import base64
import json
import wave
from pathlib import Path

import numpy as np
import pytest

from karaoke_worker import waves
from karaoke_worker.adapters.base import StageError


def write_wav(path: Path, samples: np.ndarray, rate: int = 44100) -> Path:
    stereo = np.stack([samples, samples], axis=1).astype("<i2")
    with wave.open(str(path), "wb") as w:
        w.setnchannels(2)
        w.setsampwidth(2)
        w.setframerate(rate)
        w.writeframes(stereo.tobytes())
    return path


def test_frames_cover_duration_and_have_fixed_points(tmp_path):
    t = np.arange(44100) / 44100
    wav = write_wav(tmp_path / "a.wav", (np.sin(2 * np.pi * 220 * t) * 16000).astype(np.int16))
    data = waves.encode_track(wav, duration_ms=1000)
    assert len(data) == 30 * waves.POINTS
    assert max(abs(b) for b in data) > 60  # loud sine reaches near full scale


def test_silence_encodes_to_zero(tmp_path):
    wav = write_wav(tmp_path / "s.wav", np.zeros(44100, dtype=np.int16))
    assert set(waves.encode_track(wav, duration_ms=1000)) == {0}


def test_short_audio_is_padded_with_silence(tmp_path):
    wav = write_wav(tmp_path / "s.wav", np.full(4410, 20000, dtype=np.int16))  # 100 ms
    data = waves.encode_track(wav, duration_ms=1000)
    assert len(data) == 30 * waves.POINTS and data[-1] == 0


def test_write_waves_document(tmp_path):
    acc = write_wav(tmp_path / "acc.wav", np.full(44100, 8000, dtype=np.int16))
    orig = write_wav(tmp_path / "orig.wav", np.full(44100, -8000, dtype=np.int16))
    out = waves.write_waves(acc, orig, tmp_path / "waves.json", duration_ms=1000, color="#F4F4F5")
    doc = json.loads(out.read_text("utf-8"))
    assert (doc["version"], doc["fps"], doc["points"], doc["frames"], doc["color"]) == (1, 30, 64, 30, "#F4F4F5")
    a = np.frombuffer(base64.b64decode(doc["tracks"]["accompaniment"]), dtype=np.int8)
    o = np.frombuffer(base64.b64decode(doc["tracks"]["original"]), dtype=np.int8)
    assert a.size == o.size == 30 * 64 and a.mean() > 0 > o.mean()


def test_write_waves_without_original(tmp_path):
    acc = write_wav(tmp_path / "acc.wav", np.zeros(44100, dtype=np.int16))
    doc = json.loads(waves.write_waves(acc, None, tmp_path / "w.json", duration_ms=1000, color="#000000").read_text("utf-8"))
    assert set(doc["tracks"]) == {"accompaniment"}


def test_rejects_non_pcm16(tmp_path):
    path = tmp_path / "bad.wav"
    with wave.open(str(path), "wb") as w:
        w.setnchannels(1)
        w.setsampwidth(1)
        w.setframerate(8000)
        w.writeframes(b"\x80" * 8000)
    with pytest.raises(StageError):
        waves.encode_track(path, duration_ms=1000)


def test_single_spike_is_kept_as_segment_peak(tmp_path):
    samples = np.zeros(44100, dtype=np.int16)
    samples[700] = 30000  # inside frame 0
    data = waves.encode_track(write_wav(tmp_path / "sp.wav", samples), duration_ms=1000)
    frame0 = data[: waves.POINTS]
    assert frame0.max() > 100 and np.count_nonzero(frame0) == 1


