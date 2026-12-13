import math
import os
import subprocess
import sys
import threading
import time
from types import SimpleNamespace

import pytest

from karaoke_worker.adapters import basic_pitch
from karaoke_worker.adapters.base import StageError


@pytest.fixture
def stem(tmp_path):
    p = tmp_path / "bass.wav"
    p.write_bytes(b"RIFF bass")
    return p


def _write_midi(path, notes=((40, 0.5, 1.0, 90),)):
    import mido
    mid = mido.MidiFile(ticks_per_beat=480)
    track = mido.MidiTrack()
    mid.tracks.append(track)
    events = []
    for pitch, start, end, vel in notes:  # 120 bpm default: 960 ticks per second
        events.append((round(start * 960), 1, mido.Message("note_on", note=pitch, velocity=vel)))
        events.append((round(end * 960), 0, mido.Message("note_off", note=pitch, velocity=0)))
    now = 0
    for tick, _, msg in sorted(events, key=lambda e: (e[0], e[1])):
        track.append(msg.copy(time=tick - now))
        now = tick
    mid.save(str(path))


def fake_cli(outputs=("bass_basic_pitch.mid",), calls=None, extra=None):
    def run(command, timeout, cancel_event=None, **kw):
        if calls is not None:
            calls.append(dict(command=command, timeout=timeout, cancel_event=cancel_event, **kw))
        out = command[1]
        for name in outputs:
            path = os.path.join(out, name)
            if name.endswith(".mid"):
                _write_midi(path)
            else:
                with open(path, "w") as fh:
                    fh.write("start_time_s,end_time_s,pitch_midi,velocity,pitch_bend\n")
        if extra:
            extra(out)
        return subprocess.CompletedProcess(command, 0, b"", b"")
    return run


def test_cli_command_is_an_argument_list_on_cpu(tmp_path, stem, monkeypatch):
    calls = []
    monkeypatch.setattr(basic_pitch, "run_bounded", fake_cli(("bass_basic_pitch.mid", "bass_basic_pitch.csv"), calls))
    monkeypatch.setattr(basic_pitch, "executable", lambda: "/opt/venv/bin/basic-pitch")
    evt = threading.Event()
    midi = basic_pitch.transcribe(stem, tmp_path / "out", timeout=77, cancel_event=evt)
    call = calls[0]
    out_dir = (tmp_path / "out").resolve()
    assert call["command"] == ["/opt/venv/bin/basic-pitch", str(out_dir), str(stem.resolve()), "--save-midi", "--save-note-events"]
    assert call["timeout"] == 77 and call["cancel_event"] is evt
    assert call["env"]["CUDA_VISIBLE_DEVICES"] == "-1"
    assert midi == (out_dir / "bass_basic_pitch.mid")


def test_output_directory_must_be_fresh(tmp_path, stem, monkeypatch):
    monkeypatch.setattr(basic_pitch, "run_bounded", fake_cli())
    monkeypatch.setattr(basic_pitch, "executable", lambda: "basic-pitch")
    (tmp_path / "out").mkdir()
    (tmp_path / "out" / "stale.mid").write_bytes(b"x")
    with pytest.raises(StageError) as e:
        basic_pitch.transcribe(stem, tmp_path / "out", timeout=1)
    assert e.value.code == "invalid_input"


@pytest.mark.parametrize("outputs", [(), ("a_basic_pitch.mid", "b_basic_pitch.mid")])
def test_exactly_one_midi_is_required(tmp_path, stem, monkeypatch, outputs):
    monkeypatch.setattr(basic_pitch, "run_bounded", fake_cli(outputs))
    monkeypatch.setattr(basic_pitch, "executable", lambda: "basic-pitch")
    with pytest.raises(StageError) as e:
        basic_pitch.transcribe(stem, tmp_path / "out", timeout=1)
    assert e.value.code == "invalid_output" and not e.value.retryable


def test_midi_in_a_subdirectory_is_not_accepted(tmp_path, stem, monkeypatch):
    def nested(out):
        os.mkdir(os.path.join(out, "sub"))
        _write_midi(os.path.join(out, "sub", "x.mid"))
    monkeypatch.setattr(basic_pitch, "run_bounded", fake_cli((), extra=nested))
    monkeypatch.setattr(basic_pitch, "executable", lambda: "basic-pitch")
    with pytest.raises(StageError) as e:
        basic_pitch.transcribe(stem, tmp_path / "out", timeout=1)
    assert e.value.code == "invalid_output"


