import pytest

from karaoke_worker.score import evaluation


def n(identifier, pitch, start, duration=100, family="Bass"):
    return evaluation.EvalNote(identifier, pitch, start, duration, family)


def report(tp, fp, fn):
    def scope(has_counts):
        return {
            mode: evaluation.metrics(tp, fp, fn) if has_counts else evaluation.metrics(0, 0, 0)
            for mode in ("onset", "onset_offset")
        }

    return {
        "global": scope(True),
        "families": {family: scope(family == "Bass") for family in evaluation.FAMILIES},
    }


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


def test_notes_from_score_excludes_muted_vocal_reference():
    vocal = score("vocal", program=53, muted=True, notes=[("note-1", 60, 0, 100)])
    vocal["tracks"][0]["name"] = "Vocal melody (reference)"

    assert evaluation.notes_from_score(vocal) == []


def test_evaluate_scores_reports_global_and_all_family_metrics():
    reference = score("reference", notes=[("bass", 40, 1000, 100)])
    predicted = score("predicted", notes=[("bass", 40, 1000, 100)])
    predicted["tracks"].append(
        score("candidate-drums", channel=9, program=0, notes=[("drum", 36, 500, 80)])[
            "tracks"
        ][0]
    )

    result = evaluation.evaluate_scores(reference, predicted)

    assert list(result) == ["global", "families", "drum_classes"]
    assert list(result["global"]) == ["onset", "onset_offset"]
    assert list(result["families"]) == ["Bass", "Drums", "Guitar", "Keyboard", "Other"]
    assert result["global"]["onset"]["tp"] == 1
    assert result["global"]["onset"]["fp"] == 1
    assert result["families"]["Bass"]["onset"]["tp"] == 1
    assert result["families"]["Drums"]["onset"]["fp"] == 1
    assert result["families"]["Drums"]["onset"]["recall"] is None
    assert result["families"]["Guitar"]["onset_offset"]["f1"] is None


def test_aggregate_micro_and_macro_ignore_only_undefined_family_recall():
    result = evaluation.aggregate_reports([report(8, 2, 2), report(6, 4, 4)])

    micro = result["micro"]["global"]["onset"]
    assert (micro["tp"], micro["fp"], micro["fn"]) == (14, 6, 6)
    assert result["macro"]["global"]["onset"]["f1"] == pytest.approx((0.8 + 0.6) / 2)
    assert result["macro"]["families"]["Drums"]["onset"]["f1"] is None


def test_default_gate_requires_five_points_and_limits_family_regression():
    result = evaluation.automatic_default_gate([report(50, 25, 25)], [report(70, 20, 10)])

    assert result["metrics_pass"] is True
    assert result["micro_f1_delta_points"] > 5
    assert result["reasons"] == []
    assert result["manual_ab_confirmed"] is False
    assert result["licenses_confirmed"] is False
    assert result["reproducible_linux_build_confirmed"] is False
    assert result["slow_regressions_confirmed"] is False


def test_default_gate_fails_on_small_global_gain_or_family_loss():
    small_gain = evaluation.automatic_default_gate([report(50, 25, 25)], [report(52, 24, 24)])

    assert small_gain["metrics_pass"] is False
    assert small_gain["reasons"] == ["micro_onset_f1_gain_below_5_points"]

    candidate = report(70, 20, 10)
    candidate["families"]["Bass"]["onset"] = evaluation.metrics(30, 20, 50)
    family_loss = evaluation.automatic_default_gate([report(50, 25, 25)], [candidate])

    assert family_loss["metrics_pass"] is False
    assert family_loss["reasons"] == ["bass_onset_f1_loss_above_2_points"]


def test_candidate_only_family_false_positives_stay_in_report():
    predicted = score("t", channel=1, program=48, notes=[("n", 60, 0, 100)])
    predicted["tracks"][0]["notes"][0]["velocity"] = 80

    result = evaluation.evaluate_scores({"tracks": []}, predicted)

    assert result["families"]["Other"]["onset"]["fp"] == 1
    assert result["families"]["Other"]["onset"]["f1"] is None


def test_default_gate_includes_exact_five_point_gain_and_two_point_family_loss():
    baseline = report(1, 1, 1)
    candidate = report(11, 9, 9)
    candidate["families"]["Bass"]["onset"] = evaluation.metrics(12, 13, 13)

    result = evaluation.automatic_default_gate([baseline], [candidate])

    assert result["micro_f1_delta_points"] == pytest.approx(5)
    assert result["family_f1_delta_points"]["Bass"] == pytest.approx(-2)
    assert result["metrics_pass"] is True


