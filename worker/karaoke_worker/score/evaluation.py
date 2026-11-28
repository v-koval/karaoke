"""Deterministic note metrics; octave diagnostics never become exact-pitch true positives."""

from __future__ import annotations

from collections.abc import Iterable, Mapping, Sequence
from dataclasses import dataclass
from typing import Any

ONSET_TOLERANCE_MS = 50
FAMILIES = ("Bass", "Drums", "Guitar", "Keyboard", "Other")


@dataclass(frozen=True)
class EvalNote:
    stable_id: str
    pitch: int
    start_ms: int
    duration_ms: int
    family: str

    @property
    def end_ms(self) -> int:
        return self.start_ms + self.duration_ms


def metrics(tp: int, fp: int, fn: int, octave_errors: int = 0) -> dict[str, int | float | None]:
    """Return note counts and precision, recall and F1, leaving undefined values as None."""
    precision = tp / (tp + fp) if tp + fp else None
    recall = tp / (tp + fn) if tp + fn else None
    if precision is None or recall is None:
        f1 = None
    elif precision + recall == 0:
        f1 = 0.0
    else:
        f1 = 2 * precision * recall / (precision + recall)
    return {
        "tp": tp,
        "fp": fp,
        "fn": fn,
        "octave_errors": octave_errors,
        "precision": precision,
        "recall": recall,
        "f1": f1,
    }


def _pair_key(pair: tuple[EvalNote, EvalNote]) -> tuple[int, int, int, int, int, int, int, str, str]:
    reference, predicted = pair
    return (
        abs(reference.start_ms - predicted.start_ms),
        reference.pitch,
        predicted.pitch,
        reference.start_ms,
        predicted.start_ms,
        reference.duration_ms,
        predicted.duration_ms,
        reference.stable_id,
        predicted.stable_id,
    )


def _greedy(pairs: Iterable[tuple[EvalNote, EvalNote]]) -> list[tuple[EvalNote, EvalNote]]:
    """Select sorted candidate pairs without reusing either stable note ID."""
    matches = []
    used_reference = set()
    used_predicted = set()
    for reference, predicted in sorted(pairs, key=_pair_key):
        if reference.stable_id in used_reference or predicted.stable_id in used_predicted:
            continue
        matches.append((reference, predicted))
        used_reference.add(reference.stable_id)
        used_predicted.add(predicted.stable_id)
    return matches


def _candidate_pairs(
    reference: Sequence[EvalNote],
    predicted: Sequence[EvalNote],
    *,
    octave: bool = False,
    match_offset: bool = False,
) -> list[tuple[EvalNote, EvalNote]]:
    pairs = []
    for ref in reference:
        for pred in predicted:
            if abs(ref.start_ms - pred.start_ms) > ONSET_TOLERANCE_MS:
                continue
            pitch_difference = pred.pitch - ref.pitch
            if octave:
                if pitch_difference == 0 or pitch_difference % 12 != 0:
                    continue
            elif ref.pitch != pred.pitch:
                continue
            if match_offset:
                tolerance = max(100, 0.2 * ref.duration_ms)
                if abs(ref.end_ms - pred.end_ms) > tolerance:
                    continue
            pairs.append((ref, pred))
    return pairs


def match_onset(
    reference: Sequence[EvalNote], predicted: Sequence[EvalNote]
) -> dict[str, int | float | None]:
    """Match exact pitches by onset, then diagnose octave errors among unmatched notes."""
    exact = _greedy(_candidate_pairs(reference, predicted))
    matched_reference = {ref.stable_id for ref, _ in exact}
    matched_predicted = {pred.stable_id for _, pred in exact}
    unmatched_reference = [note for note in reference if note.stable_id not in matched_reference]
    unmatched_predicted = [note for note in predicted if note.stable_id not in matched_predicted]
    octave = _greedy(_candidate_pairs(unmatched_reference, unmatched_predicted, octave=True))
    return metrics(
        len(exact),
        len(predicted) - len(exact),
        len(reference) - len(exact),
        octave_errors=len(octave),
    )


def match_onset_offset(
    reference: Sequence[EvalNote], predicted: Sequence[EvalNote]
) -> dict[str, int | float | None]:
    """Match exact pitches by onset and an offset tolerance based on reference duration."""
    exact = _greedy(_candidate_pairs(reference, predicted, match_offset=True))
    return metrics(len(exact), len(predicted) - len(exact), len(reference) - len(exact))


def family_for_track(track: Mapping[str, Any]) -> str:
    """Map a score track to its fixed evaluation family."""
    if track["channel"] == 9:
        return "Drums"
    program = track["program"]
    if 32 <= program <= 39:
        return "Bass"
    if 24 <= program <= 31:
        return "Guitar"
    if 0 <= program <= 7:
        return "Keyboard"
    return "Other"


def notes_from_score(score: Mapping[str, Any]) -> list[EvalNote]:
    """Extract stable evaluation notes from every unmuted score track."""
    notes = []
    for track in score["tracks"]:
        if track["muted"]:
            continue
        family = family_for_track(track)
        for note in track["notes"]:
            notes.append(
                EvalNote(
                    f"{track['id']}:{note['id']}",
                    note["pitch"],
                    note["start_ms"],
                    note["duration_ms"],
                    family,
                )
            )
    return notes


def evaluate_scores(reference: Mapping[str, Any], predicted: Mapping[str, Any]) -> dict[str, Any]:
    """Evaluate global and fixed-family onset and onset-plus-offset note metrics."""
    reference_notes = notes_from_score(reference)
    predicted_notes = notes_from_score(predicted)

    def evaluate(reference_subset: Sequence[EvalNote], predicted_subset: Sequence[EvalNote]) -> dict[str, Any]:
        return {
            "onset": match_onset(reference_subset, predicted_subset),
            "onset_offset": match_onset_offset(reference_subset, predicted_subset),
        }

    families = {}
    for family in FAMILIES:
        families[family] = evaluate(
            [note for note in reference_notes if note.family == family],
            [note for note in predicted_notes if note.family == family],
        )
    return {"global": evaluate(reference_notes, predicted_notes), "families": families}
