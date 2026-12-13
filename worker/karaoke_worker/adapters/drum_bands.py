"""In-house drum transcription: energy rises in three frequency bands of the drums stem.

kick 36 = 30-150 Hz, snare 38 = 1.5-5 kHz, closed hi-hat 42 = 7-16 kHz. Each
band's compressed energy flux is normalised per song, peak-picked with a
per-class threshold and minimum gap; a hi-hat within HAT_SNARE_WINDOW_MS of a
snare is snare bleed unless it is at least HAT_KEEP_STRENGTH strong. No model
weights are involved.
"""
from __future__ import annotations

from pathlib import Path

import numpy as np

from .base import StageError

VERSION = 1
SAMPLE_RATE = 44100
N_FFT = 2048
HOP = 441  # 10 ms
CHUNK_FRAMES = 2048  # frames transformed at once; bounds peak memory to tens of MB
BANDS = {36: (30.0, 150.0), 38: (1500.0, 5000.0), 42: (7000.0, 16000.0)}
THRESHOLDS = {36: 0.30, 38: 0.30, 42: 0.25}
MIN_GAP_MS = {36: 60, 38: 60, 42: 40}
PEAK_RADIUS = 3
# A band whose loudest frame is below this fraction of the loudest band's peak energy is
# leakage from another drum (a bare kick leaks about -55 dB into the snare band), not hits.
BAND_FLOOR = 1e-4
HAT_SNARE_WINDOW_MS = 30
HAT_KEEP_STRENGTH = 0.8
DRUM_NOTE_MS = 80


def describe() -> dict:
    return {"version": VERSION, "bands": {str(k): list(v) for k, v in BANDS.items()},
            "thresholds": {str(k): v for k, v in THRESHOLDS.items()},
            "min_gap_ms": {str(k): v for k, v in MIN_GAP_MS.items()},
            "hat_snare_window_ms": HAT_SNARE_WINDOW_MS, "hat_keep_strength": HAT_KEEP_STRENGTH}


def _band_energies(y: np.ndarray, sr: int) -> dict[int, np.ndarray]:
    """Per-frame energy of each band, transformed CHUNK_FRAMES frames at a time."""
    if len(y) < N_FFT:
        y = np.pad(y, (0, N_FFT - len(y)))
    count = 1 + (len(y) - N_FFT) // HOP
    freqs = np.fft.rfftfreq(N_FFT, 1.0 / sr)
    masks = {pitch: (freqs >= lo) & (freqs < hi) for pitch, (lo, hi) in BANDS.items()}
    window = np.hanning(N_FFT)[None, :]
    offsets = np.arange(N_FFT)[None, :]
    out = {pitch: np.empty(count) for pitch in BANDS}
    for first in range(0, count, CHUNK_FRAMES):
        last = min(count, first + CHUNK_FRAMES)
        idx = offsets + HOP * np.arange(first, last)[:, None]
        spec = np.abs(np.fft.rfft(y[idx] * window, axis=1)) ** 2
        for pitch, mask in masks.items():
            out[pitch][first:last] = spec[:, mask].sum(axis=1)
    return out


def band_strengths(y: np.ndarray, sr: int) -> dict[int, np.ndarray]:
    out = {}
    energies = _band_energies(np.asarray(y, dtype=np.float64), sr)
    loudest = max((float(e.max()) for e in energies.values() if len(e)), default=0.0)
    for pitch, energy in energies.items():
        peak = float(energy.max()) if len(energy) else 0.0
        if peak <= 0.0 or peak < BAND_FLOOR * loudest:
            out[pitch] = np.zeros(len(energy))
            continue
        c = np.log1p(100.0 * energy / peak)
        flux = np.maximum(0.0, np.diff(c, prepend=c[0]))
        scale = max(float(np.percentile(flux, 99)), 0.5 * float(flux.max()), 1e-9)
        out[pitch] = flux / scale
    return out


def pick_peaks(strength: np.ndarray, threshold: float, min_gap_frames: int) -> list[tuple[int, float]]:
    peaks: list[tuple[int, float]] = []
    for i, v in enumerate(strength):
        if v < threshold:
            continue
        if v < strength[max(0, i - PEAK_RADIUS):i + PEAK_RADIUS + 1].max():
            continue
        if peaks and i - peaks[-1][0] < min_gap_frames:
            if v > peaks[-1][1]:
                peaks[-1] = (i, float(v))
            continue
        peaks.append((i, float(v)))
    return peaks


def suppress_hats(hits: dict[int, list[tuple[int, float]]]) -> dict[int, list[tuple[int, float]]]:
    snares = [t for t, _ in hits.get(38, [])]
    kept = [(t, s) for t, s in hits.get(42, [])
            if s >= HAT_KEEP_STRENGTH or all(abs(t - st) > HAT_SNARE_WINDOW_MS for st in snares)]
    return {**hits, 42: kept}


def detect(y: np.ndarray, sr: int) -> list[tuple[int, int, float]]:
    """Sorted (time_ms, pitch, strength 0..1+) hits; time is the analysis frame centre."""
    frame_ms = HOP * 1000.0 / sr
    centre_ms = N_FFT * 500.0 / sr
    hits = {}
    for pitch, strength in band_strengths(y, sr).items():
        gap = max(1, int(round(MIN_GAP_MS[pitch] / frame_ms)))
        hits[pitch] = [(int(round(i * frame_ms + centre_ms)), v)
                       for i, v in pick_peaks(strength, THRESHOLDS[pitch], gap)]
    hits = suppress_hats(hits)
    return sorted((t, p, s) for p, items in hits.items() for t, s in items)


def _load(path: Path):
    try:
        import librosa
    except ImportError:
        raise StageError("tool_unavailable", "librosa is not installed (install the media extra)", False) from None
    try:
        return librosa.load(str(path), sr=SAMPLE_RATE, mono=True)
    except Exception:
        raise StageError("invalid_input", "The drums stem could not be decoded", False) from None


def drum_notes(path: Path, *, duration_ms: int) -> list[dict]:
    y, sr = _load(path)
    notes = []
    for t, pitch, strength in detect(y, sr):
        if t < 0 or t >= duration_ms:
            continue
        velocity = int(round(40 + 80 * min(1.0, max(0.0, strength))))
        notes.append({"pitch": pitch, "start_ms": t, "duration_ms": min(DRUM_NOTE_MS, duration_ms - t),
                      "velocity": velocity})
    return sorted(notes, key=lambda n: (n["start_ms"], n["pitch"]))
