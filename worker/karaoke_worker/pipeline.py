"""Stage orchestration for the CPU pipeline: ingest, separate, lyrics and score.

The render kinds (``render_preview``, ``render_package``) are registered here
too; their stages live in :mod:`karaoke_worker.render`.

Each job runs in its own temporary workspace (removed even on failure):

* ``ingest`` downloads the immutable source through a signed GET, checks its
  bytes against the SHA-256 in its key, probes and normalizes it with FFmpeg,
  uploads ``working.wav`` and completes with
  ``{"working_wav": <artifact>, "duration_ms", "media_kind", "technical"}``.
* ``separate`` downloads ``input.ingest.working_wav`` (hash-checked), runs CPU
  Demucs and completes with ``{"vocals", "drums", "bass", "other": <artifact>,
  "model"}`` (plus ``"piano"`` and ``"guitar"`` for ``htdemucs_6s``).
* ``transcribe_lyrics`` runs faster-whisper on the vocals stem (see
  :mod:`karaoke_worker.lyrics`) and uploads ``lyrics.json``.
* ``transcribe_score`` downloads (hash-checked) ``working.wav`` and the four
  stems and estimates one initial tempo from ``working.wav`` (librosa). Legacy
  jobs and ``score_transcriber=basic_pitch`` jobs run Basic Pitch separately on
  bass, other and vocals and turn drum onsets into channel-9 kicks. Jobs with
  ``score_transcriber=mr_mt3`` instead transcribe the full mix with pinned
  MR-MT3, run Basic Pitch only on vocals, preserve model programs in the
  canonical score and upload the raw diagnostic ``mr_mt3.mid`` as working kind
  ``transcriber_midi``. Both paths upload ``score.json`` (kind ``score``),
  ``score.mid`` (``midi``) and ``score.musicxml`` (``musicxml``). Output records
  ``score_transcriber``, full model provenance and resources, plus optional
  ``model_midi``; reuse requires the complete identity to match and is disabled
  when Basic Pitch (or selected MR-MT3) is unavailable.
* ``score_transcriber=stem_ensemble`` (explicit only, never a fallback; needs
  ``demucs_model=htdemucs_6s``, else ``invalid_parameter``; any of the six
  stems missing fails with ``stem_missing``, Basic Pitch missing with
  ``model_unavailable`` before beat tracking) tracks beats on ``working.wav``
  with pinned Beat This!, derives a tempo map and a sixteenth grid
  (:mod:`karaoke_worker.score.beatgrid`), runs Basic Pitch with per-stem presets
  (:mod:`karaoke_worker.score.stem_presets`) on bass, guitar, piano, other and
  vocals (raw MIDI uploaded as ``<stem>.raw.mid``, kind ``transcriber_midi``)
  and classifies drum hits of the drums stem in house
  (:mod:`karaoke_worker.adapters.drum_bands`). Pitched stems except vocals,
  and the drum onsets, are gently quantized; with fewer than two beats the
  librosa tempo is used, nothing is quantized and ``beats_insufficient`` is
  warned. It writes the six-track ``ensemble`` layout with the tempo map and
  adds ``drum_onsets`` (raw classifier hits) and ``quantized_notes`` (pitched
  notes whose start or end snapped to the grid; drums excluded) to the output.
  Each raw MIDI is registered at its stem's checkpoint. Its reuse identity also
  covers Beat This!, the presets, the drum classifier and the grid, with flat
  ``*_version`` / ``beat_this_checkpoint_sha256`` keys for package manifests.

An artifact is ``{"kind", "storage_key", "mime", "size_bytes", "sha256"}``.
Keys are deterministic: ``productions/{production}/working/{stage}/
{input_hash}/{filename}``, where ``input_hash`` is the claim's own input hash
(the source SHA-256 for ingest, the API's canonical stage hash afterwards).
After the artifacts, a ``stage.json`` manifest (stage, input hash, output and
artifacts) is uploaded last. A re-run of the same input downloads the
manifest and every artifact it lists; if all exist with matching size and
SHA-256, the stored output is reused instead of recomputing. A missing object
(404) or any mismatch simply recomputes and overwrites the same keys, so
re-runs never duplicate assets (the API upserts by key) or jobs.
"""

from __future__ import annotations

import hashlib
import json
import logging
import math
import os
import re
import shutil
import tempfile
import time
from dataclasses import dataclass
from functools import partial
from importlib import metadata
from pathlib import Path
from typing import Any, Callable, Mapping

from . import lyrics, render
from .adapters import basic_pitch, beat_this, demucs, drum_bands, ffmpeg, mr_mt3, rhythm, whisper
from .adapters.base import StageError
from .api_client import StorageError
from .contracts import contract_json_dumps
from .main import Handler, HandlerResult, JobContext
from .score import beatgrid, builder, model_draft, stem_presets

log = logging.getLogger("karaoke_worker.pipeline")