def reference_encode(wav: Path, duration_ms: int) -> np.ndarray:
    """The straightforward per-frame, per-segment definition the encoder must match."""
    with wave.open(str(wav), "rb") as w:
        channels, rate = w.getnchannels(), w.getframerate()
        raw = np.frombuffer(w.readframes(w.getnframes()), dtype="<i2")
    mono = raw.reshape(-1, channels).astype(np.float32).mean(axis=1) / 32768.0
    frames = -(-duration_ms * waves.FPS // 1000)
    per_frame = rate / waves.FPS
    out = np.zeros((frames, waves.POINTS), dtype=np.int8)
    for i in range(frames):
        chunk = mono[int(round(i * per_frame)):int(round((i + 1) * per_frame))]
        if chunk.size == 0:
            continue
        bounds = np.linspace(0, chunk.size, waves.POINTS + 1).astype(np.int64)
        for k in range(waves.POINTS):
            seg = chunk[bounds[k]:bounds[k + 1]]
            if seg.size:
                out[i, k] = np.clip(np.round(seg[np.argmax(np.abs(seg))] * 127), -127, 127)
    return out.reshape(-1)


def write_raw(path: Path, interleaved: np.ndarray, channels: int, rate: int) -> Path:
    with wave.open(str(path), "wb") as w:
        w.setnchannels(channels)
        w.setsampwidth(2)
        w.setframerate(rate)
        w.writeframes(interleaved.astype("<i2").tobytes())
    return path


@pytest.mark.parametrize(("rate", "channels", "seconds", "duration_ms"), [
    (44100, 2, 25.3, 25_300),   # several read blocks, exact fit
    (44100, 2, 3.0, 4_000),     # short audio: padded tail frames
    (44100, 2, 5.0, 2_000),     # long audio: extra samples ignored
    (22051, 1, 12.7, 12_700),   # non-integer samples per frame, mono
    (48000, 2, 0.5, 1_000),     # less audio than one read block
])
def test_matches_reference_on_random_data(tmp_path, rate, channels, seconds, duration_ms):
    rng = np.random.default_rng(rate + channels)
    n = int(rate * seconds)
    data = rng.integers(-32768, 32768, size=n * channels, dtype=np.int32)
    # quiet stretches and exact +/- ties exercise the first-peak sign rule
    data[: n * channels // 4] //= 300
    data[channels * 100: channels * 102] = np.repeat([-12000, 12000], channels)
    wav = write_raw(tmp_path / "r.wav", data, channels, rate)
    got = waves.encode_track(wav, duration_ms=duration_ms)
    np.testing.assert_array_equal(got, reference_encode(wav, duration_ms))


def test_tie_between_positive_and_negative_peak_keeps_the_first(tmp_path):
    samples = np.zeros(44100, dtype=np.int16)
    samples[3], samples[5] = -20000, 20000  # same segment of frame 0, negative first
    data = waves.encode_track(write_wav(tmp_path / "t.wav", samples), duration_ms=1000)
    assert data[0] < 0
    np.testing.assert_array_equal(data, reference_encode(tmp_path / "t.wav", 1000))


def _long_wav(path: Path, minutes: float) -> Path:
    """Half silence, half a 440 Hz tone, written in blocks to keep the test's own memory low."""
    rate, total = 44100, int(minutes * 60 * 44100)
    block = rate * 10
    t = np.arange(block) / rate
    tone = (np.sin(2 * np.pi * 440 * t) * 12000).astype("<i2")
    with wave.open(str(path), "wb") as w:
        w.setnchannels(2)
        w.setsampwidth(2)
        w.setframerate(rate)
        for start in range(0, total, block):
            n = min(block, total - start)
            mono = np.zeros(n, dtype="<i2") if start < total // 2 else tone[:n]
            w.writeframes(np.repeat(mono, 2).tobytes())
    return path


def _encode_bounded(wav: Path, duration_ms: int) -> tuple[np.ndarray, float, int]:
    import time
    import tracemalloc
    tracemalloc.start()
    t0 = time.perf_counter()
    data = waves.encode_track(wav, duration_ms=duration_ms)
    elapsed = time.perf_counter() - t0
    _, peak = tracemalloc.get_traced_memory()
    tracemalloc.stop()
    return data, elapsed, peak


def test_long_song_is_encoded_in_bounded_memory_and_time(tmp_path):
    minutes = 3
    wav = _long_wav(tmp_path / "long.wav", minutes)
    data, elapsed, peak = _encode_bounded(wav, minutes * 60_000)
    frames = minutes * 60 * waves.FPS
    assert data.size == frames * waves.POINTS
    half = frames // 2 * waves.POINTS
    assert not data[:half].any() and data[half + waves.POINTS:].max() > 40
    # The whole song as float32 would be ~32 MB (the old reader peaked well above that).
    assert peak < 16 * 1024 * 1024, peak
    assert elapsed < 10, elapsed


@pytest.mark.slow
def test_twenty_minute_song_is_encoded_in_bounded_memory_and_time(tmp_path):
    minutes = 20
    wav = _long_wav(tmp_path / "long.wav", minutes)
    data, elapsed, peak = _encode_bounded(wav, minutes * 60_000)
    assert data.size == minutes * 60 * waves.FPS * waves.POINTS
    assert peak < 16 * 1024 * 1024, peak
    assert elapsed < 30, elapsed
