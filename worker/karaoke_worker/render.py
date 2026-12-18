"""Render stages: ``render_preview`` and ``render_package``.

The synth rendering paths read the job's exact immutable revision through the
lease-authorized ``POST /internal/v1/jobs/{id}/revision`` (never the
production's newer current revision) and the SoundFont from its immutable key,
verified against the SHA-256 in the job input. Separated previews are the
exception: they validate that the input revision matches the job locally, then
download only the immutable drums, bass and other (or five, with piano and guitar) descriptors. They never fetch
the revision, SoundFont or full source and never invoke FluidSynth or Demucs. Packages (both modes) always
fetch the source once: for the original track and, for video sources, the picture.

``render_preview`` synth input: ``{"revision_id", "soundfont": {"id", "version",
"sha256", "storage_key"}, "start_ms", "end_ms", "renderer_version"}``. The
range is clipped into a temporary score shifted to 0 ms (tempo map rebased),
rendered with FluidSynth, normalized to exactly ``end_ms - start_ms`` and
encoded as ``preview.m4a`` (AAC 192k) under
``productions/{production}/working/render_preview/{input_hash}/``. Synth output:
``{"preview": <artifact>, "revision_id", "start_ms", "end_ms", "duration_ms",
"soundfont", "renderer_versions"}``.

With ``accompaniment_mode="demucs_no_vocals"``, the same absolute range is cut
from the three or five verified stems and mixed without vocals before AAC encoding.
Separated output replaces ``soundfont`` with ``accompaniment_mode`` and
``mix_version``; its ``renderer_versions`` contain worker format 2, FFmpeg,
worker and mix provenance without FluidSynth. The preview duration remains
exactly ``end_ms - start_ms`` and its browser clock starts at zero.

``render_package`` synth input: ``{"package_id" (= job id), "revision_id",
"render_config_hash" (= input hash), "renderer_version", "source_key",
"source": {"key", "sha256", "media_kind", "duration_ms"}, "soundfont",
"production": {"title", "artist", "language", "duration_ms"}, "cover":
null | <artifact>, "allow_empty_score", "model_versions"}``. Separated package
input replaces ``soundfont`` with ``accompaniment_mode="demucs_no_vocals"``,
``source_sha256``, ``demucs_model``, ``mix_version`` and the exact three or five stem
descriptors. It validates the job revision locally, then fetches and validates
that exact revision for score, lyrics and visualizer exports; an empty score is
allowed. Only the verified drums, bass and other stems (plus piano and guitar
for six-stem separations) are mixed, from 0 ms for
the production duration. SoundFont download, FluidSynth, MIDI-for-audio and the
audible-note requirement are skipped. Its v2 manifest exposes stem hashes and
sizes, never their storage descriptors.

Both package modes write the nine package files, ``audio/original.m4a`` (the
source's own audio, AAC) when the source has an audio stream,
``visualizer/waves.json`` (browser-drawn wave data) for visualizer videos with
``show_wave``, and ``manifest.json`` (uploaded last) under the staging prefix
``productions/{production}/working/render_package/{job id}/``; the worker can
never write the final ``packages/{production}/{package_id}/`` prefix, which
only the API's verified server-side copy fills. Output: ``{"package_id",
"revision_id", "render_config_hash", "duration_ms", "manifest": <artifact>,
"renderer_versions"}``; the API re-verifies every object before publishing
and records the assets itself, so the completion carries no assets.
"""

from __future__ import annotations

import hashlib
import logging
import re
import shutil
import tempfile
from importlib import metadata
from pathlib import Path
from typing import Any, Mapping

from . import cover as cover_art
from . import manifest as mf
from . import original as original_audio
from . import package
from . import separated
from . import waves
from .adapters import ffmpeg, fluidsynth, video
from .adapters.base import StageError, run_bounded
from .contracts import ContractError
from .domain import validate_lyrics, validate_score, validate_visualizer
from .main import HandlerResult, JobContext
from .score.midi import score_to_midi_bytes
from .score.musicxml import score_to_musicxml_bytes

log = logging.getLogger("karaoke_worker.render")

PREVIEW_NAME = "preview.m4a"
_UUID = re.compile(r"^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$")
_HEX64 = re.compile(r"^[0-9a-f]{64}$")