MANIFEST_NAME = "stage.json"
MANIFEST_VERSION = 1
LYRICS_NAME = "lyrics.json"
SCORE_BUILDER_VERSION = 2
SCORE_STEMS = ("bass", "other", "vocals")  # transcribed by Basic Pitch; drums come from onsets
TRANSCRIBERS = ("basic_pitch", "mr_mt3", "stem_ensemble")
ENSEMBLE_STEMS = ("bass", "guitar", "piano", "other", "vocals")  # Basic Pitch; drums come from drum_bands
ENSEMBLE_DEMUCS_MODEL = "htdemucs_6s"
SCORE_MIMES = {"score": "application/json", "midi": "audio/midi", "musicxml": "application/vnd.recordare.musicxml+xml"}
ARTIFACT_KEYS = ("kind", "storage_key", "mime", "size_bytes", "sha256")

_UUID = re.compile(r"^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$")
_HEX64 = re.compile(r"^[0-9a-f]{64}$")
_STAGE = re.compile(r"^[a-z][a-z0-9_]{0,63}$")
_FILENAME = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$")
_SEGMENT = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$")


@dataclass(frozen=True)
class Settings:
    max_duration_ms: int = 1_200_000
    max_source_bytes: int = 1 << 30
    ffmpeg_timeout: float = 900.0
    demucs_timeout: float = 3600.0
    demucs_model: str = demucs.DEFAULT_MODEL
    whisper_model: str = whisper.DEFAULT_MODEL
    whisper_cpu_threads: int = max(1, min(8, os.cpu_count() or 1))
    whisper_timeout: float = 3600.0
    basic_pitch_timeout: float = 1800.0
    score_transcriber: str = "basic_pitch"
    mr_mt3_timeout: float = 7200.0
    mr_mt3_download_timeout: float = 300.0
    mr_mt3_cache_dir: Path = Path("/models/mr-mt3")
    beat_this_timeout: float = 1800.0
    beat_this_download_timeout: float = 300.0
    beat_this_cache_dir: Path = Path("/models/beat-this")
    fluidsynth_timeout: float = 1800.0
    other_program: int = 0  # GM program of the "Other" score track
    workspace_root: Path | None = None  # None: the system temporary directory
    cover_font_dir: Path = Path("/usr/share/fonts/truetype/dejavu")  # DejaVu Sans (fonts-dejavu-core)

    @classmethod
    def from_env(cls, env: Mapping[str, str] = os.environ) -> "Settings":
        def positive(name: str, default: float, kind: Callable[[str], Any]) -> Any:
            raw = env.get(name)
            if raw in (None, ""):
                return default
            try:
                value = kind(raw)
            except ValueError:
                raise SystemExit(f"{name} must be a positive number") from None
            if not math.isfinite(value) or value <= 0:
                raise SystemExit(f"{name} must be a positive number")
            return value

        model = env.get("DEMUCS_MODEL") or demucs.DEFAULT_MODEL
        try:
            demucs.validate_model(model)
        except StageError:
            raise SystemExit("DEMUCS_MODEL must be a short lowercase model name") from None
        whisper_model = env.get("WHISPER_MODEL") or whisper.DEFAULT_MODEL
        try:
            whisper.validate_model(whisper_model)
        except StageError:
            raise SystemExit("WHISPER_MODEL must be a faster-whisper model size name") from None
        score_transcriber = env.get("SCORE_TRANSCRIBER") or cls.score_transcriber
        if score_transcriber not in TRANSCRIBERS:
            raise SystemExit("SCORE_TRANSCRIBER must be basic_pitch, mr_mt3 or stem_ensemble")
        if score_transcriber == "stem_ensemble" and model != ENSEMBLE_DEMUCS_MODEL:
            raise SystemExit("SCORE_TRANSCRIBER=stem_ensemble requires DEMUCS_MODEL=htdemucs_6s")
        mr_mt3_cache_dir = env.get("KARAOKE_MR_MT3_CACHE_DIR")
        beat_this_cache_dir = env.get("KARAOKE_BEAT_THIS_CACHE_DIR")
        other_program = env.get("KARAOKE_OTHER_PROGRAM") or "0"
        if not re.fullmatch(r"[0-9]{1,3}", other_program) or int(other_program) > 127:
            raise SystemExit("KARAOKE_OTHER_PROGRAM must be a General MIDI program number 0-127")
        root = env.get("KARAOKE_WORKSPACE_DIR")
        cover_font_dir = env.get("COVER_FONT_DIR")
        return cls(
            max_duration_ms=positive("MAX_DURATION_MS", cls.max_duration_ms, int),
            max_source_bytes=positive("MAX_SOURCE_BYTES", cls.max_source_bytes, int),
            ffmpeg_timeout=positive("KARAOKE_FFMPEG_TIMEOUT_S", cls.ffmpeg_timeout, float),
            demucs_timeout=positive("KARAOKE_DEMUCS_TIMEOUT_S", cls.demucs_timeout, float),
            demucs_model=model,
            whisper_model=whisper_model,
            whisper_cpu_threads=positive("KARAOKE_WHISPER_CPU_THREADS", cls.whisper_cpu_threads, int),
            whisper_timeout=positive("KARAOKE_WHISPER_TIMEOUT_S", cls.whisper_timeout, float),
            basic_pitch_timeout=positive("KARAOKE_BASIC_PITCH_TIMEOUT_S", cls.basic_pitch_timeout, float),
            score_transcriber=score_transcriber,
            mr_mt3_timeout=positive("KARAOKE_MR_MT3_TIMEOUT_S", cls.mr_mt3_timeout, float),
            mr_mt3_download_timeout=positive("KARAOKE_MR_MT3_DOWNLOAD_TIMEOUT_S", cls.mr_mt3_download_timeout, float),
            mr_mt3_cache_dir=Path(mr_mt3_cache_dir) if mr_mt3_cache_dir else cls.mr_mt3_cache_dir,
            beat_this_timeout=positive("KARAOKE_BEAT_THIS_TIMEOUT_S", cls.beat_this_timeout, float),
            beat_this_download_timeout=positive("KARAOKE_BEAT_THIS_DOWNLOAD_TIMEOUT_S", cls.beat_this_download_timeout, float),
            beat_this_cache_dir=Path(beat_this_cache_dir) if beat_this_cache_dir else cls.beat_this_cache_dir,
            fluidsynth_timeout=positive("KARAOKE_FLUIDSYNTH_TIMEOUT_S", cls.fluidsynth_timeout, float),
            other_program=int(other_program),
            workspace_root=Path(root) if root else None,
            cover_font_dir=Path(cover_font_dir) if cover_font_dir else cls.cover_font_dir,
        )


