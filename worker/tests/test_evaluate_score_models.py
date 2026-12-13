"""Local score-model evaluation runner, tested without invoking real models."""

from __future__ import annotations

import hashlib
import importlib.util
import json
from pathlib import Path
from types import SimpleNamespace

import pytest

SCRIPT = Path(__file__).resolve().parents[2] / "scripts" / "evaluate_score_models.py"


def load():
    spec = importlib.util.spec_from_file_location("evaluate_score_models", SCRIPT)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


@pytest.fixture
def runner():
    return load()


def settings():
    return SimpleNamespace(
        max_duration_ms=120_000,
        max_source_bytes=1_000_000,
        ffmpeg_timeout=10.0,
        demucs_timeout=20.0,
        demucs_model="htdemucs",
        basic_pitch_timeout=30.0,
        mr_mt3_timeout=40.0,
        mr_mt3_download_timeout=50.0,
        mr_mt3_cache_dir=Path("model-cache"),
        other_program=25,
    )


def empty_evaluation(runner):
    return runner.evaluation.evaluate_scores({"tracks": []}, {"tracks": []})


def assert_no_paths(value):
    assert not isinstance(value, Path)
    if isinstance(value, dict):
        for key, item in value.items():
            assert_no_paths(key)
            assert_no_paths(item)
    elif isinstance(value, (list, tuple)):
        for item in value:
            assert_no_paths(item)


def test_output_root_defaults_to_timestamped_ignored_directory(runner, tmp_path):
    result = runner.output_root(tmp_path, None)

    assert result.parent == (tmp_path / ".data" / "score-evaluation").resolve()
    assert result.is_dir()
    assert len(result.name) == 16
    assert result.name.endswith("Z")


@pytest.mark.parametrize("kind", ["outside", "sibling-prefix", "traversal"])
def test_output_root_rejects_paths_outside_ignored_directory(runner, tmp_path, kind):
    allowed = tmp_path / ".data" / "score-evaluation"
    requested = {
        "outside": tmp_path / "outside",
        "sibling-prefix": allowed.with_name("score-evaluation-private"),
        "traversal": allowed / ".." / "private",
    }[kind]

    with pytest.raises(ValueError, match="inside .data/score-evaluation"):
        runner.output_root(tmp_path, requested)


@pytest.mark.parametrize("component", ["data", "evaluation"])
@pytest.mark.parametrize("broken", [False, True], ids=["target-exists", "broken-link"])
def test_output_root_rejects_symlinked_allowed_components(
    runner, tmp_path, component, broken
):
    root = tmp_path / "root"
    root.mkdir()
    external = tmp_path / "external"
    external.mkdir()
    link = root / ".data"
    if component == "evaluation":
        link.mkdir()
        link = link / "score-evaluation"
    target = external / "missing" if broken else external
    try:
        link.symlink_to(target, target_is_directory=True)
    except (OSError, NotImplementedError) as error:
        pytest.skip(f"directory symlinks are unavailable: {error}")

    with pytest.raises(ValueError, match="inside .data/score-evaluation"):
        runner.output_root(root, None)

    assert list(external.iterdir()) == []


def test_output_root_never_overwrites_existing_evidence(runner, tmp_path):
    requested = tmp_path / ".data" / "score-evaluation" / "existing"
    requested.mkdir(parents=True)
    sentinel = requested / "evidence.txt"
    sentinel.write_text("keep", encoding="utf-8")

    with pytest.raises(FileExistsError):
        runner.output_root(tmp_path, requested)

    assert sentinel.read_text(encoding="utf-8") == "keep"


def test_stem_ensemble_is_an_evaluated_model(runner):
    assert "stem_ensemble" in runner.MODEL_NAMES


def test_case_id_is_one_based_and_zero_padded(runner):
    assert runner.case_id("song", 0) == "song-01"
    assert runner.case_id("song", 1) == "song-02"


def test_source_seed_depends_only_on_file_contents(runner, tmp_path):
    first = tmp_path / "Private Title One.wav"
    second = tmp_path / "Private Title Two.wav"
    first.write_bytes(b"private audio" * 200_000)
    second.write_bytes(first.read_bytes())

    assert runner._source_seed(first) == runner._source_seed(second)
    assert runner._source_seed(first) == hashlib.sha256(first.read_bytes()).hexdigest()


