import json
import uuid

import pytest

from karaoke_worker.domain import validate_score
from karaoke_worker.score import builder
from karaoke_worker.score.midi import midi_bytes_to_score

SEED = "ab" * 32


def n(pitch, start, dur, vel=80):
    return {"pitch": pitch, "start_ms": start, "duration_ms": dur, "velocity": vel}


def drafts(other_program=0, **notes):
    return {
        "bass": notes.get("bass", [n(40, 0, 500), n(43, 500, 500)]),
        "other": notes.get("other", [n(60, 0, 1000, 70)]),
        "vocals": notes.get("vocals", [n(72, 100, 400, 90)]),
        "drums": notes.get("drums", [n(36, 0, 80, 127), n(36, 500, 80, 60)]),
    }


def build(**kw):
    args = dict(seed=SEED, duration_ms=2000, tempo_bpm=123.457, stem_notes=drafts(), other_program=0)
    args.update(kw)
    return builder.build_score(**args)


def test_builds_valid_score_v1_with_fixed_track_layout():
    score, warnings = build()
    validate_score(score)
    assert (score["schema_version"], score["duration_ms"], score["ppq"]) == (1, 2000, 480)
    assert score["tempos"] == [{"time_ms": 0, "bpm": 123.457}]
    tracks = {t["name"]: t for t in score["tracks"]}
    assert [t["name"] for t in score["tracks"]] == ["Bass", "Other", "Drums", "Vocal melody (reference)"]
    bass, other, drums, vocals = (tracks[k] for k in ("Bass", "Other", "Drums", "Vocal melody (reference)"))
    assert (bass["kind"], bass["program"], bass["muted"]) == ("pitched", 33, False)
    assert (other["program"], other["muted"]) == (0, False)
    assert (drums["kind"], drums["channel"], drums["muted"]) == ("drums", 9, False)
    assert vocals["muted"] is True and vocals["kind"] == "pitched" and vocals["notes"][0]["pitch"] == 72
    assert len({t["channel"] for t in score["tracks"]}) == 4
    assert warnings == []


def test_other_program_is_configurable():
    score, _ = build(other_program=48)
    assert score["tracks"][1]["program"] == 48


def test_ids_are_deterministic_uuid5_of_seed_and_stable_index():
    a, _ = build()
    b, _ = build()
    assert a == b
    c, _ = build(seed="cd" * 32)
    ids = lambda s: [t["id"] for t in s["tracks"]] + [x["id"] for t in s["tracks"] for x in t["notes"]]
    assert set(ids(a)).isdisjoint(ids(c))
    for i in ids(a):
        assert uuid.UUID(i).version == 5 and i == i.lower()
    assert a["tracks"][0]["id"] == builder.track_id(SEED, "bass")
    assert a["tracks"][0]["notes"][1]["id"] == builder.note_id(SEED, "bass", 1)


def test_notes_are_sorted_before_ids_are_assigned():
    shuffled, _ = build(stem_notes=drafts(bass=[n(43, 500, 500), n(40, 0, 500)]))
    ordered, _ = build()
    assert shuffled == ordered


def test_empty_stems_keep_valid_empty_tracks_with_warning():
    score, warnings = build(stem_notes=drafts(bass=[], drums=[], other=[], vocals=[]))
    validate_score(score)
    assert len(score["tracks"]) == 4 and all(t["notes"] == [] for t in score["tracks"])
    assert [w["code"] for w in warnings] == ["notes_empty"] * 4


def test_invalid_input_is_rejected_by_domain_validation():
    with pytest.raises(ValueError):
        build(stem_notes=drafts(bass=[n(40, 1900, 500)]))
    with pytest.raises(ValueError):
        build(tempo_bpm=500.0)
    with pytest.raises(ValueError):
        build(other_program=128)


