import math

import pytest

from karaoke_worker.score.timing import Tempo, ms_to_tick, tempo_ticks, tick_to_ms, tempos_from_score


def test_tempo_map_converts_across_tempo_change():
    tempos = [Tempo(0, 120.0), Tempo(1000, 60.0)]
    assert ms_to_tick(0, tempos, 480) == 0
    assert ms_to_tick(1000, tempos, 480) == 960
    assert ms_to_tick(2000, tempos, 480) == 1440
    assert tick_to_ms(1440, tempos, 480) == 2000


def test_integral_float_tempo_and_position_values_use_exact_integer_arithmetic():
    tempos = [Tempo(0.0, 120.0), Tempo(1000.0, 60.0)]
    assert tempo_ticks(tempos, 480) == [0, 960]
    assert ms_to_tick(1500.0, tempos, 480) == 1200
    assert tick_to_ms(1200.0, tempos, 480) == 1500
    assert tempos == [Tempo(0.0, 120.0), Tempo(1000.0, 60.0)]


def test_single_tempo_zero_interior_and_end():
    tempos = [Tempo(0, 120.0)]
    assert ms_to_tick(0, tempos, 480) == 0
    assert ms_to_tick(500, tempos, 480) == 480  # one beat
    assert ms_to_tick(60_000, tempos, 480) == 57_600
    assert tick_to_ms(0, tempos, 480) == 0
    assert tick_to_ms(480, tempos, 480) == 500
    assert tick_to_ms(57_600, tempos, 480) == 60_000


def test_interior_points_of_each_segment():
    tempos = [Tempo(0, 120.0), Tempo(1000, 60.0)]
    assert ms_to_tick(250, tempos, 480) == 240
    assert ms_to_tick(1500, tempos, 480) == 1200
    assert tick_to_ms(240, tempos, 480) == 250
    assert tick_to_ms(960, tempos, 480) == 1000
    assert tick_to_ms(1200, tempos, 480) == 1500


def test_multiple_tempo_changes():
    tempos = [Tempo(0, 120.0), Tempo(1000, 60.0), Tempo(3000, 240.0)]
    assert tempo_ticks(tempos, 480) == [0, 960, 1920]
    assert ms_to_tick(3000, tempos, 480) == 1920
    assert ms_to_tick(3500, tempos, 480) == 1920 + 960
    assert tick_to_ms(1920 + 960, tempos, 480) == 3500
    assert tick_to_ms(1920, tempos, 480) == 3000


def test_segment_boundaries_are_rounded_once_and_monotonic():
    # 100 bpm: 0.8 ticks per ms, so a change at 1001 ms lands between ticks.
    tempos = [Tempo(0, 100.0), Tempo(1001, 90.0)]
    assert tempo_ticks(tempos, 480) == [0, 801]  # 800.8 rounds half up once
    ticks = [ms_to_tick(ms, tempos, 480) for ms in range(0, 3000)]
    assert ticks == sorted(ticks)
    assert ms_to_tick(1001, tempos, 480) == 801


@pytest.mark.parametrize("bpm", [60.0, 97.5, 120.0, 123.457, 400.0])
def test_round_trip_is_within_one_millisecond(bpm):
    # Holds while a tick is shorter than 3 ms (bpm > ~42 at PPQ 480); slower
    # tempos quantize milliseconds to their coarser tick grid.
    tempos = [Tempo(0, bpm), Tempo(777, 150.0)]
    for ms in range(0, 5000, 7):
        assert abs(tick_to_ms(ms_to_tick(ms, tempos, 480), tempos, 480) - ms) <= 1


def test_tick_round_trip_is_exact_when_ticks_are_coarser_than_ms():
    tempos = [Tempo(0, 60.0)]  # 0.48 ticks per ms
    for tick in range(0, 3000):
        assert ms_to_tick(tick_to_ms(tick, tempos, 480), tempos, 480) == tick


@pytest.mark.parametrize("tempos", [
    [],
    [Tempo(10, 120.0)],
    [Tempo(0, 120.0), Tempo(500, 90.0), Tempo(400, 100.0)],
    [Tempo(0, 120.0), Tempo(0, 90.0)],
    [Tempo(0, 19.9)],
    [Tempo(0, 400.1)],
    [Tempo(0, math.nan)],
    [Tempo(0, math.inf)],
    [Tempo(-1, 120.0)],
    [Tempo(0, True)],
    [Tempo(0.5, 120.0)],
    [(0, 120.0)],
])
def test_invalid_tempo_maps_are_rejected(tempos):
    with pytest.raises(ValueError):
        ms_to_tick(0, tempos, 480)
    with pytest.raises(ValueError):
        tick_to_ms(0, tempos, 480)


@pytest.mark.parametrize("value", [-1, 1.5, True, None, math.nan])
def test_invalid_positions_are_rejected(value):
    tempos = [Tempo(0, 120.0)]
    with pytest.raises(ValueError):
        ms_to_tick(value, tempos, 480)
    with pytest.raises(ValueError):
        tick_to_ms(value, tempos, 480)


@pytest.mark.parametrize("ppq", [0, -480, 1.5, True])
def test_invalid_ppq_is_rejected(ppq):
    with pytest.raises(ValueError):
        ms_to_tick(0, [Tempo(0, 120.0)], ppq)


def test_tempos_from_score():
    score = {"tempos": [{"time_ms": 0, "bpm": 120}, {"time_ms": 1000, "bpm": 60.5}]}
    assert tempos_from_score(score) == [Tempo(0, 120.0), Tempo(1000, 60.5)]


def test_exact_quarter_positions_and_inverse():
    from fractions import Fraction

    from karaoke_worker.score.timing import ms_to_quarters, quarters_to_ms
    tempos = [Tempo(0, 120.0), Tempo(1000, 60.0)]
    assert ms_to_quarters(0, tempos) == 0
    assert ms_to_quarters(1000, tempos) == 2
    assert ms_to_quarters(1500, tempos) == Fraction(5, 2)
    assert ms_to_quarters(1, tempos) == Fraction(1, 500)  # no tick or grid rounding
    for ms in (0, 1, 999, 1000, 1001, 4321):
        assert quarters_to_ms(ms_to_quarters(ms, tempos), tempos) == ms
    odd = [Tempo(0, 97.531), Tempo(1333, 61.7)]
    for ms in (7, 1332, 1333, 1334, 5000):
        assert quarters_to_ms(ms_to_quarters(ms, odd), odd) == ms
    with pytest.raises(ValueError):
        quarters_to_ms(Fraction(-1), tempos)
