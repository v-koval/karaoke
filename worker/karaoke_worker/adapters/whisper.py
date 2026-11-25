"""In-process faster-whisper transcription on CPU.

One :class:`WhisperTranscriber` lives for the worker process (it is created by
``pipeline.make_handlers``) and loads each model configuration lazily, once:
``WhisperModel(name, device="cpu", compute_type="int8", cpu_threads=N)``.
Vocals are transcribed with ``word_timestamps=True, vad_filter=True,
condition_on_previous_text=False`` (plus ``language=`` when the job names
the production language ``ru``/``en``, which skips Whisper's language
detection; without it detection is automatic) and the lazy segment generator is consumed
exactly once into a list, checking cancellation and the time limit between
segments (a single segment's decoding cannot be interrupted in-process).
Audio never leaves the process; only the first model load may reach
the network, to fetch CTranslate2 weights from the Hugging Face hub into its
cache (``HF_HOME``), which deployments mount as a volume.

Errors are :class:`StageError` with fixed messages (exception text may carry
URLs, tokens or cache paths and is never copied): an unknown model name is
``invalid_parameter`` and a missing repository ``model_unavailable`` (not
retryable); network/download failures are ``model_download_failed``
(retryable); any other load failure is ``model_load_failed`` and a failure
while decoding ``transcription_failed`` (not retryable).
"""

from __future__ import annotations

import re
import threading
import time
from dataclasses import dataclass
from pathlib import Path
from typing import Any, Callable

from .base import StageError

DEFAULT_MODEL = "small"
LANGUAGES = ("ru", "en")
_LANGUAGE = re.compile(r"^[a-z]{2,3}$")
_MODEL = re.compile(r"^[a-z0-9][a-z0-9.-]{0,47}$")
_NONRETRYABLE_HUB = {"RepositoryNotFoundError", "RevisionNotFoundError", "GatedRepoError", "EntryNotFoundError", "DisabledRepoError"}
_RETRYABLE = {"LocalEntryNotFoundError", "HfHubHTTPError", "ConnectionError", "TimeoutError", "Timeout", "ConnectTimeout",
              "ReadTimeout", "TransportError", "ProtocolError", "ChunkedEncodingError", "OfflineModeIsEnabled"}


def validate_model(model: Any) -> str:
    """A faster-whisper size name (``tiny``, ``small``, ``large-v3`` ...); never a path or repo id."""
    if not isinstance(model, str) or not _MODEL.match(model) or ".." in model:
        raise StageError("invalid_parameter", "whisper_model must be a faster-whisper model size name", False)
    return model


def validate_language(language: Any) -> str | None:
    """``None`` (auto-detect) or ``ru``/``en``; never an arbitrary language code."""
    if language is None:
        return None
    if not isinstance(language, str) or not _LANGUAGE.match(language):
        raise StageError("invalid_parameter", "language must be a lowercase language code (ru or en)", False)
    if language not in LANGUAGES:
        raise StageError("unsupported_language", "Only Russian (ru) and English (en) lyrics are supported", False)
    return language


def _default_factory(name: str, **kwargs: Any) -> Any:
    try:
        from faster_whisper import WhisperModel
    except ImportError:
        raise StageError("tool_unavailable", "faster-whisper is not installed (install the media extra)", False) from None
    return WhisperModel(name, **kwargs)


def _load_error(exc: BaseException) -> StageError:
    if isinstance(exc, StageError):
        return exc
    names = {cls.__name__ for cls in type(exc).__mro__}
    if names & _NONRETRYABLE_HUB:
        return StageError("model_unavailable", "The Whisper model is not available from the model hub", False)
    if names & _RETRYABLE:
        return StageError("model_download_failed", "The Whisper model could not be downloaded", True)
    if isinstance(exc, ValueError):
        return StageError("invalid_parameter", "whisper_model is not a known faster-whisper model", False)
    return StageError("model_load_failed", "The Whisper model could not be loaded", False)


@dataclass(frozen=True)
class Transcription:
    info: Any
    segments: list
    model: str
    language: str | None


class WhisperTranscriber:
    def __init__(self, cpu_threads: int, factory: Callable[..., Any] | None = None):
        if isinstance(cpu_threads, bool) or not isinstance(cpu_threads, int) or cpu_threads <= 0:
            raise ValueError("cpu_threads must be a positive integer")
        self.cpu_threads = cpu_threads
        self._factory = factory or _default_factory
        self._models: dict[str, Any] = {}
        self._lock = threading.Lock()

    def model(self, name: str) -> Any:
        validate_model(name)
        with self._lock:
            loaded = self._models.get(name)
            if loaded is None:
                try:
                    loaded = self._factory(name, device="cpu", compute_type="int8", cpu_threads=self.cpu_threads)
                except Exception as exc:
                    raise _load_error(exc) from None
                self._models[name] = loaded
            return loaded

    def transcribe(self, audio: Path, *, model: str = DEFAULT_MODEL, language: str | None = None,
                   cancel_event: threading.Event | None = None, timeout: float = 3600.0) -> Transcription:
        language = validate_language(language)
        loaded = self.model(model)
        options: dict[str, Any] = {"word_timestamps": True, "vad_filter": True, "condition_on_previous_text": False}
        if language is not None:
            options["language"] = language
        deadline = time.monotonic() + timeout
        segments: list = []
        try:
            generator, info = loaded.transcribe(str(audio), **options)
            for segment in generator:
                segments.append(segment)
                if cancel_event is not None and cancel_event.is_set():
                    raise StageError("process_cancelled", "Whisper transcription was cancelled", True)
                if time.monotonic() >= deadline:
                    raise StageError("process_timeout", f"Whisper exceeded its {timeout:g}s time limit", True)
        except StageError:
            raise
        except Exception:
            raise StageError("transcription_failed", f"Whisper ({model}) could not transcribe the vocals", False) from None
        return Transcription(info=info, segments=segments, model=model, language=language or getattr(info, "language", None))
