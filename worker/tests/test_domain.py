import copy
import json
from pathlib import Path
import pytest
from jsonschema import Draft202012Validator
from karaoke_worker.domain import validate_score, validate_lyrics
from tests.score_fixtures import note, track

FIXTURES = Path(__file__).parent / "fixtures"

def test_valid_score_and_lyrics():
    score = json.loads((FIXTURES / "score_valid.json").read_text(encoding="utf-8"))
    lyrics = json.loads((FIXTURES / "lyrics_valid.json").read_text(encoding="utf-8"))
    validate_score(score)
    validate_lyrics(lyrics)


def test_midi_invariants_allow_touching_different_pitch_and_muted_tracks():
    score = json.loads((FIXTURES / "score_valid.json").read_text(encoding="utf-8"))
    score["tempos"] = [{"time_ms": 0, "bpm": 20.7}]
    score["tracks"] = [
        track("Controls", [
            note("touch-a", 60, 0, 500),
            note("touch-b", 60, 500, 500),
            note("different-pitch", 61, 0, 500),
        ], channel=0),
        track("Muted duplicate", [
            note("muted-a", 62, 624, 1),
            note("muted-b", 62, 625, 1),
        ], channel=0, muted=True),
    ]

    validate_score(score)


def test_integral_valued_json_numbers_validate_and_export_without_mutation():
    from karaoke_worker.score.midi import score_to_midi_bytes

    score = json.loads(INTEGRAL_SCORE_JSON)
    before = copy.deepcopy(score)
    validate_score(score)
    assert score_to_midi_bytes(score)
    assert score == before
    assert isinstance(score["schema_version"], float) and isinstance(score["ppq"], float)
    assert isinstance(score["duration_ms"], float)
    assert isinstance(score["tempos"][0]["time_ms"], float)
    track = score["tracks"][0]
    assert all(isinstance(track[field], float) for field in ("channel", "program", "volume", "pan"))
    assert all(isinstance(note[field], float) for note in track["notes"]
               for field in ("pitch", "start_ms", "duration_ms", "velocity"))


def test_integral_valued_json_numbers_keep_exact_tick_collision_parity():
    from karaoke_worker.contracts import ContractError

    with pytest.raises(ContractError) as error:
        validate_score(json.loads(INTEGRAL_COLLISION_JSON))
    assert error.value.path == "$.tracks[0].notes[1].start_ms"
    assert error.value.message == "Same-pitch overlapping notes cannot be exported unambiguously to MIDI"


@pytest.mark.parametrize("old,new,path", [
    ('"time_ms":0.0', '"time_ms":0.5', "$.tempos[0].time_ms"),
    ('"start_ms":0.0', '"start_ms":1.5', "$.tracks[0].notes[0].start_ms"),
    ('"duration_ms":1.0', '"duration_ms":1.5', "$.tracks[0].notes[0].duration_ms"),
    ('"duration_ms":4000.0', '"duration_ms":4000.5', "$.duration_ms"),
    ('"start_ms":0.0', '"start_ms":true', "$.tracks[0].notes[0].start_ms"),
    ('"channel":1.0', '"channel":1.5', "$.tracks[0].channel"),
    ('"program":33.0', '"program":true', "$.tracks[0].program"),
    ('"volume":100.0', '"volume":100.5', "$.tracks[0].volume"),
    ('"pan":64.0', '"pan":true', "$.tracks[0].pan"),
    ('"pitch":48.0', '"pitch":48.5', "$.tracks[0].notes[0].pitch"),
    ('"velocity":90.0', '"velocity":true', "$.tracks[0].notes[0].velocity"),
])
def test_nonintegral_json_numbers_keep_canonical_field_errors(old, new, path):
    from karaoke_worker.contracts import ContractError

    with pytest.raises(ContractError) as error:
        validate_score(json.loads(INTEGRAL_SCORE_JSON.replace(old, new, 1)))
    assert error.value.path == path


@pytest.mark.parametrize("field", ["start_ms", "pitch", "velocity"])
@pytest.mark.parametrize("bad", [float("nan"), float("inf"), float("-inf")])
def test_nonfinite_note_positions_keep_canonical_field_errors(field, bad):
    from karaoke_worker.contracts import ContractError

    score = json.loads(INTEGRAL_SCORE_JSON)
    score["tracks"][0]["notes"][0][field] = bad
    with pytest.raises(ContractError) as error:
        validate_score(score)
    assert error.value.path == f"$.tracks[0].notes[0].{field}"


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