def test_markdown_report_has_metrics_family_aggregates_note_and_gate(runner):
    fixture_evaluation = empty_evaluation(runner)
    report = {
        "fixtures": [
            {
                "id": "pop_backbeat",
                "models": {
                    "basic_pitch": {
                        "evaluation": fixture_evaluation,
                        "wall_ms": 10,
                        "peak_rss_bytes": None,
                    }
                },
            }
        ],
        "aggregate": {"basic_pitch": runner.evaluation.aggregate_reports([fixture_evaluation])},
        "default_gate": runner.evaluation.automatic_default_gate(
            [fixture_evaluation], [fixture_evaluation]
        ),
    }

    markdown = runner.markdown_report(report)

    assert "| Case | Model | Onset F1 | Onset+offset F1 | TP | FP | FN | Octave errors | Wall ms | Peak RSS |" in markdown
    assert "Family onset metrics: basic_pitch" in markdown
    assert "| Family | TP | FP | FN | F1 |" in markdown
    assert "| Bass | 0 | 0 | 0 |" in markdown
    assert "Families without reference notes have undefined F1 but retain FP." in markdown
    assert "micro_onset_f1_gain_below_5_points" in markdown


def test_markdown_report_accepts_no_fixtures(runner):
    markdown = runner.markdown_report({"fixtures": [], "aggregate": {}})

    assert "| Case | Model |" in markdown
    assert "Families without reference notes have undefined F1 but retain FP." in markdown


def test_markdown_report_renders_only_fixture_rows_from_all_case_report(runner):
    fixture_evaluation = empty_evaluation(runner)

    def case(identifier):
        return {
            "id": identifier,
            "models": {
                "basic_pitch": {
                    "evaluation": fixture_evaluation,
                    "wall_ms": 10,
                    "peak_rss_bytes": None,
                }
            },
        }

    fixture_case = case("visible-fixture")
    user_case = case("song-01")
    markdown = runner.markdown_report({
        "fixtures": [fixture_case],
        "cases": [fixture_case, user_case],
        "aggregate": {},
    })

    assert markdown.count("| visible-fixture | basic_pitch |") == 1
    assert "| song-01 |" not in markdown


def test_transcribe_baseline_uses_production_adapters_and_returns_shared_inputs(
    runner, tmp_path, monkeypatch
):
    working = tmp_path / "working.wav"
    stems = {name: tmp_path / f"{name}.wav" for name in ("bass", "other", "vocals", "drums")}
    calls = []
    monkeypatch.setattr(
        runner.rhythm,
        "estimate_tempo",
        lambda path: (123.0, [{"code": "tempo", "message": "tempo warning"}]),
    )

    def fake_transcribe(stem, out_dir, **kwargs):
        name = stem.stem
        calls.append((name, stem, out_dir, kwargs))
        return (
            [{"pitch": 40, "start_ms": 0, "duration_ms": 100, "velocity": 80}],
            [{"code": "notes", "message": "note warning"}],
        )

    monkeypatch.setattr(runner.basic_pitch, "transcribe_notes", fake_transcribe)
    monkeypatch.setattr(
        runner.rhythm,
        "drum_notes",
        lambda path, *, duration_ms: [
            {"pitch": 36, "start_ms": 0, "duration_ms": 80, "velocity": 100}
        ],
    )
    built = {}

    def fake_build(**kwargs):
        built.update(kwargs)
        return {"tracks": []}, [{"code": "built", "message": "build warning"}]

    exports = {}
    monkeypatch.setattr(runner.builder, "build_score", fake_build)
    def fake_exports(score, directory):
        exports["call"] = (score, directory)
        return {}

    monkeypatch.setattr(runner.builder, "write_exports", fake_exports)

    score, paths, metadata = runner.transcribe_baseline(
        working, stems, 2000, tmp_path / "baseline", "seed", settings()
    )

    assert [call[0] for call in calls] == ["bass", "other", "vocals"]
    assert all(call[1] == stems[call[0]] for call in calls)
    assert [call[2] for call in calls] == [
        tmp_path / "baseline" / "basic-pitch" / name for name in ("bass", "other", "vocals")
    ]
    assert all(
        call[3] == {"duration_ms": 2000, "timeout": 30.0, "cancel_event": None}
        for call in calls
    )
    assert built["seed"] == "seed"
    assert built["duration_ms"] == 2000
    assert built["tempo_bpm"] == 123.0
    assert built["other_program"] == 25
    assert set(built["stem_notes"]) == {"bass", "other", "vocals", "drums"}
    assert exports["call"] == (score, tmp_path / "baseline" / "exports")
    assert paths == {}
    assert metadata["vocal_notes"] == built["stem_notes"]["vocals"]
    assert metadata["tempo_bpm"] == 123.0
    assert metadata["peak_rss_bytes"] is None
    assert isinstance(metadata["wall_ms"], int)
    assert [warning["code"] for warning in metadata["warnings"]] == [
        "tempo", "notes", "notes", "notes", "built"
    ]
    assert [warning["message"] for warning in metadata["warnings"][1:4]] == [
        "bass stem: note warning", "other stem: note warning", "vocals stem: note warning"
    ]
    assert metadata["shared_warnings"] == [
        {"code": "tempo", "message": "tempo warning"},
        {"code": "notes", "message": "vocals stem: note warning"},
    ]


