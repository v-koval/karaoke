"""Normalize a faster-whisper transcription into the lyrics contract (v1).

* Times arrive in seconds and become integer milliseconds, rounded half up on
  the decimal value (``Decimal(str(seconds))``), so 0.0025 s is 3 ms.
* Only a tiny overflow at the end (at most :data:`END_TOLERANCE_MS`, one
  Whisper timestamp step) is clamped to the duration. Inverted, negative,
  nonfinite, out-of-order or overlapping intervals are rejected as
  ``invalid_transcription`` (not retryable), never silently repaired.
* One segment is one line. Line ids are lowercase UUIDv5 values of
  ``seed`` (the stage input hash) and the segment index, so recomputing the
  same input yields the same ids. Line and word text keep every character;
  only outer whitespace is trimmed.
* Word confidence is the (finite) Whisper probability clamped to [0, 1]; line
  confidence is the mean of its words. A segment with text but no word
  timings gets one segment-sized word whose confidence is
  ``exp(avg_logprob)`` (0 when that is unavailable), with warning
  ``word_timing_estimated``. A zero-length word is merged with its
  neighbour (text joined by a space, warning ``word_timing_merged``) because
  the contract requires ``start_ms < end_ms``.
* No lines at all is ``lines: []`` with warning ``lyrics_empty``; lines below
  :data:`LOW_CONFIDENCE` are kept and reported as ``low_confidence``.
* An explicit ``language`` (the production's ``ru``/``en``, passed to Whisper
  so detection is skipped) is the document language; otherwise a detected
  language other than ``ru``/``en`` is ``unsupported_language`` (not
  retryable). Both are checked before any segment is consumed.
"""

from __future__ import annotations

import math
import uuid
from decimal import ROUND_HALF_UP, Decimal
from typing import Any, Iterable

from .adapters.base import StageError
from .adapters.whisper import validate_language
from .domain import validate_lyrics

SCHEMA_VERSION = 1
SUPPORTED_LANGUAGES = ("ru", "en")
LOW_CONFIDENCE = 0.5
END_TOLERANCE_MS = 20
LINE_NAMESPACE = uuid.UUID("5d0f8a0e-3c1b-5b7e-9a52-6b1f3f7c2e41")


def _invalid(message: str) -> StageError:
    return StageError("invalid_transcription", message, False)


def _finite(value: Any, what: str) -> float:
    if isinstance(value, bool) or not isinstance(value, (int, float)) or not math.isfinite(value):
        raise _invalid(f"{what} is not a finite number")
    return float(value)


def seconds_to_ms(seconds: float) -> int:
    """Seconds to integer milliseconds, rounded half up on the decimal value."""
    value = _finite(seconds, "timestamp")
    return int((Decimal(repr(value)) * 1000).quantize(Decimal(1), rounding=ROUND_HALF_UP))


def _interval(start: Any, end: Any, duration_ms: int, what: str) -> tuple[int, int]:
    start_ms, end_ms = seconds_to_ms(start), seconds_to_ms(end)
    if start_ms < 0 or end_ms < start_ms:
        raise _invalid(f"{what} has a negative or inverted interval")
    if end_ms > duration_ms:
        if end_ms - duration_ms > END_TOLERANCE_MS:
            raise _invalid(f"{what} ends after the audio duration")
        end_ms = duration_ms
    if start_ms >= duration_ms:
        raise _invalid(f"{what} starts at or after the audio end")
    return start_ms, end_ms


def _text(value: Any) -> str:
    return value.strip() if isinstance(value, str) else ""


def line_id(seed: str, index: int) -> str:
    return str(uuid.uuid5(LINE_NAMESPACE, f"{seed}:{index}"))


def _merge_zero_length(words: list[dict]) -> tuple[list[dict], bool]:
    """Join each zero-length word to its next (else previous) neighbour."""
    merged = False
    out: list[dict] = []
    pending: list[dict] = []
    for w in words:
        if w["start_ms"] == w["end_ms"]:
            pending.append(w)
            merged = True
            continue
        if pending:
            group = [*pending, w]
            w = {"text": " ".join(x["text"] for x in group), "start_ms": pending[0]["start_ms"], "end_ms": w["end_ms"],
                 "probs": [p for x in group for p in x["probs"]]}
            pending = []
        out.append(w)
    if pending:
        if not out:
            return [], merged
        prev = out[-1]
        group = [prev, *pending]
        out[-1] = {"text": " ".join(x["text"] for x in group), "start_ms": prev["start_ms"], "end_ms": max(prev["end_ms"], pending[-1]["end_ms"]),
                   "probs": [p for x in group for p in x["probs"]]}
    return out, merged