def _invalid(message: str) -> StageError:
    return StageError("invalid_input", message, False)


def _int(value: Any) -> bool:
    return isinstance(value, int) and not isinstance(value, bool)


def _digest(path: Path) -> str:
    h = hashlib.sha256()
    with open(path, "rb") as fh:
        for chunk in iter(lambda: fh.read(1 << 20), b""):
            h.update(chunk)
    return h.hexdigest()


def worker_version() -> str:
    try:
        return metadata.version("karaoke-worker")
    except metadata.PackageNotFoundError:
        return "0"


def renderer_versions(job_input: Mapping[str, Any]) -> dict[str, str]:
    fs, ff = fluidsynth.version(), video.ffmpeg_version()
    if not fs or not ff:
        raise StageError("tool_unavailable", "FluidSynth and FFmpeg must be installed to render", False)
    versions = {"fluidsynth": fs, "ffmpeg": ff, "worker_format": str(mf.FORMAT_VERSION), "worker": worker_version()}
    renderer = job_input.get("renderer_version")
    if isinstance(renderer, str) and renderer:
        versions["renderer"] = renderer
    models = job_input.get("model_versions")
    if isinstance(models, Mapping):
        for name, value in sorted(models.items()):
            if isinstance(name, str) and re.fullmatch(r"[a-z][a-z0-9_]{0,63}", name) and isinstance(value, (str, int)) and str(value):
                versions[f"model_{name}"] = str(value)
    return versions


def separated_renderer_versions(job_input: Mapping[str, Any], spec: separated.SeparatedSpec) -> dict[str, str]:
    ff = video.ffmpeg_version()
    if not ff:
        raise StageError("tool_unavailable", "FFmpeg must be installed to render", False)
    versions = {"ffmpeg": ff, "worker_format": "2", "worker": worker_version(), "mix": spec.mix_version}
    renderer = job_input.get("renderer_version")
    if isinstance(renderer, str) and renderer:
        versions["renderer"] = renderer
    return versions


class _Render:
    def __init__(self, ctx: JobContext, settings: Any, workspace: Path):
        self.ctx, self.settings, self.ws, self.job = ctx, settings, workspace, ctx.job
        self.cancel = ctx.lease_lost

    def check(self) -> None:
        self.ctx.check()

    def checkpoint(self, progress: int, assets: list[dict] = ()) -> None:
        self.check()
        self.ctx.client.checkpoint(self.job, progress, assets=list(assets))

    def download_verified(self, key: str, sha256: str, dest: Path, what: str, *, expected_size: int | None = None) -> Path:
        self.check()
        self.ctx.client.download(self.job, key, dest)
        if expected_size is not None and dest.stat().st_size != expected_size:
            raise StageError("input_integrity", f"The {what} does not match its recorded size", False)
        if _digest(dest) != sha256:
            raise StageError("input_integrity", f"The {what} does not match its recorded SHA-256", False)
        return dest

    def upload(self, key: str, path: Path, mime: str, kind: str) -> dict:
        self.check()
        return self.ctx.client.upload(self.job, key, path, mime, kind=kind)

    def revision(self) -> dict:
        """The job's exact revision, contract-validated."""
        self.check()
        rev = self.ctx.client.revision(self.job)
        if rev.get("id") != self.job.revision_id or rev.get("id") != self.job.input.get("revision_id"):
            raise _invalid("the API returned a revision other than the job's revision")
        try:
            validate_score(rev["score"])
            validate_lyrics(rev["lyrics"])
            validate_visualizer(rev["visualizer"])
        except ContractError as exc:
            raise _invalid(str(exc)) from None
        except (KeyError, TypeError, ValueError):
            raise _invalid("the job revision does not satisfy its contracts") from None
        return rev

    def soundfont(self) -> tuple[Path, dict]:
        sf = self.job.input.get("soundfont")
        if not (isinstance(sf, Mapping) and isinstance(sf.get("id"), str) and _UUID.match(sf["id"])
                and isinstance(sf.get("version"), str) and sf["version"]
                and isinstance(sf.get("sha256"), str) and _HEX64.match(sf["sha256"])
                and sf.get("storage_key") == f"soundfonts/{sf['id']}/{sf['sha256']}.sf2"):
            raise _invalid("the job input has no valid immutable SoundFont")
        path = self.download_verified(sf["storage_key"], sf["sha256"], self.ws / "soundfont.sf2", "SoundFont")
        fluidsynth.check_soundfont(path)
        return path, {"id": sf["id"], "version": sf["version"], "sha256": sf["sha256"]}