def test_transcribe_candidate_uses_production_adapters_and_copies_raw_midi(
    runner, tmp_path, monkeypatch
):
    working = tmp_path / "working.wav"
    raw_midi = tmp_path / "inference.mid"
    raw_midi.write_bytes(b"raw model midi")
    result = SimpleNamespace(
        midi=raw_midi,
        metadata={
            "checkpoint_sha256": "checkpoint",
            "elapsed_ms": 42,
            "peak_rss_bytes": 1024,
            "invalid_events": 1,
            "dropped_events": 0,
        },
    )
    transcribe_calls = []
    monkeypatch.setattr(
        runner.mr_mt3,
        "transcribe",
        lambda *args, **kwargs: transcribe_calls.append((args, kwargs)) or result,
    )
    built = {}

    def fake_build(**kwargs):
        built.update(kwargs)
        return {"tracks": []}, [{"code": "built", "message": "build warning"}]

    monkeypatch.setattr(runner.model_draft, "build_model_score", fake_build)
    monkeypatch.setattr(runner.builder, "write_exports", lambda score, directory: {})
    vocals = [{"pitch": 60, "start_ms": 0, "duration_ms": 100, "velocity": 80}]

    score, paths, metadata = runner.transcribe_candidate(
        working, vocals, 120.0, 2000, tmp_path / "candidate", "seed", settings()
    )

    args, kwargs = transcribe_calls[0]
    assert args == (working, tmp_path / "candidate" / "mr-mt3", Path("model-cache"))
    assert kwargs == {"timeout": 40.0, "download_timeout": 50.0, "cancel_event": None}
    assert built == {
        "seed": "seed",
        "duration_ms": 2000,
        "tempo_bpm": 120.0,
        "raw_midi": raw_midi,
        "vocal_notes": vocals,
        "model_id": runner.mr_mt3.MODEL_ID,
        "checkpoint_sha256": "checkpoint",
    }
    assert score == {"tracks": []}
    assert paths == {}
    copied = tmp_path / "candidate" / "mr_mt3.mid"
    assert copied.read_bytes() == b"raw model midi"
    assert metadata["raw_midi"] == copied
    assert metadata["wall_ms"] == 42
    assert metadata["peak_rss_bytes"] == 1024
    assert metadata["provenance"] is result.metadata
    assert [warning["code"] for warning in metadata["warnings"]] == [
        "model_events_rejected", "built"
    ]


