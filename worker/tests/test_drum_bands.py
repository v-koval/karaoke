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


N = int(0.2 * SR)
T = np.arange(N) / SR


def noise(lo, hi, decay, seed):
    rng = np.random.default_rng(seed)
    spec = np.fft.rfft(rng.standard_normal(N))
    f = np.fft.rfftfreq(N, 1 / SR)
    spec[(f < lo) | (f > hi)] = 0
    sig = np.fft.irfft(spec, N) * np.exp(-T / decay)
    return sig / np.abs(sig).max()


def real_kick(seed, click_db=-20):
    """Pitch-swept body plus a 1-8 kHz beater click click_db below it."""
    body = np.sin(2 * np.pi * (50 + 80 * np.exp(-T / 0.02)) * T) * np.exp(-T / 0.08)
    return body + 10 ** (click_db / 20) * noise(1000, 8000, 0.004, seed)


def broad_snare(seed):
    """Broadband snare: 190 Hz shell plus 200 Hz-16 kHz wires, bleeding into the hat band."""
    return 0.5 * np.sin(2 * np.pi * 190 * T) * np.exp(-T / 0.05) + noise(200, 16000, 0.07, seed)


def hat(seed):
    return noise(8000, 15000, 0.03, seed)


def place(y, sig, at_s, amp):
    i = int(at_s * SR)
    m = min(len(sig), len(y) - i)
    y[i:i + m] += amp * sig[:m]


def db(value):
    return 10 ** (value / 20)


def classes(y):
    return [(t, p) for t, p, _ in drum_bands.detect(y, SR)]


def by_pitch(y):
    out = {36: [], 38: [], 42: []}
    for t, p, _ in drum_bands.detect(y, SR):
        out[p].append(t)
    return out


def matched(found, want_ms, tol=30):
    return all(any(abs(f - w) <= tol for f in found) for w in want_ms)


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
    # Frames are 10 ms. Every snare bleeds half its energy into the hat band; real hats away
    # from snares have energy 0.1. A hat pick at a snare whose hat-band energy is only the
    # bleed is dropped; one that clearly exceeds the bleed by more than a typical hat is kept.
    e38, e42 = np.zeros(700), np.zeros(700)
    snares = [100, 200, 300, 400, 500]
    for f in snares:
        e38[f] = 1.0
        e42[f] = 0.5
    for f in (150, 250, 350, 450):
        e42[f] = 0.1
    e42[300] = 3.0  # an accented hat on the snare at 300
    hits = {38: [(f, 1.0) for f in snares], 42: [(150, 0.5), (201, 1.8), (250, 0.5), (301, 1.9), (350, 0.5)]}
    kept = drum_bands.suppress_hats(hits, {38: e38, 42: e42})[42]
    assert kept == [(150, 0.5), (250, 0.5), (301, 1.9), (350, 0.5)]


def test_kick_with_beater_click_alone_gives_only_kicks():
    for click_db in (-20, -12):
        y = np.zeros(7 * SR)
        for i in range(12):
            place(y, real_kick(i, click_db), 0.1 + 0.5 * i, 0.8)
        found = by_pitch(y)
        assert found[38] == [] and found[42] == [], (click_db, found)
        assert len(found[36]) == 12


def test_kick_with_click_snares_and_hats_are_counted_per_class():
    # One bar every 2 s: kick on 1 and 3, a broadband snare on 2 and 4, closed hats on the
    # off-beat eighths 12 dB below the snare. Kick clicks must not add snares or hats, and
    # snare bleed must not add hats.
    y = np.zeros(9 * SR)
    want = {36: [], 38: [], 42: []}
    for beat in range(16):
        at = 0.1 + 0.5 * beat
        if beat % 2 == 0:
            place(y, real_kick(beat), at, 0.8)
            want[36].append(at)
        else:
            place(y, broad_snare(beat), at, 0.8)
            want[38].append(at)
        place(y, hat(100 + beat), at + 0.25, 0.8 * db(-12))
        want[42].append(at + 0.25)
    found = by_pitch(y)
    for pitch, times in want.items():
        assert len(found[pitch]) == len(times), (pitch, found[pitch])
        assert matched(found[pitch], [int(t * 1000) for t in times]), (pitch, found[pitch])


def test_hats_on_every_eighth_survive_kicks_with_click():
    # Hats land on every kick too; with no kick-only frame to compare against, the hats on the
    # kicks are kept because they are as loud as the hats between kicks.
    y = np.zeros(5 * SR)
    for i in range(8):
        place(y, real_kick(i), 0.1 + 0.5 * i, 0.8)
    for j in range(16):
        place(y, hat(200 + j), 0.1 + 0.25 * j, 0.8 * db(-20))
    found = by_pitch(y)
    assert len(found[36]) == 8 and found[38] == []
    assert len(found[42]) == 16 and matched(found[42], [100 + 250 * j for j in range(16)])


def test_low_tuned_snare_body_does_not_become_kicks():
    # A snare with a 150-190 Hz body spills about -5 dB into the kick band: kick on 1 and 3,
    # snare on 2 and 4 at 90 bpm must give no kicks on 2 and 4.
    beat = 60 / 90
    y = np.zeros(int(12 * beat * SR + SR))
    body = (np.sin(2 * np.pi * 150 * T) + np.sin(2 * np.pi * 190 * T)) * 0.3 * np.exp(-T / 0.05)
    kicks, snares = [], []
    for q in range(12):
        at = 0.2 + q * beat
        if q % 2:
            place(y, body + noise(200, 16000, 0.07, q), at, 0.7)
            snares.append(int(at * 1000))
        else:
            place(y, real_kick(q, click_db=-18), at, 0.9)
            kicks.append(int(at * 1000))
    found = by_pitch(y)
    assert len(found[38]) == 6 and matched(found[38], snares)
    assert len(found[36]) == 6 and matched(found[36], kicks), found[36]


