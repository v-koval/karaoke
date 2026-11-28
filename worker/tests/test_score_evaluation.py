import pytest

from karaoke_worker.score import evaluation


def n(identifier, pitch, start, duration=100, family="Bass"):
    return evaluation.EvalNote(identifier, pitch, start, duration, family)


def test_onset_50ms_boundary_is_inclusive_and_one_to_one():
    reference = [n("r1", 40, 1000)]
    predicted = [n("p1", 40, 1050), n("p2", 40, 1000)]

    result = evaluation.match_onset(reference, predicted)

    assert (result["tp"], result["fp"], result["fn"], result["octave_errors"]) == (1, 1, 0, 0)
    assert result["f1"] == pytest.approx(2 / 3)


def test_octave_errors_are_not_true_positives():
    result = evaluation.match_onset([n("r1", 40, 1000)], [n("p1", 52, 1020)])

    assert (result["tp"], result["fp"], result["fn"], result["octave_errors"]) == (0, 1, 1, 1)
    assert result["f1"] == 0.0


def test_exact_matches_are_removed_before_octave_diagnostics():
    reference = [n("r1", 40, 1000), n("r2", 40, 2000)]
    predicted = [n("p1", 40, 1000), n("p2", 52, 2000)]

    result = evaluation.match_onset(reference, predicted)

    assert (result["tp"], result["fp"], result["fn"], result["octave_errors"]) == (1, 1, 1, 1)


def test_onset_offset_uses_reference_duration_tolerance():
    reference = [n("r1", 40, 1000, duration=1000)]

    accepted = evaluation.match_onset_offset(reference, [n("p1", 40, 1050, duration=800)])
    rejected = evaluation.match_onset_offset(reference, [n("p2", 40, 1050, duration=700)])
    inclusive_boundary = evaluation.match_onset_offset(
        reference, [n("p3", 40, 1000, duration=800)]
    )
    wrong_pitch = evaluation.match_onset_offset(reference, [n("p4", 41, 1000, duration=1000)])
    outside_onset = evaluation.match_onset_offset(
        reference, [n("p5", 40, 1051, duration=949)]
    )

    assert (accepted["tp"], accepted["fp"], accepted["fn"]) == (1, 0, 0)
    assert (rejected["tp"], rejected["fp"], rejected["fn"]) == (0, 1, 1)
    assert (inclusive_boundary["tp"], inclusive_boundary["fp"], inclusive_boundary["fn"]) == (1, 0, 0)
    assert (wrong_pitch["tp"], wrong_pitch["fp"], wrong_pitch["fn"]) == (0, 1, 1)
    assert (outside_onset["tp"], outside_onset["fp"], outside_onset["fn"]) == (0, 1, 1)


def test_duplicate_candidates_cannot_inflate_recall():
    reference = [n("r1", 40, 1000)]
    predicted = [n(f"p{i}", 40, 1000 + i) for i in range(5)]

    result = evaluation.match_onset(reference, predicted)

    assert (result["tp"], result["fp"], result["fn"]) == (1, 4, 0)


def test_metrics_leave_undefined_values_none():
    assert evaluation.metrics(0, 0, 0) == {
        "tp": 0,
        "fp": 0,
        "fn": 0,
        "octave_errors": 0,
        "precision": None,
        "recall": None,
        "f1": None,
    }
    candidate_only = evaluation.metrics(0, 1, 0)
    assert candidate_only["precision"] == 0.0
    assert candidate_only["recall"] is None
    assert candidate_only["f1"] is None
    reference_only = evaluation.metrics(0, 0, 1)
    assert reference_only["precision"] is None
    assert reference_only["recall"] == 0.0
    assert reference_only["f1"] is None


@pytest.mark.parametrize(
    ("channel", "program", "expected"),
    [
        (9, 33, "Drums"),
        (0, 32, "Bass"),
        (0, 39, "Bass"),
        (0, 24, "Guitar"),
        (0, 31, "Guitar"),
        (0, 0, "Keyboard"),
        (0, 7, "Keyboard"),
        (0, 48, "Other"),
    ],
)
def test_family_for_track(channel, program, expected):
    assert evaluation.family_for_track({"channel": channel, "program": program}) == expected


def score(track_id, *, channel=0, program=33, muted=False, notes=()):
    return {
        "tracks": [
            {
                "id": track_id,
                "channel": channel,
                "program": program,
                "muted": muted,
                "notes": [
                    {
                        "id": identifier,
                        "pitch": pitch,
                        "start_ms": start,
                        "duration_ms": duration,
                    }
                    for identifier, pitch, start, duration in notes
                ],
            }
        ]
    }


def test_notes_from_score_skips_muted_tracks_and_preserves_note_identity():
    audible = score("bass", notes=[("note-1", 40, 1000, 200)])
    audible["tracks"].append(
        score("muted", program=48, muted=True, notes=[("note-2", 60, 0, 100)])["tracks"][0]
    )

    assert evaluation.notes_from_score(audible) == [
        evaluation.EvalNote("bass:note-1", 40, 1000, 200, "Bass")
    ]


def test_evaluate_scores_reports_global_and_all_family_metrics():
    reference = score("reference", notes=[("bass", 40, 1000, 100)])
    predicted = score("predicted", notes=[("bass", 40, 1000, 100)])
    predicted["tracks"].append(
        score("candidate-drums", channel=9, program=0, notes=[("drum", 36, 500, 80)])[
            "tracks"
        ][0]
    )

    result = evaluation.evaluate_scores(reference, predicted)

    assert list(result) == ["global", "families"]
    assert list(result["global"]) == ["onset", "onset_offset"]
    assert list(result["families"]) == ["Bass", "Drums", "Guitar", "Keyboard", "Other"]
    assert result["global"]["onset"]["tp"] == 1
    assert result["global"]["onset"]["fp"] == 1
    assert result["families"]["Bass"]["onset"]["tp"] == 1
    assert result["families"]["Drums"]["onset"]["fp"] == 1
    assert result["families"]["Drums"]["onset"]["recall"] is None
    assert result["families"]["Guitar"]["onset_offset"]["f1"] is None
