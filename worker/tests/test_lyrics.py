import math
import uuid
from dataclasses import dataclass, field

import pytest

from karaoke_worker.adapters.base import StageError
from karaoke_worker.contracts import contract_json_dumps
from karaoke_worker.domain import validate_lyrics
from karaoke_worker.lyrics import normalize_transcription, seconds_to_ms, transcription_to_lyrics

SEED = "ab" * 32


@dataclass
class FakeInfo:
    language: str


@dataclass
class FakeWord:
    text: str
    start: float
    end: float
    probability: float


@dataclass
class FakeSegment:
    text: str
    start: float
    end: float
    words: list[FakeWord] | None = field(default_factory=list)
    avg_logprob: float = -0.2


def codes(warnings):
    return [w["code"] for w in warnings]


def test_words_become_versioned_lyrics():
    result = normalize_transcription(FakeInfo("ru"), [FakeSegment("Привет", 0.01, 0.49, [
        FakeWord("Привет", 0.01, 0.49, 0.82)
    ])], duration_ms=1000)
    assert result["schema_version"] == 1
    assert result["lines"][0]["words"][0] == {
        "text": "Привет", "start_ms": 10, "end_ms": 490, "confidence": 0.82
    }
    validate_lyrics(result)


def test_two_words_make_one_line_with_mean_confidence():
    doc, warnings = transcription_to_lyrics(FakeInfo("en"), [FakeSegment(" Hello world", 0.5, 1.2, [
        FakeWord(" Hello", 0.5, 0.8, 0.9), FakeWord(" world", 0.8, 1.2, 0.7),
    ])], duration_ms=2000, seed=SEED)
    validate_lyrics(doc)
    assert doc["language"] == "en" and doc["duration_ms"] == 2000
    line = doc["lines"][0]
    assert (line["text"], line["start_ms"], line["end_ms"]) == ("Hello world", 500, 1200)
    assert line["confidence"] == pytest.approx(0.8)
    assert [w["text"] for w in line["words"]] == ["Hello", "world"]
    assert [(w["start_ms"], w["end_ms"]) for w in line["words"]] == [(500, 800), (800, 1200)]
    assert warnings == []


def test_line_ids_are_deterministic_lowercase_uuids_per_seed_and_index():
    segs = [FakeSegment("a", 0.0, 0.5, [FakeWord("a", 0.0, 0.5, 0.9)]),
            FakeSegment("b", 0.6, 1.0, [FakeWord("b", 0.6, 1.0, 0.9)])]
    first, _ = transcription_to_lyrics(FakeInfo("en"), segs, duration_ms=1000, seed=SEED)
    again, _ = transcription_to_lyrics(FakeInfo("en"), segs, duration_ms=1000, seed=SEED)
    other, _ = transcription_to_lyrics(FakeInfo("en"), segs, duration_ms=1000, seed="cd" * 32)
    ids = [l["id"] for l in first["lines"]]
    assert ids == [l["id"] for l in again["lines"]]
    assert len(set(ids)) == 2
    assert ids != [l["id"] for l in other["lines"]]
    for i in ids:
        assert i == i.lower() and uuid.UUID(i).version == 5


def test_empty_transcription_gives_no_lines_and_warning():
    doc, warnings = transcription_to_lyrics(FakeInfo("ru"), [], duration_ms=1000, seed=SEED)
    validate_lyrics(doc)
    assert doc["lines"] == []
    assert codes(warnings) == ["lyrics_empty"]


def test_blank_segments_are_skipped():
    doc, warnings = transcription_to_lyrics(FakeInfo("ru"), [FakeSegment("   ", 0.0, 0.5, [])], duration_ms=1000, seed=SEED)
    assert doc["lines"] == [] and codes(warnings) == ["lyrics_empty"]


@pytest.mark.parametrize("language", ["de", "uk", "", None])
def test_unsupported_language_is_not_retryable(language):
    with pytest.raises(StageError) as info:
        transcription_to_lyrics(FakeInfo(language), [FakeSegment("Hallo", 0.0, 0.5, [FakeWord("Hallo", 0.0, 0.5, 0.9)])],
                                duration_ms=1000, seed=SEED)
    assert (info.value.code, info.value.retryable) == ("unsupported_language", False)


def test_unsupported_language_does_not_consume_segments():
    consumed = []

    def gen():
        consumed.append(True)
        yield FakeSegment("x", 0, 1, [])

    with pytest.raises(StageError):
        transcription_to_lyrics(FakeInfo("de"), gen(), duration_ms=1000, seed=SEED)
    assert consumed == []


