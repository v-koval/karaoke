import copy
import json
from pathlib import Path
import pytest
from jsonschema import Draft202012Validator
from karaoke_worker.domain import validate_score, validate_lyrics

FIXTURES = Path(__file__).parent / "fixtures"

def test_valid_score_and_lyrics():
    score = json.loads((FIXTURES / "score_valid.json").read_text(encoding="utf-8"))
    lyrics = json.loads((FIXTURES / "lyrics_valid.json").read_text(encoding="utf-8"))
    validate_score(score)
    validate_lyrics(lyrics)

def test_rejects_word_outside_its_line():
    lyrics = json.loads((FIXTURES / "lyrics_valid.json").read_text(encoding="utf-8"))
    lyrics["lines"][0]["words"][0]["end_ms"] = 2000
    with pytest.raises(ValueError, match="word outside line"):
        validate_lyrics(lyrics)

def test_rejects_note_outside_production():
    score = json.loads((FIXTURES / "score_valid.json").read_text(encoding="utf-8"))
    score["tracks"][0]["notes"][0]["start_ms"] = 5000
    with pytest.raises(ValueError, match="note outside duration"):
        validate_score(score)


def load(name):
    return json.loads((FIXTURES / name).read_text(encoding="utf-8"))

ROOT = Path(__file__).resolve().parents[2] / "contracts"

@pytest.mark.parametrize("name", ["score", "lyrics", "visualizer"])
def test_schema_is_valid_draft_2020_12(name):
    schema = json.loads((ROOT / f"{name}.schema.json").read_text(encoding="utf-8"))
    Draft202012Validator.check_schema(schema)

def test_visualizer_valid_and_invalid():
    from karaoke_worker.contracts import validate_contract
    ok = {"schema_version": 1, "theme": "dark", "background": "#000000",
          "foreground": "#FFFFFF", "show_wave": True}
    validate_contract("visualizer", ok)
    bad = dict(ok, background="red")
    with pytest.raises(ValueError, match="visualizer contract"):
        validate_contract("visualizer", bad)

@pytest.mark.parametrize("name", ["../score", "score.schema", "other", "C:/x", ""])
def test_contract_name_is_restricted(name):
    from karaoke_worker.contracts import validate_contract
    with pytest.raises(ValueError, match="unknown contract"):
        validate_contract(name, {})

def test_score_first_tempo_must_be_zero():
    score = load("score_valid.json")
    score["tempos"][0]["time_ms"] = 10
    with pytest.raises(ValueError, match="first tempo must start at zero"):
        validate_score(score)

def test_score_tempos_must_increase():
    score = load("score_valid.json")
    score["tempos"] = [{"time_ms": 0, "bpm": 120}, {"time_ms": 500, "bpm": 100}, {"time_ms": 400, "bpm": 90}]
    with pytest.raises(ValueError, match="strictly increasing"):
        validate_score(score)

def test_score_drum_channel_mismatch():
    score = load("score_valid.json")
    score["tracks"][0]["kind"] = "drums"
    with pytest.raises(ValueError, match="drums require channel 9"):
        validate_score(score)
    score = load("score_valid.json")
    score["tracks"][0]["channel"] = 9
    with pytest.raises(ValueError, match="drums require channel 9"):
        validate_score(score)

def test_score_duplicate_track_id():
    score = load("score_valid.json")
    other = copy.deepcopy(score["tracks"][0])
    other["notes"][0]["id"] = "0c1b6e7a-5a2f-4a0e-9a7b-3f6a1c2d4e5f"
    score["tracks"].append(other)
    with pytest.raises(ValueError, match="duplicate track id"):
        validate_score(score)

def test_score_duplicate_note_id():
    score = load("score_valid.json")
    score["tracks"][0]["notes"].append(copy.deepcopy(score["tracks"][0]["notes"][0]))
    with pytest.raises(ValueError, match="duplicate note id"):
        validate_score(score)

def test_lyrics_duplicate_line_id():
    lyrics = load("lyrics_valid.json")
    second = copy.deepcopy(lyrics["lines"][0])
    second["start_ms"], second["end_ms"] = 600, 900
    second["words"][0]["start_ms"], second["words"][0]["end_ms"] = 600, 900
    lyrics["lines"].append(second)
    with pytest.raises(ValueError, match="duplicate line id"):
        validate_lyrics(lyrics)

def test_lyrics_overlapping_lines():
    lyrics = load("lyrics_valid.json")
    second = copy.deepcopy(lyrics["lines"][0])
    second["id"] = "5d0f2a64-1b7e-4c1a-8f43-9a1b2c3d4e5f"
    second["start_ms"], second["end_ms"] = 400, 900
    second["words"][0]["start_ms"], second["words"][0]["end_ms"] = 400, 900
    lyrics["lines"].append(second)
    with pytest.raises(ValueError, match="overlapping lines"):
        validate_lyrics(lyrics)

def test_lyrics_overlapping_words():
    lyrics = load("lyrics_valid.json")
    lyrics["lines"][0]["words"].append({"text": "мир", "start_ms": 400, "end_ms": 500, "confidence": 0.8})
    with pytest.raises(ValueError, match="overlapping words"):
        validate_lyrics(lyrics)