@pytest.mark.skipif(os.name == "nt", reason="symlinks need privileges on Windows")
def test_symlinked_midi_is_rejected(tmp_path, stem, monkeypatch):
    target = tmp_path / "elsewhere.mid"
    _write_midi(target)
    monkeypatch.setattr(basic_pitch, "run_bounded", fake_cli((), extra=lambda out: os.symlink(target, os.path.join(out, "bass_basic_pitch.mid"))))
    monkeypatch.setattr(basic_pitch, "executable", lambda: "basic-pitch")
    with pytest.raises(StageError) as e:
        basic_pitch.transcribe(stem, tmp_path / "out", timeout=1)
    assert e.value.code == "invalid_output"


def test_nonzero_exit_is_a_structured_transcription_failure(tmp_path, stem, monkeypatch):
    def failing(command, timeout, cancel_event=None, **kw):
        raise StageError("process_failed", "basic-pitch exited with status 1", False)
    monkeypatch.setattr(basic_pitch, "run_bounded", failing)
    monkeypatch.setattr(basic_pitch, "executable", lambda: "basic-pitch")
    with pytest.raises(StageError) as e:
        basic_pitch.transcribe(stem, tmp_path / "out", timeout=1)
    assert (e.value.code, e.value.retryable) == ("transcription_failed", False)


def test_missing_cli_is_tool_unavailable(tmp_path, stem, monkeypatch):
    monkeypatch.setattr(basic_pitch, "executable", lambda: None)
    with pytest.raises(StageError) as e:
        basic_pitch.transcribe(stem, tmp_path / "out", timeout=1)
    assert (e.value.code, e.value.retryable) == ("tool_unavailable", False)


def test_real_bounded_runner_reports_missing_executable(tmp_path, stem, monkeypatch):
    monkeypatch.setattr(basic_pitch, "executable", lambda: str(tmp_path / "no-such-basic-pitch"))
    with pytest.raises(StageError) as e:
        basic_pitch.transcribe(stem, tmp_path / "out", timeout=5)
    assert e.value.code == "tool_unavailable"


def test_timeout_and_cancellation_stay_retryable(tmp_path, stem, monkeypatch):
    for code in ("process_timeout", "process_cancelled"):
        def run(command, timeout, cancel_event=None, code=code, **kw):
            raise StageError(code, "x", True)
        monkeypatch.setattr(basic_pitch, "run_bounded", run)
        monkeypatch.setattr(basic_pitch, "executable", lambda: "basic-pitch")
        with pytest.raises(StageError) as e:
            basic_pitch.transcribe(stem, tmp_path / f"out-{code}", timeout=1)
        assert e.value.code == code and e.value.retryable


# ---- MIDI notes -> canonical note drafts ----


def N(pitch, start, end, velocity=80):
    return SimpleNamespace(pitch=pitch, start=start, end=end, velocity=velocity)


def test_notes_convert_seconds_to_integer_milliseconds():
    notes, warnings = basic_pitch.notes_from_midi_notes([N(40, 0.0105, 0.5004, 90), N(43, 1.0, 1.25, 64)], duration_ms=2000)
    assert notes == [{"pitch": 40, "start_ms": 11, "duration_ms": 489, "velocity": 90},
                     {"pitch": 43, "start_ms": 1000, "duration_ms": 250, "velocity": 64}]
    assert warnings == []


def test_notes_are_clamped_only_to_production_boundaries():
    notes, warnings = basic_pitch.notes_from_midi_notes(
        [N(40, 1.9, 2.5, 0), N(41, 0.1, 0.1002, 200), N(42, 0.5, 0.6, 50)], duration_ms=2000)
    assert notes == [{"pitch": 41, "start_ms": 100, "duration_ms": 1, "velocity": 127},
                     {"pitch": 42, "start_ms": 500, "duration_ms": 100, "velocity": 50},
                     {"pitch": 40, "start_ms": 1900, "duration_ms": 100, "velocity": 1}]
    assert [w["code"] for w in warnings] == ["notes_clamped"]
    assert warnings[0]["message"].startswith("2 ")


