"""In-house drum transcription: energy rises in three frequency bands of the drums stem.

kick 36 = 30-150 Hz, snare 38 = 1.5-5 kHz, closed hi-hat 42 = 7-16 kHz. Each band's energy
is log-compressed (log1p(COMPRESSION * e / band peak), so about 40 dB below the band's peak is
the floor), its positive flux is normalised per song (with an absolute SCALE_FLOOR) and
peak-picked with a per-class threshold and minimum gap. Frames are centred at i * HOP (the
stem is zero-padded by N_FFT/2 on both sides, silence is assumed before it), so a hit at
0 ms is found; ONSET_BIAS_MS corrects the measured early bias of the onset frame. The usable
dynamic range is about 20 dB: hits that far below the loudest event in their band (ghost
notes, or quiet hats under a loud snare's bleed) fall under the thresholds and are dropped.

Two per-song gates then remove spill from another drum (the "masker"):

* Spill (every ordered pair of bands, e.g. a kick's beater click 12-25 dB below the body in
  the snare and hat bands). A pick within SPILL_WINDOW_MS of a masker pick is compared, by
  its band-to-masker-band energy ratio at that masker pick, with the masker's own spill: the
  LEAK_QUANTILE percentile of that ratio over all masker picks. The pick is kept if the
  ratio is at least SPILL_MARGIN times the spill, or if its band energy looks like the
  song's typical hit of its class away from that masker (TYPICAL_RANGE times the median;
  this keeps hats played on every kick). For a class with no hit of its own away from the
  masker the spill estimate is capped at SPILL_CAP (every masker hit may carry a real hit,
  as in strict unison), and the ratio must also be at least LONE_MIN_RATIO, since spill
  varies widely from hit to hit. A first pass caps every spill estimate, so that a real
  snare is not lost to its own bleed picked in the hat band; a second pass gates the
  survivors against the surviving maskers and caps only classes without hits of their own,
  since a low-tuned snare spills about -5 dB into the kick band and a cap would let all of
  that spill through. So a kick-only passage gives only kicks, and snares that always coincide with
  kicks are kept only if their energy is within about 14 dB of the kick's in their band.
* Snare bleed: a hi-hat within HAT_SNARE_WINDOW_MS of a snare is dropped unless it is
  strong, judged against the song's typical hat (the median hat-band energy of hats away
  from snares). It is strong if its hat-band energy is within HAT_TYPICAL_RANGE of the
  typical hat (a normal hat on a snare whose bleed is small), or if its hat-to-snare energy
  ratio is at least SNARE_BLEED_MARGIN times the snare's bleed ratio (LEAK_QUANTILE
  percentile over the song's snares) and its energy, bleed subtracted, is at least
  HAT_STRONG typical hats (an accent). A broadband snare bleeds about 10 dB louder into the
  hat band than normal hats and its bleed ratio varies by under 2 dB, so its bleed fails
  both tests; normal hats played on such a snare are dropped with it. Hats that only ever
  land on snares have no typical hat to compare with, and the bleed estimate then includes
  them, so they are all dropped.

No model weights are involved.
"""
from __future__ import annotations

from bisect import bisect_left
from pathlib import Path

import numpy as np
from numpy.lib.stride_tricks import sliding_window_view

from .base import StageError

VERSION = 3
SAMPLE_RATE = 44100
N_FFT = 2048
HOP = 441  # 10 ms
# Frames transformed at once: the windowed float64 frames, their complex spectrum and the
# power take about 25 MB per chunk. Besides that the stem is held once more, zero-padded, in
# its own dtype (float32 from librosa, about 106 MB for 10 minutes); frames are a view.
CHUNK_FRAMES = 512
BANDS = {36: (30.0, 150.0), 38: (1500.0, 5000.0), 42: (7000.0, 16000.0)}
THRESHOLDS = {36: 0.30, 38: 0.30, 42: 0.25}
MIN_GAP_MS = {36: 60, 38: 60, 42: 40}
PEAK_RADIUS = 3  # frames; also the radius over which a pick's band energy is measured
COMPRESSION = 100.0
# Absolute floor of the flux scale (compressed domain), so a band whose only content is a
# faint rise cannot reach the thresholds.
SCALE_FLOOR = 0.1 * float(np.log1p(COMPRESSION))
# A band whose loudest frame is below this fraction of the loudest band's peak energy is
# silent apart from spill (a sine kick leaks about -55 dB into the snare band); hats at
# -40 dB amplitude under a loud kick stay above it.
BAND_FLOOR = 1e-5
ONSET_BIAS_MS = 4  # measured: onset frames peak 4-5 ms early on loud hits, 1-2 ms on soft ones
SPILL_WINDOW_MS = 20
LEAK_QUANTILE = 25
SPILL_MARGIN = 4.0
SPILL_CAP = 0.01
LONE_MIN_RATIO = 10 ** -2.5  # -25 dB
TYPICAL_RANGE = (0.5, 4.0)
HAT_SNARE_WINDOW_MS = 30
SNARE_BLEED_MARGIN = 2.0
HAT_STRONG = 1.0
HAT_TYPICAL_RANGE = (0.5, 2.0)
DRUM_NOTE_MS = 80
VELOCITY_QUANTILE = 95
FRAME_MS = HOP * 1000.0 / SAMPLE_RATE