@pytest.mark.parametrize("name", ["score", "lyrics", "visualizer"])
def test_schema_declares_draft_2020_12_dialect(name):
    from jsonschema.validators import validator_for
    schema = json.loads((ROOT / f"{name}.schema.json").read_text(encoding="utf-8"))
    assert validator_for(schema, default=None) is Draft202012Validator


def test_score_rejects_bad_track_and_note_uuid():
    score = load("score_valid.json")
    score["tracks"][0]["id"] = "not-a-uuid"
    with pytest.raises(ValueError, match="score contract"):
        validate_score(score)
    score = load("score_valid.json")
    score["tracks"][0]["notes"][0]["id"] = "not-a-uuid"
    with pytest.raises(ValueError, match="score contract"):
        validate_score(score)


def test_lyrics_rejects_bad_line_uuid():
    lyrics = load("lyrics_valid.json")
    lyrics["lines"][0]["id"] = "not-a-uuid"
    with pytest.raises(ValueError, match="lyrics contract"):
        validate_lyrics(lyrics)


def test_visualizer_rejects_bad_cover_asset_uuid():
    from karaoke_worker.contracts import validate_contract
    value = {"schema_version": 1, "theme": "dark", "background": "#000000",
             "foreground": "#FFFFFF", "show_wave": True, "cover_asset": "not-a-uuid"}
    with pytest.raises(ValueError, match="visualizer contract"):
        validate_contract("visualizer", value)


@pytest.mark.parametrize("bpm", [float("nan"), float("inf"), float("-inf"), 19.99, 400.01, 0])
def test_score_rejects_non_finite_or_out_of_range_bpm(bpm):
    score = load("score_valid.json")
    score["tempos"][0]["bpm"] = bpm
    with pytest.raises(ValueError):
        validate_score(score)


@pytest.mark.parametrize("bpm", [20, 400])
def test_score_accepts_bpm_bounds(bpm):
    score = load("score_valid.json")
    score["tempos"][0]["bpm"] = bpm
    validate_score(score)


@pytest.mark.parametrize("bad", [float("nan"), float("inf"), float("-inf")])
def test_lyrics_rejects_non_finite_line_confidence(bad):
    lyrics = load("lyrics_valid.json")
    lyrics["lines"][0]["confidence"] = bad
    with pytest.raises(ValueError):
        validate_lyrics(lyrics)


@pytest.mark.parametrize("bad", [float("nan"), float("inf"), float("-inf")])
def test_lyrics_rejects_non_finite_word_confidence(bad):
    lyrics = load("lyrics_valid.json")
    lyrics["lines"][0]["words"][0]["confidence"] = bad
    with pytest.raises(ValueError):
        validate_lyrics(lyrics)


def test_contract_json_dumps_rejects_nan_and_keeps_unicode():
    from karaoke_worker.contracts import contract_json_dumps
    assert contract_json_dumps({"text": "Привет"}) == '{"text": "Привет"}'
    with pytest.raises(ValueError):
        contract_json_dumps({"x": float("nan")})
    with pytest.raises(ValueError):
        contract_json_dumps({"x": float("inf")})


BAD_UUIDS = ["12345678-1234-5678-1234-5678-12345678",
             "D0F43CF6-FB6C-4F17-B5FD-366084C2A502",
             "d0f43cf6-fb6c-4f17-b5fd-366084c2a502\n"]


@pytest.mark.parametrize("bad", BAD_UUIDS)
def test_score_rejects_non_canonical_uuids(bad):
    score = load("score_valid.json")
    score["tracks"][0]["id"] = bad
    with pytest.raises(ValueError):
        validate_score(score)
    score = load("score_valid.json")
    score["tracks"][0]["notes"][0]["id"] = bad
    with pytest.raises(ValueError):
        validate_score(score)


@pytest.mark.parametrize("bad", BAD_UUIDS)
def test_lyrics_rejects_non_canonical_uuids(bad):
    lyrics = load("lyrics_valid.json")
    lyrics["lines"][0]["id"] = bad
    with pytest.raises(ValueError):
        validate_lyrics(lyrics)


@pytest.mark.parametrize("bad", BAD_UUIDS)
def test_visualizer_rejects_non_canonical_cover_uuid(bad):
    from karaoke_worker.contracts import validate_contract
    value = {"schema_version": 1, "theme": "dark", "background": "#000000",
             "foreground": "#FFFFFF", "show_wave": True, "cover_asset": bad}
    with pytest.raises(ValueError):
        validate_contract("visualizer", value)


def test_visualizer_accepts_lowercase_uuid_cover():
    from karaoke_worker.contracts import validate_contract
    validate_contract("visualizer", {
        "schema_version": 1, "theme": "dark", "background": "#000000",
        "foreground": "#FFFFFF", "show_wave": True,
        "cover_asset": "d0f43cf6-fb6c-4f17-b5fd-366084c2a502"})


@pytest.mark.parametrize("field", ["background", "foreground"])
@pytest.mark.parametrize("bad", ["#000000\n", "#0000000", "#00000"])
def test_visualizer_rejects_bad_colour(field, bad):
    from karaoke_worker.contracts import validate_contract
    value = {"schema_version": 1, "theme": "dark", "background": "#000000",
             "foreground": "#FFFFFF", "show_wave": True}
    value[field] = bad
    with pytest.raises(ValueError):
        validate_contract("visualizer", value)
