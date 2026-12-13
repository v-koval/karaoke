#!/usr/bin/env python3
"""Reproduce local synthetic and private-song score model evaluations.

All generated media, stems, model output, exports and reports stay below the
repository's ignored ``.data/score-evaluation`` directory. Private songs are
identified only by ordinal IDs in reports; their names and paths are never
included. This module uses the production adapters and score builders directly
and does not call the API, packaging or production render pipeline.
"""

from __future__ import annotations

import argparse
import hashlib
import json
import shutil
import stat
import time
from datetime import datetime, timezone
from pathlib import Path
from typing import Any, Mapping, Sequence

from karaoke_worker.adapters import basic_pitch, demucs, ffmpeg, mr_mt3, rhythm
from karaoke_worker.contracts import contract_json_dumps
from karaoke_worker import pipeline
from karaoke_worker.pipeline import Settings
from karaoke_worker.score import builder, evaluation, evaluation_fixtures, model_draft

MODEL_NAMES = ("basic_pitch", "mr_mt3", "stem_ensemble")
ENSEMBLE_DEMUCS_MODEL = pipeline.ENSEMBLE_DEMUCS_MODEL


def _is_link_or_reparse_point(path: Path) -> bool:
    """Inspect one existing path component without following its target."""
    try:
        info = path.lstat()
    except FileNotFoundError:
        return False
    if stat.S_ISLNK(info.st_mode):
        return True
    attributes = getattr(info, "st_file_attributes", 0)
    reparse_point = getattr(stat, "FILE_ATTRIBUTE_REPARSE_POINT", 0)
    return bool(attributes & reparse_point)


def output_root(root: Path, requested: Path | None) -> Path:
    """Create one new evidence directory inside the ignored evaluation root."""
    allowed_path = Path(root) / ".data" / "score-evaluation"
    if any(_is_link_or_reparse_point(path) for path in (allowed_path.parent, allowed_path)):
        raise ValueError("evaluation output must stay inside .data/score-evaluation")
    allowed = allowed_path.resolve()
    if requested is None:
        timestamp = datetime.now(timezone.utc).strftime("%Y%m%dT%H%M%SZ")
        target = allowed / timestamp
    else:
        target = Path(requested).resolve()
    try:
        target.relative_to(allowed)
    except ValueError:
        raise ValueError("evaluation output must stay inside .data/score-evaluation") from None
    target.mkdir(parents=True, exist_ok=False)
    return target


def case_id(prefix: str, index: int) -> str:
    """Return a stable, one-based public case identifier."""
    return f"{prefix}-{index + 1:02d}"


def _source_seed(path: Path) -> str:
    """Hash only source bytes, never its filename, title or location."""
    digest = hashlib.sha256()
    with Path(path).open("rb") as handle:
        for chunk in iter(lambda: handle.read(1 << 20), b""):
            digest.update(chunk)
    return digest.hexdigest()


def transcribe_baseline(working, stems, duration_ms, out_dir, seed, settings):
    """Run the production Basic Pitch/rhythm baseline on shared stems."""
    started = time.monotonic()
    out_dir = Path(out_dir)
    tempo_bpm, warnings = rhythm.estimate_tempo(working)
    shared_warnings = list(warnings)
    stem_notes: dict[str, list[dict]] = {}
    for name in ("bass", "other", "vocals"):
        notes, stem_warnings = basic_pitch.transcribe_notes(
            stems[name],
            out_dir / "basic-pitch" / name,
            duration_ms=duration_ms,
            timeout=settings.basic_pitch_timeout,
            cancel_event=None,
        )
        stem_notes[name] = notes
        prefixed_warnings = [
            {"code": warning["code"], "message": f"{name} stem: {warning['message']}"}
            for warning in stem_warnings
        ]
        warnings.extend(prefixed_warnings)
        if name == "vocals":
            shared_warnings.extend(prefixed_warnings)
    stem_notes["drums"] = rhythm.drum_notes(stems["drums"], duration_ms=duration_ms)
    score, score_warnings = builder.build_score(
        seed=seed,
        duration_ms=duration_ms,
        tempo_bpm=tempo_bpm,
        stem_notes=stem_notes,
        other_program=settings.other_program,
    )
    paths = builder.write_exports(score, out_dir / "exports")
    warnings.extend(score_warnings)
    metadata = {
        "warnings": warnings,
        "wall_ms": round((time.monotonic() - started) * 1000),
        "peak_rss_bytes": None,
        "vocal_notes": stem_notes["vocals"],
        "tempo_bpm": tempo_bpm,
        "shared_warnings": shared_warnings,
    }
    return score, paths, metadata