def install_run_case_fakes(runner, monkeypatch, tmp_path, *, baseline_available=True):
    working = tmp_path / "working.wav"
    stems = {name: tmp_path / "stems" / f"{name}.wav" for name in ("vocals", "drums", "bass", "other")}
    calls = {"demucs": [], "baseline": [], "candidate": [], "tempo": [], "vocals": []}

    def separate(source, out_dir, **kwargs):
        calls["demucs"].append((source, out_dir, kwargs))
        return stems

    monkeypatch.setattr(runner.demucs, "separate", separate)

    def baseline(*args, **kwargs):
        if not baseline_available:
            raise AssertionError("candidate-only evaluation must not fall back to baseline transcription")
        calls["baseline"].append((args, kwargs))
        return {"tracks": []}, {"score": tmp_path / "baseline-score.json"}, {
            "warnings": [{"code": "baseline", "message": "baseline"}],
            "wall_ms": 10,
            "peak_rss_bytes": None,
            "vocal_notes": [{"pitch": 60, "start_ms": 0, "duration_ms": 100, "velocity": 80}],
            "tempo_bpm": 123.0,
            "shared_warnings": [
                {"code": "tempo", "message": "shared tempo"},
                {"code": "vocal", "message": "vocals stem: shared vocal"},
            ],
        }

    def candidate(*args, **kwargs):
        calls["candidate"].append((args, kwargs))
        return {"tracks": []}, {"score": tmp_path / "candidate-score.json"}, {
            "warnings": [{"code": "candidate", "message": "candidate"}],
            "wall_ms": 20,
            "peak_rss_bytes": 2048,
            "provenance": {"model_id": "mr_mt3"},
            "raw_midi": tmp_path / "private-raw.mid",
        }

    monkeypatch.setattr(runner, "transcribe_baseline", baseline)
    monkeypatch.setattr(runner, "transcribe_candidate", candidate)
    return working, stems, calls


def test_run_case_shares_separation_tempo_and_vocals_and_strips_internal_paths(
    runner, tmp_path, monkeypatch
):
    working, stems, calls = install_run_case_fakes(runner, monkeypatch, tmp_path)
    monkeypatch.setattr(
        runner.rhythm,
        "estimate_tempo",
        lambda path: (_ for _ in ()).throw(AssertionError("baseline supplies shared tempo")),
    )

    case = runner.run_case(
        "pop_backbeat", working, 2000, tmp_path / "case", "seed", settings(),
        ["basic_pitch", "mr_mt3"], reference={"tracks": []},
    )

    assert len(calls["demucs"]) == 1
    assert calls["demucs"][0] == (
        working,
        tmp_path / "case" / "stems",
        {"model": "htdemucs", "timeout": 20.0, "cancel_event": None},
    )
    baseline_args, baseline_kwargs = calls["baseline"][0]
    candidate_args, candidate_kwargs = calls["candidate"][0]
    assert baseline_args == ()
    assert candidate_args == ()
    assert baseline_kwargs["working"] == candidate_kwargs["working"] == working
    assert baseline_kwargs["stems"] == stems
    assert baseline_kwargs["out_dir"] == tmp_path / "case" / "basic_pitch"
    assert candidate_kwargs["out_dir"] == tmp_path / "case" / "mr_mt3"
    assert candidate_kwargs["vocal_notes"] == [
        {"pitch": 60, "start_ms": 0, "duration_ms": 100, "velocity": 80}
    ]
    assert candidate_kwargs["tempo_bpm"] == 123.0
    assert set(case) == {"id", "models"}
    baseline_result = case["models"]["basic_pitch"]
    candidate_result = case["models"]["mr_mt3"]
    assert "vocal_notes" not in baseline_result
    assert "tempo_bpm" not in baseline_result
    assert "shared_warnings" not in baseline_result
    assert "raw_midi" not in candidate_result
    assert "evaluation" in baseline_result and "evaluation" in candidate_result
    assert_no_paths(case)
    json.dumps(case, allow_nan=False)