@pytest.mark.parametrize("raw,expected", [
    (  # Nested: the outer note ends at the inner note's onset.
        [N(60, 0.0, 1.0, 80), N(60, 0.25, 0.5, 90)],
        [{"pitch": 60, "start_ms": 0, "duration_ms": 250, "velocity": 80},
         {"pitch": 60, "start_ms": 250, "duration_ms": 250, "velocity": 90}],
    ),
    (  # Crossing: both onsets and the second note's full duration survive.
        [N(60, 0.0, 0.5, 80), N(60, 0.25, 0.75, 90)],
        [{"pitch": 60, "start_ms": 0, "duration_ms": 250, "velocity": 80},
         {"pitch": 60, "start_ms": 250, "duration_ms": 500, "velocity": 90}],
    ),
    (  # Clipping never reduces a positive-duration note below 1 ms.
        [N(60, 0.0, 0.01, 80), N(60, 0.0006, 0.005, 90)],
        [{"pitch": 60, "start_ms": 0, "duration_ms": 1, "velocity": 80},
         {"pitch": 60, "start_ms": 1, "duration_ms": 4, "velocity": 90}],
    ),
])
def test_basic_pitch_clips_same_pitch_overlaps_at_the_next_onset(raw, expected):
    notes, warnings = basic_pitch.notes_from_midi_notes(
        raw, duration_ms=2000, normalize_overlaps=True)

    assert notes == expected
    assert warnings == [{
        "code": "notes_overlap_clipped",
        "message": "1 Basic Pitch note(s) were shortened at the next same-pitch onset",
    }]


@pytest.mark.parametrize("raw,expected", [
    (
        [N(60, 0.0, 0.25, 80), N(60, 0.25, 0.5, 90)],
        [{"pitch": 60, "start_ms": 0, "duration_ms": 250, "velocity": 80},
         {"pitch": 60, "start_ms": 250, "duration_ms": 250, "velocity": 90}],
    ),
    (
        [N(60, 0.0, 1.0, 80), N(61, 0.25, 0.5, 90)],
        [{"pitch": 60, "start_ms": 0, "duration_ms": 1000, "velocity": 80},
         {"pitch": 61, "start_ms": 250, "duration_ms": 250, "velocity": 90}],
    ),
])
def test_basic_pitch_leaves_touching_and_different_pitch_notes_unchanged(raw, expected):
    notes, warnings = basic_pitch.notes_from_midi_notes(
        raw, duration_ms=2000, normalize_overlaps=True)

    assert notes == expected
    assert warnings == []


def test_basic_pitch_overlap_clipping_is_deterministic_and_preserves_note_ids():
    from karaoke_worker.score import builder

    raw = [N(60, 0.0, 1.0, 80), N(60, 0.25, 0.75, 90), N(60, 0.5, 1.25, 100)]

    def build(events):
        notes, warnings = basic_pitch.notes_from_midi_notes(
            events, duration_ms=2000, normalize_overlaps=True)
        score, _ = builder.build_score(
            seed="ab" * 32, duration_ms=2000, tempo_bpm=120.0,
            stem_notes={"bass": notes, "other": [], "drums": [], "vocals": []})
        return score, warnings

    forward, forward_warnings = build(raw)
    reverse, reverse_warnings = build(list(reversed(raw)))

    assert forward == reverse
    assert forward_warnings == reverse_warnings
    assert forward_warnings == [{
        "code": "notes_overlap_clipped",
        "message": "2 Basic Pitch note(s) were shortened at the next same-pitch onset",
    }]
    bass = forward["tracks"][0]["notes"]
    assert [(item["start_ms"], item["duration_ms"]) for item in bass] == [(0, 250), (250, 250), (500, 750)]
    assert [item["id"] for item in bass] == [builder.note_id("ab" * 32, "bass", i) for i in range(3)]


def test_basic_pitch_rejects_simultaneous_same_pitch_onsets_without_dropping_notes():
    with pytest.raises(StageError) as error:
        basic_pitch.notes_from_midi_notes(
            [N(60, 0.0, 0.5, 80), N(60, 0.0, 0.25, 90)],
            duration_ms=2000, normalize_overlaps=True)

    assert (error.value.code, error.value.retryable) == ("invalid_output", False)
    assert error.value.message == "Basic Pitch produced simultaneous same-pitch note onsets that cannot be exported unambiguously"