def describe() -> dict:
    return {"version": VERSION, "sample_rate": SAMPLE_RATE, "n_fft": N_FFT, "hop": HOP,
            "bands": {str(k): list(v) for k, v in BANDS.items()},
            "thresholds": {str(k): v for k, v in THRESHOLDS.items()},
            "min_gap_ms": {str(k): v for k, v in MIN_GAP_MS.items()},
            "peak_radius": PEAK_RADIUS, "compression": COMPRESSION, "scale_floor": round(SCALE_FLOOR, 6),
            "band_floor": BAND_FLOOR, "onset_bias_ms": ONSET_BIAS_MS,
            "spill_window_ms": SPILL_WINDOW_MS, "leak_quantile": LEAK_QUANTILE,
            "spill_margin": SPILL_MARGIN, "spill_cap": SPILL_CAP, "lone_min_ratio": LONE_MIN_RATIO,
            "typical_range": list(TYPICAL_RANGE), "hat_snare_window_ms": HAT_SNARE_WINDOW_MS,
            "snare_bleed_margin": SNARE_BLEED_MARGIN, "hat_strong": HAT_STRONG,
            "hat_typical_range": list(HAT_TYPICAL_RANGE),
            "dynamic_range_db": 20, "note_ms": DRUM_NOTE_MS, "velocity_quantile": VELOCITY_QUANTILE}