def test_candidate_only_computes_shared_tempo_and_vocals_without_baseline_fallback(
    runner, tmp_path, monkeypatch
):
    working, stems, calls = install_run_case_fakes(
        runner, monkeypatch, tmp_path, baseline_available=False
    )
    vocals = [{"pitch": 62, "start_ms": 10, "duration_ms": 100, "velocity": 90}]
    monkeypatch.setattr(
        runner.rhythm,
        "estimate_tempo",
        lambda path: calls["tempo"].append(path) or (
            128.0, [{"code": "tempo", "message": "shared tempo"}]
        ),
    )

    def transcribe_vocals(stem, out_dir, **kwargs):
        calls["vocals"].append((stem, out_dir, kwargs))
        return vocals, [{"code": "vocal", "message": "shared vocal"}]

    monkeypatch.setattr(runner.basic_pitch, "transcribe_notes", transcribe_vocals)

    case = runner.run_case(
        "song-01", working, 3000, tmp_path / "case", "seed", settings(), ["mr_mt3"]
    )

    assert calls["baseline"] == []
    assert calls["tempo"] == [working]
    assert len(calls["demucs"]) == 1
    assert calls["vocals"] == [
        (
            stems["vocals"],
            tmp_path / "case" / "shared-vocal",
            {"duration_ms": 3000, "timeout": 30.0, "cancel_event": None},
        )
    ]
    _, candidate_kwargs = calls["candidate"][0]
    assert candidate_kwargs["working"] == working
    assert candidate_kwargs["vocal_notes"] is vocals
    assert candidate_kwargs["tempo_bpm"] == 128.0
    result = case["models"]["mr_mt3"]
    assert [warning["code"] for warning in result["warnings"]] == ["tempo", "vocal", "candidate"]
    assert result["warnings"][1]["message"] == "vocals stem: shared vocal"
    assert "evaluation" not in result
    assert "raw_midi" not in result
    assert set(case["models"]) == {"mr_mt3"}
    assert_no_paths(case)


def test_run_case_candidate_warnings_match_with_and_without_baseline(
    runner, tmp_path, monkeypatch
):
    working = tmp_path / "working.wav"
    stems = {
        name: tmp_path / f"{name}.wav" for name in ("vocals", "drums", "bass", "other")
    }
    tempo_warning = {"code": "tempo", "message": "tempo fallback"}
    vocal_warning = {"code": "vocal", "message": "vocals stem: vocal clamped"}
    bass_warning = {"code": "bass", "message": "bass stem: private to baseline"}
    other_warning = {"code": "other", "message": "other stem: private to baseline"}
    baseline_warning = {"code": "baseline", "message": "baseline builder"}
    candidate_warning = {"code": "candidate", "message": "candidate builder"}
    vocal_notes = [{"pitch": 60, "start_ms": 0, "duration_ms": 100, "velocity": 80}]
    monkeypatch.setattr(runner.demucs, "separate", lambda *args, **kwargs: stems)
    monkeypatch.setattr(
        runner.rhythm, "estimate_tempo", lambda path: (120.0, [tempo_warning])
    )
    monkeypatch.setattr(
        runner.basic_pitch,
        "transcribe_notes",
        lambda *args, **kwargs: (
            vocal_notes, [{"code": "vocal", "message": "vocal clamped"}]
        ),
    )

    def baseline(**kwargs):
        return {"tracks": []}, {}, {
            "warnings": [
                tempo_warning, bass_warning, other_warning, vocal_warning, baseline_warning
            ],
            "shared_warnings": [tempo_warning, vocal_warning],
            "wall_ms": 10,
            "peak_rss_bytes": None,
            "vocal_notes": vocal_notes,
            "tempo_bpm": 120.0,
        }

    def candidate(**kwargs):
        return {"tracks": []}, {}, {
            "warnings": [candidate_warning],
            "wall_ms": 20,
            "peak_rss_bytes": 100,
            "provenance": {"model_id": "mr_mt3"},
            "raw_midi": tmp_path / "raw.mid",
        }

    monkeypatch.setattr(runner, "transcribe_baseline", baseline)
    monkeypatch.setattr(runner, "transcribe_candidate", candidate)

    both = runner.run_case(
        "both", working, 1000, tmp_path / "both", "seed", settings(),
        ["basic_pitch", "mr_mt3"],
    )
    candidate_only = runner.run_case(
        "candidate", working, 1000, tmp_path / "candidate", "seed", settings(), ["mr_mt3"]
    )

    expected_candidate_warnings = [tempo_warning, vocal_warning, candidate_warning]
    assert both["models"]["mr_mt3"]["warnings"] == expected_candidate_warnings
    assert candidate_only["models"]["mr_mt3"]["warnings"] == expected_candidate_warnings
    assert both["models"]["mr_mt3"]["warnings"] == candidate_only["models"]["mr_mt3"]["warnings"]
    assert both["models"]["basic_pitch"]["warnings"] == [
        tempo_warning, bass_warning, other_warning, vocal_warning, baseline_warning
    ]
    assert "shared_warnings" not in both["models"]["basic_pitch"]
    assert bass_warning not in both["models"]["mr_mt3"]["warnings"]
    assert other_warning not in both["models"]["mr_mt3"]["warnings"]