INTEGRAL_SCORE_JSON = """{"schema_version":1.0,"duration_ms":4000.0,"ppq":480.0,"tempos":[{"time_ms":0.0,"bpm":120.0}],
"tracks":[{"id":"d0f43cf6-fb6c-4f17-b5fd-366084c2a502","name":"Bass","kind":"pitched","channel":1.0,"program":33.0,
"volume":100.0,"pan":64.0,"muted":false,"notes":[
{"id":"8b2c7048-23ef-45aa-9767-efabf17fbf55","pitch":48.0,"start_ms":0.0,"duration_ms":1.0,"velocity":90.0},
{"id":"1b8f7c3e-2f4a-4d61-9a7e-4c2d8b1f6e93","pitch":48.0,"start_ms":1.0,"duration_ms":1.0,"velocity":90.0}]}]}"""
INTEGRAL_COLLISION_JSON = INTEGRAL_SCORE_JSON.replace('"bpm":120.0', '"bpm":20.7').replace(
    '"start_ms":0.0', '"start_ms":624.0').replace('"start_ms":1.0', '"start_ms":625.0')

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


# ---- canonical field paths (shared with internal/contracts in Go) ----

CROSS = json.loads((ROOT / "testdata" / "validation_errors.json").read_text(encoding="utf-8"))


def _apply(doc, pointer, value, delete=False):
    parts = pointer.lstrip("/").split("/")
    node = doc
    for part in parts[:-1]:
        node = node[int(part)] if isinstance(node, list) else node[part]
    last = parts[-1]
    if isinstance(node, list):
        index = int(last)
        if index == len(node):
            node.append(value)
        else:
            node[index] = value
    elif delete:
        del node[last]
    else:
        node[last] = value


def _validate(contract, doc):
    from karaoke_worker.domain import validate_visualizer
    {"score": validate_score, "lyrics": validate_lyrics, "visualizer": validate_visualizer}[contract](doc)


@pytest.mark.parametrize("case", CROSS["cases"], ids=[c["name"] for c in CROSS["cases"]])
def test_cross_language_field_paths(case):
    from karaoke_worker.contracts import ContractError
    doc = copy.deepcopy(CROSS["bases"][case["contract"]])
    for pointer, value in case.get("set", []):
        _apply(doc, pointer, copy.deepcopy(value))
    for pointer in case.get("delete", []):
        _apply(doc, pointer, None, delete=True)
    with pytest.raises(ContractError) as info:
        _validate(case["contract"], doc)
    err = info.value
    assert err.contract == case["contract"]
    assert err.path == case["path"]
    if "message" in case:
        assert err.message == case["message"]
    assert str(err) == f"{case['contract']} contract at {case['path']}: {err.message}"


@pytest.mark.parametrize("contract", ["score", "lyrics", "visualizer"])
def test_cross_language_bases_are_valid(contract):
    _validate(contract, copy.deepcopy(CROSS["bases"][contract]))


def test_contract_error_is_a_value_error_with_dollar_root():
    from karaoke_worker.contracts import ContractError, validate_contract
    with pytest.raises(ValueError) as info:
        validate_contract("visualizer", {})
    assert isinstance(info.value, ContractError)
    assert info.value.path == "$"
    assert str(info.value).startswith("visualizer contract at $: ")


def test_semantic_error_paths_keep_existing_phrases():
    lyrics = load("lyrics_valid.json")
    lyrics["lines"][0]["words"][0]["end_ms"] = 2000
    with pytest.raises(ValueError, match=r"lyrics contract at \$\.lines\[0\]\.words\[0\]\.end_ms: word outside line"):
        validate_lyrics(lyrics)
    score = load("score_valid.json")
    score["tracks"][0]["notes"][0]["start_ms"] = 5000
    with pytest.raises(ValueError, match=r"score contract at \$\.tracks\[0\]\.notes\[0\]\.start_ms: note outside duration"):
        validate_score(score)