def _run(body, settings: Any, ctx: JobContext) -> HandlerResult:
    ctx.check()
    root = settings.workspace_root
    if root is not None:
        Path(root).mkdir(parents=True, exist_ok=True)
    ws = Path(tempfile.mkdtemp(prefix=f"karaoke-{ctx.job.kind}-", dir=root))
    try:
        return body(_Render(ctx, settings, ws))
    except StageError as exc:
        if exc.code == "process_cancelled" or ctx.lease_lost.is_set():
            ctx.check()
        raise
    finally:
        shutil.rmtree(ws, ignore_errors=True)


def staging_prefix(production_id: str, job_id: str) -> str:
    """The only prefix a render_package job may write; the API copies verified objects to packages/."""
    if not (_UUID.match(production_id) and _UUID.match(job_id)):
        raise _invalid("staging prefix needs a production UUID and a job UUID")
    return f"productions/{production_id}/working/render_package/{job_id}/"


def preview_key(production_id: str, input_hash: str) -> str:
    if not (_UUID.match(production_id) and _HEX64.match(input_hash)):
        raise _invalid("preview key needs a production UUID and an input hash")
    return f"productions/{production_id}/working/render_preview/{input_hash}/{PREVIEW_NAME}"


def _render_separated_preview(r: _Render, start: int, end: int) -> HandlerResult:
    job, settings = r.job, r.settings
    if job.input.get("revision_id") != job.revision_id:
        raise _invalid("separated preview input must match the job's revision")
    spec = separated.parse_separated_input(job.input, production_id=job.production_id)
    versions = separated_renderer_versions(job.input, spec)
    stems = {}
    for descriptor in spec.stems:
        stems[descriptor.name] = r.download_verified(
            descriptor.storage_key,
            descriptor.sha256,
            r.ws / f"{descriptor.name}.wav",
            f"{descriptor.name} stem",
            expected_size=descriptor.size_bytes,
        )
    r.checkpoint(20)
    duration = end - start
    wav = separated.mix_no_vocals(stems, r.ws / "mix", start_ms=start, duration_ms=duration,
                                  timeout=settings.ffmpeg_timeout, cancel_event=r.cancel)
    r.check()
    out = r.ws / PREVIEW_NAME
    package.encode_aac(wav, out, timeout=settings.ffmpeg_timeout, cancel_event=r.cancel)
    video.check_audio(ffmpeg.probe(out, timeout=settings.ffmpeg_timeout, cancel_event=r.cancel), duration, "aac")
    asset = r.upload(preview_key(job.production_id, job.input_hash), out, "audio/mp4", "preview")
    r.checkpoint(90, [asset])
    output = {"preview": asset, "revision_id": job.revision_id, "start_ms": start, "end_ms": end,
              "duration_ms": duration, "accompaniment_mode": "demucs_no_vocals", "mix_version": spec.mix_version,
              "renderer_versions": versions}
    return HandlerResult(output=output, assets=[asset])