def transcribe_candidate(working, vocal_notes, tempo_bpm, duration_ms, out_dir, seed, settings):
    """Run pinned MR-MT3 on the same working mix and shared vocal reference."""
    out_dir = Path(out_dir)
    out_dir.mkdir(parents=True, exist_ok=True)
    result = mr_mt3.transcribe(
        working,
        out_dir / "mr-mt3",
        settings.mr_mt3_cache_dir,
        timeout=settings.mr_mt3_timeout,
        download_timeout=settings.mr_mt3_download_timeout,
        cancel_event=None,
    )
    warnings = []
    if result.metadata["invalid_events"] + result.metadata["dropped_events"]:
        warnings.append({
            "code": "model_events_rejected",
            "message": "MR-MT3 decoder rejected invalid or dropped events",
        })
    score, score_warnings = model_draft.build_model_score(
        seed=seed,
        duration_ms=duration_ms,
        tempo_bpm=tempo_bpm,
        raw_midi=result.midi,
        vocal_notes=vocal_notes,
        model_id=mr_mt3.MODEL_ID,
        checkpoint_sha256=result.metadata["checkpoint_sha256"],
    )
    warnings.extend(score_warnings)
    paths = builder.write_exports(score, out_dir / "exports")
    raw_path = out_dir / "mr_mt3.mid"
    shutil.copyfile(result.midi, raw_path)
    metadata = {
        "warnings": warnings,
        "wall_ms": result.metadata["elapsed_ms"],
        "peak_rss_bytes": result.metadata["peak_rss_bytes"],
        "provenance": result.metadata,
        "raw_midi": raw_path,
    }
    return score, paths, metadata


def transcribe_ensemble(working, stems6, duration_ms, out_dir, seed, settings):
    """Run the production stem_ensemble code path (pipeline.ensemble_score) on six stems."""
    started = time.monotonic()
    score, paths, warnings, extras = pipeline.ensemble_score(
        {"working": working, **stems6},
        Path(out_dir),
        seed=seed,
        duration_ms=duration_ms,
        settings=settings,
        cancel_event=None,
    )
    metadata = {
        "warnings": warnings,
        "wall_ms": round((time.monotonic() - started) * 1000),
        "peak_rss_bytes": None,
        "tempos": extras["tempos"],
        "drum_onsets": extras["drum_onsets"],
        "quantized_notes": extras["quantized_notes"],
    }
    return score, paths, metadata