def artifact_key(production_id: str, stage: str, input_hash: str, filename: str) -> str:
    """The deterministic working key of one stage artifact."""
    if not (isinstance(production_id, str) and _UUID.match(production_id)):
        raise StageError("invalid_input", "production id is not a UUID", False)
    if not (isinstance(stage, str) and _STAGE.match(stage)):
        raise StageError("invalid_input", "stage name is not snake_case", False)
    if not (isinstance(input_hash, str) and _HEX64.match(input_hash)):
        raise StageError("invalid_input", "input hash is not 64 lowercase hex characters", False)
    if not (isinstance(filename, str) and _FILENAME.match(filename)) or ".." in filename:
        raise StageError("invalid_input", "artifact filename is not a safe file name", False)
    return f"productions/{production_id}/working/{stage}/{input_hash}/{filename}"


def working_prefix(production_id: str) -> str:
    return f"productions/{production_id}/working/"


def _safe_working_key(key: Any, production_id: str) -> bool:
    if not isinstance(key, str) or not key.startswith(working_prefix(production_id)):
        return False
    rest = key[len(working_prefix(production_id)):].split("/")
    return bool(rest) and all(_SEGMENT.match(s) and ".." not in s for s in rest)


def file_digest(path: Path) -> tuple[str, int]:
    digest, size = hashlib.sha256(), 0
    with open(path, "rb") as fh:
        for chunk in iter(lambda: fh.read(1 << 20), b""):
            digest.update(chunk)
            size += len(chunk)
    return digest.hexdigest(), size


def _is_artifact(value: Any) -> bool:
    return (isinstance(value, dict) and set(value) == set(ARTIFACT_KEYS) and all(isinstance(value[k], str) for k in ("kind", "storage_key", "mime"))
            and isinstance(value["size_bytes"], int) and not isinstance(value["size_bytes"], bool) and value["size_bytes"] >= 0
            and isinstance(value["sha256"], str) and bool(_HEX64.match(value["sha256"])))


def _is_warning(value: Any) -> bool:
    return isinstance(value, dict) and set(value) == {"code", "message"} and all(isinstance(v, str) for v in value.values())


def _limit(configured: int, requested: Any) -> int:
    """A job parameter may tighten a configured limit, never loosen it."""
    if isinstance(requested, int) and not isinstance(requested, bool) and requested > 0:
        return min(configured, requested)
    return configured


