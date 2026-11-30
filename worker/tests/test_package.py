import copy
import io
import json

import mido
import pytest

from karaoke_worker import package
from karaoke_worker.adapters.base import StageError
from karaoke_worker.domain import validate_score
from karaoke_worker.score.midi import score_to_midi_bytes
from tests.score_fixtures import note, sample_score, track


def three_tempo_score():
    s = sample_score()
    s["duration_ms"] = 10_000
    s["tempos"] = [{"time_ms": 0, "bpm": 120.0}, {"time_ms": 2000, "bpm": 60.0}, {"time_ms": 6000, "bpm": 90.0}]
    s["tracks"][0]["notes"].append(note("b9", 50, 5500, 1500, 90))
    return s


def notes_by_id(score):
    return {n["id"]: n for t in score["tracks"] for n in t["notes"]}


def test_clip_keeps_intersecting_notes_shifted_to_zero_and_leaves_saved_score_unchanged():
    score = three_tempo_score()
    saved = copy.deepcopy(score)
    clipped = package.clip_score(score, 2500, 6500)
    assert score == saved
    validate_score(clipped)
    assert clipped["duration_ms"] == 4000
    got = notes_by_id(clipped)
    # b3 2000..3000 -> 0..500; k4 2500..3000 -> 0..500; b9 5500..7000 -> 3000..4000
    assert (got[note("b3", 0, 0, 0)["id"]]["start_ms"], got[note("b3", 0, 0, 0)["id"]]["duration_ms"]) == (0, 500)
    assert (got[note("k4", 0, 0, 0)["id"]]["start_ms"], got[note("k4", 0, 0, 0)["id"]]["duration_ms"]) == (0, 500)
    assert (got[note("b9", 0, 0, 0)["id"]]["start_ms"], got[note("b9", 0, 0, 0)["id"]]["duration_ms"]) == (3000, 1000)
    # notes entirely before the range are dropped
    assert note("b1", 0, 0, 0)["id"] not in got and note("d1", 0, 0, 0)["id"] not in got


def test_clip_rebases_tempo_map_with_tempo_active_at_start_and_later_changes():
    score = three_tempo_score()
    assert package.clip_score(score, 3000, 8000)["tempos"] == [{"time_ms": 0, "bpm": 60.0}, {"time_ms": 3000, "bpm": 90.0}]
    assert package.clip_score(score, 2000, 4000)["tempos"] == [{"time_ms": 0, "bpm": 60.0}]
    assert package.clip_score(score, 0, 1000)["tempos"] == [{"time_ms": 0, "bpm": 120.0}]
    assert package.clip_score(score, 1000, 7000)["tempos"] == [
        {"time_ms": 0, "bpm": 120.0}, {"time_ms": 1000, "bpm": 60.0}, {"time_ms": 5000, "bpm": 90.0}]


def test_clipped_midi_places_events_with_rebased_tempo():
    score = three_tempo_score()
    clipped = package.clip_score(score, 3000, 8000)
    mid = mido.MidiFile(file=io.BytesIO(score_to_midi_bytes(clipped)))
    tempo_events = [(m.time, m.tempo) for m in mid.tracks[0] if m.type == "set_tempo"]
    # 60 bpm for the first 3000 ms = 3 beats = 1440 ticks, then 90 bpm.
    assert tempo_events[0] == (0, 1_000_000)
    ticks = 0
    changes = []
    for m in mid.tracks[0]:
        ticks += m.time
        if m.type == "set_tempo":
            changes.append((ticks, m.tempo))
    assert changes == [(0, 1_000_000), (1440, 666_667)]
    bass = mid.tracks[1]
    ticks, first_on = 0, None
    for m in bass:
        ticks += m.time
        if m.type == "note_on" and first_on is None:
            first_on = ticks
    # b9 starts 5500 -> 2500 ms after clip start, at 60 bpm = 2.5 beats = 1200 ticks
    assert first_on == 1200


@pytest.mark.parametrize("start,end", [(-1, 100), (100, 100), (200, 100), (0, 10_001)])
def test_clip_rejects_invalid_ranges(start, end):
    with pytest.raises(StageError) as err:
        package.clip_score(three_tempo_score(), start, end)
    assert err.value.code == "invalid_input"


def test_audible_note_count_ignores_muted_tracks_and_silent_tracks():
    score = sample_score()
    assert package.audible_note_count(score) == 9
    for t in score["tracks"]:
        if not t["muted"]:
            t["notes"] = []
    assert package.audible_note_count(score) == 0
    score["tracks"].append(track("Silent", [note("s1", 60, 0, 100)], channel=3, volume=0))
    assert package.audible_note_count(score) == 0


def test_timestamp_format():
    assert package.vtt_timestamp(0) == "00:00:00.000"
    assert package.vtt_timestamp(3_723_045) == "01:02:03.045"
    assert package.vtt_timestamp(36_000_000) == "10:00:00.000"


def test_lyrics_to_vtt_escapes_markup_and_uses_line_timing():
    lyrics = {"schema_version": 1, "duration_ms": 10_000, "language": "en", "lines": [
        {"id": "219f3c3b-99b0-4970-a1ed-315f1630bb6b", "text": "<b>Rock</b> & roll --> now\nnext", "start_ms": 1000,
         "end_ms": 2500, "confidence": 1, "words": []},
        {"id": "319f3c3b-99b0-4970-a1ed-315f1630bb6b", "text": "Привет", "start_ms": 3000, "end_ms": 4000,
         "confidence": 1, "words": []},
    ]}
    vtt = package.lyrics_to_vtt(lyrics)
    assert vtt.startswith("WEBVTT\n\n")
    assert "00:00:01.000 --> 00:00:02.500\n&lt;b&gt;Rock&lt;/b&gt; &amp; roll --&gt; now next\n" in vtt
    assert "00:00:03.000 --> 00:00:04.000\nПривет\n" in vtt
    assert vtt.count("-->") == 2


def test_empty_lyrics_vtt_is_header_only():
    assert package.lyrics_to_vtt({"schema_version": 1, "duration_ms": 1, "language": "ru", "lines": []}) == "WEBVTT\n"


def test_words_json_equals_revision_lyrics(tmp_path):
    lyrics = json.loads((package.Path(__file__).parent / "fixtures" / "lyrics_valid.json").read_text(encoding="utf-8"))
    path = package.write_words(lyrics, tmp_path / "words.json")
    assert json.loads(path.read_bytes().decode("utf-8")) == lyrics


def test_render_accompaniment_maps_residual_midi_value_error_to_invalid_input(tmp_path, monkeypatch):
    message = "Same-pitch overlapping notes cannot be exported unambiguously to MIDI"

    def reject(score):
        raise ValueError(message)

    monkeypatch.setattr(package, "score_to_midi_bytes", reject)
    with pytest.raises(StageError) as error:
        package.render_accompaniment(sample_score(), tmp_path / "font.sf2", tmp_path / "render", duration_ms=4000,
                                     timeout=1, cancel_event=None)

    assert (error.value.code, error.value.retryable, error.value.message) == ("invalid_input", False, message)


def test_render_accompaniment_does_not_wrap_unrelated_programming_errors(tmp_path, monkeypatch):
    def broken(score):
        raise TypeError("programming error")

    monkeypatch.setattr(package, "score_to_midi_bytes", broken)
    with pytest.raises(TypeError, match="programming error"):
        package.render_accompaniment(sample_score(), tmp_path / "font.sf2", tmp_path / "render", duration_ms=4000,
                                     timeout=1, cancel_event=None)