def _band_energies(y: np.ndarray, sr: int) -> dict[int, np.ndarray]:
    """Per-frame energy of each band; frame i is centred at sample i * HOP."""
    y = np.asarray(y)
    if not np.issubdtype(y.dtype, np.floating):
        y = y.astype(np.float32)
    padded = np.pad(y, N_FFT // 2)
    frames = sliding_window_view(padded, N_FFT)[::HOP]  # a view, no copy
    count = len(frames)
    freqs = np.fft.rfftfreq(N_FFT, 1.0 / sr)
    masks = {pitch: (freqs >= lo) & (freqs < hi) for pitch, (lo, hi) in BANDS.items()}
    window = np.hanning(N_FFT)
    out = {pitch: np.empty(count) for pitch in BANDS}
    for first in range(0, count, CHUNK_FRAMES):
        last = min(count, first + CHUNK_FRAMES)
        spec = np.abs(np.fft.rfft(frames[first:last] * window, axis=1)) ** 2
        for pitch, mask in masks.items():
            out[pitch][first:last] = spec[:, mask].sum(axis=1)
    return out


def _strengths(energies: dict[int, np.ndarray]) -> dict[int, np.ndarray]:
    out = {}
    loudest = max((float(e.max()) for e in energies.values() if len(e)), default=0.0)
    for pitch, energy in energies.items():
        peak = float(energy.max()) if len(energy) else 0.0
        if peak <= 0.0 or peak < BAND_FLOOR * loudest:
            out[pitch] = np.zeros(len(energy))
            continue
        c = np.log1p(COMPRESSION * energy / peak)
        flux = np.maximum(0.0, np.diff(c, prepend=0.0))  # silence before the stem
        scale = max(float(np.percentile(flux, 99)), 0.5 * float(flux.max()), SCALE_FLOOR)
        out[pitch] = flux / scale
    return out


def band_strengths(y: np.ndarray, sr: int) -> dict[int, np.ndarray]:
    return _strengths(_band_energies(y, sr))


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


def _peak(energy: np.ndarray, i: int) -> float:
    return float(energy[max(0, i - PEAK_RADIUS):i + PEAK_RADIUS + 1].max())


def _nearest(frames: list[int], i: int, window: int) -> int | None:
    """The frame in sorted `frames` closest to i, if within `window` frames."""
    k = bisect_left(frames, i)
    near = [m for m in frames[max(0, k - 1):k + 1] if abs(m - i) <= window]
    return min(near, key=lambda m: abs(m - i)) if near else None


def _spill(hits, energies, target: int, masker: int):
    """Per masker pick: target-band to masker-band energy ratio, and the song's spill ratio."""
    maskers = [m for m, _ in hits.get(masker, [])]
    ratio = {m: _peak(energies[target], m) / max(_peak(energies[masker], m), 1e-30) for m in maskers}
    ref = float(np.percentile(list(ratio.values()), LEAK_QUANTILE)) if ratio else 0.0
    return maskers, ratio, ref


def _in_range(value: float, typical: float | None, bounds: tuple[float, float]) -> bool:
    return typical is not None and bounds[0] * typical <= value <= bounds[1] * typical


def _typical(picks, energy, maskers, window) -> float | None:
    away = [_peak(energy, i) for i, _ in picks if _nearest(maskers, i, window) is None]
    return float(np.median(away)) if away else None


def _gate_spill(hits, energies, window: int, always_cap: bool):
    out = {}
    for target, picks in hits.items():
        kept = list(picks)
        for masker in hits:
            if masker == target or not kept:
                continue
            maskers, ratio, ref = _spill(hits, energies, target, masker)
            if not maskers:
                continue
            typical = _typical(picks, energies[target], maskers, window)
            if typical is None:  # no hit of its own away from the masker: spill spreads widely
                threshold = max(SPILL_MARGIN * min(ref, SPILL_CAP), LONE_MIN_RATIO)
            else:
                threshold = SPILL_MARGIN * (min(ref, SPILL_CAP) if always_cap else ref)
            survivors = []
            for i, s in kept:
                m = _nearest(maskers, i, window)
                if (m is None or ratio[m] >= threshold
                        or _in_range(_peak(energies[target], i), typical, TYPICAL_RANGE)):
                    survivors.append((i, s))
            kept = survivors
        out[target] = kept
    return out


def suppress_spill(hits: dict[int, list[tuple[int, float]]], energies: dict[int, np.ndarray],
                   frame_ms: float = FRAME_MS) -> dict[int, list[tuple[int, float]]]:
    """Drop picks (frame, strength) that are only another drum's spill into their band.

    For every ordered pair of bands, a target pick within SPILL_WINDOW_MS of a masker pick is
    kept if the target-to-masker energy ratio at that masker pick is at least SPILL_MARGIN
    times the masker's spill ratio, or if its energy looks like the song's typical target hit
    away from that masker. Two passes: the first caps every spill estimate at SPILL_CAP, so
    a real hit is not lost to its own spill picked in another band; the second gates the
    survivors against the surviving maskers and caps only classes without hits of their own,
    so a loud spill (a low-tuned snare in the kick band) is not let through by the cap.
    """
    window = int(round(SPILL_WINDOW_MS / frame_ms))
    return _gate_spill(_gate_spill(hits, energies, window, True), energies, window, False)


def suppress_hats(hits: dict[int, list[tuple[int, float]]], energies: dict[int, np.ndarray],
                  frame_ms: float = FRAME_MS) -> dict[int, list[tuple[int, float]]]:
    """Drop hat picks (frame, strength) within HAT_SNARE_WINDOW_MS of a snare unless strong."""
    window = int(round(HAT_SNARE_WINDOW_MS / frame_ms))
    picks = hits.get(42, [])
    maskers, ratio, ref = _spill(hits, energies, 42, 38)
    if not picks or not maskers:
        return dict(hits)
    typical = _typical(picks, energies[42], maskers, window)
    kept = []
    for i, s in picks:
        m = _nearest(maskers, i, window)
        if m is not None:
            own = _peak(energies[42], m) - ref * _peak(energies[38], m)
            above_bleed = ratio[m] >= SNARE_BLEED_MARGIN * ref and (typical is None or own >= HAT_STRONG * typical)
            if not (above_bleed or _in_range(_peak(energies[42], i), typical, HAT_TYPICAL_RANGE)):
                continue
        kept.append((i, s))
    return {**hits, 42: kept}


def detect(y: np.ndarray, sr: int) -> list[tuple[int, int, float]]:
    """Sorted (time_ms, pitch, strength 0..1+) hits; time is the onset frame's centre."""
    frame_ms = HOP * 1000.0 / sr
    energies = _band_energies(y, sr)
    hits = {}
    for pitch, strength in _strengths(energies).items():
        gap = max(1, int(round(MIN_GAP_MS[pitch] / frame_ms)))
        hits[pitch] = pick_peaks(strength, THRESHOLDS[pitch], gap)
    hits = suppress_hats(suppress_spill(hits, energies, frame_ms), energies, frame_ms)
    return sorted((max(0, int(round(i * frame_ms + ONSET_BIAS_MS))), p, s) for p, items in hits.items()
                  for i, s in items)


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
    """Velocity 40..120 by strength relative to the VELOCITY_QUANTILE pick of the same class."""
    y, sr = _load(path)
    hits = [h for h in detect(y, sr) if 0 <= h[0] < duration_ms]
    top = {p: float(np.percentile([s for _, q, s in hits if q == p], VELOCITY_QUANTILE))
           for p in {p for _, p, _ in hits}}
    notes = []
    for t, pitch, strength in hits:
        rel = strength / top[pitch] if top[pitch] > 0 else 0.0
        velocity = int(round(40 + 80 * min(1.0, max(0.0, rel))))
        notes.append({"pitch": pitch, "start_ms": t, "duration_ms": min(DRUM_NOTE_MS, duration_ms - t),
                      "velocity": velocity})
    return sorted(notes, key=lambda n: (n["start_ms"], n["pitch"]))