class _Stage:
    """One job's stage run: workspace, uploads, manifest and reuse."""

    def __init__(self, ctx: JobContext, settings: Settings, stage: str, workspace: Path):
        self.ctx, self.settings, self.stage, self.ws = ctx, settings, stage, workspace
        self.job = ctx.job
        self.production = self.job.production_id

    def key(self, filename: str) -> str:
        return artifact_key(self.production, self.stage, self.job.input_hash, filename)

    def download(self, key: str, dest: Path) -> Path:
        self.ctx.check()
        return self.ctx.client.download(self.job, key, dest)

    def upload(self, filename: str, path: Path, mime: str, kind: str) -> dict:
        self.ctx.check()
        return self.ctx.client.upload(self.job, self.key(filename), path, mime, kind=kind)

    def checkpoint(self, progress: int, assets: list[dict] = (), warnings: list[dict] = ()) -> None:
        self.ctx.check()
        self.ctx.client.checkpoint(self.job, progress, warnings=list(warnings), assets=list(assets))

    def finish(self, output: dict, artifacts: list[dict], warnings: list[dict] = ()) -> HandlerResult:
        """Upload the manifest last and return the completion result."""
        warnings = [dict(w) for w in warnings]
        manifest = {"version": MANIFEST_VERSION, "stage": self.stage, "input_hash": self.job.input_hash,
                    "output": output, "artifacts": artifacts, "warnings": warnings}
        path = self.ws / MANIFEST_NAME
        path.write_text(contract_json_dumps(manifest), encoding="utf-8")
        manifest_asset = self.upload(MANIFEST_NAME, path, "application/json", "stage_manifest")
        return HandlerResult(output=output, assets=[*artifacts, manifest_asset], warnings=warnings)

    def reuse(self, expected: Mapping[str, Any] | None = None) -> HandlerResult | None:
        """Return the stored result if its manifest and every artifact verify.

        ``expected`` lists output fields that depend on job parameters (the
        input hash covers only kind and input): each must be present in the
        stored output with exactly this value, otherwise the stage recomputes.
        """
        reuse_dir = self.ws / "reuse"
        reuse_dir.mkdir()
        manifest_path = reuse_dir / MANIFEST_NAME
        if not self._fetch(self.key(MANIFEST_NAME), manifest_path):
            return None
        try:
            manifest = json.loads(manifest_path.read_text(encoding="utf-8"))
        except (UnicodeDecodeError, ValueError):
            return self._reject("unreadable manifest")
        if not (isinstance(manifest, dict) and manifest.get("version") == MANIFEST_VERSION and manifest.get("stage") == self.stage
                and manifest.get("input_hash") == self.job.input_hash and isinstance(manifest.get("output"), dict)
                and isinstance(manifest.get("artifacts"), list) and manifest["artifacts"]):
            return self._reject("manifest does not describe this input")
        for field, value in (expected or {}).items():
            if field not in manifest["output"] or manifest["output"][field] != value:
                return self._reject(f"stored {field} does not match the job parameters")
        if self.stage == "separate":
            # A pre-six-stem run of htdemucs_6s stored only four stems; recompute it.
            stem_keys = {"model"} | set(demucs.stems_for(manifest["output"]["model"]))
            if set(manifest["output"]) != stem_keys:
                return self._reject("stored stems do not match the model")
        artifacts = manifest["artifacts"]
        warnings = manifest.get("warnings", [])
        if not (isinstance(warnings, list) and all(_is_warning(w) for w in warnings)):
            return self._reject("malformed warnings")
        keys = set()
        for i, a in enumerate(artifacts):
            if not _is_artifact(a):
                return self._reject("malformed artifact")
            filename = a["storage_key"].rsplit("/", 1)[-1]
            try:
                expected = self.key(filename)
            except StageError:
                return self._reject("unsafe artifact name")
            if a["storage_key"] != expected or filename == MANIFEST_NAME:
                return self._reject("artifact key is not deterministic")
            local = reuse_dir / f"{i}-{filename}"
            if not self._fetch(a["storage_key"], local):
                return None
            if file_digest(local) != (a["sha256"], a["size_bytes"]):
                return self._reject("artifact bytes do not match")
            local.unlink()
            keys.add(a["storage_key"])
        referenced = [v for v in manifest["output"].values() if isinstance(v, dict) and "storage_key" in v]
        if not all(_is_artifact(v) and v in artifacts for v in referenced):
            return self._reject("output references unknown artifacts")
        digest, size = file_digest(manifest_path)
        manifest_asset = {"kind": "stage_manifest", "storage_key": self.key(MANIFEST_NAME), "mime": "application/json",
                          "size_bytes": size, "sha256": digest}
        log.info("job %s kind=%s reusing %d verified artifacts", self.job.id, self.job.kind, len(keys))
        return HandlerResult(output=manifest["output"], assets=[*artifacts, manifest_asset], warnings=warnings)

    def _fetch(self, key: str, dest: Path) -> bool:
        try:
            self.download(key, dest)
        except StorageError as exc:
            if exc.code == "storage_not_found":
                return False
            raise
        return True

    def _reject(self, reason: str) -> None:
        log.info("job %s kind=%s not reusing stored output: %s", self.job.id, self.job.kind, reason)
        return None


def _run(stage_name: str, body: Callable[[_Stage], HandlerResult], settings: Settings, ctx: JobContext,
         expect: Callable[[Any, Settings], Mapping[str, Any] | None] | None = None) -> HandlerResult:
    """Run one stage, reusing a verified stored result when allowed.

    ``expect`` (when given) returns the output fields a stored result must
    match, or None to always recompute. Without ``expect`` any verified stored
    result is reused (no parameter constraints).
    """
    ctx.check()
    expected: Mapping[str, Any] | None = {}
    if expect is not None:
        expected = expect(ctx.job, settings)
    root = settings.workspace_root
    if root is not None:
        Path(root).mkdir(parents=True, exist_ok=True)
    ws = Path(tempfile.mkdtemp(prefix=f"karaoke-{stage_name}-", dir=root))
    try:
        stage = _Stage(ctx, settings, stage_name, ws)
        reused = stage.reuse(expected) if expected is not None else None
        if reused is not None:
            return reused
        return body(stage)
    except StageError as exc:
        # A subprocess killed because the lease was lost is not a stage failure.
        if exc.code == "process_cancelled" or ctx.lease_lost.is_set():
            ctx.check()
        raise
    finally:
        shutil.rmtree(ws, ignore_errors=True)


