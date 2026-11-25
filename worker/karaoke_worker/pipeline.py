"""Stage orchestration for the CPU pipeline: ``ingest`` and ``separate``.

Each job runs in its own temporary workspace (removed even on failure):

* ``ingest`` downloads the immutable source through a signed GET, checks its
  bytes against the SHA-256 in its key, probes and normalizes it with FFmpeg,
  uploads ``working.wav`` and completes with
  ``{"working_wav": <artifact>, "duration_ms", "media_kind", "technical"}``.
* ``separate`` downloads ``input.ingest.working_wav`` (hash-checked), runs CPU
  Demucs and completes with ``{"vocals", "drums", "bass", "other": <artifact>,
  "model"}``.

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
import os
import re
import shutil
import tempfile
from dataclasses import dataclass
from functools import partial
from pathlib import Path
from typing import Any, Callable, Mapping

from . import lyrics
from .adapters import demucs, ffmpeg, whisper
from .adapters.base import StageError
from .api_client import StorageError
from .contracts import contract_json_dumps
from .main import Handler, HandlerResult, JobContext

log = logging.getLogger("karaoke_worker.pipeline")

MANIFEST_NAME = "stage.json"
MANIFEST_VERSION = 1
LYRICS_NAME = "lyrics.json"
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
    workspace_root: Path | None = None  # None: the system temporary directory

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
            if value <= 0:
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
        root = env.get("KARAOKE_WORKSPACE_DIR")
        return cls(
            max_duration_ms=positive("MAX_DURATION_MS", cls.max_duration_ms, int),
            max_source_bytes=positive("MAX_SOURCE_BYTES", cls.max_source_bytes, int),
            ffmpeg_timeout=positive("KARAOKE_FFMPEG_TIMEOUT_S", cls.ffmpeg_timeout, float),
            demucs_timeout=positive("KARAOKE_DEMUCS_TIMEOUT_S", cls.demucs_timeout, float),
            demucs_model=model,
            whisper_model=whisper_model,
            whisper_cpu_threads=positive("KARAOKE_WHISPER_CPU_THREADS", cls.whisper_cpu_threads, int),
            whisper_timeout=positive("KARAOKE_WHISPER_TIMEOUT_S", cls.whisper_timeout, float),
            workspace_root=Path(root) if root else None,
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
    """Run one stage; ``expect`` gives the output fields reuse must match, or None to never reuse."""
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
    for name in demucs.STEMS:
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
    }
