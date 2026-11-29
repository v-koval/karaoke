"""Initial tempo and drum onsets from librosa (in-process, CPU).

* :func:`estimate_tempo` reads ``working.wav`` and returns one global tempo
  for the whole song, rounded to three decimals: the score starts with a
  single tempo (``time_ms`` 0) rather than pretending to per-beat precision
  the estimate does not have. A value outside the contract range 20..400 is
  clamped (``tempo_clamped``); an unusable estimate (silence, nonfinite,
  non-positive) becomes :data:`DEFAULT_BPM` (``tempo_default``).
* :func:`drum_notes` runs ``onset_strength`` + ``onset_detect`` on the drums
  stem. Each onset is a kick (GM pitch 36, channel 9 in the score) with a
  synthetic percussive envelope of at most 80 ms, shortened at the next
  distinct onset or the audio end; these are not transcribed sustained-note
  durations. Velocity is ``127 * strength / max`` (half up, clamped to 1..127;
  64 when every strength is zero). Onsets at or after the end, negative or
  nonfinite ones and duplicates (same millisecond) are dropped.

Unreadable audio is ``invalid_input``; a missing librosa install is
``tool_unavailable`` (both not retryable).
"""

from __future__ import annotations

import logging
import math
import warnings
from decimal import ROUND_HALF_UP, Decimal
from pathlib import Path
from typing import Any, Sequence

from ..lyrics import seconds_to_ms
from .base import StageError

log = logging.getLogger("karaoke_worker.rhythm")

SAMPLE_RATE = 22050
DEFAULT_BPM = 120.0
MIN_BPM, MAX_BPM = 20.0, 400.0
KICK_PITCH = 36
DRUM_NOTE_MS = 80


def _librosa():
    try:
        import librosa
    except ImportError:
        raise StageError("tool_unavailable", "librosa is not installed (install the media extra)", False) from None
    return librosa


def _load(path: Path):
    librosa = _librosa()
    try:
        with warnings.catch_warnings():  # librosa's audioread fallback chatter
            warnings.simplefilter("ignore")
            y, sr = librosa.load(str(path), sr=SAMPLE_RATE, mono=True)
    except Exception as exc:
        # Local file only (no URLs or tokens): the log keeps the real cause.
        log.warning("rhythm analysis could not decode %s: %s: %s", Path(path).name, type(exc).__name__, exc)
        raise StageError("invalid_input", "The audio could not be decoded for rhythm analysis", False) from None
    return librosa, y, sr


def tempo_from_estimate(raw: Any) -> tuple[float, list[dict]]:
    """One contract-valid bpm (3 decimals) from a librosa estimate, and warnings."""
    value = raw
    try:
        if hasattr(raw, "__len__"):
            value = raw[0] if len(raw) else None
        value = float(value) if value is not None else math.nan
    except (TypeError, ValueError, IndexError):
        value = math.nan
    if not math.isfinite(value) or value <= 0:
        return DEFAULT_BPM, [{"code": "tempo_default", "message": f"No usable tempo was detected; using {DEFAULT_BPM:g} bpm"}]
    bpm = float(Decimal(repr(value)).quantize(Decimal("0.001"), rounding=ROUND_HALF_UP))
    if MIN_BPM <= bpm <= MAX_BPM:
        return bpm, []
    clamped = min(MAX_BPM, max(MIN_BPM, bpm))
    return clamped, [{"code": "tempo_clamped", "message": f"Detected tempo {bpm:g} bpm was clamped to {clamped:g} bpm"}]


def estimate_tempo(path: Path) -> tuple[float, list[dict]]:
    librosa, y, sr = _load(path)
    try:
        envelope = librosa.onset.onset_strength(y=y, sr=sr)
        raw = librosa.feature.tempo(onset_envelope=envelope, sr=sr)
    except Exception:
        raw = None
    return tempo_from_estimate(raw)


def _half_up(value: float) -> int:
    return int(Decimal(repr(value)).quantize(Decimal(1), rounding=ROUND_HALF_UP))


def onsets_to_notes(times_s: Sequence[float], strengths: Sequence[float], *, duration_ms: int) -> list[dict]:
    """Build kicks whose synthetic envelopes stop at the next onset or audio end."""
    kept: list[tuple[int, float]] = []
    seen = set()
    for t, s in zip(times_s, strengths):
        t = float(t)
        if not math.isfinite(t) or t < 0:
            continue
        start = seconds_to_ms(t)
        if start >= duration_ms or start in seen:
            continue
        seen.add(start)
        s = float(s)
        kept.append((start, s if math.isfinite(s) and s > 0 else 0.0))
    top = max((s for _, s in kept), default=0.0)
    ordered = sorted(kept)
    notes = []
    for index, (start, s) in enumerate(ordered):
        velocity = 64 if top <= 0 else min(127, max(1, _half_up(127 * s / top)))
        end = ordered[index + 1][0] if index + 1 < len(ordered) else duration_ms
        notes.append({"pitch": KICK_PITCH, "start_ms": start, "duration_ms": min(DRUM_NOTE_MS, end - start), "velocity": velocity})
    return notes


def drum_notes(path: Path, *, duration_ms: int) -> list[dict]:
    librosa, y, sr = _load(path)
    try:
        envelope = librosa.onset.onset_strength(y=y, sr=sr)
        frames = librosa.onset.onset_detect(onset_envelope=envelope, sr=sr, units="frames")
        times = librosa.frames_to_time(frames, sr=sr)
        strengths = envelope[frames] if len(frames) else []
    except Exception:
        raise StageError("rhythm_failed", "Drum onsets could not be detected", False) from None
    return onsets_to_notes(list(times), list(strengths), duration_ms=duration_ms)
