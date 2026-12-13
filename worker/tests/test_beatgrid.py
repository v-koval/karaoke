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
                 "tempo_seed_beats": 16, "seed_tolerance": 0.05, "min_beat_ms": 150.0, "max_beat_ms": 3000.0,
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
    assert lines[0] == 105  # beats extrapolate back to -270, 230, 730 -> first line at or after 0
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
    out, _ = beatgrid.quantize_notes([{"pitch": 60, "start_ms": 1000, "duration_ms": 5, "velocity": 90},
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
    assert moved == 0  # clipping alone is not a quantization move


def test_notes_keep_extra_keys():
    lines = list(range(0, 2001, 100))
    out, _ = beatgrid.quantize_notes([{"pitch": 60, "start_ms": 1020, "duration_ms": 180, "velocity": 90, "id": "n1"}],
                                     lines, 0.30, duration_ms=2000)
    assert out[0]["id"] == "n1"
    drums = beatgrid.quantize_onsets([{"pitch": 36, "start_ms": 1020, "duration_ms": 80, "velocity": 100, "tag": "k"}],
                                     lines, 0.25, duration_ms=2000)
    assert drums[0]["tag"] == "k"


def test_fill_at_the_start_does_not_seed_a_phantom_tempo():
    beats = [0, 1000, 2000] + steady(2500, 500, 20)
    assert beatgrid.tempo_map(beats) == [{"time_ms": 0, "bpm": 120.0}]


def test_run_starting_at_time_zero_overwrites_the_seed_tempo():
    beats = steady(0, 600, 6) + steady(3500, 500, 20)
    assert beatgrid.tempo_map(beats) == [{"time_ms": 0, "bpm": 100.0}, {"time_ms": 3000, "bpm": 120.0}]


def test_bpm_is_clamped():
    assert beatgrid.tempo_map(steady(0, 100, 10)) == [{"time_ms": 0, "bpm": 400.0}]


def test_tempos_equal_after_clamp_are_merged():
    beats = steady(0, 100, 10) + steady(950, 50, 10)
    assert beatgrid.tempo_map(beats) == [{"time_ms": 0, "bpm": 400.0}]


def test_two_consecutive_changes():
    beats = steady(0, 500, 17) + steady(8400, 400, 10) + steady(12300, 300, 10)
    assert beatgrid.tempo_map(beats) == [{"time_ms": 0, "bpm": 120.0}, {"time_ms": 8000, "bpm": 150.0},
                                         {"time_ms": 12000, "bpm": 200.0}]


def test_snap_uses_the_gap_containing_the_time():
    lines = [0, 100, 200, 400]
    n = lambda start: [{"pitch": 60, "start_ms": start, "duration_ms": 100, "velocity": 90}]
    # 160 sits in the 100 ms gap (tolerance 30), so 200 is too far
    assert beatgrid.quantize_notes(n(160), lines, 0.30, duration_ms=400)[0][0]["start_ms"] == 160
    # 390 sits in the 200 ms gap (tolerance 60)
    out = beatgrid.quantize_onsets([{"pitch": 36, "start_ms": 390, "duration_ms": 5, "velocity": 1}], lines, 0.30, duration_ms=1000)
    assert out[0]["start_ms"] == 400
    out = beatgrid.quantize_onsets([{"pitch": 36, "start_ms": 430, "duration_ms": 5, "velocity": 1}], lines, 0.30, duration_ms=1000)
    assert out[0]["start_ms"] == 400  # past the last line: the last gap applies
    out = beatgrid.quantize_onsets([{"pitch": 36, "start_ms": 160, "duration_ms": 5, "velocity": 1}], lines, 0.30, duration_ms=1000)
    assert out[0]["start_ms"] == 160


def test_grid_lines_with_a_tiny_edge_interval_stay_bounded():
    lines = beatgrid.grid_lines([300000, 300001, 300500], duration_ms=600000)
    assert lines == sorted(set(lines)) and lines[0] >= 0 and lines[-1] <= 600000
    assert len(lines) < 100000


def test_moved_counts_only_snapped_notes():
    lines = list(range(0, 2001, 100))
    notes = [{"pitch": 60, "start_ms": 1000, "duration_ms": 200, "velocity": 90},
             {"pitch": 62, "start_ms": 1250, "duration_ms": 250, "velocity": 90}]
    _, moved = beatgrid.quantize_notes(notes, lines, 0.30, duration_ms=2000)
    assert moved == 0


def test_note_snapping_onto_the_audio_end_keeps_its_start():
    lines = list(range(0, 2001, 100))
    out, _ = beatgrid.quantize_notes([{"pitch": 60, "start_ms": 1990, "duration_ms": 50, "velocity": 90}],
                                     lines, 0.30, duration_ms=2000)
    assert out == [{"pitch": 60, "start_ms": 1990, "duration_ms": 10, "velocity": 90}]
    out = beatgrid.quantize_onsets([{"pitch": 36, "start_ms": 1990, "duration_ms": 50, "velocity": 90}],
                                   lines, 0.30, duration_ms=2000)
    assert out == [{"pitch": 36, "start_ms": 1990, "duration_ms": 10, "velocity": 90}]


def test_quantize_onsets_clips_at_duration_and_drops_late_onsets():
    lines = list(range(0, 2001, 100))
    out = beatgrid.quantize_onsets([{"pitch": 36, "start_ms": 1950, "duration_ms": 200, "velocity": 90},
                                    {"pitch": 38, "start_ms": 2000, "duration_ms": 50, "velocity": 90}],
                                   lines, 0.25, duration_ms=2000)
    assert out == [{"pitch": 36, "start_ms": 1950, "duration_ms": 50, "velocity": 90}]