def _ingest(stage: _Stage) -> HandlerResult:
    job, settings = stage.job, stage.settings
    source_key = job.input.get("source_key")
    match = re.fullmatch(rf"sources/{re.escape(job.production_id)}/([0-9a-f]{{64}})", source_key) if isinstance(source_key, str) else None
    if match is None:
        raise StageError("invalid_input", "ingest input has no immutable source key of this production", False)
    source = stage.download(source_key, stage.ws / "source")
    digest, _ = file_digest(source)
    if digest != match.group(1):
        raise StageError("source_integrity", "The downloaded source does not match its SHA-256", False)
    stage.checkpoint(10)

    result = ffmpeg.ingest(
        source, stage.ws / "work",
        max_duration_ms=_limit(settings.max_duration_ms, job.parameters.get("max_duration_ms")),
        max_source_bytes=_limit(settings.max_source_bytes, job.parameters.get("max_source_bytes")),
        timeout=settings.ffmpeg_timeout, cancel_event=stage.ctx.lease_lost,
    )
    if not (isinstance(result.duration_ms, int) and result.duration_ms > 0 and result.media_kind in ("audio", "video")):
        raise StageError("invalid_output", "Ingest produced invalid media metadata", False)
    wav = stage.upload(ffmpeg.WORKING_NAME, result.path, "audio/wav", "normalized_audio")
    stage.checkpoint(80, [wav])
    output = {"working_wav": wav, "duration_ms": result.duration_ms, "media_kind": result.media_kind, "technical": dict(result.technical)}
    return stage.finish(output, [wav])


def _separate(stage: _Stage) -> HandlerResult:
    job, settings = stage.job, stage.settings
    ingest_out = job.input.get("ingest")
    wav = ingest_out.get("working_wav") if isinstance(ingest_out, Mapping) else None
    if not (_is_artifact(wav) and _safe_working_key(wav["storage_key"], job.production_id)):
        raise StageError("invalid_input", "separate input has no valid ingest working_wav artifact", False)
    model = job.parameters.get("demucs_model") or settings.demucs_model
    demucs.validate_model(model)
    working = stage.download(wav["storage_key"], stage.ws / "working.wav")
    if file_digest(working) != (wav["sha256"], wav["size_bytes"]):
        raise StageError("input_integrity", "The working audio does not match its recorded SHA-256", False)
    stage.checkpoint(10)

    stems = demucs.separate(working, stage.ws / "stems", model=model, timeout=settings.demucs_timeout,
                            cancel_event=stage.ctx.lease_lost)
    output: dict[str, Any] = {}
    artifacts = []
    for name in demucs.stems_for(model):
        asset = stage.upload(f"{name}.wav", stems[name], "audio/wav", f"stem_{name}")
        output[name] = asset
        artifacts.append(asset)
    stage.checkpoint(90, artifacts)
    output["model"] = model
    return stage.finish(output, artifacts)


def _transcribe_lyrics(transcriber: Any, stage: _Stage) -> HandlerResult:
    job, settings = stage.job, stage.settings
    separate_out, ingest_out = job.input.get("separate"), job.input.get("ingest")
    vocals = separate_out.get("vocals") if isinstance(separate_out, Mapping) else None
    if not (_is_artifact(vocals) and _safe_working_key(vocals["storage_key"], job.production_id)):
        raise StageError("invalid_input", "transcribe_lyrics input has no valid separate vocals artifact", False)
    duration_ms = ingest_out.get("duration_ms") if isinstance(ingest_out, Mapping) else None
    if isinstance(duration_ms, bool) or not isinstance(duration_ms, int) or duration_ms <= 0:
        raise StageError("invalid_input", "transcribe_lyrics input has no positive ingest duration_ms", False)
    model = whisper.validate_model(job.parameters.get("whisper_model") or settings.whisper_model)
    language = whisper.validate_language(job.parameters.get("language"))
    local = stage.download(vocals["storage_key"], stage.ws / "vocals.wav")
    if file_digest(local) != (vocals["sha256"], vocals["size_bytes"]):
        raise StageError("input_integrity", "The vocals stem does not match its recorded SHA-256", False)
    stage.checkpoint(10)

    result = transcriber.transcribe(local, model=model, language=language, cancel_event=stage.ctx.lease_lost,
                                    timeout=settings.whisper_timeout)
    stage.ctx.check()
    doc, warnings = lyrics.transcription_to_lyrics(result.info, result.segments, duration_ms=duration_ms, seed=job.input_hash,
                                                   language=language)
    path = stage.ws / LYRICS_NAME
    path.write_bytes(contract_json_dumps(doc).encode("utf-8"))
    asset = stage.upload(LYRICS_NAME, path, "application/json", "lyrics")
    stage.checkpoint(90, [asset])  # warnings go only with completion, so they are recorded once
    output = {"lyrics": asset, "language": doc["language"], "line_count": len(doc["lines"]), "model": model, "warnings": warnings}
    return stage.finish(output, [asset], warnings)


def rhythm_version() -> str | None:
    """The installed librosa version (tempo and onset detection), or None."""
    try:
        return metadata.version("librosa")
    except metadata.PackageNotFoundError:
        return None


def _score_transcriber(job: Any, settings: Settings) -> str:
    """Select only from the immutable job; missing legacy values always mean Basic Pitch."""
    selected = job.parameters.get("score_transcriber")
    if selected is None or selected == "":
        return "basic_pitch"
    if selected not in TRANSCRIBERS:
        raise StageError("invalid_parameter", "score_transcriber must be basic_pitch, mr_mt3 or stem_ensemble", False)
    if selected == "stem_ensemble" and (job.parameters.get("demucs_model") or settings.demucs_model) != ENSEMBLE_DEMUCS_MODEL:
        raise StageError("invalid_parameter", "stem_ensemble requires demucs_model htdemucs_6s", False)
    return selected