def test_out_of_order_words_are_rejected_not_repaired():
    with pytest.raises(StageError) as info:
        transcription_to_lyrics(FakeInfo("en"), [FakeSegment("a b", 0.0, 1.0, [
            FakeWord("a", 0.5, 0.9, 0.9), FakeWord("b", 0.2, 0.4, 0.9)])], duration_ms=2000, seed=SEED)
    assert (info.value.code, info.value.retryable) == ("invalid_transcription", False)


def test_overlapping_lines_are_rejected():
    with pytest.raises(StageError) as info:
        transcription_to_lyrics(FakeInfo("en"), [
            FakeSegment("a", 0.0, 1.0, [FakeWord("a", 0.0, 1.0, 0.9)]),
            FakeSegment("b", 0.5, 1.5, [FakeWord("b", 0.5, 1.5, 0.9)])], duration_ms=2000, seed=SEED)
    assert info.value.code == "invalid_transcription"


@pytest.mark.parametrize("start,end", [(0.8, 0.3), (-0.1, 0.3)])
def test_inverted_or_negative_word_interval_is_rejected(start, end):
    with pytest.raises(StageError) as info:
        transcription_to_lyrics(FakeInfo("en"), [FakeSegment("a", 0.0, 1.0, [FakeWord("a", start, end, 0.9)])],
                                duration_ms=2000, seed=SEED)
    assert (info.value.code, info.value.retryable) == ("invalid_transcription", False)


def test_inverted_segment_without_words_is_rejected():
    with pytest.raises(StageError) as info:
        transcription_to_lyrics(FakeInfo("en"), [FakeSegment("a", 1.0, 0.5, [])], duration_ms=2000, seed=SEED)
    assert info.value.code == "invalid_transcription"


@pytest.mark.parametrize("bad", [math.nan, math.inf, -math.inf])
def test_nonfinite_word_timing_is_rejected(bad):
    with pytest.raises(StageError) as info:
        transcription_to_lyrics(FakeInfo("en"), [FakeSegment("a", 0.0, 1.0, [FakeWord("a", 0.0, bad, 0.9)])],
                                duration_ms=2000, seed=SEED)
    assert info.value.code == "invalid_transcription"


@pytest.mark.parametrize("bad", [math.nan, math.inf, -math.inf])
def test_nonfinite_probability_is_rejected(bad):
    with pytest.raises(StageError) as info:
        transcription_to_lyrics(FakeInfo("en"), [FakeSegment("a", 0.0, 1.0, [FakeWord("a", 0.0, 1.0, bad)])],
                                duration_ms=2000, seed=SEED)
    assert (info.value.code, info.value.retryable) == ("invalid_transcription", False)


def test_probability_is_clamped_to_unit_interval():
    doc, _ = transcription_to_lyrics(FakeInfo("en"), [FakeSegment("a b", 0.0, 1.0, [
        FakeWord("a", 0.0, 0.5, 1.0000001), FakeWord("b", 0.5, 1.0, -0.0001)])], duration_ms=2000, seed=SEED)
    validate_lyrics(doc)
    assert [w["confidence"] for w in doc["lines"][0]["words"]] == [1.0, 0.0]


def test_text_is_preserved_including_cyrillic_and_only_outer_whitespace_is_trimmed():
    text = "  Ёлки-палки, «ура»!  "
    doc, _ = transcription_to_lyrics(FakeInfo("ru"), [FakeSegment(text, 0.0, 1.0, [
        FakeWord(" Ёлки-палки,", 0.0, 0.6, 0.9), FakeWord(" «ура»!", 0.6, 1.0, 0.9)])], duration_ms=2000, seed=SEED)
    line = doc["lines"][0]
    assert line["text"] == "Ёлки-палки, «ура»!"
    assert [w["text"] for w in line["words"]] == ["Ёлки-палки,", "«ура»!"]
    assert "Ёлки" in contract_json_dumps(doc)


@pytest.mark.parametrize("seconds,ms", [(0.0005, 1), (0.0015, 2), (0.0025, 3), (0.0004, 0), (1.2345, 1235), (0.49, 490), (2.0, 2000)])
def test_seconds_round_half_up(seconds, ms):
    assert seconds_to_ms(seconds) == ms


def test_tiny_overflow_at_duration_is_clamped():
    doc, _ = transcription_to_lyrics(FakeInfo("en"), [FakeSegment("a", 0.5, 1.0004, [FakeWord("a", 0.5, 1.0104, 0.9)])],
                                     duration_ms=1000, seed=SEED)
    validate_lyrics(doc)
    assert doc["lines"][0]["end_ms"] == 1000 and doc["lines"][0]["words"][0]["end_ms"] == 1000


