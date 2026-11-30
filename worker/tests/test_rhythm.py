import math
import wave

import numpy as np
import pytest

from karaoke_worker.adapters import rhythm
from karaoke_worker.adapters.base import StageError


@pytest.mark.parametrize("raw,bpm", [(120.0, 120.0), (np.array([123.45678]), 123.457), (np.float64(99.9994), 99.999)])
def test_single_initial_tempo_rounded_to_three_decimals(raw, bpm):
    assert rhythm.tempo_from_estimate(raw) == (bpm, [])


@pytest.mark.parametrize("raw,bpm", [(12.0, 20.0), (812.5, 400.0)])
def test_out_of_contract_tempo_is_clamped_with_warning(raw, bpm):
    value, warnings = rhythm.tempo_from_estimate(raw)
    assert value == bpm and [w["code"] for w in warnings] == ["tempo_clamped"]


@pytest.mark.parametrize("raw", [0.0, -5.0, math.nan, math.inf, np.array([]), None])
def test_unusable_tempo_falls_back_to_default_with_warning(raw):
    value, warnings = rhythm.tempo_from_estimate(raw)
    assert value == rhythm.DEFAULT_BPM and [w["code"] for w in warnings] == ["tempo_default"]


def test_onsets_become_kick_notes_on_channel_nine_inside_duration():
    notes = rhythm.onsets_to_notes([0.0, 0.5, 0.9604, 0.99, 1.2], [1.0, 4.0, 2.0, 0.0, 9.0], duration_ms=1000)
    assert notes == [
        {"pitch": 36, "start_ms": 0, "duration_ms": 80, "velocity": 32},
        {"pitch": 36, "start_ms": 500, "duration_ms": 80, "velocity": 127},
        {"pitch": 36, "start_ms": 960, "duration_ms": 30, "velocity": 64},  # shortened at the next onset
        {"pitch": 36, "start_ms": 990, "duration_ms": 10, "velocity": 1},  # shortened at the audio end
    ]  # 1.2 s starts after the end and is dropped; velocity scales with the strongest kept onset


def test_close_kicks_stop_at_next_onset_and_export(tmp_path):
    from karaoke_worker.score import builder

    notes = rhythm.onsets_to_notes([2.461, 2.531], [1.0, 2.0], duration_ms=2600)

    assert [(n["start_ms"], n["duration_ms"], n["velocity"]) for n in notes] == [(2461, 70, 64), (2531, 69, 127)]
    score, _ = builder.build_score(
        seed="ab" * 32, duration_ms=2600, tempo_bpm=117.454,
        stem_notes={"bass": [], "other": [], "drums": notes, "vocals": []})
    paths = builder.write_exports(score, tmp_path / "exports")

    assert paths["midi"].is_file()


def test_unsorted_duplicate_onsets_keep_first_strength_and_cap_after_sorting():
    notes = rhythm.onsets_to_notes(
        [0.17, 0.1, 0.17, 0.4, 0.1], [2.0, 1.0, 4.0, 4.0, 4.0], duration_ms=1000)

    assert [(n["start_ms"], n["duration_ms"], n["velocity"]) for n in notes] == [
        (100, 70, 32), (170, 80, 64), (400, 80, 127)]


def test_onset_spacing_over_80ms_keeps_full_kick_duration():
    notes = rhythm.onsets_to_notes([0.1, 0.181, 0.5], [1.0, 1.0, 1.0], duration_ms=1000)

    assert [n["duration_ms"] for n in notes] == [80, 80, 80]


def test_one_ms_onset_spacing_is_preserved_without_dropping_onsets():
    notes = rhythm.onsets_to_notes([0.1, 0.101, 0.2], [1.0, 1.0, 1.0], duration_ms=1000)

    assert [(n["start_ms"], n["duration_ms"]) for n in notes] == [(100, 1), (101, 80), (200, 80)]