def render_preview(r: _Render) -> HandlerResult:
    job, settings = r.job, r.settings
    start, end = job.input.get("start_ms"), job.input.get("end_ms")
    if not (_int(start) and _int(end) and 0 <= start < end and end - start <= package.MAX_PREVIEW_MS):
        raise _invalid("preview range must be 0 <= start_ms < end_ms with at most 30 s")
    if separated.accompaniment_mode(job.input) == "demucs_no_vocals":
        return _render_separated_preview(r, start, end)
    versions = renderer_versions(job.input)
    rev = r.revision()
    try:
        clipped = package.clip_score(rev["score"], start, end)
    except ValueError as exc:
        raise _invalid(str(exc)) from None
    soundfont, sf_meta = r.soundfont()
    r.checkpoint(20)
    duration = end - start
    wav = package.render_accompaniment(clipped, soundfont, r.ws / "audio", duration_ms=duration,
                                       timeout=settings.fluidsynth_timeout, cancel_event=r.cancel)
    r.check()
    out = r.ws / PREVIEW_NAME
    package.encode_aac(wav, out, timeout=settings.ffmpeg_timeout, cancel_event=r.cancel)
    video.check_audio(ffmpeg.probe(out, timeout=settings.ffmpeg_timeout, cancel_event=r.cancel), duration, "aac")
    asset = r.upload(preview_key(job.production_id, job.input_hash), out, "audio/mp4", "preview")
    r.checkpoint(90, [asset])
    output = {"preview": asset, "revision_id": rev["id"], "start_ms": start, "end_ms": end, "duration_ms": duration,
              "soundfont": sf_meta, "renderer_versions": versions}
    return HandlerResult(output=output, assets=[asset])


def _package_input(job: Any) -> dict:
    inp = job.input
    production, source = inp.get("production"), inp.get("source")
    if inp.get("package_id") != job.id or inp.get("render_config_hash") != job.input_hash:
        raise _invalid("package input does not match the job")
    if not (isinstance(production, Mapping) and isinstance(production.get("title"), str) and production["title"]
            and isinstance(production.get("artist"), str) and production.get("language") in ("ru", "en")
            and _int(production.get("duration_ms")) and production["duration_ms"] > 0):
        raise _invalid("package input has no valid production metadata")
    if not (isinstance(source, Mapping) and source.get("media_kind") in ("audio", "video") and isinstance(source.get("sha256"), str)
            and _HEX64.match(source["sha256"]) and source.get("key") == f"sources/{job.production_id}/{source['sha256']}"
            and source.get("key") == inp.get("source_key")):
        raise _invalid("package input has no valid immutable source")
    return {"production": production, "source": source}


def _cover(r: _Render, visualizer: Mapping[str, Any], dest: Path, wav: Path,
           production: Mapping[str, Any]) -> tuple[Path, Path | None]:
    """The cover and, for the ``overlay`` style, the frame background of the visualizer video.

    No cover asset: the generated cover (karaoke_worker.cover) drawn from the
    final mix, colours, title and artist. Style ``image`` (or none, older jobs):
    the asset letterboxed by FFmpeg. Style ``overlay``: the asset under the
    scrim, wave, title and credit, plus its blurred 1280x720 frame background.
    """
    cover = r.job.input.get("cover")
    timeout = r.settings.ffmpeg_timeout
    background = None
    if cover is None:
        cover_art.render_cover(wav, dest, visualizer=visualizer, title=production["title"],
                               artist=production.get("artist"), font_dir=r.settings.cover_font_dir)
    else:
        if not (isinstance(cover, Mapping) and isinstance(cover.get("storage_key"), str)
                and cover["storage_key"].startswith(f"productions/{r.job.production_id}/")
                and isinstance(cover.get("sha256"), str) and _HEX64.match(cover["sha256"])):
            raise _invalid("package input has an invalid cover asset")
        style, credit = cover.get("style", "image"), cover.get("credit", "")
        if style not in ("image", "overlay"):
            raise StageError("invalid_input", "Unknown cover style", False)
        if not isinstance(credit, str):
            raise _invalid("package input has an invalid cover credit")
        image = r.download_verified(cover["storage_key"], cover["sha256"], r.ws / "cover-source", "cover image")
        if style == "overlay":
            font_dir = r.settings.cover_font_dir
            cover_art.render_overlay_cover(image, wav, dest, visualizer=visualizer, title=production["title"],
                                           artist=production.get("artist"), credit=credit, font_dir=font_dir)
            # In the job workspace, outside the package folder: the frame is not a package file.
            background = cover_art.frame_background(image, r.ws / "frame.png", visualizer=visualizer,
                                                    credit=credit, font_dir=font_dir)
        else:
            run_bounded(video.cover_from_image_command(image, dest, visualizer), timeout, r.cancel,
                        failure_code="encode_failed")
    if not dest.is_file() or dest.stat().st_size == 0:
        raise StageError("encode_failed", "No cover image was produced", False)
    return dest, background