def test_quiet_hats_under_a_loud_kick_are_detected():
    y = np.zeros(5 * SR)
    for i in range(8):
        place(y, real_kick(i, click_db=-60), 0.1 + 0.5 * i, 0.8)
    for j in range(16):
        place(y, hat(300 + j), 0.1 + 0.25 * j, 0.8 * db(-40))
    found = by_pitch(y)
    assert len(found[36]) == 8 and found[38] == []
    assert len(found[42]) == 16 and matched(found[42], [100 + 250 * j for j in range(16)])


def _snares_and_offbeat_hats(accent_at=None):
    y = np.zeros(9 * SR)
    hats = []
    for beat in range(16):
        at = 0.1 + 0.5 * beat
        if beat % 2:
            place(y, broad_snare(beat), at, 0.8)
        place(y, hat(400 + beat), at + 0.25, 0.8 * db(-12))
        hats.append(int((at + 0.25) * 1000))
    if accent_at is not None:
        place(y, hat(999), accent_at, 0.8)
        hats.append(int(accent_at * 1000))
    return y, sorted(hats)


def test_snare_bleed_does_not_become_hats():
    y, hats = _snares_and_offbeat_hats()
    found = by_pitch(y)
    assert len(found[38]) == 8
    assert len(found[42]) == len(hats) and matched(found[42], hats)


def test_accented_hat_on_a_snare_is_kept():
    y, hats = _snares_and_offbeat_hats(accent_at=2.1)  # the snare on beat 4 of bar 2
    found = by_pitch(y)
    assert len(found[42]) == len(hats) and matched(found[42], hats)


def test_hats_on_every_eighth_with_a_clean_snare_are_kept():
    # A snare without wires above 5 kHz leaves the hat band clean: hats played on the snare
    # beats are as loud as the other hats, so they are not bleed.
    y = np.zeros(5 * SR)
    for beat in range(8):
        at = 0.1 + 0.5 * beat
        if beat % 2:
            place(y, noise(1500, 5000, 0.06, beat), at, 0.8)
        else:
            place(y, real_kick(beat), at, 0.8)
        for k in (0, 1):
            place(y, hat(600 + 2 * beat + k), at + 0.25 * k, 0.8 * db(-12))
    found = by_pitch(y)
    assert len(found[36]) == 4 and len(found[38]) == 4
    assert len(found[42]) == 16 and matched(found[42], [100 + 250 * j for j in range(16)])


@pytest.mark.parametrize("kind,pitch", [("kick", 36), ("snare", 38), ("hat", 42)])
def test_hit_at_time_zero_is_detected(kind, pitch):
    found = classes(burst(kind, 0.0, total_s=1.0))
    assert len(found) == 1 and found[0][1] == pitch and found[0][0] <= 10


def test_snare_at_zero_and_kick_later_give_exactly_those():
    y = burst("snare", 0.0, total_s=1.0) + burst("kick", 0.5, total_s=1.0)
    assert near(classes(y), [(0, 38), (500, 36)], tol=10)


@pytest.mark.parametrize("kind,pitch", [("kick", 36), ("snare", 38), ("hat", 42)])
def test_onset_timing_is_unbiased(kind, pitch):
    starts = [0.1234 + 0.3117 * i for i in range(6)]
    y = sum(burst(kind, s, total_s=2.2, seed=i) for i, s in enumerate(starts))
    found = [t for t, p in classes(y) if p == pitch]
    assert len(found) == len(starts)
    offsets = [f - s * 1000 for f, s in zip(found, starts)]
    assert all(abs(o) <= 10 for o in offsets), offsets


def test_velocity_follows_accents(monkeypatch, tmp_path):
    y = np.zeros(5 * SR)
    for j in range(16):
        place(y, hat(500 + j), 0.1 + 0.25 * j, 0.8 * (1.0 if j % 4 == 0 else db(-14)))
    monkeypatch.setattr(drum_bands, "_load", lambda path: (y, SR))
    notes = drum_bands.drum_notes(tmp_path / "drums.wav", duration_ms=5000)
    vel = [n["velocity"] for n in notes if n["pitch"] == 42]
    assert len(vel) == 16
    accents, soft = vel[::4], [v for j, v in enumerate(vel) if j % 4]
    assert min(accents) > max(soft) and max(soft) < 110 and max(accents) == 120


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
    hits = drum_bands.detect(np.random.default_rng(0).standard_normal(100) * 0.1, SR)
    assert isinstance(hits, list) and all(t >= 0 for t, _, _ in hits)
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
    assert d["version"] == 3 and d["hat_snare_window_ms"] == 30
    assert set(d["thresholds"]) == set(d["min_gap_ms"]) == {"36", "38", "42"}
    for key in ("sample_rate", "n_fft", "hop", "peak_radius", "compression", "scale_floor", "band_floor",
                "onset_bias_ms", "spill_window_ms", "leak_quantile", "spill_margin", "spill_cap",
                "typical_range", "snare_bleed_margin", "hat_strong", "hat_typical_range", "lone_min_ratio", "note_ms", "velocity_quantile"):
        assert key in d, key


def test_load_rejects_undecodable_file(tmp_path):
    bad = tmp_path / "drums.wav"
    bad.write_bytes(b"this is not audio" * 100)
    with pytest.raises(StageError) as err:
        drum_bands._load(bad)
    assert err.value.code == "invalid_input" and not err.value.retryable


def test_bare_kick_does_not_leak_into_other_bands():
    assert [p for _, p in classes(burst("kick", 0.5))] == [36]
