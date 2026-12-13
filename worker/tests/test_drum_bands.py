import numpy as np
import pytest

from karaoke_worker.adapters import drum_bands
from karaoke_worker.adapters.base import StageError

SR = drum_bands.SAMPLE_RATE


def burst(kind, at_s, total_s=2.0, seed=0):
    y = np.zeros(int(total_s * SR))
    n = int(0.2 * SR)
    t = np.arange(n) / SR
    rng = np.random.default_rng(seed)
    if kind == "kick":
        sig = np.sin(2 * np.pi * 60 * t) * np.exp(-t / 0.08)
    else:
        lo, hi, decay = {"snare": (1500, 5000, 0.06), "hat": (8000, 15000, 0.03)}[kind]
        spec = np.fft.rfft(rng.standard_normal(n))
        f = np.fft.rfftfreq(n, 1 / SR)
        spec[(f < lo) | (f > hi)] = 0
        sig = np.fft.irfft(spec, n) * np.exp(-t / decay)
        sig /= np.abs(sig).max()
    start = int(at_s * SR)
    y[start:start + n] += 0.8 * sig
    return y


def classes(y):
    return [(t, p) for t, p, _ in drum_bands.detect(y, SR)]


def near(found, want, tol=30):
    return len(found) == len(want) and all(p == wp and abs(t - wt) <= tol for (t, p), (wt, wp) in zip(found, want))


def test_each_band_is_one_class():
    y = burst("kick", 0.25) + burst("snare", 0.75) + burst("hat", 1.25)
    assert near(classes(y), [(250, 36), (750, 38), (1250, 42)])


def test_simultaneous_kick_and_hat_are_both_found():
    found = classes(burst("kick", 0.5) + burst("hat", 0.5, seed=1))
    assert sorted(p for _, p in found) == [36, 42] and all(abs(t - 500) <= 30 for t, _ in found)


def test_silence_has_no_hits():
    assert drum_bands.detect(np.zeros(SR), SR) == []


def test_weak_hat_next_to_snare_is_suppressed():
    hits = {38: [(1000, 0.9)], 42: [(1010, 0.5), (1500, 0.5), (990, 0.95)]}
    assert drum_bands.suppress_hats(hits)[42] == [(1500, 0.5), (990, 0.95)]


def test_drum_notes_maps_strength_to_velocity_and_clips_to_audio(monkeypatch, tmp_path):
    monkeypatch.setattr(drum_bands, "_load", lambda path: (np.zeros(10), SR))
    monkeypatch.setattr(drum_bands, "detect", lambda y, sr: [(100, 36, 1.0), (995, 42, 0.0), (1000, 38, 0.5)])
    notes = drum_bands.drum_notes(tmp_path / "drums.wav", duration_ms=1000)
    assert notes == [{"pitch": 36, "start_ms": 100, "duration_ms": 80, "velocity": 120},
                     {"pitch": 42, "start_ms": 995, "duration_ms": 5, "velocity": 40}]


def test_steady_kick_pattern_has_no_doubles():
    y = sum(burst("kick", 0.1 + 0.25 * i, total_s=2.5) for i in range(8))
    found = classes(y)
    assert [p for _, p in found] == [36] * 8
    assert all(abs(t - (100 + 250 * i)) <= 30 for i, (t, _) in enumerate(found))


def test_input_shorter_than_one_frame_does_not_crash():
    assert drum_bands.detect(np.random.default_rng(0).standard_normal(100) * 0.1, SR) is not None
    assert drum_bands.detect(np.zeros(0), SR) == []


def test_chunked_band_strengths_match_unchunked(monkeypatch):
    y = burst("kick", 0.25) + burst("snare", 0.75) + burst("hat", 1.25)
    whole = drum_bands.band_strengths(y, SR)
    monkeypatch.setattr(drum_bands, "CHUNK_FRAMES", 7)
    chunked = drum_bands.band_strengths(y, SR)
    assert whole.keys() == chunked.keys()
    for pitch in whole:
        assert np.allclose(whole[pitch], chunked[pitch])


def test_describe_lists_the_tuning():
    d = drum_bands.describe()
    assert d["version"] == drum_bands.VERSION
    assert d["bands"] == {"36": [30.0, 150.0], "38": [1500.0, 5000.0], "42": [7000.0, 16000.0]}
    assert d["hat_snare_window_ms"] == 30 and d["hat_keep_strength"] == 0.8
    assert set(d["thresholds"]) == set(d["min_gap_ms"]) == {"36", "38", "42"}


def test_load_rejects_undecodable_file(tmp_path):
    bad = tmp_path / "drums.wav"
    bad.write_bytes(b"this is not audio" * 100)
    with pytest.raises(StageError) as err:
        drum_bands._load(bad)
    assert err.value.code == "invalid_input" and not err.value.retryable


def test_bare_kick_does_not_leak_into_other_bands():
    assert [p for _, p in classes(burst("kick", 0.5))] == [36]