def test_cli_user_songs_are_anonymized_and_gate_requires_both_models(
    runner, tmp_path, monkeypatch, capsys
):
    private_song = tmp_path / "Private Original Title.wav"
    private_song.write_bytes(b"private")
    soundfont = tmp_path / "soundfont.sf2"
    soundfont.write_bytes(b"soundfont")
    monkeypatch.setattr(runner.evaluation_fixtures, "FIXTURE_NAMES", ("synthetic",))
    monkeypatch.setattr(
        runner.evaluation_fixtures,
        "write_fixture",
        lambda name, directory: SimpleNamespace(reference_midi=tmp_path / "reference.mid"),
    )
    monkeypatch.setattr(runner.evaluation_fixtures, "render_mix", lambda *args: None)
    monkeypatch.setattr(
        runner.evaluation_fixtures,
        "fixture_score",
        lambda name: {"duration_ms": 2000, "tracks": []},
    )
    monkeypatch.setattr(runner, "_source_seed", lambda path: "content-only-seed")
    monkeypatch.setattr(runner.Settings, "from_env", classmethod(lambda cls: settings()))
    ingest_calls = []

    def ingest(source, directory, **kwargs):
        ingest_calls.append((source, directory, kwargs))
        return SimpleNamespace(path=directory / "working.wav", duration_ms=3456)

    monkeypatch.setattr(runner.ffmpeg, "ingest", ingest)
    run_calls = []

    def run_case(identifier, working, duration_ms, out_dir, seed, configured, models, reference=None):
        run_calls.append((identifier, working, duration_ms, out_dir, seed, list(models), reference))
        model_results = {}
        for model in dict.fromkeys(models):
            model_results[model] = {"wall_ms": 1, "peak_rss_bytes": None, "warnings": []}
            if reference is not None:
                model_results[model]["evaluation"] = empty_evaluation(runner)
        return {"id": identifier, "models": model_results}

    monkeypatch.setattr(runner, "run_case", run_case)
    real_dumps = runner.contract_json_dumps

    def checked_dumps(value):
        assert_no_paths(value)
        return real_dumps(value)

    monkeypatch.setattr(runner, "contract_json_dumps", checked_dumps)

    def fake_output_root(root, requested):
        requested.mkdir(parents=True, exist_ok=False)
        return requested

    monkeypatch.setattr(runner, "output_root", fake_output_root)
    candidate_out = tmp_path / "candidate-report"
    both_out = tmp_path / "both-report"

    assert runner.main([
        "--soundfont", str(soundfont), "--song", str(private_song),
        "--out", str(candidate_out), "--models", "mr_mt3",
    ]) == 0
    assert runner.main([
        "--soundfont", str(soundfont), "--song", str(private_song),
        "--out", str(both_out), "--models", "basic_pitch", "mr_mt3",
    ]) == 0

    candidate_report = json.loads((candidate_out / "report.json").read_text(encoding="utf-8"))
    both_report = json.loads((both_out / "report.json").read_text(encoding="utf-8"))
    assert "default_gate" not in candidate_report
    assert both_report["default_gate"]["reasons"] == ["micro_onset_f1_gain_below_5_points"]
    for report in (candidate_report, both_report):
        assert report["fixtures"] == report["cases"][:1]
        assert [case["id"] for case in report["fixtures"]] == ["synthetic"]
        assert [case["id"] for case in report["cases"]] == ["synthetic", "song-01"]
        assert report["user_song_count"] == 1
    assert [call[0] for call in run_calls] == ["synthetic", "song-01"] * 2
    assert ingest_calls[0][0] == private_song
    assert ingest_calls[0][2] == {
        "max_duration_ms": 120_000,
        "max_source_bytes": 1_000_000,
        "timeout": 10.0,
        "cancel_event": None,
    }
    for output in (candidate_out, both_out):
        report_json = (output / "report.json").read_text(encoding="utf-8")
        report_md = (output / "report.md").read_text(encoding="utf-8")
        for private_text in (str(private_song), private_song.name, private_song.stem):
            assert private_text not in report_json
            assert private_text not in report_md
    printed = capsys.readouterr().out.splitlines()
    assert printed == [
        str(candidate_out), json.dumps(candidate_report["aggregate"], allow_nan=False, sort_keys=True),
        str(both_out), json.dumps(both_report["aggregate"], allow_nan=False, sort_keys=True),
    ]