def test_write_exports_creates_json_midi_and_musicxml(tmp_path):
    score, _ = build()
    paths = builder.write_exports(score, tmp_path)
    assert {k: p.name for k, p in paths.items()} == {"score": "score.json", "midi": "score.mid", "musicxml": "score.musicxml"}
    raw = paths["score"].read_bytes()
    assert json.loads(raw.decode("utf-8")) == score
    back = midi_bytes_to_score(paths["midi"].read_bytes(), duration_ms=2000)
    assert sum(len(t["notes"]) for t in back["tracks"]) == 2 + 1 + 2  # muted vocals not in MIDI
    assert paths["musicxml"].read_bytes().startswith(b"<?xml")
    again = builder.write_exports(score, tmp_path / "again")
    assert all(paths[k].read_bytes() == again[k].read_bytes() for k in paths)


def test_json_export_rejects_nan(tmp_path):
    score, _ = build()
    score["tempos"][0]["bpm"] = float("nan")
    with pytest.raises(ValueError):
        builder.write_exports(score, tmp_path)


ENSEMBLE_TEMPOS = [{"time_ms": 0, "bpm": 120.0}, {"time_ms": 1000, "bpm": 150.0}]


def ensemble(**kw):
    args = dict(seed=SEED, duration_ms=2000, tempo_bpm=120.0, layout="ensemble", tempos=ENSEMBLE_TEMPOS,
                stem_notes={"guitar": [n(64, 0, 500)], "other": [n(60, 1000, 500)]})
    args.update(kw)
    return builder.build_score(**args)


def test_ensemble_layout_tracks_channels_and_programs():
    score, _ = ensemble()
    got = [(t["name"], t["channel"], t["program"], t["muted"]) for t in score["tracks"]]
    assert got == [("Bass", 0, 33, False), ("Guitar", 1, 27, False), ("Piano", 3, 0, False), ("Other", 4, 48, False),
                   ("Drums", 9, 0, False), ("Vocal melody (reference)", 2, 53, True)]
    assert score["tempos"] == [{"time_ms": 0, "bpm": 120.0}, {"time_ms": 1000, "bpm": 150.0}]


def test_classic_layout_is_unchanged():
    score, _ = builder.build_score(seed=SEED, duration_ms=2000, tempo_bpm=120.0, stem_notes={})
    assert [t["name"] for t in score["tracks"]] == ["Bass", "Other", "Drums", "Vocal melody (reference)"]
    assert score["tempos"] == [{"time_ms": 0, "bpm": 120.0}]


def test_ensemble_score_validates_and_empty_tracks_warn():
    score, warnings = ensemble()
    validate_score(score)
    assert {w["message"] for w in warnings} >= {"No notes were detected for the Piano track"}


def test_unknown_layout_is_rejected():
    with pytest.raises(ValueError):
        builder.build_score(seed=SEED, duration_ms=2000, tempo_bpm=120.0, stem_notes={}, layout="quartet")


def test_tempos_are_copied():
    tempos = [dict(t) for t in ENSEMBLE_TEMPOS]
    score, _ = ensemble(tempos=tempos)
    tempos[1]["bpm"] = 999.0
    tempos.append({"time_ms": 1500, "bpm": 90.0})
    assert score["tempos"] == ENSEMBLE_TEMPOS


def test_ensemble_exports_keep_tempo_change_channel_and_program(tmp_path):
    import mido
    from music21 import converter, tempo as m21tempo

    score, _ = ensemble()
    paths = builder.write_exports(score, tmp_path)
    mid = mido.MidiFile(file=__import__("io").BytesIO(paths["midi"].read_bytes()))
    tempos = [m.tempo for t in mid.tracks for m in t if m.type == "set_tempo"]
    assert tempos == [500000, 400000]
    msgs = [m for t in mid.tracks for m in t]
    assert any(m.type == "program_change" and m.channel == 4 and m.program == 48 for m in msgs)
    assert any(m.type == "note_on" and m.channel == 4 for m in msgs)
    assert not any(getattr(m, "channel", None) == 2 and m.type == "note_on" for m in msgs)
    parsed = converter.parse(paths["musicxml"].read_bytes(), format="musicxml")
    assert sorted({m.number for m in parsed.recurse().getElementsByClass(m21tempo.MetronomeMark)}) == [120, 150]