def transcription_to_lyrics(info: Any, segments: Iterable[Any], *, duration_ms: int, seed: str = "",
                            language: str | None = None) -> tuple[dict, list[dict]]:
    """Return ``(lyrics document, warnings)``; the document always validates.

    ``language`` is the explicit ``ru``/``en`` the model was told to use (the
    production language); Whisper must then report that same language.
    """
    if isinstance(duration_ms, bool) or not isinstance(duration_ms, int) or duration_ms <= 0:
        raise StageError("invalid_input", "lyrics duration_ms must be a positive integer", False)
    explicit = validate_language(language)
    detected = getattr(info, "language", None)
    if explicit is not None and detected != explicit:
        raise _invalid("Whisper did not transcribe in the requested language")
    language = explicit or detected
    if language not in SUPPORTED_LANGUAGES:
        raise StageError("unsupported_language", "Detected lyrics language is not Russian or English", False)

    lines: list[dict] = []
    estimated = merged_any = False
    previous_end = 0
    for index, segment in enumerate(segments):
        raw_words = getattr(segment, "words", None) or []
        words: list[dict] = []
        word_end = 0
        for raw in raw_words:
            text = _text(getattr(raw, "text", getattr(raw, "word", None)))
            start_ms, end_ms = _interval(raw.start, raw.end, duration_ms, "word")
            prob = min(1.0, max(0.0, _finite(raw.probability, "word probability")))
            if not text:
                continue
            if start_ms < word_end:
                raise _invalid("words are out of order or overlap")
            word_end = end_ms
            words.append({"text": text, "start_ms": start_ms, "end_ms": end_ms, "probs": [prob]})
        words, merged = _merge_zero_length(words)
        merged_any |= merged

        text = _text(getattr(segment, "text", None)) or " ".join(w["text"] for w in words)
        if not text:
            continue
        if words:
            start_ms, end_ms = words[0]["start_ms"], words[-1]["end_ms"]
            out_words = [{"text": w["text"], "start_ms": w["start_ms"], "end_ms": w["end_ms"],
                          "confidence": sum(w["probs"]) / len(w["probs"])} for w in words]
            confidence = sum(w["confidence"] for w in out_words) / len(out_words)
        else:
            start_ms, end_ms = _interval(segment.start, segment.end, duration_ms, "segment")
            if start_ms == end_ms:
                raise _invalid("segment has no duration")
            logprob = getattr(segment, "avg_logprob", None)
            ok = not isinstance(logprob, bool) and isinstance(logprob, (int, float)) and math.isfinite(logprob)
            confidence = min(1.0, max(0.0, math.exp(min(0.0, logprob)))) if ok else 0.0
            out_words = [{"text": text, "start_ms": start_ms, "end_ms": end_ms, "confidence": confidence}]
            estimated = True
        if start_ms < previous_end:
            raise _invalid("lines are out of order or overlap")
        previous_end = end_ms
        lines.append({"id": line_id(seed, index), "text": text, "start_ms": start_ms, "end_ms": end_ms,
                      "confidence": confidence, "words": out_words})

    warnings: list[dict] = []
    if not lines:
        warnings.append({"code": "lyrics_empty", "message": "No lyrics were recognized in the vocals"})
    if estimated:
        warnings.append({"code": "word_timing_estimated", "message": "Some lines had no word timings; one word per line was estimated"})
    if merged_any:
        warnings.append({"code": "word_timing_merged", "message": "Zero-length words were merged with a neighbouring word"})
    low = sum(1 for line in lines if line["confidence"] < LOW_CONFIDENCE)
    if low:
        warnings.append({"code": "low_confidence", "message": f"{low} lyric line(s) have confidence below {LOW_CONFIDENCE}"})

    doc = {"schema_version": SCHEMA_VERSION, "duration_ms": duration_ms, "language": language, "lines": lines}
    try:
        validate_lyrics(doc)
    except ValueError:
        raise _invalid("Normalized lyrics do not satisfy the lyrics contract") from None
    return doc, warnings


def normalize_transcription(info: Any, segments: Iterable[Any], *, duration_ms: int, seed: str = "",
                            language: str | None = None) -> dict:
    """The lyrics document only (see :func:`transcription_to_lyrics`)."""
    return transcription_to_lyrics(info, segments, duration_ms=duration_ms, seed=seed, language=language)[0]