def _source_picture(source: Mapping[str, Any], probe: Mapping[str, Any]) -> dict | None:
    """The source's own video stream, or ``None`` when the package gets the visualizer video."""
    return video.video_stream(probe) if source["media_kind"] == "video" else None


def _final_video(r: _Render, source: Mapping[str, Any], local: Path, probe: Mapping[str, Any], wav: Path, cover: Path,
                 visualizer: Mapping[str, Any], duration_ms: int, out: Path, background: Path | None = None) -> None:
    """The visualizer video (over ``background`` when given) or the source's own picture with the new audio.

    ``local`` is the downloaded, verified source and ``probe`` its FFprobe body.
    """
    timeout = r.settings.ffmpeg_timeout
    stream = _source_picture(source, probe)
    if stream is None:
        commands = [video.visualizer_command(wav, cover, out, visualizer, duration_ms=duration_ms,
                                             background=background)]
    elif video.can_copy(stream):
        # A copied stream that fails the output check is re-encoded once.
        index = video.stream_index(stream)
        commands = [video.source_video_command(local, wav, out, copy=True, duration_ms=duration_ms, stream_index=index),
                    video.source_video_command(local, wav, out, copy=False, duration_ms=duration_ms, stream_index=index)]
    else:
        commands = [video.source_video_command(local, wav, out, copy=False, duration_ms=duration_ms,
                                               stream_index=video.stream_index(stream))]
    for i, command in enumerate(commands):
        r.check()
        run_bounded(command, timeout, r.cancel, failure_code="encode_failed")
        try:
            video.check_final_video(ffmpeg.probe(out, timeout=timeout, cancel_event=r.cancel), duration_ms)
            return
        except StageError:
            if i == len(commands) - 1:
                raise
            log.info("job %s: copied video failed the output check; re-encoding", r.job.id)


# Failures of these codes stop the job; any other original-track failure only drops the optional file.
_FATAL_CODES = frozenset({"process_cancelled", "process_timeout"})


def _original_track(r: _Render, local: Path, probe: Mapping[str, Any], m4a: Path, duration_ms: int) -> Path | None:
    """Decode and publish the optional original track; its exact-length WAV, or None.

    The original is optional: an undecodable or drifting audio stream logs a
    warning and the package is published without ``audio/original.m4a``.
    Cancellation, timeouts and a lost lease still abort the render.
    """
    if not original_audio.has_audio(probe):
        return None
    timeout = r.settings.ffmpeg_timeout
    try:
        wav = original_audio.decode_wav(local, r.ws / "original" / "original.wav", duration_ms=duration_ms,
                                        timeout=timeout, cancel_event=r.cancel)
        package.encode_aac(wav, m4a, timeout=timeout, cancel_event=r.cancel)
        video.check_audio(ffmpeg.probe(m4a, timeout=timeout, cancel_event=r.cancel), duration_ms, "aac")
        return wav
    except StageError as exc:
        if exc.code in _FATAL_CODES:
            raise
        r.check()
        m4a.unlink(missing_ok=True)
        log.warning("job %s: no original track (%s): %s", r.job.id, exc.code, exc)
        return None


