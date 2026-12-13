"""Real CPU check of the stem_ensemble models; run in the worker image only."""
import os
import shutil
import sys
import subprocess
import time
from pathlib import Path

import numpy as np
import pytest
import soundfile as sf

from karaoke_worker.adapters import basic_pitch, beat_this, drum_bands
from karaoke_worker.score import stem_presets

pytestmark = [pytest.mark.slow,
              pytest.mark.skipif(sys.platform != "linux", reason="real models run in the Linux worker image")]


def test_beat_this_and_drum_bands_on_a_click_track(tmp_path):
    if beat_this.version() is None:
        pytest.skip("beat-this is installed in the Linux worker image only")
    sr = 44100
    y = np.zeros(sr * 8)
    for k in range(16):  # 120 bpm kicks
        start = int(k * 0.5 * sr)
        t = np.arange(int(0.15 * sr)) / sr
        y[start:start + len(t)] += 0.8 * np.sin(2 * np.pi * 60 * t) * np.exp(-t / 0.08)
    wav = tmp_path / "click.wav"
    sf.write(wav, y, sr)
    cache = Path(os.environ.get("KARAOKE_BEAT_THIS_CACHE_DIR", "/models/beat-this"))
    beats = beat_this.track(wav, tmp_path / "bt", cache, duration_ms=8000)
    print("beat_this beats_ms", beats.beats_ms, "downbeats_ms", beats.downbeats_ms)
    intervals = np.diff(beats.beats_ms)
    assert len(beats.beats_ms) >= 8 and abs(float(np.median(intervals)) - 500) < 25
    kicks = [n for n in drum_bands.drum_notes(wav, duration_ms=8000) if n["pitch"] == 36]
    print("drum_bands kicks", len(kicks))
    assert len(kicks) >= 14


def test_basic_pitch_accepts_the_bass_preset_flags(tmp_path):
    if basic_pitch.executable() is None:
        pytest.skip("Basic Pitch runs in the Linux worker image only")
    sr = 22050
    parts = []
    for freq in (55.0, 65.41, 73.42, 55.0, 65.41, 73.42):  # A1, C2, D2
        t = np.arange(int(0.5 * sr)) / sr
        tone = sum(np.sin(2 * np.pi * freq * h * t) / h for h in range(1, 6))  # bass-like harmonics
        envelope = np.minimum(1.0, t / 0.01) * np.exp(-t / 0.6)
        parts.append(0.3 * tone * envelope)
    wav = tmp_path / "bass.wav"
    sf.write(wav, np.concatenate(parts), sr)
    options = stem_presets.PRESETS["bass"].options
    print("basic-pitch bass flags", options.args())
    midi = basic_pitch.transcribe(wav, tmp_path / "bp", timeout=600, options=options)
    notes, warnings = basic_pitch.read_notes(midi, duration_ms=3000)
    print("basic-pitch bass notes", [(n["pitch"], n["start_ms"], n["duration_ms"]) for n in notes], warnings)
    assert notes
    # 30..400 Hz band of the preset: MIDI 23..67
    assert all(23 <= n["pitch"] <= 67 for n in notes)
    assert {n["pitch"] % 12 for n in notes} & {9, 0, 2}  # A, C or D present


def test_real_demucs_six_stem_model(tmp_path):
    pytest.importorskip("demucs")
    if shutil.which("ffmpeg") is None:
        pytest.skip("FFmpeg not installed")
    from karaoke_worker.adapters.demucs import SIX_STEMS, separate
    from karaoke_worker.adapters.ffmpeg import ingest

    tone = tmp_path / "tone.wav"
    subprocess.run(["ffmpeg", "-nostdin", "-v", "error", "-f", "lavfi", "-i", "sine=frequency=440:duration=2", str(tone)],
                   check=True, timeout=60)
    working = ingest(tone, tmp_path / "work", max_duration_ms=1_200_000, max_source_bytes=1 << 24, timeout=120,
                     cancel_event=None).path
    started = time.monotonic()
    stems = separate(working, tmp_path / "stems", model="htdemucs_6s", timeout=1800)
    print(f"demucs htdemucs_6s cpu elapsed {time.monotonic() - started:.1f}s")
    assert set(stems) == set(SIX_STEMS)
    for path in stems.values():
        assert path.stat().st_size > 44