def run_case(
    identifier,
    working,
    duration_ms,
    out_dir,
    seed,
    settings,
    models,
    reference=None,
):
    """Evaluate selected models with shared Demucs separations and shared inputs.

    Basic Pitch and MR-MT3 share one separation with the configured model;
    stem_ensemble gets its own htdemucs_6s separation.
    """
    out_dir = Path(out_dir)
    out_dir.mkdir(parents=True, exist_ok=True)
    stems = None
    if "basic_pitch" in models or "mr_mt3" in models:
        stems = demucs.separate(
            working,
            out_dir / "stems",
            model=settings.demucs_model,
            timeout=settings.demucs_timeout,
            cancel_event=None,
        )
    case = {"id": identifier, "models": {}}

    baseline = None
    if "basic_pitch" in models:
        baseline = transcribe_baseline(
            working=working,
            stems=stems,
            duration_ms=duration_ms,
            out_dir=out_dir / "basic_pitch",
            seed=seed,
            settings=settings,
        )

    shared_warnings = []
    if baseline is not None:
        vocal_notes = baseline[2]["vocal_notes"]
        tempo_bpm = baseline[2]["tempo_bpm"]
        shared_warnings = list(baseline[2]["shared_warnings"])
    elif "mr_mt3" in models:
        tempo_bpm, tempo_warnings = rhythm.estimate_tempo(working)
        vocal_notes, vocal_warnings = basic_pitch.transcribe_notes(
            stems["vocals"],
            out_dir / "shared-vocal",
            duration_ms=duration_ms,
            timeout=settings.basic_pitch_timeout,
            cancel_event=None,
        )
        shared_warnings = list(tempo_warnings) + [
            {"code": warning["code"], "message": f"vocals stem: {warning['message']}"}
            for warning in vocal_warnings
        ]

    if baseline is not None:
        score, _, metadata = baseline
        result = dict(metadata)
        result.pop("vocal_notes")
        result.pop("tempo_bpm")
        result.pop("shared_warnings")
        if reference is not None:
            result["evaluation"] = evaluation.evaluate_scores(reference, score)
        case["models"]["basic_pitch"] = result

    if "mr_mt3" in models:
        score, _, metadata = transcribe_candidate(
            working=working,
            vocal_notes=vocal_notes,
            tempo_bpm=tempo_bpm,
            duration_ms=duration_ms,
            out_dir=out_dir / "mr_mt3",
            seed=seed,
            settings=settings,
        )
        result = dict(metadata)
        result.pop("raw_midi")
        result["warnings"] = [*shared_warnings, *result["warnings"]]
        if reference is not None:
            result["evaluation"] = evaluation.evaluate_scores(reference, score)
        case["models"]["mr_mt3"] = result

    if "stem_ensemble" in models:
        stems6 = demucs.separate(
            working,
            out_dir / "stems6",
            model=ENSEMBLE_DEMUCS_MODEL,
            timeout=settings.demucs_timeout,
            cancel_event=None,
        )
        score, _, metadata = transcribe_ensemble(
            working=working,
            stems6=stems6,
            duration_ms=duration_ms,
            out_dir=out_dir / "stem_ensemble",
            seed=seed,
            settings=settings,
        )
        result = dict(metadata)
        if reference is not None:
            result["evaluation"] = evaluation.evaluate_scores(reference, score)
        case["models"]["stem_ensemble"] = result

    return case


def _display(value: Any) -> str:
    if value is None:
        return "n/a"
    if isinstance(value, float):
        return f"{value:.6f}"
    return str(value)


def markdown_report(report: Mapping[str, Any]) -> str:
    """Render fixture metrics and aggregates without exposing private cases."""
    lines = [
        "# Score model evaluation",
        "",
        "| Case | Model | Onset F1 | Onset+offset F1 | TP | FP | FN | Octave errors | Wall ms | Peak RSS |",
        "| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |",
    ]
    for case in report["fixtures"]:
        for model, result in case["models"].items():
            fixture = result.get("evaluation")
            if fixture is None:
                continue
            onset = fixture["global"]["onset"]
            onset_offset = fixture["global"]["onset_offset"]
            values = (
                case["id"],
                model,
                _display(onset["f1"]),
                _display(onset_offset["f1"]),
                onset["tp"],
                onset["fp"],
                onset["fn"],
                onset["octave_errors"],
                _display(result["wall_ms"]),
                _display(result["peak_rss_bytes"]),
            )
            lines.append("| " + " | ".join(str(value) for value in values) + " |")

    for model, aggregate in report.get("aggregate", {}).items():
        lines.extend([
            "",
            f"## Family onset metrics: {model}",
            "",
            "| Family | TP | FP | FN | F1 |",
            "| --- | ---: | ---: | ---: | ---: |",
        ])
        for family in evaluation.FAMILIES:
            metrics = aggregate["micro"]["families"][family]["onset"]
            lines.append(
                f"| {family} | {metrics['tp']} | {metrics['fp']} | {metrics['fn']} | "
                f"{_display(metrics['f1'])} |"
            )
    for model, classes in report.get("drum_classes", {}).items():
        lines.extend([
            "",
            f"## Drum classes: {model}",
            "",
            "| GM pitch | TP | FP | FN | F1 |",
            "| --- | ---: | ---: | ---: | ---: |",
        ])
        for pitch, metrics in classes.items():
            lines.append(
                f"| {pitch} | {metrics['tp']} | {metrics['fp']} | {metrics['fn']} | "
                f"{_display(metrics['f1'])} |"
            )
    lines.extend([
        "",
        "Families without reference notes have undefined F1 but retain FP.",
    ])
    for key, title in (("default_gate", "Default gate"),
                       ("ensemble_gate", "stem_ensemble vs basic_pitch gate")):
        if key not in report:
            continue
        lines.extend([
            "",
            f"## {title}",
            "",
            "```json",
            json.dumps(
                report[key], ensure_ascii=False, allow_nan=False,
                sort_keys=True, indent=2,
            ),
            "```",
        ])
    return "\n".join(lines) + "\n"