def _score_model(settings: Settings, transcriber: str) -> dict[str, Any]:
    """Everything besides the input that decides the score: tool versions, settings and layout."""
    if transcriber == "stem_ensemble":
        # numpy/scipy versions are deliberately not part of the identity (librosa is).
        beat = beat_this.provenance()
        presets = stem_presets.describe()
        return {"basic_pitch": basic_pitch.version(), "librosa": rhythm_version(), "score_builder": SCORE_BUILDER_VERSION,
                "layout": "ensemble",
                # Flat scalars: package manifests (internal/packages modelVersions) keep only top-level values.
                "beat_this_version": beat["beat_this"], "beat_this_checkpoint_sha256": beat["checkpoint_sha256"],
                "stem_presets_version": presets["version"], "drum_bands_version": drum_bands.VERSION,
                "beatgrid_version": beatgrid.VERSION,
                "beat_this": beat, "stem_presets": presets, "drum_bands": drum_bands.describe(),
                "beatgrid": beatgrid.describe()}
    model = {"basic_pitch": basic_pitch.version(), "librosa": rhythm_version(), "other_program": settings.other_program,
             "score_builder": SCORE_BUILDER_VERSION}
    if transcriber == "mr_mt3":
        model.update(mr_mt3.provenance())
    return model


def _verified(stage: _Stage, artifact: Mapping[str, Any], filename: str, what: str) -> Path:
    local = stage.download(artifact["storage_key"], stage.ws / filename)
    if file_digest(local) != (artifact["sha256"], artifact["size_bytes"]):
        raise StageError("input_integrity", f"The {what} does not match its recorded SHA-256", False)
    return local


def _no_check() -> None:
    return None


def _no_progress(progress: int, assets: list[dict] = ()) -> None:
    return None


def ensemble_score(local: Mapping[str, Path], ws: Path, *, seed: str, duration_ms: int, settings: Settings,
                   cancel_event: Any, upload: Callable[[str, Path], Any] | None = None,
                   check: Callable[[], None] = _no_check,
                   progress: Callable[..., None] = _no_progress) -> tuple[dict, dict[str, Path], list[dict], dict]:
    """The stem_ensemble transcription of verified local inputs (working audio and the six stems).

    Returns (score, export paths, warnings, extras with tempos, tempo_bpm,
    drum_onsets, quantized_notes and raw_assets). ``upload(name, path)`` is
    called per raw MIDI and its result registered with ``progress(25 + 10i,
    [asset])``; ``check()`` runs between steps (the stage's lease check). The
    evaluation runner uses the no-op defaults: nothing is uploaded.
    """
    ws = Path(ws)
    # Fail fast: without Basic Pitch the beat tracking (up to its timeout) would be wasted.
    if basic_pitch.version() is None or basic_pitch.executable() is None:
        raise StageError("model_unavailable", "Basic Pitch is not installed (it runs in the Linux worker image only)",
                         False)
    warnings: list[dict] = []
    raw_assets: list[Any] = []
    beats = beat_this.track(local["working"], ws / "beat_this", settings.beat_this_cache_dir,
                            duration_ms=duration_ms, timeout=settings.beat_this_timeout,
                            download_timeout=settings.beat_this_download_timeout, cancel_event=cancel_event)
    check()
    lines = None
    if len(beats.beats_ms) >= 2:  # downbeats alone never make a grid
        try:
            tempos = beatgrid.tempo_map(beats.beats_ms)
            lines = beatgrid.grid_lines(beats.beats_ms, duration_ms)
        except ValueError:
            raise StageError("invalid_output", "Beat This! beats do not form a usable beat grid", False) from None
    else:
        bpm, tempo_warnings = rhythm.estimate_tempo(local["working"])
        tempos = [{"time_ms": 0, "bpm": bpm}]
        warnings += tempo_warnings
        warnings.append({"code": "beats_insufficient",
                         "message": "Beat This! found fewer than two beats; one tempo, no quantization"})
    tempo_bpm = tempos[0]["bpm"]
    progress(20)
    stem_notes: dict[str, list[dict]] = {}
    quantized = 0
    for i, name in enumerate(ENSEMBLE_STEMS):
        preset = stem_presets.PRESETS[name]
        midi = basic_pitch.transcribe(local[name], ws / "basic_pitch" / name, timeout=settings.basic_pitch_timeout,
                                      cancel_event=cancel_event, options=preset.options)
        check()
        notes, stem_warnings = basic_pitch.read_notes(midi, duration_ms=duration_ms)
        warnings += [{"code": w["code"], "message": f"{name} stem: {w['message']}"} for w in stem_warnings]
        asset = upload(f"{name}.raw.mid", midi) if upload is not None else None
        if asset is not None:
            raw_assets.append(asset)
        notes, preset_warnings = stem_presets.apply(name, notes)  # its messages already name the stem
        warnings += preset_warnings
        if lines is not None and preset.quantize:
            notes, moved = beatgrid.quantize_notes(notes, lines, beatgrid.SNAP_FRACTION, duration_ms=duration_ms)
            quantized += moved
        stem_notes[name] = notes
        progress(25 + 10 * i, [asset] if asset is not None else [])
    check()
    drums = drum_bands.drum_notes(local["drums"], duration_ms=duration_ms)
    check()
    drum_onsets = len(drums)
    if lines is not None:
        drums = beatgrid.quantize_onsets(drums, lines, beatgrid.DRUM_SNAP_FRACTION, duration_ms=duration_ms)
    stem_notes["drums"] = drums
    try:
        score, score_warnings = builder.build_score(seed=seed, duration_ms=duration_ms, tempo_bpm=tempo_bpm,
                                                    stem_notes=stem_notes, layout="ensemble", tempos=tempos)
        paths = builder.write_exports(score, ws / "exports")
    except ValueError:
        raise StageError("invalid_output", "The ensemble score does not satisfy the score contract", False) from None
    warnings += score_warnings
    extras = {"tempos": tempos, "tempo_bpm": tempo_bpm, "drum_onsets": drum_onsets, "quantized_notes": quantized,
              "raw_assets": raw_assets}
    return score, paths, warnings, extras