def test_default_gate_skips_families_absent_from_baseline_references():
    result = evaluation.automatic_default_gate([report(0, 0, 0)], [report(0, 1, 0)])

    assert result["metrics_pass"] is False
    assert result["micro_f1_delta_points"] is None
    assert result["family_f1_delta_points"] == {}
    assert result["reasons"] == ["micro_onset_f1_gain_below_5_points"]


def test_default_gate_treats_new_positive_family_f1_as_coverage_improvement():
    baseline = report(50, 25, 25)
    candidate = report(70, 20, 10)
    baseline["families"]["Bass"]["onset"] = evaluation.metrics(0, 0, 1)
    candidate["families"]["Bass"]["onset"] = evaluation.metrics(1, 0, 0)

    result = evaluation.automatic_default_gate([baseline], [candidate])

    assert result["micro_f1_delta_points"] > 5
    assert result["family_f1_delta_points"]["Bass"] is None
    assert result["reasons"] == []
    assert result["metrics_pass"] is True


@pytest.mark.parametrize(
    ("baseline_family", "candidate_family"),
    [
        (evaluation.metrics(0, 0, 1), evaluation.metrics(0, 0, 1)),
        (evaluation.metrics(0, 0, 1), evaluation.metrics(0, 1, 1)),
        (evaluation.metrics(1, 1, 0), evaluation.metrics(0, 0, 1)),
    ],
    ids=["newly-covered-family-still-missing", "newly-covered-family-zero-f1", "defined-old-new-missing"],
)
def test_default_gate_family_fails_closed_without_positive_candidate_f1(
    baseline_family, candidate_family
):
    baseline = report(50, 25, 25)
    candidate = report(70, 20, 10)
    baseline["families"]["Bass"]["onset"] = baseline_family
    candidate["families"]["Bass"]["onset"] = candidate_family

    result = evaluation.automatic_default_gate([baseline], [candidate])

    assert result["micro_f1_delta_points"] > 5
    assert result["family_f1_delta_points"]["Bass"] is None
    assert result["reasons"] == ["bass_onset_f1_loss_above_2_points"]
    assert result["metrics_pass"] is False


def test_aggregate_empty_reports_has_zero_sums_and_undefined_macro_metrics():
    result = evaluation.aggregate_reports([])

    for mode in ("onset", "onset_offset"):
        micro = result["micro"]["global"][mode]
        assert (micro["tp"], micro["fp"], micro["fn"], micro["octave_errors"]) == (0, 0, 0, 0)
        assert result["macro"]["global"][mode] == {
            "precision": None,
            "recall": None,
            "f1": None,
        }
        for family in evaluation.FAMILIES:
            assert result["micro"]["families"][family][mode]["tp"] == 0
            assert result["macro"]["families"][family][mode]["f1"] is None


def _drum_score(notes):
    return {"tracks": [{"id": "d", "channel": 9, "program": 0, "muted": False,
                        "notes": [{"id": str(i), "pitch": p, "start_ms": t, "duration_ms": 80, "velocity": 90}
                                  for i, (p, t) in enumerate(notes)]}]}


def test_drum_classes_report_per_pitch_onset_metrics():
    reference = _drum_score([(36, 0), (38, 500), (42, 250)])
    predicted = _drum_score([(36, 10), (36, 500), (42, 260)])
    report = evaluation.drum_classes(reference, predicted)
    assert report["36"]["tp"] == 1 and report["38"]["fn"] == 1 and report["42"]["tp"] == 1
    assert report["36"]["fp"] == 1 and set(report) == {"36", "38", "42"}


def test_evaluate_scores_includes_drum_classes():
    reference = _drum_score([(36, 0), (42, 250)])
    result = evaluation.evaluate_scores(reference, _drum_score([(42, 250)]))
    assert result["drum_classes"]["42"]["tp"] == 1 and result["drum_classes"]["36"]["fn"] == 1
    assert result["drum_classes"]["38"]["f1"] is None


def test_aggregate_drum_classes_sums_counts_across_reports():
    first = evaluation.evaluate_scores(_drum_score([(36, 0)]), _drum_score([(36, 0), (38, 0)]))
    second = evaluation.evaluate_scores(_drum_score([(36, 0), (42, 500)]), _drum_score([]))
    total = evaluation.aggregate_drum_classes([first, second, {"global": {}}])
    assert (total["36"]["tp"], total["36"]["fn"]) == (1, 1)
    assert (total["38"]["fp"], total["42"]["fn"]) == (1, 1)