def test_non_finite_bpm_reports_its_path():
    from karaoke_worker.contracts import ContractError
    score = load("score_valid.json")
    score["tempos"][0]["bpm"] = float("nan")
    with pytest.raises(ContractError) as info:
        validate_score(score)
    assert info.value.path == "$.tempos[0].bpm"


def test_schema_errors_sort_array_indexes_numerically():
    from karaoke_worker.contracts import ContractError
    score = load("score_valid.json")
    note = score["tracks"][0]["notes"][0]
    notes = []
    for i in range(11):
        n = dict(note, id=f"00000000-0000-4000-8000-0000000000{10 + i}", start_ms=0, duration_ms=1, velocity=1)
        if i in (2, 10):
            n["pitch"] = 200
        notes.append(n)
    score["tracks"][0]["notes"] = notes
    with pytest.raises(ContractError) as info:
        validate_score(score)
    assert info.value.path == "$.tracks[0].notes[2].pitch"


def test_cross_language_fixture_size():
    # Keep in step with internal/contracts/validate_test.go.
    assert len(CROSS["cases"]) == 34


def test_contracts_dir_env_overrides_repository_layout(tmp_path, monkeypatch):
    """Installed workers (the container) read schemas from KARAOKE_CONTRACTS_DIR."""
    from karaoke_worker import contracts

    (tmp_path / "lyrics.schema.json").write_text(
        json.dumps({"$schema": "https://json-schema.org/draft/2020-12/schema", "type": "object", "required": ["only_here"]}),
        encoding="utf-8")
    monkeypatch.setenv("KARAOKE_CONTRACTS_DIR", str(tmp_path))
    contracts.validator.cache_clear()
    try:
        assert contracts.contracts_root() == tmp_path
        with pytest.raises(contracts.ContractError):
            contracts.validate_contract("lyrics", {"schema_version": 1})
        contracts.validate_contract("lyrics", {"only_here": True})
    finally:
        monkeypatch.delenv("KARAOKE_CONTRACTS_DIR")
        contracts.validator.cache_clear()
    assert contracts.contracts_root() == ROOT


def test_missing_contracts_dir_fails_clearly(tmp_path, monkeypatch):
    from karaoke_worker import contracts

    monkeypatch.setenv("KARAOKE_CONTRACTS_DIR", str(tmp_path / "absent"))
    contracts.validator.cache_clear()
    try:
        with pytest.raises(FileNotFoundError, match="KARAOKE_CONTRACTS_DIR"):
            contracts.validator("score")
    finally:
        monkeypatch.delenv("KARAOKE_CONTRACTS_DIR")
        contracts.validator.cache_clear()


def test_worker_number_literals_stay_within_the_api_exponent_bound():
    """Parity with the Go API (contracts.MaxNumberExponent = 400): every float
    the worker can write through contract_json_dumps has an explicit exponent
    within ±400, so the API never rejects worker output as out of range, while
    it does reject zero-mantissa literals such as 0e9999999."""
    import re
    from karaoke_worker.contracts import contract_json_dumps

    extremes = [5e-324, 2.2250738585072014e-308, 1.7976931348623157e308, -0.0, 0.0, 1e-300, 1e300, 123456.789]
    text = contract_json_dumps({"values": extremes})
    exponents = [int(e) for e in re.findall(r"[eE]([+-]?\d+)", text)]
    assert exponents and all(-400 <= e <= 400 for e in exponents), exponents
    with pytest.raises(ValueError):
        contract_json_dumps({"x": float("inf")})


@pytest.mark.parametrize("style", ["image", "overlay"])
def test_visualizer_accepts_cover_style(style):
    from karaoke_worker.domain import validate_visualizer
    validate_visualizer({"schema_version": 1, "theme": "dark", "background": "#000000",
                         "foreground": "#FFFFFF", "show_wave": True, "cover_style": style})


@pytest.mark.parametrize("bad", ["blur", "", "Overlay", 1, None])
def test_visualizer_rejects_unknown_cover_style(bad):
    from karaoke_worker.domain import validate_visualizer
    with pytest.raises(ValueError, match=r"visualizer contract at \$\.cover_style"):
        validate_visualizer({"schema_version": 1, "theme": "dark", "background": "#000000",
                             "foreground": "#FFFFFF", "show_wave": True, "cover_style": bad})
