import pytest

from karaoke_worker.score import beatgrid


def steady(start, step, count):
    return [start + i * step for i in range(count)]


def test_steady_tempo_with_jitter_is_one_tempo():
    beats = [b + (5 if i % 2 else -5) for i, b in enumerate(steady(1000, 500, 16))]
    tempos = beatgrid.tempo_map(beats)
    assert len(tempos) == 1 and tempos[0]["time_ms"] == 0 and abs(tempos[0]["bpm"] - 120) < 1


def test_sustained_change_adds_a_tempo_at_its_first_beat():
    beats = steady(0, 500, 9) + steady(4400, 400, 8)
    assert beatgrid.tempo_map(beats) == [{"time_ms": 0, "bpm": 120.0}, {"time_ms": 4000, "bpm": 150.0}]


def test_short_deviation_is_ignored():
    beats = steady(0, 500, 8) + [3900, 4300, 4700] + steady(5200, 500, 8)
    assert len(beatgrid.tempo_map(beats)) == 1


def test_tempo_map_needs_two_beats():
    with pytest.raises(ValueError):
        beatgrid.tempo_map([1000])


def test_tempo_map_rejects_non_increasing_beats():
    with pytest.raises(ValueError):
        beatgrid.tempo_map([0, 500, 500, 1000])
    with pytest.raises(ValueError):
        beatgrid.tempo_map([0, 500, 400])


def test_describe_returns_the_constants():
    d = beatgrid.describe()
    assert d == {"version": beatgrid.VERSION, "tempo_change_ratio": 0.02, "tempo_hold_beats": 4,
                 "grid_divisions": 4, "snap_fraction": 0.30, "drum_snap_fraction": 0.25}


def test_gradual_accelerando_produces_several_increasing_tempos():
    beats = [0]
    step = 600.0
    for _ in range(40):
        step *= 0.96
        beats.append(int(beats[-1] + step))
    tempos = beatgrid.tempo_map(beats)
    times = [t["time_ms"] for t in tempos]
    assert len(tempos) >= 3
    assert times == sorted(set(times))
    assert [t["bpm"] for t in tempos] == sorted(t["bpm"] for t in tempos)


def test_grid_lines_split_beats_into_sixteenths_and_cover_the_song():
    lines = beatgrid.grid_lines([1000, 1400, 1800], duration_ms=2500)
    assert lines[:4] == [0, 100, 200, 300] and 1000 in lines and 1100 in lines and lines[-1] <= 2500
    assert lines == sorted(set(lines))


def test_grid_lines_never_exceed_duration_and_start_at_zero():
    lines = beatgrid.grid_lines([730, 1230, 1730], duration_ms=2000)
    assert lines[0] == 0 or lines[0] < 125
    assert max(lines) <= 2000 and min(lines) >= 0
    assert lines == sorted(set(lines))


def test_grid_lines_reject_bad_input():
    with pytest.raises(ValueError):
        beatgrid.grid_lines([1000], duration_ms=2000)
    with pytest.raises(ValueError):
        beatgrid.grid_lines([1000, 1000, 1500], duration_ms=2000)
    with pytest.raises(ValueError):
        beatgrid.grid_lines([1000, 1500], duration_ms=0)


def test_quantize_snaps_inside_tolerance_only():
    lines = list(range(0, 2001, 100))
    notes = [{"pitch": 60, "start_ms": 1020, "duration_ms": 180, "velocity": 90},   # 20 ms < 30 ms: snaps
             {"pitch": 62, "start_ms": 1450, "duration_ms": 200, "velocity": 90}]   # 50 ms > 30 ms: stays
    out, moved = beatgrid.quantize_notes(notes, lines, 0.30, duration_ms=2000)
    assert out[0]["start_ms"] == 1000 and out[0]["duration_ms"] == 200
    assert out[1]["start_ms"] == 1450
    assert moved == 1


def test_quantize_keeps_at_least_one_step_and_the_audio_end():
    lines = list(range(0, 1001, 100))
    out, _ = beatgrid.quantize_notes([{"pitch": 60, "start_ms": 995, "duration_ms": 5, "velocity": 90},
                                      {"pitch": 64, "start_ms": 500, "duration_ms": 20, "velocity": 90}], lines, 0.30, duration_ms=1000)
    assert out == [{"pitch": 64, "start_ms": 500, "duration_ms": 100, "velocity": 90}]  # the first started at the end


def test_same_pitch_onsets_merge_and_overlaps_clip():
    lines = list(range(0, 2001, 100))
    notes = [{"pitch": 60, "start_ms": 990, "duration_ms": 300, "velocity": 50},
             {"pitch": 60, "start_ms": 1010, "duration_ms": 100, "velocity": 90},
             {"pitch": 60, "start_ms": 1200, "duration_ms": 300, "velocity": 80}]
    out, _ = beatgrid.quantize_notes(notes, lines, 0.30, duration_ms=2000)
    assert out == [{"pitch": 60, "start_ms": 1000, "duration_ms": 200, "velocity": 50},
                   {"pitch": 60, "start_ms": 1200, "duration_ms": 300, "velocity": 80}]


def test_quantize_onsets_keeps_drum_durations():
    out = beatgrid.quantize_onsets([{"pitch": 36, "start_ms": 1020, "duration_ms": 80, "velocity": 100}],
                                   list(range(0, 2001, 100)), 0.25, duration_ms=2000)
    assert out == [{"pitch": 36, "start_ms": 1000, "duration_ms": 80, "velocity": 100}]


def test_quantize_without_lines_only_clips_and_resolves():
    notes = [{"pitch": 60, "start_ms": 100, "duration_ms": 500, "velocity": 70},
             {"pitch": 60, "start_ms": 400, "duration_ms": 900, "velocity": 70}]
    out, moved = beatgrid.quantize_notes(notes, [], 0.30, duration_ms=1000)
    assert out == [{"pitch": 60, "start_ms": 100, "duration_ms": 300, "velocity": 70},
                   {"pitch": 60, "start_ms": 400, "duration_ms": 600, "velocity": 70}]
    assert moved == 1


def test_notes_keep_extra_keys():
    lines = list(range(0, 2001, 100))
    out, _ = beatgrid.quantize_notes([{"pitch": 60, "start_ms": 1020, "duration_ms": 180, "velocity": 90, "id": "n1"}],
                                     lines, 0.30, duration_ms=2000)
    assert out[0]["id"] == "n1"
    drums = beatgrid.quantize_onsets([{"pitch": 36, "start_ms": 1020, "duration_ms": 80, "velocity": 100, "tag": "k"}],
                                     lines, 0.25, duration_ms=2000)
    assert drums[0]["tag"] == "k"