def main(argv: Sequence[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__.split("\n\n")[0])
    parser.add_argument("--soundfont", type=Path, required=True)
    parser.add_argument("--song", type=Path, action="append", default=[])
    parser.add_argument("--out", type=Path)
    parser.add_argument("--models", nargs="+", choices=MODEL_NAMES, default=list(MODEL_NAMES))
    args = parser.parse_args(argv)
    root = Path(__file__).resolve().parents[1]
    try:
        output = output_root(root, args.out)
    except (OSError, ValueError) as error:
        parser.error(str(error))
    settings = Settings.from_env()
    models = list(dict.fromkeys(args.models))
    cases = []

    for name in evaluation_fixtures.FIXTURE_NAMES:
        case_dir = output / name
        written = evaluation_fixtures.write_fixture(name, case_dir)
        working = case_dir / "working.wav"
        evaluation_fixtures.render_mix(written.reference_midi, args.soundfont, working)
        reference = evaluation_fixtures.fixture_score(name)
        cases.append(run_case(
            name,
            working,
            reference["duration_ms"],
            case_dir,
            _source_seed(written.reference_midi),
            settings,
            models,
            reference=reference,
        ))

    for index, song in enumerate(args.song):
        identifier = case_id("song", index)
        case_dir = output / identifier
        ingested = ffmpeg.ingest(
            song,
            case_dir / "ingest",
            max_duration_ms=settings.max_duration_ms,
            max_source_bytes=settings.max_source_bytes,
            timeout=settings.ffmpeg_timeout,
            cancel_event=None,
        )
        cases.append(run_case(
            identifier,
            ingested.path,
            ingested.duration_ms,
            case_dir,
            _source_seed(song),
            settings,
            models,
        ))

    fixture_cases = cases[:len(evaluation_fixtures.FIXTURE_NAMES)]
    report: dict[str, Any] = {
        "cases": cases,
        "fixtures": fixture_cases,
        "user_song_count": len(args.song),
        "aggregate": {},
        "drum_classes": {},
    }
    if fixture_cases:
        for model in models:
            reports = [
                case["models"][model]["evaluation"]
                for case in fixture_cases
                if "evaluation" in case["models"].get(model, {})
            ]
            if reports:
                report["aggregate"][model] = evaluation.aggregate_reports(reports)
                report["drum_classes"][model] = evaluation.aggregate_drum_classes(reports)
        # The gate block compares a candidate with the baseline; it never changes the default.
        for candidate, key in (("mr_mt3", "default_gate"), ("stem_ensemble", "ensemble_gate")):
            if "basic_pitch" not in models or candidate not in models:
                continue
            baseline_reports = [
                case["models"]["basic_pitch"]["evaluation"] for case in fixture_cases
            ]
            candidate_reports = [
                case["models"][candidate]["evaluation"] for case in fixture_cases
            ]
            report[key] = evaluation.automatic_default_gate(
                baseline_reports, candidate_reports
            )

    (output / "report.json").write_bytes(contract_json_dumps(report).encode("utf-8"))
    (output / "report.md").write_text(markdown_report(report), encoding="utf-8")
    print(output)
    print(json.dumps(report["aggregate"], ensure_ascii=False, allow_nan=False, sort_keys=True))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