def test_transcribe_ensemble_runs_the_pipeline_ensemble_code_path(runner, tmp_path, monkeypatch):
    working = tmp_path / "working.wav"
    stems6 = {name: tmp_path / "stems6" / f"{name}.wav"
              for name in ("vocals", "drums", "bass", "other", "guitar", "piano")}
    calls = []

    def fake_ensemble(local, ws, **kwargs):
        calls.append((local, ws, kwargs))
        return {"tracks": []}, {"score": ws / "exports" / "score.json"}, [{"code": "w", "message": "m"}], {
            "tempos": [{"time_ms": 0, "bpm": 120.0}], "tempo_bpm": 120.0, "drum_onsets": 7,
            "quantized_notes": 3, "raw_assets": [],
        }

    monkeypatch.setattr(runner.pipeline, "ensemble_score", fake_ensemble)
    configured = settings()

    score, paths, metadata = runner.transcribe_ensemble(
        working, stems6, 2000, tmp_path / "ensemble", "seed", configured
    )

    local, ws, kwargs = calls[0]
    assert local == {"working": working, **stems6}
    assert ws == tmp_path / "ensemble"
    assert kwargs == {"seed": "seed", "duration_ms": 2000, "settings": configured, "cancel_event": None}
    assert score == {"tracks": []} and paths == {"score": tmp_path / "ensemble" / "exports" / "score.json"}
    assert metadata["warnings"] == [{"code": "w", "message": "m"}]
    assert metadata["peak_rss_bytes"] is None and isinstance(metadata["wall_ms"], int)
    assert metadata["tempos"] == [{"time_ms": 0, "bpm": 120.0}]
    assert (metadata["drum_onsets"], metadata["quantized_notes"]) == (7, 3)
    assert_no_paths(metadata)


def test_run_case_separates_six_stems_for_stem_ensemble(runner, tmp_path, monkeypatch):
    working, stems, calls = install_run_case_fakes(runner, monkeypatch, tmp_path)
    stems6 = {name: tmp_path / "stems6" / f"{name}.wav"
              for name in ("vocals", "drums", "bass", "other", "guitar", "piano")}

    def separate(source, out_dir, **kwargs):
        calls["demucs"].append((source, out_dir, kwargs))
        return stems6 if kwargs["model"] == "htdemucs_6s" else stems

    monkeypatch.setattr(runner.demucs, "separate", separate)
    ensemble_calls = []

    def ensemble(**kwargs):
        ensemble_calls.append(kwargs)
        return {"tracks": []}, {}, {"warnings": [], "wall_ms": 30, "peak_rss_bytes": None,
                                    "tempos": [{"time_ms": 0, "bpm": 120.0}], "drum_onsets": 2,
                                    "quantized_notes": 1}

    monkeypatch.setattr(runner, "transcribe_ensemble", ensemble)

    case = runner.run_case(
        "pop_backbeat", working, 2000, tmp_path / "case", "seed", settings(),
        ["basic_pitch", "stem_ensemble"], reference={"tracks": []},
    )

    assert [(out_dir, kwargs["model"]) for _, out_dir, kwargs in calls["demucs"]] == [
        (tmp_path / "case" / "stems", "htdemucs"), (tmp_path / "case" / "stems6", "htdemucs_6s"),
    ]
    assert calls["demucs"][1][2] == {"model": "htdemucs_6s", "timeout": 20.0, "cancel_event": None}
    assert ensemble_calls[0]["working"] == working and ensemble_calls[0]["stems6"] == stems6
    assert ensemble_calls[0]["out_dir"] == tmp_path / "case" / "stem_ensemble"
    assert (ensemble_calls[0]["duration_ms"], ensemble_calls[0]["seed"]) == (2000, "seed")
    assert set(case["models"]) == {"basic_pitch", "stem_ensemble"}
    assert "evaluation" in case["models"]["stem_ensemble"]
    assert calls["candidate"] == []
    assert_no_paths(case)