def _transcribe_score(stage: _Stage) -> HandlerResult:
    started = time.monotonic()
    job, settings = stage.job, stage.settings
    ingest_out, separate_out = job.input.get("ingest"), job.input.get("separate")
    if not (isinstance(ingest_out, Mapping) and isinstance(separate_out, Mapping)):
        raise StageError("invalid_input", "transcribe_score input needs ingest and separate outputs", False)
    duration_ms = ingest_out.get("duration_ms")
    if isinstance(duration_ms, bool) or not isinstance(duration_ms, int) or duration_ms <= 0:
        raise StageError("invalid_input", "transcribe_score input has no positive ingest duration_ms", False)
    transcriber = _score_transcriber(job, settings)
    # Only stem_ensemble reads piano and guitar; the other transcribers use the four base stems.
    stem_names = demucs.stems_for(ENSEMBLE_DEMUCS_MODEL) if transcriber == "stem_ensemble" else demucs.STEMS
    inputs = {"working": ingest_out.get("working_wav"), **{name: separate_out.get(name) for name in stem_names}}
    for name, artifact in inputs.items():
        if not (_is_artifact(artifact) and _safe_working_key(artifact["storage_key"], job.production_id)):
            if transcriber == "stem_ensemble" and name != "working":  # the ensemble needs all six stems
                raise StageError("stem_missing", f"transcribe_score input has no valid {name} stem", False)
            raise StageError("invalid_input", f"transcribe_score input has no valid {name} artifact", False)
    model = _score_model(settings, transcriber)
    local = {name: _verified(stage, artifact, f"{name}.wav", "working audio" if name == "working" else f"{name} stem")
             for name, artifact in inputs.items()}
    stage.checkpoint(10)

    warnings: list[dict] = []
    raw_assets: list[dict] = []
    extra_output: dict[str, Any] = {}
    if transcriber == "stem_ensemble":
        score, paths, warnings, extras = ensemble_score(
            local, stage.ws, seed=job.input_hash, duration_ms=duration_ms, settings=settings,
            cancel_event=stage.ctx.lease_lost, check=stage.ctx.check,
            upload=lambda name, path: stage.upload(name, path, "audio/midi", "transcriber_midi"),
            progress=stage.checkpoint)
        tempo_bpm = extras["tempo_bpm"]
        raw_assets = extras["raw_assets"]
        extra_output = {"drum_onsets": extras["drum_onsets"], "quantized_notes": extras["quantized_notes"]}
    elif transcriber == "mr_mt3":
        tempo_bpm, tempo_warnings = rhythm.estimate_tempo(local["working"])
        warnings += tempo_warnings
        stage.checkpoint(20)
        candidate = mr_mt3.transcribe(local["working"], stage.ws / "mr_mt3", settings.mr_mt3_cache_dir,
                                      timeout=settings.mr_mt3_timeout, download_timeout=settings.mr_mt3_download_timeout,
                                      cancel_event=stage.ctx.lease_lost)
        stage.ctx.check()
        stage.checkpoint(30)
        vocal_notes, vocal_warnings = basic_pitch.transcribe_notes(
            local["vocals"], stage.ws / "basic_pitch" / "vocals", duration_ms=duration_ms,
            timeout=settings.basic_pitch_timeout, cancel_event=stage.ctx.lease_lost)
        stage.ctx.check()
        warnings += [{"code": w["code"], "message": f"vocals stem: {w['message']}"} for w in vocal_warnings]
        stage.checkpoint(60)
        if candidate.metadata["invalid_events"] + candidate.metadata["dropped_events"]:
            warnings.append({"code": "model_events_rejected",
                             "message": "MR-MT3 decoder rejected invalid or dropped events"})
        try:
            score, score_warnings = model_draft.build_model_score(
                seed=job.input_hash, duration_ms=duration_ms, tempo_bpm=tempo_bpm, raw_midi=candidate.midi,
                vocal_notes=vocal_notes, model_id=mr_mt3.MODEL_ID,
                checkpoint_sha256=candidate.metadata["checkpoint_sha256"])
            paths = builder.write_exports(score, stage.ws / "exports")
        except ValueError:
            raise StageError("invalid_output", "The MR-MT3 score does not satisfy the score contract", False) from None
        warnings += score_warnings
        raw_asset = stage.upload("mr_mt3.mid", candidate.midi, "audio/midi", "transcriber_midi")
        raw_assets.append(raw_asset)
        extra_output = {"model_midi": raw_asset}
        stage.checkpoint(75, [raw_asset])
        resources = {"peak_rss_bytes": candidate.metadata["peak_rss_bytes"],
                     "elapsed_ms": candidate.metadata["elapsed_ms"]}
    else:
        tempo_bpm, tempo_warnings = rhythm.estimate_tempo(local["working"])
        warnings += tempo_warnings
        stage.checkpoint(20)
        stem_notes = {}
        for i, name in enumerate(SCORE_STEMS):
            notes, stem_warnings = basic_pitch.transcribe_notes(local[name], stage.ws / "basic_pitch" / name,
                                                                duration_ms=duration_ms, timeout=settings.basic_pitch_timeout,
                                                                cancel_event=stage.ctx.lease_lost)
            stage.ctx.check()
            stem_notes[name] = notes
            warnings += [{"code": w["code"], "message": f"{name} stem: {w['message']}"} for w in stem_warnings]
            stage.checkpoint(30 + 15 * i)
        stem_notes["drums"] = rhythm.drum_notes(local["drums"], duration_ms=duration_ms)
        stage.ctx.check()
        try:
            score, score_warnings = builder.build_score(seed=job.input_hash, duration_ms=duration_ms, tempo_bpm=tempo_bpm,
                                                        stem_notes=stem_notes, other_program=settings.other_program)
            paths = builder.write_exports(score, stage.ws / "exports")
        except ValueError:
            raise StageError("invalid_output", "The transcribed score does not satisfy the score contract", False) from None
        warnings += score_warnings

    artifacts = [stage.upload(builder.EXPORT_NAMES[kind], paths[kind], SCORE_MIMES[kind], kind) for kind in ("score", "midi", "musicxml")]
    # The ensemble registered each raw MIDI at its stem checkpoint; MR-MT3 keeps re-sending its one at 90.
    stage.checkpoint(90, artifacts if transcriber == "stem_ensemble" else artifacts + raw_assets)  # warnings only with completion
    artifacts += raw_assets
    if transcriber in ("basic_pitch", "stem_ensemble"):
        # Baseline timing covers the stage; MR-MT3 deliberately reports inference wall time only.
        resources = {"peak_rss_bytes": None, "elapsed_ms": round((time.monotonic() - started) * 1000)}
    output = {"score": artifacts[0], "midi": artifacts[1], "musicxml": artifacts[2], "tempo_bpm": tempo_bpm,
              "track_count": len(score["tracks"]), "note_count": sum(len(t["notes"]) for t in score["tracks"]),
              "score_transcriber": transcriber, "model": model, "resources": resources, "warnings": warnings,
              **extra_output}
    return stage.finish(output, artifacts, warnings)