@pytest.mark.parametrize("bad", [
    N(40, 2.0, 2.5),          # starts at the end
    N(40, -0.1, 0.5),         # negative
    N(40, 0.5, 0.4),          # inverted
    N(40, math.nan, 0.5),     # nonfinite
    N(40, 0.1, math.inf),
    N(128, 0.1, 0.2),         # pitch out of range
    N(-1, 0.1, 0.2),
    N(40.5, 0.1, 0.2),
])
def test_invalid_notes_are_rejected_with_a_warning(bad):
    notes, warnings = basic_pitch.notes_from_midi_notes([bad, N(50, 0.0, 0.1)], duration_ms=2000)
    assert notes == [{"pitch": 50, "start_ms": 0, "duration_ms": 100, "velocity": 80}]
    assert [w["code"] for w in warnings] == ["notes_rejected"]


def test_empty_midi_yields_no_notes_without_error(tmp_path):
    path = tmp_path / "empty.mid"
    _write_midi(path, notes=())
    assert basic_pitch.read_notes(path, duration_ms=1000) == ([], [])


def test_read_notes_parses_real_midi_with_pretty_midi(tmp_path):
    path = tmp_path / "x.mid"
    _write_midi(path, notes=((40, 0.5, 1.0, 90), (47, 0.25, 0.75, 30)))
    notes, warnings = basic_pitch.read_notes(path, duration_ms=1500)
    assert notes == [{"pitch": 47, "start_ms": 250, "duration_ms": 500, "velocity": 30},
                     {"pitch": 40, "start_ms": 500, "duration_ms": 500, "velocity": 90}]
    assert warnings == []


def test_read_notes_normalizes_overlaps_before_baseline_exports(tmp_path):
    from karaoke_worker.score import builder

    path = tmp_path / "overlap.mid"
    _write_midi(path, notes=((60, 0.0, 1.0, 80), (60, 0.25, 0.75, 90)))

    notes, warnings = basic_pitch.read_notes(path, duration_ms=2000)
    score, _ = builder.build_score(
        seed="ab" * 32, duration_ms=2000, tempo_bpm=120.0,
        stem_notes={"bass": notes, "other": [], "drums": [], "vocals": []})
    paths = builder.write_exports(score, tmp_path / "exports")

    assert paths["midi"].is_file()
    assert [(item["start_ms"], item["duration_ms"]) for item in score["tracks"][0]["notes"]] == [(0, 250), (250, 500)]
    assert warnings == [{
        "code": "notes_overlap_clipped",
        "message": "1 Basic Pitch note(s) were shortened at the next same-pitch onset",
    }]


def test_sub_tick_same_pitch_onsets_remain_an_explicit_validation_error():
    from karaoke_worker.score import builder

    notes, warnings = basic_pitch.notes_from_midi_notes(
        [N(60, 0.0, 0.01, 80), N(60, 0.001, 0.01, 90)],
        duration_ms=2000, normalize_overlaps=True)

    # Both onsets survive in canonical milliseconds, but they share tick 0 at
    # 60 BPM/PPQ 480. Shifting or dropping either onset would hide the loss.
    assert [(item["start_ms"], item["duration_ms"]) for item in notes] == [(0, 1), (1, 9)]
    assert [warning["code"] for warning in warnings] == ["notes_overlap_clipped"]
    with pytest.raises(ValueError) as error:
        builder.build_score(
            seed="ab" * 32, duration_ms=2000, tempo_bpm=60.0,
            stem_notes={"bass": notes, "other": [], "drums": [], "vocals": []})

    assert error.value.path == "$.tracks[0].notes[1].start_ms"
    assert error.value.message == "Same-pitch overlapping notes cannot be exported unambiguously to MIDI"


def test_unreadable_midi_is_invalid_output(tmp_path):
    path = tmp_path / "bad.mid"
    path.write_bytes(b"not midi")
    with pytest.raises(StageError) as e:
        basic_pitch.read_notes(path, duration_ms=1000)
    assert e.value.code == "invalid_output"


def test_version_is_none_when_not_installed(monkeypatch):
    import importlib.metadata as md

    def missing(name):
        raise md.PackageNotFoundError(name)
    monkeypatch.setattr(basic_pitch.metadata, "version", missing)
    assert basic_pitch.version() is None


# ---- real model (Linux only; see README) ----