def test_sub_tick_distinct_kicks_keep_explicit_validation_fail_fast():
    from karaoke_worker.score import builder

    notes = rhythm.onsets_to_notes([0.0, 0.001], [1.0, 1.0], duration_ms=2000)
    assert [(n["start_ms"], n["duration_ms"]) for n in notes] == [(0, 1), (1, 80)]

    # Both onsets survive in canonical milliseconds, but they share tick 0 at
    # 60 BPM/PPQ 480. Shifting or dropping either onset would hide the loss.
    with pytest.raises(ValueError) as error:
        builder.build_score(
            seed="ab" * 32, duration_ms=2000, tempo_bpm=60.0,
            stem_notes={"bass": [], "other": [], "drums": notes, "vocals": []})

    assert error.value.path == "$.tracks[2].notes[1].start_ms"
    assert error.value.message == "Same-pitch overlapping notes cannot be exported unambiguously to MIDI"


def test_onsets_ignore_duplicates_and_nonfinite_values():
    notes = rhythm.onsets_to_notes([0.1, 0.1, math.nan, -0.1], [1.0, 1.0, 1.0, 1.0], duration_ms=1000)
    assert [n["start_ms"] for n in notes] == [100]


def test_no_onsets_is_an_empty_list():
    assert rhythm.onsets_to_notes([], [], duration_ms=1000) == []


def test_all_zero_strength_onsets_get_mid_velocity():
    assert [n["velocity"] for n in rhythm.onsets_to_notes([0.1, 0.2], [0.0, 0.0], duration_ms=1000)] == [64, 64]


def _clicks(path, bpm=120.0, seconds=8.0, sr=22050):
    audio = np.zeros(int(sr * seconds), dtype=np.float32)
    step = int(sr * 60.0 / bpm)
    click = (np.hanning(200) * np.sin(np.arange(200) * 0.9)).astype(np.float32)
    for start in range(0, len(audio) - 200, step):
        audio[start:start + 200] += 0.8 * click
    with wave.open(str(path), "wb") as w:
        w.setnchannels(1)
        w.setsampwidth(2)
        w.setframerate(sr)
        w.writeframes((audio * 32767).astype("<i2").tobytes())
    return int(seconds * 1000)


def test_librosa_tempo_and_onsets_on_a_click_track(tmp_path):
    path = tmp_path / "clicks.wav"
    duration_ms = _clicks(path)
    bpm, warnings = rhythm.estimate_tempo(path)
    assert abs(bpm - 120.0) < 3 and warnings == [] and round(bpm, 3) == bpm
    notes = rhythm.drum_notes(path, duration_ms=duration_ms)
    assert 12 <= len(notes) <= 17
    assert all(n["start_ms"] + n["duration_ms"] <= duration_ms for n in notes)


def test_silence_gives_default_tempo_and_no_drums(tmp_path):
    path = tmp_path / "silence.wav"
    with wave.open(str(path), "wb") as w:
        w.setnchannels(1)
        w.setsampwidth(2)
        w.setframerate(22050)
        w.writeframes(b"\0\0" * 22050)
    bpm, warnings = rhythm.estimate_tempo(path)
    assert 20 <= bpm <= 400
    assert rhythm.drum_notes(path, duration_ms=1000) == []


def test_unreadable_audio_is_a_structured_error(tmp_path):
    path = tmp_path / "bad.wav"
    path.write_bytes(b"not audio")
    with pytest.raises(StageError) as e:
        rhythm.estimate_tempo(path)
    assert e.value.code == "invalid_input" and not e.value.retryable


def test_decode_failure_logs_the_underlying_exception(tmp_path, monkeypatch, caplog):
    """The structured error stays generic, but the worker log names the real
    cause (e.g. a numba cache problem) so operators can fix it."""
    import librosa

    def boom(*args, **kwargs):
        raise RuntimeError("cannot cache function '__o_fold': no locator available")

    monkeypatch.setattr(librosa, "load", boom)
    path = tmp_path / "x.wav"
    path.write_bytes(b"RIFF")
    with caplog.at_level("WARNING", logger="karaoke_worker"):
        with pytest.raises(StageError) as err:
            rhythm.estimate_tempo(path)
    assert err.value.code == "invalid_input"
    assert "RuntimeError" in caplog.text and "no locator available" in caplog.text