def _score_expect(job: Any, settings: Settings) -> dict[str, Any] | None:
    """Reuse only the same selected transcriber and complete pinned model identity."""
    transcriber = _score_transcriber(job, settings)
    model = _score_model(settings, transcriber)
    if (model["basic_pitch"] is None or (transcriber == "mr_mt3" and model["mt3_infer"] is None)
            or (transcriber == "stem_ensemble" and model["beat_this"]["beat_this"] is None)):
        return None
    return {"score_transcriber": transcriber, "model": model}


def _separate_expect(job: Any, settings: Settings) -> dict[str, Any]:
    return {"model": demucs.validate_model(job.parameters.get("demucs_model") or settings.demucs_model)}


def _lyrics_expect(job: Any, settings: Settings) -> dict[str, Any] | None:
    """Resolved model and explicit language; None (always recompute) for auto-detection.

    Deliberately conservative: a manifest does not record whether its language
    was requested or detected, so an auto job never reuses stored lyrics.
    """
    model = whisper.validate_model(job.parameters.get("whisper_model") or settings.whisper_model)
    language = whisper.validate_language(job.parameters.get("language"))
    if language is None:
        return None
    return {"model": model, "language": language}


def make_handlers(settings: Settings, transcriber: Any = None) -> dict[str, Handler]:
    """Stage handlers; one lazily loading Whisper transcriber is shared by every lyrics job."""
    if transcriber is None:
        transcriber = whisper.WhisperTranscriber(settings.whisper_cpu_threads)
    return {
        "ingest": partial(_run, "ingest", _ingest, settings),
        "separate": partial(_run, "separate", _separate, settings, expect=_separate_expect),
        "transcribe_lyrics": partial(_run, "transcribe_lyrics", partial(_transcribe_lyrics, transcriber), settings,
                                     expect=_lyrics_expect),
        "transcribe_score": partial(_run, "transcribe_score", _transcribe_score, settings, expect=_score_expect),
        # Render stages always recompute (no stage.json reuse): see karaoke_worker.render.
        "render_preview": partial(render._run, render.render_preview, settings),
        "render_package": partial(render._run, render.render_package, settings),
    }