@pytest.mark.slow
@pytest.mark.skipif(sys.platform != "linux", reason="Basic Pitch (TensorFlow) is installed only on Linux")
def test_real_basic_pitch_on_generated_scale(tmp_path):
    import wave

    import numpy as np

    sr, beat = 22050, 0.5
    scale = [48, 50, 52, 53, 55, 57, 59, 60]
    t = np.arange(int(sr * beat)) / sr
    env = np.minimum(1.0, np.minimum(t / 0.01, (beat - t) / 0.05))
    audio = np.concatenate([0.4 * env * np.sin(2 * np.pi * 440.0 * 2 ** ((p - 69) / 12) * t) for p in scale])
    path = tmp_path / "scale.wav"
    with wave.open(str(path), "wb") as w:
        w.setnchannels(1)
        w.setsampwidth(2)
        w.setframerate(sr)
        w.writeframes((audio * 32767).astype("<i2").tobytes())
    duration_ms = int(len(audio) * 1000 / sr)

    started = time.process_time(), time.monotonic()
    midi = basic_pitch.transcribe(path, tmp_path / "out", timeout=900)
    notes, warnings = basic_pitch.read_notes(midi, duration_ms=duration_ms)
    cpu, wall = time.process_time() - started[0], time.monotonic() - started[1]
    print(f"\nbasic-pitch {basic_pitch.version()}: {len(notes)} notes, warnings={[w['code'] for w in warnings]}, "
          f"wall {wall:.1f}s (parent CPU {cpu:.1f}s)")
    for n in notes:
        print(f"  pitch {n['pitch']:3d} start {n['start_ms']:5d} ms dur {n['duration_ms']:4d} ms vel {n['velocity']}")
    for n in notes:
        assert 0 <= n["start_ms"] < duration_ms and n["start_ms"] + n["duration_ms"] <= duration_ms
        assert 0 <= n["pitch"] <= 127 and 1 <= n["velocity"] <= 127
    assert notes, "a clean sine scale should yield at least one note"
    print(f"  scale pitches {scale}; detected pitch set {sorted({n['pitch'] for n in notes})}")

    # The real notes build a valid draft and deterministic exports.
    from karaoke_worker.adapters import rhythm
    from karaoke_worker.domain import validate_score
    from karaoke_worker.score import builder

    bpm, tempo_warnings = rhythm.estimate_tempo(path)
    score, _ = builder.build_score(seed="5c" * 32, duration_ms=duration_ms, tempo_bpm=bpm,
                                   stem_notes={"bass": [], "other": notes, "vocals": notes, "drums": []})
    validate_score(score)
    first = builder.write_exports(score, tmp_path / "exports")
    again = builder.write_exports(score, tmp_path / "exports-again")
    assert all(first[k].read_bytes() == again[k].read_bytes() for k in first)
    print(f"  tempo {bpm} bpm {[w['code'] for w in tempo_warnings]}; exports "
          f"{ {k: p.stat().st_size for k, p in first.items()} } bytes")


def test_options_become_cli_flags(tmp_path, stem, monkeypatch):
    calls = []
    monkeypatch.setattr(basic_pitch, "run_bounded", fake_cli(("bass_basic_pitch.mid",), calls))
    monkeypatch.setattr(basic_pitch, "executable", lambda: "basic-pitch")
    opts = basic_pitch.Options(onset_threshold=0.6, frame_threshold=0.4, minimum_note_length_ms=80.0,
                               minimum_frequency=30.0, maximum_frequency=400.0)
    basic_pitch.transcribe(stem, tmp_path / "out", options=opts)
    command = calls[0]["command"]
    assert command[3:5] == ["--save-midi", "--save-note-events"]
    assert command[-10:] == ["--onset-threshold", "0.6", "--frame-threshold", "0.4", "--minimum-note-length", "80.0",
                             "--minimum-frequency", "30.0", "--maximum-frequency", "400.0"]
    assert len(command) == 15


def test_default_command_is_unchanged_without_options(tmp_path, stem, monkeypatch):
    calls = []
    monkeypatch.setattr(basic_pitch, "run_bounded", fake_cli(("bass_basic_pitch.mid",), calls))
    monkeypatch.setattr(basic_pitch, "executable", lambda: "basic-pitch")
    basic_pitch.transcribe(stem, tmp_path / "out")
    assert calls[0]["command"][3:] == ["--save-midi", "--save-note-events"]
    assert len(calls[0]["command"]) == 5


def test_partial_options_only_emit_the_given_flags_and_describe():
    opts = basic_pitch.Options(onset_threshold=0.5, maximum_frequency=1400)
    assert opts.args() == ["--onset-threshold", "0.5", "--maximum-frequency", "1400.0"]
    assert opts.describe() == {"onset_threshold": 0.5, "maximum_frequency": 1400}
    assert basic_pitch.Options().args() == [] and basic_pitch.Options().describe() == {}