def test_large_overflow_past_duration_is_rejected():
    with pytest.raises(StageError) as info:
        transcription_to_lyrics(FakeInfo("en"), [FakeSegment("a", 0.5, 1.5, [FakeWord("a", 0.5, 1.5, 0.9)])],
                                duration_ms=1000, seed=SEED)
    assert info.value.code == "invalid_transcription"


@pytest.mark.parametrize("words", [None, []])
def test_missing_word_timings_estimate_one_segment_word(words):
    doc, warnings = transcription_to_lyrics(FakeInfo("ru"), [FakeSegment(" Привет мир ", 0.2, 0.9, words, avg_logprob=-0.1)],
                                            duration_ms=1000, seed=SEED)
    validate_lyrics(doc)
    line = doc["lines"][0]
    assert line["words"] == [{"text": "Привет мир", "start_ms": 200, "end_ms": 900, "confidence": line["confidence"]}]
    assert line["confidence"] == pytest.approx(math.exp(-0.1))
    assert "word_timing_estimated" in codes(warnings)


def test_estimated_word_without_finite_segment_score_has_zero_confidence():
    doc, warnings = transcription_to_lyrics(FakeInfo("ru"), [FakeSegment("Привет", 0.2, 0.9, [], avg_logprob=math.nan)],
                                            duration_ms=1000, seed=SEED)
    validate_lyrics(doc)
    assert doc["lines"][0]["confidence"] == 0.0
    assert set(codes(warnings)) == {"word_timing_estimated", "low_confidence"}


def test_zero_length_word_is_merged_into_neighbour_with_warning():
    doc, warnings = transcription_to_lyrics(FakeInfo("en"), [FakeSegment("Hi there you", 0.0, 1.0, [
        FakeWord("Hi", 0.0, 0.4, 0.9), FakeWord("there", 0.4, 0.4, 0.5), FakeWord("you", 0.4, 1.0, 0.7)])],
        duration_ms=2000, seed=SEED)
    validate_lyrics(doc)
    words = doc["lines"][0]["words"]
    assert [w["text"] for w in words] == ["Hi", "there you"]
    assert (words[1]["start_ms"], words[1]["end_ms"]) == (400, 1000)
    assert words[1]["confidence"] == pytest.approx(0.6)
    assert doc["lines"][0]["text"] == "Hi there you"
    assert "word_timing_merged" in codes(warnings)


def test_low_confidence_is_kept_with_warning():
    doc, warnings = transcription_to_lyrics(FakeInfo("en"), [FakeSegment("mumble", 0.0, 1.0, [FakeWord("mumble", 0.0, 1.0, 0.2)])],
                                            duration_ms=2000, seed=SEED)
    validate_lyrics(doc)
    assert doc["lines"][0]["text"] == "mumble" and doc["lines"][0]["confidence"] == 0.2
    assert codes(warnings) == ["low_confidence"]


def test_warnings_are_snake_case_code_and_message():
    _, warnings = transcription_to_lyrics(FakeInfo("ru"), [], duration_ms=1000, seed=SEED)
    for w in warnings:
        assert set(w) == {"code", "message"} and w["message"]


@pytest.mark.parametrize("duration", [0, -1, 1.5, True, None])
def test_invalid_duration_is_rejected(duration):
    with pytest.raises(StageError) as info:
        transcription_to_lyrics(FakeInfo("en"), [], duration_ms=duration, seed=SEED)
    assert info.value.code == "invalid_input"


@pytest.mark.parametrize("language", ["ru", "en"])
def test_explicit_language_is_used_for_the_document(language):
    doc, _ = transcription_to_lyrics(FakeInfo(language), [FakeSegment("a", 0.0, 0.5, [FakeWord("a", 0.0, 0.5, 0.9)])],
                                     duration_ms=1000, seed=SEED, language=language)
    validate_lyrics(doc)
    assert doc["language"] == language


def test_explicit_language_must_match_what_whisper_reports():
    with pytest.raises(StageError) as info:
        transcription_to_lyrics(FakeInfo("en"), [], duration_ms=1000, seed=SEED, language="ru")
    assert (info.value.code, info.value.retryable) == ("invalid_transcription", False)


@pytest.mark.parametrize("language", ["de", "RU", "", 5])
def test_explicit_language_outside_ru_en_is_rejected(language):
    with pytest.raises(StageError) as info:
        transcription_to_lyrics(FakeInfo("ru"), [], duration_ms=1000, seed=SEED, language=language)
    assert info.value.code in ("unsupported_language", "invalid_parameter") and info.value.retryable is False