def test_run_case_ensemble_only_skips_four_stem_work(runner, tmp_path, monkeypatch):
    working, stems, calls = install_run_case_fakes(
        runner, monkeypatch, tmp_path, baseline_available=False
    )
    monkeypatch.setattr(runner.rhythm, "estimate_tempo",
                        lambda path: (_ for _ in ()).throw(AssertionError("no shared tempo needed")))
    monkeypatch.setattr(runner.basic_pitch, "transcribe_notes",
                        lambda *a, **k: (_ for _ in ()).throw(AssertionError("no shared vocals needed")))
    monkeypatch.setattr(runner, "transcribe_ensemble", lambda **kwargs: (
        {"tracks": []}, {}, {"warnings": [], "wall_ms": 1, "peak_rss_bytes": None, "tempos": [],
                             "drum_onsets": 0, "quantized_notes": 0}))

    case = runner.run_case("song-01", working, 1000, tmp_path / "case", "seed", settings(), ["stem_ensemble"])

    assert [kwargs["model"] for _, _, kwargs in calls["demucs"]] == ["htdemucs_6s"]
    assert set(case["models"]) == {"stem_ensemble"} and "evaluation" not in case["models"]["stem_ensemble"]


def test_cli_reports_ensemble_gate_without_changing_default_gate(runner, tmp_path, monkeypatch):
    soundfont = tmp_path / "soundfont.sf2"
    soundfont.write_bytes(b"soundfont")
    monkeypatch.setattr(runner.evaluation_fixtures, "FIXTURE_NAMES", ("synthetic",))
    monkeypatch.setattr(runner.evaluation_fixtures, "write_fixture",
                        lambda name, directory: SimpleNamespace(reference_midi=tmp_path / "reference.mid"))
    monkeypatch.setattr(runner.evaluation_fixtures, "render_mix", lambda *args: None)
    monkeypatch.setattr(runner.evaluation_fixtures, "fixture_score", lambda name: {"duration_ms": 2000, "tracks": []})
    monkeypatch.setattr(runner, "_source_seed", lambda path: "seed")
    monkeypatch.setattr(runner.Settings, "from_env", classmethod(lambda cls: settings()))

    def run_case(identifier, working, duration_ms, out_dir, seed, configured, models, reference=None):
        return {"id": identifier, "models": {
            model: {"wall_ms": 1, "peak_rss_bytes": None, "warnings": [], "evaluation": empty_evaluation(runner)}
            for model in models}}

    monkeypatch.setattr(runner, "run_case", run_case)

    def fake_output_root(root, requested):
        requested.mkdir(parents=True, exist_ok=False)
        return requested

    monkeypatch.setattr(runner, "output_root", fake_output_root)
    out = tmp_path / "report"

    assert runner.main(["--soundfont", str(soundfont), "--out", str(out),
                        "--models", "basic_pitch", "stem_ensemble"]) == 0

    report = json.loads((out / "report.json").read_text(encoding="utf-8"))
    assert "default_gate" not in report
    assert report["ensemble_gate"]["reasons"] == ["micro_onset_f1_gain_below_5_points"]
    assert set(report["drum_classes"]) == {"basic_pitch", "stem_ensemble"}
    markdown = (out / "report.md").read_text(encoding="utf-8")
    assert "## stem_ensemble vs basic_pitch gate" in markdown
    assert "## Drum classes: stem_ensemble" in markdown
