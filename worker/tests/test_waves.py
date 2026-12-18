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