def render_package(r: _Render) -> HandlerResult:
    job, settings = r.job, r.settings
    meta = _package_input(job)
    production, source = meta["production"], meta["source"]
    duration = production["duration_ms"]
    mode = separated.accompaniment_mode(job.input)
    spec = None
    if mode == "demucs_no_vocals":
        if job.input.get("revision_id") != job.revision_id:
            raise _invalid("separated package input must match the job's revision")
        spec = separated.parse_separated_input(job.input, production_id=job.production_id)
        versions = separated_renderer_versions(job.input, spec)
    else:
        versions = renderer_versions(job.input)
    rev = r.revision()
    score, lyrics, visualizer = rev["score"], rev["lyrics"], rev["visualizer"]
    if score["duration_ms"] != duration or lyrics["duration_ms"] != duration:
        raise _invalid("the revision duration does not match the production duration")
    if mode == "synth" and package.audible_note_count(score) == 0 and job.input.get("allow_empty_score") is not True:
        raise StageError("empty_score", "The score has no audible notes and silence was not confirmed", False)

    if spec is not None:
        stems = {}
        for descriptor in spec.stems:
            stems[descriptor.name] = r.download_verified(
                descriptor.storage_key,
                descriptor.sha256,
                r.ws / f"{descriptor.name}.wav",
                f"{descriptor.name} stem",
                expected_size=descriptor.size_bytes,
            )
    else:
        soundfont, sf_meta = r.soundfont()
    r.checkpoint(10)

    root = r.ws / "package"
    for sub in ("audio", "video", "score", "lyrics"):
        (root / sub).mkdir(parents=True, exist_ok=True)
    if spec is not None:
        wav = separated.mix_no_vocals(stems, r.ws / "mix", start_ms=0, duration_ms=duration,
                                      timeout=settings.ffmpeg_timeout, cancel_event=r.cancel)
    else:
        wav = package.render_accompaniment(score, soundfont, r.ws / "render", duration_ms=duration,
                                           timeout=settings.fluidsynth_timeout, cancel_event=r.cancel)
    r.checkpoint(40)
    flac, m4a = root / "audio" / "accompaniment.flac", root / "audio" / "accompaniment.m4a"
    package.encode_audio(wav, flac, m4a, timeout=settings.ffmpeg_timeout, cancel_event=r.cancel)
    video.check_audio(ffmpeg.probe(flac, timeout=settings.ffmpeg_timeout, cancel_event=r.cancel), duration, "flac")
    video.check_audio(ffmpeg.probe(m4a, timeout=settings.ffmpeg_timeout, cancel_event=r.cancel), duration, "aac")
    timeout = settings.ffmpeg_timeout
    local = r.download_verified(source["key"], source["sha256"], r.ws / "source", "source")
    source_probe = ffmpeg.probe(local, timeout=timeout, cancel_event=r.cancel)
    orig_wav = _original_track(r, local, source_probe, root / "audio" / "original.m4a", duration)
    cover, background = _cover(r, visualizer, root / "cover.jpg", wav, production)
    r.checkpoint(55)
    _final_video(r, source, local, source_probe, wav, cover, visualizer, duration, root / "video" / "final.mp4",
                 background)
    if _source_picture(source, source_probe) is None and visualizer.get("show_wave"):
        waves.write_waves(wav, orig_wav, root / "visualizer" / "waves.json", duration_ms=duration,
                          color=visualizer["foreground"])
    r.checkpoint(80)

    try:
        score_midi = score_to_midi_bytes(score)
    except ValueError as exc:
        raise _invalid(str(exc)) from None
    (root / "score" / "score.mid").write_bytes(score_midi)
    (root / "score" / "score.musicxml").write_bytes(score_to_musicxml_bytes(score))
    package.write_vtt(lyrics, root / "lyrics" / "cues.vtt")
    package.write_words(lyrics, root / "lyrics" / "words.json")
    package.write_json(visualizer, root / "visualizer.json")
    if spec is not None:
        manifest = mf.build_manifest_v2(package_id=job.id, revision_id=rev["id"], title=production["title"],
                                        artist=production["artist"], language=production["language"], duration_ms=duration,
                                        demucs_model=spec.demucs_model, mix_version=spec.mix_version,
                                        stems=job.input["stems"], renderer_versions=versions, root=root)
    else:
        manifest = mf.build_manifest(package_id=job.id, revision_id=rev["id"], title=production["title"],
                                     artist=production["artist"], language=production["language"], duration_ms=duration,
                                     soundfont=sf_meta, renderer_versions=versions, root=root)
    mf.verify_files(manifest, root)
    manifest_path = mf.write_manifest(manifest, r.ws / mf.MANIFEST_NAME)

    prefix = staging_prefix(job.production_id, job.id)
    for entry in manifest["files"]:
        r.upload(prefix + entry["path"], root.joinpath(*entry["path"].split("/")), entry["mime"], "package_file")
    r.checkpoint(95)
    manifest_asset = r.upload(prefix + mf.MANIFEST_NAME, manifest_path, "application/json", "package_manifest")
    output = {"package_id": job.id, "revision_id": rev["id"], "render_config_hash": job.input_hash, "duration_ms": duration,
              "manifest": manifest_asset, "renderer_versions": versions}
    return HandlerResult(output=output, assets=[])
