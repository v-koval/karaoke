# Score Quality and Song Reprocessing Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Add an explicit `stem_ensemble` score transcriber with a separate local model for each instrument: 6-stem Demucs, a Beat This! beat grid, a band-split drum classifier and per-stem Basic Pitch presets. Also add a manual "reprocess from source" action, so the transcribers can be compared on songs that are already uploaded.

**Architecture:**
- **Worker.** Gains small focused modules:
  - `adapters/pinned_file.py`, `adapters/beat_this.py` and `adapters/beat_this_inference.py`;
  - `adapters/drum_bands.py`;
  - `score/beatgrid.py` and `score/stem_presets.py`.

  It also gets an `ensemble` layout in `score/builder.py` and a `stem_ensemble` branch in `pipeline._transcribe_score`. Demucs, the separated mix and the v2 manifest accept the two extra `htdemucs_6s` stems.
- **Go API.**
  - The next pipeline stage's input hash includes the model parameters, so different model sets never overwrite each other's working files.
  - New staff routes: `GET /v1/pipeline/options`, `POST /v1/productions/{id}/reprocess` and `GET /v1/productions/{id}/recognized-lyrics`.
  - `attachDraftRevision` can keep the current lyrics.
- **Web.** A reprocess panel on the production page and a second source in the reference-lyrics panel.

**Tech Stack:** Go 1.26 (`net/http`, pgx); Python 3.11 worker (numpy, librosa, Basic Pitch CLI, beat-this 1.1.0, Demucs 4.1); React 19 + TypeScript (Vitest, Testing Library).

**Spec:** `docs/superpowers/specs/2026-12-12-score-quality-reprocess-design.md`. Read it before Task 1. Task 0 amends it with the decisions taken after it was approved (see "Spec amendments").

---

## Ground rules for every task

- **Branch and worktree.** Work on branch `feat/score-quality` cut from `chore/project-baseline`, in the worktree `.worktrees/score-quality` (`.worktrees` is already git-ignored). Every path below is relative to the worktree root.
- **Go.**
  - Run Go commands on the host: `go vet ./... && go test ./internal/<pkg>/ -count=1`.
  - Integration tests need `KARAOKE_TEST_DATABASE_URL` and `KARAOKE_TEST_S3_ENDPOINT`. **They must point at the dedicated test PostgreSQL and test MinIO, never at the local stand's database.** The controller supplies the exact values when it dispatches a task. `internal/jobs` creates and drops its own scratch database.
- **Worker.** Run worker tests on the host: `uv run --locked --directory worker pytest <files> -q`. The host venv already contains librosa, torch and demucs. Basic Pitch (TensorFlow) exists only in the Linux image, so tests always fake it. Tests marked `slow` run only where a task says so.
- **Web.** Frontend tests run **only in Docker on Node 22. Host Node 24 is forbidden.** From the worktree root (Git Bash):

  ```bash
  MSYS_NO_PATHCONV=1 docker run --rm -v "$(pwd -W)/web:/src" -w /src node:22-bookworm-slim@sha256:be979e5523c76fa4d5ca4ebd3099078f220aa47ec39c48ad5b5df9314debd6eb sh -c "npm test -- --pool=vmThreads --maxWorkers=2 <FILES>"
  ```

  This is called **WEBTEST** below. `<FILES>` are paths relative to `web/`. Run only one Docker build or test container at a time.
- **Downloads.**
  - Downloaded model files are untrusted data. Put each download in its own new, empty directory, keep your scripts in a different directory, and run any Python that reads them with `python -I`.
  - Download only from the URL pinned in this plan.
  - Never commit weights, media, `.env` files or build outputs.
- **Privacy.** No external AI APIs. User songs, their titles and reports stay local.
- **Commits.** Every commit message ends with:

  ```
  Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>
  ```

- **No silent fallback.** Never fall back silently to Basic Pitch or to another transcriber, and never swap a model or checkpoint. Only the cases this plan defines may degrade, and each one emits a warning: fewer than two beats → one tempo, no quantization; an empty stem → an empty track.

## Spec amendments (decided after approval; Task 0 writes them into the spec)

1. **Drums.** The ADTOF PyTorch port has no license for its code or weights. On 2026-12-12 the user chose an in-house band-split classifier instead. It has three classes: kick 36, snare 38, closed hi-hat 42. There are no toms or cymbals in this version. ADTOF is dropped from the model table.
2. **Error codes.** Use the existing worker codes: `model_unavailable`, `model_integrity` (in place of the spec's `checkpoint_mismatch`), `stem_missing` and `invalid_parameter` (singular, as `pipeline.py` already uses).
3. **Multiple tempos.** These are confirmed supported: `score.schema.json` allows several `tempos`, `score/midi.py` and `score/musicxml.py` handle a tempo map, and the editor has a `TempoEditor`. There is no single-tempo fallback, apart from the "fewer than two beats" case.
4. **Mix version.** The separated mix keeps `mix_version = demucs-no-vocals-f32sum-alimiter-1db-v1`. The algorithm, a unity sum of every non-vocal stem followed by the limiter, is unchanged; only the input count becomes 3 or 5.
5. **Weights download.** There is no separate weights script. The worker downloads the Beat This! checkpoint on first use, the same way it already handles MR-MT3: from the pinned official URL, verified by SHA-256, cached, and never downloaded again once verified. Demucs downloads `htdemucs_6s` itself from its official source. Task 17 records that file's SHA-256 in `docs/model-licenses.md`.
6. **Busy check.** `job_active` covers active `ingest`, `separate`, `transcribe_lyrics`, `transcribe_score` and `render_package` jobs. Previews never block reprocessing.
7. **Production status.**
   - Reprocessing a `failed` or `cancelled` production moves it to `processing`, so it can finish in `needs_editing`. Other statuses do not change.
   - Cancelling a reprocess job never sets `cancelled` on a production that already has a revision. A production that was `processing` because of the reprocess goes back to `needs_editing`.
8. **Raw diagnostics.** Raw MIDI is uploaded per Basic Pitch stem (`<stem>.raw.mid`). The drum classifier's raw onset count is reported in the stage output as `drum_onsets`.

## File map

| File | Responsibility |
|---|---|
| `internal/jobs/service.go` (modify) | model parameters join the next stage's input hash |
| `internal/packages/separation.go`, `verify.go` (modify) | 3- or 5-stem separation snapshot and v2 manifest check |
| `contracts/manifest_v2.schema.json` (modify) | optional `piano` and `guitar` stems, both or neither |
| `worker/karaoke_worker/separated.py`, `manifest.py` (modify) | 3/5-stem parse, mix and public manifest stems |
| `worker/karaoke_worker/adapters/demucs.py` (modify) | stems per model (`htdemucs_6s` → 6) |
| `worker/karaoke_worker/adapters/pinned_file.py` (create) | pinned-URL, SHA-256-verified cached download |
| `worker/karaoke_worker/adapters/beat_this.py`, `beat_this_inference.py` (create) | Beat This! beats and downbeats in a bounded subprocess |
| `worker/karaoke_worker/score/beatgrid.py` (create) | tempo map, 1/16 grid, quantization, same-pitch cleanup |
| `worker/karaoke_worker/adapters/drum_bands.py` (create) | band-split kick, snare and hi-hat onset classifier |
| `worker/karaoke_worker/adapters/basic_pitch.py` (modify) | optional CLI threshold and frequency options |
| `worker/karaoke_worker/score/stem_presets.py` (create) | per-stem Basic Pitch options and note post-filters |
| `worker/karaoke_worker/score/builder.py` (modify) | `ensemble` layout and explicit tempo map |
| `worker/karaoke_worker/pipeline.py` (modify) | `stem_ensemble` branch, settings, provenance, reuse identity |
| `internal/config/config.go`, `cmd/api/main.go` (modify) | `stem_ensemble`, `PIPELINE_*` allowed lists |
| `internal/productions/{model,service,repository,handler}.go` (modify) | options, reprocess and recognized-lyrics routes |
| `internal/jobs/repository.go` (modify) | `keep_lyrics`, reprocess summary, cancel semantics |
| `web/src/api/pipeline.ts` (create) | options, reprocess and recognized-lyrics client |
| `web/src/productions/ReprocessPanel.tsx` (create), `ProductionPage.tsx` (modify) | reprocess UI |
| `web/src/editor/ReferencePanel.tsx` (modify) | "Распознано при повторной обработке" source |
| `worker/pyproject.toml`, `worker/uv.lock`, `deploy/worker.Dockerfile`, `deploy/docker-compose.yml` (modify) | dependencies, model directory, environment |
| `scripts/evaluate_score_models.py`, `worker/karaoke_worker/score/evaluation.py` (modify) | `stem_ensemble` model and per-drum-class metrics |
| `docs/model-licenses.md`, `docs/score-evaluation.md` (modify) | licenses, hashes, results |

---

### Task 0: Worktree, baseline, spec amendment

**Files:**
- Modify: `docs/superpowers/specs/2026-12-12-score-quality-reprocess-design.md`

- [ ] **Step 1: Create the worktree.** Run in the main checkout:

```bash
git check-ignore -q .worktrees && git worktree add .worktrees/score-quality -b feat/score-quality chore/project-baseline
```

- [ ] **Step 2: Baseline.** Run in the worktree, with the test environment from the controller:

```bash
go vet ./... && go test ./... -count=1
uv run --locked --directory worker pytest -q -m "not slow"
```

Then run WEBTEST with no files. Expected: everything passes. Report any failure before you continue.

- [ ] **Step 3: Amend the spec.** Edit the spec:
  - "Часть 1. Модели": replace the ADTOF row with a row «Собственный классификатор ударных | 3 класса: бочка, малый, хай-хэт | код проекта | — | —», and delete the paragraph about ADTOF's source and license.
  - "Ударные (ADTOF)": rename the section to "Ударные (собственный классификатор)". The table becomes three rows (бочка 36, малый 38, хай-хэт 42). Add one sentence: a hit is detected as a rise of energy in its frequency band (30–150 Hz, 1.5–5 kHz, 7–16 kHz); a hi-hat within 30 ms of a snare is dropped unless it is strong.
  - "Ошибки": codes `model_unavailable`, `model_integrity`, `stem_missing`, `invalid_parameter`.
  - Add a section "## Уточнения после согласования (2026-12-12)" listing amendments 1–8 from this plan, in Russian, one sentence each.

- [ ] **Step 4: Commit.**

```bash
git add docs/superpowers/specs/2026-12-12-score-quality-reprocess-design.md
git commit -m "docs(spec): in-house drum classifier and post-approval clarifications"
```

---

### Task 1: Model parameters join the next stage's input hash

**Files:**
- Modify: `internal/jobs/service.go:309-342` (`nextJob`)
- Test: `internal/jobs/nexthash_test.go` (create; a pure unit test, no database)

- [ ] **Step 1: Write the failing test**

```go
package jobs

import (
	"encoding/json"
	"testing"
)

func TestNextJobHashIncludesModelParameters(t *testing.T) {
	out := json.RawMessage(`{"duration_ms":1000}`)
	mk := func(params string) leased {
		return leased{Kind: "ingest", Input: json.RawMessage(`{"source_key":"sources/p/abc"}`), Parameters: json.RawMessage(params)}
	}
	a, err := nextJob(mk(`{"demucs_model":"htdemucs","whisper_model":"medium","score_transcriber":"basic_pitch","language":"ru"}`), out)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := nextJob(mk(`{"demucs_model":"htdemucs_6s","whisper_model":"medium","score_transcriber":"stem_ensemble","language":"ru"}`), out)
	// keep_lyrics and reprocess only steer revision attachment, never artifacts.
	c, _ := nextJob(mk(`{"language":"ru","score_transcriber":"basic_pitch","whisper_model":"medium","demucs_model":"htdemucs","keep_lyrics":"true","reprocess":"true"}`), out)
	if a.InputHash == b.InputHash {
		t.Fatal("different model parameters must give different stage hashes")
	}
	if a.InputHash != c.InputHash {
		t.Fatal("keep_lyrics/reprocess and key order must not change the stage hash")
	}
	if string(a.Input) != string(b.Input) {
		t.Fatalf("the stage input itself must not change: %s vs %s", a.Input, b.Input)
	}
	legacy, _ := nextJob(mk(`{}`), out)
	empty, _ := nextJob(leased{Kind: "ingest", Input: json.RawMessage(`{"source_key":"sources/p/abc"}`)}, out)
	if legacy.InputHash != empty.InputHash {
		t.Fatal("empty and absent parameters must hash alike")
	}
}
```

- [ ] **Step 2: Run it and confirm it fails.** Run `go test ./internal/jobs/ -run TestNextJobHashIncludesModelParameters -count=1`. Expected: FAIL with "different model parameters must give different stage hashes".

- [ ] **Step 3: Implement.** In `internal/jobs/service.go`, add this above `nextJob`:

```go
// pipelineParamKeys are the job parameters that change what a later pipeline
// stage produces. They join the next stage's input hash, so different model
// choices never share deterministic working keys (and never overwrite the
// stems an older revision's separation snapshot is bound to). keep_lyrics and
// reprocess are deliberately absent: they only steer revision attachment.
var pipelineParamKeys = []string{"demucs_model", "language", "score_transcriber", "whisper_model"}

// paramFingerprint returns the pipelineParamKeys present (non-empty) in raw.
func paramFingerprint(raw json.RawMessage) (map[string]any, error) {
	params := map[string]any{}
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &params); err != nil {
			return nil, err
		}
	}
	out := map[string]any{}
	for _, k := range pipelineParamKeys {
		if v, ok := params[k]; ok && v != nil && v != "" {
			out[k] = v
		}
	}
	return out, nil
}
```

In `nextJob`, replace the hashed document:

```go
	fp, err := paramFingerprint(l.Parameters)
	if err != nil {
		return nil, err
	}
	hashed, err := json.Marshal(map[string]any{"kind": kind, "input": in, "parameters": fp})
```

Update the doc comment of `nextJob` to say: "SHA-256 of the canonical JSON {"input", "kind", "parameters": model fingerprint}".

- [ ] **Step 4: Run the jobs package.** Run `go vet ./... && go test ./internal/jobs/ -count=1`. Expected: PASS.

  If an existing test recomputes the old `{"input","kind"}` formula, change it to call `nextJob`, or add `"parameters": map[string]any{}` for jobs whose parameters are `'{}'`. Never weaken an assertion.

- [ ] **Step 5: Commit.**

```bash
git add internal/jobs/service.go internal/jobs/nexthash_test.go
git commit -m "feat(jobs): model parameters join the next stage input hash"
```

---

### Task 2: 3- or 5-stem separation snapshot and v2 manifest (Go and contract)

**Files:**
- Modify: `internal/packages/separation.go:75-103`
- Modify: `internal/packages/verify.go:263-278`
- Modify: `contracts/manifest_v2.schema.json` (`accompaniment.stems`)
- Modify: `web/src/editor/types.ts:110` (optional `piano`, `guitar`)
- Test: `internal/packages/separation_test.go`, `internal/contracts/manifest_test.go`

- [ ] **Step 1: Write the failing Go tests.** Append to `internal/packages/separation_test.go`:

```go
func sixStemOutput(productionID, inputHash, sha string) map[string]any {
	out := separationOutput(productionID, inputHash, sha)
	out["model"] = "htdemucs_6s"
	for _, name := range []string{"piano", "guitar"} {
		out[name] = map[string]any{
			"kind": "stem_" + name, "mime": "audio/wav", "size_bytes": int64(1), "sha256": sha,
			"storage_key": "productions/" + productionID + "/working/separate/" + inputHash + "/" + name + ".wav",
		}
	}
	return out
}

func TestParseSeparationSnapshotAcceptsSixStemModel(t *testing.T) {
	production, inputHash, sha := "85ed175b-2677-4093-8b61-700fd0c975eb", strings.Repeat("a", 64), strings.Repeat("b", 64)
	got, err := parseSeparationSnapshot(production, inputHash, sha, "htdemucs_6s", sixStemOutput(production, inputHash, sha))
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Stems) != 5 {
		t.Fatalf("stems %#v", got.Stems)
	}
	for _, name := range []string{"drums", "bass", "other", "piano", "guitar"} {
		if got.Stems[name].Kind != "stem_"+name {
			t.Errorf("%s missing: %#v", name, got.Stems[name])
		}
	}
}

func TestParseSeparationSnapshotRejectsHalfOfTheExtraStems(t *testing.T) {
	production, inputHash, sha := "85ed175b-2677-4093-8b61-700fd0c975eb", strings.Repeat("a", 64), strings.Repeat("b", 64)
	for _, drop := range []string{"piano", "guitar"} {
		out := sixStemOutput(production, inputHash, sha)
		delete(out, drop)
		if _, err := parseSeparationSnapshot(production, inputHash, sha, "htdemucs_6s", out); err == nil {
			t.Fatalf("snapshot without %s accepted", drop)
		}
	}
}
```

Append to `internal/contracts/manifest_test.go` (reuse that file's existing valid-v2-manifest helper; if it builds the manifest inline, copy that construction into `v2Manifest()` first):

```go
func TestManifestV2AcceptsFiveStemsAndRejectsOneExtra(t *testing.T) {
	stem := map[string]any{"sha256": strings.Repeat("c", 64), "size_bytes": 10}
	five := v2Manifest()
	five["accompaniment"].(map[string]any)["stems"].(map[string]any)["piano"] = stem
	five["accompaniment"].(map[string]any)["stems"].(map[string]any)["guitar"] = stem
	if _, err := Default().Validate("manifest_v2", mustJSON(t, five)); err != nil {
		t.Fatalf("five stems rejected: %v", err)
	}
	one := v2Manifest()
	one["accompaniment"].(map[string]any)["stems"].(map[string]any)["piano"] = stem
	if _, err := Default().Validate("manifest_v2", mustJSON(t, one)); err == nil {
		t.Fatal("piano without guitar accepted")
	}
}
```

If the file has no `mustJSON` helper, add it:

```go
func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
```

- [ ] **Step 2: Run them and confirm they fail.** Run `go test ./internal/packages/ ./internal/contracts/ -run "SixStem|HalfOfTheExtra|FiveStems" -count=1`. Expected: FAIL.

- [ ] **Step 3: Implement the snapshot.** In `separation.go`, replace the body of `parseSeparationSnapshot` after the model check:

```go
	for key := range output {
		switch key {
		case "model", "vocals", "drums", "bass", "other", "piano", "guitar":
		default:
			return separationSnapshot{}, fmt.Errorf("unexpected separation output %q", key)
		}
	}
	names := []string{"drums", "bass", "other"}
	_, piano := output["piano"]
	_, guitar := output["guitar"]
	switch {
	case piano && guitar:
		names = append(names, "piano", "guitar")
	case piano || guitar:
		return separationSnapshot{}, fmt.Errorf("separation output has only one of piano and guitar")
	}
	for _, name := range names {
```

Keep the existing loop body. Update the function comment to read: "copies drums, bass and other, plus piano and guitar when the model produced both".

- [ ] **Step 4: Implement the verifier.** In `verify.go`, replace the v2 accompaniment block:

```go
		acc := doc.Accompaniment
		names := []string{"drums", "bass", "other"}
		if len(in.Stems) == 5 {
			names = append(names, "piano", "guitar")
		}
		if acc.Mode != in.AccompanimentMode || acc.DemucsModel != in.DemucsModel || acc.MixVersion != in.MixVersion ||
			len(in.Stems) != len(names) || len(acc.Stems) != len(names) {
			return nil, badOutput("the manifest accompaniment does not match the render request")
		}
		for _, name := range names {
```

Keep the loop body unchanged.

- [ ] **Step 5: Implement the schema.** In `contracts/manifest_v2.schema.json`, give `stems` the two optional properties and the both-or-neither rule:

```json
        "stems": {
          "type": "object",
          "required": ["drums", "bass", "other"],
          "additionalProperties": false,
          "properties": {
            "drums": {"$ref": "#/$defs/publicStem"},
            "bass": {"$ref": "#/$defs/publicStem"},
            "other": {"$ref": "#/$defs/publicStem"},
            "piano": {"$ref": "#/$defs/publicStem"},
            "guitar": {"$ref": "#/$defs/publicStem"}
          },
          "dependentRequired": {"piano": ["guitar"], "guitar": ["piano"]}
        }
```

The Go validator (santhosh-tekuri v6, draft 2020-12) and Python `jsonschema` 4 both support `dependentRequired`.

- [ ] **Step 6: Implement the web type.** In `web/src/editor/types.ts` near line 110, add `piano?` and `guitar?` with the same type as `drums` to the manifest `stems` type.

- [ ] **Step 7: Run the tests.** Run `go vet ./... && go test ./internal/packages/ ./internal/contracts/ -count=1`, then WEBTEST with `src/editor`. Expected: PASS.

- [ ] **Step 8: Commit.**

```bash
git add internal/packages/separation.go internal/packages/verify.go internal/packages/separation_test.go contracts/manifest_v2.schema.json internal/contracts/manifest_test.go web/src/editor/types.ts
git commit -m "feat(packages): separated accompaniment accepts piano and guitar stems"
```

---

### Task 3: Worker 3- or 5-stem separated parse, mix and manifest

**Files:**
- Modify: `worker/karaoke_worker/separated.py`
- Modify: `worker/karaoke_worker/manifest.py:112-138`
- Modify: `worker/karaoke_worker/render.py` (module docstring only: "three" becomes "three or five")
- Test: `worker/tests/test_separated.py`, `worker/tests/test_manifest.py`

- [ ] **Step 1: Write the failing tests.** Append to `worker/tests/test_separated.py`:

```python
def five_stem_input():
    job_input = valid_separated_input()
    job_input["demucs_model"] = "htdemucs_6s"
    for i, name in enumerate(("piano", "guitar")):
        job_input["stems"][name] = {
            "kind": f"stem_{name}",
            "storage_key": f"productions/{PRODUCTION_ID}/working/separate/{INPUT_HASH}/{name}.wav",
            "mime": "audio/wav",
            "size_bytes": 200 + i,
            "sha256": hashlib.sha256(name.encode()).hexdigest(),
        }
    return job_input


def test_parser_accepts_five_stems_in_canonical_order():
    spec = parse_separated_input(five_stem_input(), production_id=PRODUCTION_ID)
    assert [s.name for s in spec.stems] == ["drums", "bass", "other", "piano", "guitar"]


@pytest.mark.parametrize("name", ["piano", "guitar"])
def test_parser_rejects_only_one_extra_stem(name):
    job_input = five_stem_input()
    del job_input["stems"][name]
    assert_invalid_input(job_input)


def test_mix_command_sums_five_stems(tmp_path, monkeypatch):
    names = ("drums", "bass", "other", "piano", "guitar")
    paths = {name: tmp_path / f"{name}.wav" for name in names}
    for path in paths.values():
        path.write_bytes(b"fixture")
    calls = []

    def fake_run(command, timeout, cancel_event, **kwargs):
        calls.append(command)
        Path(command[-1]).write_bytes(b"RIFF")
        return subprocess.CompletedProcess(command, 0, b"", b"")

    monkeypatch.setattr(separated, "run_bounded", fake_run)
    monkeypatch.setattr(separated.ffmpeg, "probe", lambda *args, **kwargs: pcm_probe(frames_for(1000)))
    mix_no_vocals(paths, tmp_path / "mix", start_ms=0, duration_ms=1000, timeout=1, cancel_event=None)
    command = calls[0]
    inputs = [command[i + 1] for i, arg in enumerate(command) if arg == "-i"]
    assert inputs == [str(paths[name]) for name in names]
    graph = command[command.index("-filter_complex") + 1]
    assert "[drums][bass][other][piano][guitar]amix=inputs=5:" in graph
    assert "weights=1 1 1 1 1," in graph
```

Append to `worker/tests/test_manifest.py`. The test copies the call shape of the existing `build_manifest_v2` test in that file and passes five stems:

```python
def test_manifest_v2_lists_piano_and_guitar_when_present(tmp_path):
    root = write_package_files(tmp_path)  # reuse the file's existing package-files helper
    stems = {name: {"sha256": hashlib.sha256(name.encode()).hexdigest(), "size_bytes": 10}
             for name in ("drums", "bass", "other", "piano", "guitar")}
    body = manifest.build_manifest_v2(package_id=PACKAGE_ID, revision_id=REVISION_ID, title="t", artist="a", language="ru",
                                      duration_ms=1000, demucs_model="htdemucs_6s", mix_version=MIX_VERSION, stems=stems,
                                      renderer_versions=RENDERER_VERSIONS_V2, root=root)
    assert sorted(body["accompaniment"]["stems"]) == ["bass", "drums", "guitar", "other", "piano"]
```

If the helper and constant names in `test_manifest.py` differ, use the names the file already defines. The assertion stays as written.

- [ ] **Step 2: Run them and confirm they fail.** Run `uv run --locked --directory worker pytest tests/test_separated.py tests/test_manifest.py -q`. Expected: the new tests fail.

- [ ] **Step 3: Implement `separated.py`.** Replace the constants and the stems part of the parser:

```python
BASE_STEMS = ("drums", "bass", "other")
EXTRA_STEMS = ("piano", "guitar")
STEM_NAMES = BASE_STEMS  # the stems every separation has
STEM_SETS = (BASE_STEMS, BASE_STEMS + EXTRA_STEMS)


def stem_set(names) -> tuple[str, ...] | None:
    """The canonical stem order for exactly these names, or None."""
    wanted = set(names)
    return next((s for s in STEM_SETS if set(s) == wanted), None)
```

In `SeparatedSpec`, change to `stems: tuple[StemDescriptor, ...]`. In `parse_separated_input`:

```python
    stems = job_input.get("stems")
    order = stem_set(stems) if isinstance(stems, Mapping) else None
    if order is None or len(stems) != len(order):
        raise _invalid("Separated accompaniment needs exactly drums, bass and other, optionally with both piano and guitar")
```

Loop `for name in order:` instead of `STEM_NAMES`, and return `stems=tuple(descriptors)`.

In `mix_no_vocals`, choose the names from the mapping and build the graph from them:

```python
    names = BASE_STEMS + EXTRA_STEMS if all(n in stems for n in EXTRA_STEMS) else BASE_STEMS
    command = ["ffmpeg", "-nostdin", "-y"]
    for name in names:
        command.extend(["-i", str(stems[name])])
    chains = [
        f"[{i}:a]aresample=44100,aformat=sample_fmts=flt:channel_layouts=stereo,"
        f"atrim=start_sample={start_frames},asetpts=PTS-STARTPTS[{name}]"
        for i, name in enumerate(names)
    ]
    labels = "".join(f"[{name}]" for name in names)
    weights = " ".join("1" for _ in names)
    chains.append(
        f"{labels}amix=inputs={len(names)}:duration=longest:dropout_transition=0:normalize=0:weights={weights},"
        f"alimiter=limit={LIMITER_CEILING}:level=false:attack=5:release=50:latency=true,"
        "aresample=44100,aformat=sample_fmts=s16:channel_layouts=stereo,"
        f"apad=whole_len={frames},atrim=end_sample={frames}[accompaniment]"
    )
```

For three stems the string is byte-identical to before, so the existing exact-graph test must still pass. Update the module and function docstrings: "drums, bass and other (plus piano and guitar from six-stem models)".

- [ ] **Step 4: Implement `manifest.py`.** In `build_manifest_v2`:

```python
    names = ("drums", "bass", "other", "piano", "guitar") if all(n in stems for n in ("piano", "guitar")) else ("drums", "bass", "other")
    public_stems = {name: {"sha256": stems[name]["sha256"], "size_bytes": stems[name]["size_bytes"]} for name in names}
```

- [ ] **Step 5: Run the tests.** Run `uv run --locked --directory worker pytest tests/test_separated.py tests/test_manifest.py tests/test_render_pipeline.py -q`. Expected: PASS.

- [ ] **Step 6: Commit.**

```bash
git add worker/karaoke_worker/separated.py worker/karaoke_worker/manifest.py worker/karaoke_worker/render.py worker/tests/test_separated.py worker/tests/test_manifest.py
git commit -m "feat(worker): separated mix and v2 manifest include piano and guitar stems"
```

---

### Task 4: Demucs stems per model

**Files:**
- Modify: `worker/karaoke_worker/adapters/demucs.py`
- Modify: `worker/karaoke_worker/pipeline.py:361-384` (`_separate`)
- Test: `worker/tests/test_demucs.py`, `worker/tests/test_pipeline.py`

- [ ] **Step 1: Write the failing tests.** Append to `worker/tests/test_demucs.py`:

```python
def test_six_stem_model_returns_piano_and_guitar(tmp_path, monkeypatch):
    src = tmp_path / "working.wav"
    src.write_bytes(b"RIFF")

    def fake_run(command, timeout, cancel_event, **kwargs):
        out = Path(command[command.index("-o") + 1]) / "htdemucs_6s" / "working"
        out.mkdir(parents=True)
        for name in demucs.SIX_STEMS:
            (out / f"{name}.wav").write_bytes(b"RIFF" + name.encode())

    monkeypatch.setattr(demucs, "run_bounded", fake_run)
    stems = demucs.separate(src, tmp_path / "stems", model="htdemucs_6s")
    assert list(stems) == ["vocals", "drums", "bass", "other", "piano", "guitar"]


def test_stems_for_defaults_to_four():
    assert demucs.stems_for("htdemucs") == ("vocals", "drums", "bass", "other")
    assert demucs.stems_for("htdemucs_6s")[-2:] == ("piano", "guitar")
```

In `worker/tests/test_pipeline.py`, change `FakeSeparate.__call__` to write `for name in demucs.stems_for(model):` (add `from karaoke_worker.adapters import demucs`), and append:

```python
def test_separate_six_stem_model_uploads_six_stems(client, storage, settings, ingested, fake_separate):
    job = make_job("separate", input_hash="ce" * 32,
                   input={"source_key": SOURCE_KEY, "ingest": {"working_wav": ingested, "duration_ms": 2000}},
                   parameters={"demucs_model": "htdemucs_6s"})
    _, result = run("separate", client, settings, job)
    assert result.output["model"] == "htdemucs_6s"
    assert {k for k in result.output if k != "model"} == {"vocals", "drums", "bass", "other", "piano", "guitar"}
```

- [ ] **Step 2: Run them and confirm they fail.** Run `uv run --locked --directory worker pytest tests/test_demucs.py tests/test_pipeline.py -q -k "six_stem or stems_for"`. Expected: FAIL (no `SIX_STEMS`).

- [ ] **Step 3: Implement.** In `demucs.py`:

```python
STEMS = ("vocals", "drums", "bass", "other")
SIX_STEMS = STEMS + ("piano", "guitar")
_MODEL_STEMS = {"htdemucs_6s": SIX_STEMS}


def stems_for(model: str) -> tuple[str, ...]:
    """The stems ``model`` writes (htdemucs_6s adds piano and guitar)."""
    return _MODEL_STEMS.get(model, STEMS)
```

In `separate`, loop `for name in stems_for(model):` and update the docstring ("exactly the stems of the model"). In `pipeline._separate`, loop `for name in demucs.stems_for(model):`.

- [ ] **Step 4: Run the tests.** Run `uv run --locked --directory worker pytest tests/test_demucs.py tests/test_pipeline.py -q`. Expected: PASS.

- [ ] **Step 5: Commit.**

```bash
git add worker/karaoke_worker/adapters/demucs.py worker/karaoke_worker/pipeline.py worker/tests/test_demucs.py worker/tests/test_pipeline.py
git commit -m "feat(worker): demucs htdemucs_6s yields piano and guitar stems"
```

---

### Task 5: Pinned downloads and the Beat This! adapter

**Files:**
- Create: `worker/karaoke_worker/adapters/pinned_file.py`
- Create: `worker/karaoke_worker/adapters/beat_this.py`
- Create: `worker/karaoke_worker/adapters/beat_this_inference.py`
- Test: `worker/tests/test_pinned_file.py`, `worker/tests/test_beat_this.py`

- [ ] **Step 1: Record the checkpoint hash.** This is the one network step. In Git Bash, with the official URL from `beat_this/inference.py`:

```bash
d="$(mktemp -d)"; curl -fL --max-time 600 -o "$d/final0.ckpt" "https://cloud.cp.jku.at/public.php/dav/files/7ik4RrBKTS273gp/final0.ckpt" && sha256sum "$d/final0.ckpt" && ls -l "$d/final0.ckpt"
```

Expected: a file of about 78 MB and one SHA-256 line. Keep the hex digest for Step 4 and the file size for Task 17, then delete the directory. Never copy the file into the repository. If the download fails or the size is far from 78 MB, stop and report it.

- [ ] **Step 2: Write the failing tests.** Create `worker/tests/test_pinned_file.py`:

```python
import hashlib

import httpx
import pytest

from karaoke_worker.adapters import pinned_file
from karaoke_worker.adapters.base import StageError

BODY = b"checkpoint bytes"
SHA = hashlib.sha256(BODY).hexdigest()
URL = "https://example.invalid/model.ckpt"


class FakeStream:
    def __init__(self, body, status=200):
        self.body, self.status = body, status

    def __enter__(self):
        return self

    def __exit__(self, *exc):
        return False

    def raise_for_status(self):
        if self.status >= 400:
            raise httpx.HTTPStatusError("bad", request=httpx.Request("GET", URL), response=httpx.Response(self.status))

    def iter_bytes(self, size):
        yield self.body


def test_downloads_verifies_and_caches(tmp_path, monkeypatch):
    calls = []
    monkeypatch.setattr(pinned_file.httpx, "stream", lambda *a, **k: calls.append(a) or FakeStream(BODY))
    path = pinned_file.ensure(URL, SHA, tmp_path / SHA / "model.ckpt", what="Test model")
    assert path.read_bytes() == BODY and len(calls) == 1
    monkeypatch.setattr(pinned_file.httpx, "stream", lambda *a, **k: pytest.fail("verified file must be reused"))
    assert pinned_file.ensure(URL, SHA, tmp_path / SHA / "model.ckpt", what="Test model") == path


def test_wrong_download_is_discarded(tmp_path, monkeypatch):
    monkeypatch.setattr(pinned_file.httpx, "stream", lambda *a, **k: FakeStream(b"other"))
    with pytest.raises(StageError) as err:
        pinned_file.ensure(URL, SHA, tmp_path / "model.ckpt", what="Test model")
    assert err.value.code == "model_integrity"
    assert list(tmp_path.iterdir()) == []


def test_corrupt_cache_is_removed_and_reported(tmp_path, monkeypatch):
    path = tmp_path / "model.ckpt"
    path.write_bytes(b"corrupt")
    with pytest.raises(StageError) as err:
        pinned_file.ensure(URL, SHA, path, what="Test model")
    assert err.value.code == "model_integrity" and not path.exists()


def test_missing_remote_is_model_unavailable(tmp_path, monkeypatch):
    monkeypatch.setattr(pinned_file.httpx, "stream", lambda *a, **k: FakeStream(b"", status=404))
    with pytest.raises(StageError) as err:
        pinned_file.ensure(URL, SHA, tmp_path / "model.ckpt", what="Test model")
    assert (err.value.code, err.value.retryable) == ("model_unavailable", False)
```

Create `worker/tests/test_beat_this.py`:

```python
import json
from pathlib import Path

import pytest

from karaoke_worker.adapters import beat_this
from karaoke_worker.adapters.base import StageError


@pytest.fixture
def installed(monkeypatch, tmp_path):
    ckpt = tmp_path / "final0.ckpt"
    ckpt.write_bytes(b"x")
    monkeypatch.setattr(beat_this, "version", lambda: "1.1.0")
    monkeypatch.setattr(beat_this, "ensure_checkpoint", lambda cache_dir, **kw: ckpt)
    return ckpt


def fake_inference(payload):
    def run(command, timeout, cancel_event, **kwargs):
        Path(command[-1]).write_text(json.dumps(payload), encoding="utf-8")
    return run


def test_track_returns_sorted_unique_beats_in_ms(tmp_path, monkeypatch, installed):
    monkeypatch.setattr(beat_this, "run_bounded", fake_inference({"beats": [1.0, 0.5, 0.5, 9.9], "downbeats": [0.5]}))
    wav = tmp_path / "working.wav"
    wav.write_bytes(b"RIFF")
    result = beat_this.track(wav, tmp_path / "bt", tmp_path / "cache", duration_ms=2000)
    assert result.beats_ms == [500, 1000]  # 9.9 s is past the audio end
    assert result.downbeats_ms == [500]


def test_track_requires_the_package(tmp_path, monkeypatch):
    monkeypatch.setattr(beat_this, "version", lambda: None)
    with pytest.raises(StageError) as err:
        beat_this.track(tmp_path / "w.wav", tmp_path / "bt", tmp_path / "c", duration_ms=1000)
    assert err.value.code == "model_unavailable"


@pytest.mark.parametrize("payload", [{"beats": "x", "downbeats": []}, {"beats": [float("nan")], "downbeats": []}, {"beats": [-1], "downbeats": []}, []])
def test_track_rejects_malformed_output(tmp_path, monkeypatch, installed, payload):
    monkeypatch.setattr(beat_this, "run_bounded", fake_inference(payload))
    with pytest.raises(StageError) as err:
        beat_this.track(tmp_path / "w.wav", tmp_path / "bt", tmp_path / "c", duration_ms=1000)
    assert err.value.code == "invalid_output"
```

- [ ] **Step 3: Run them and confirm they fail.** Run `uv run --locked --directory worker pytest tests/test_pinned_file.py tests/test_beat_this.py -q`. Expected: FAIL (modules missing).

- [ ] **Step 4: Implement `pinned_file.py`.**

```python
"""One pinned model file: official URL, SHA-256-verified, cached, never re-downloaded once verified."""
from __future__ import annotations

import hashlib
import os
import threading
import time
from pathlib import Path

import httpx

from .base import StageError


def _sha256(path: Path) -> str:
    digest = hashlib.sha256()
    with open(path, "rb") as fh:
        for chunk in iter(lambda: fh.read(1 << 20), b""):
            digest.update(chunk)
    return digest.hexdigest()


def _check(cancel_event: threading.Event | None, deadline: float, what: str) -> float:
    if cancel_event is not None and cancel_event.is_set():
        raise StageError("process_cancelled", f"{what} download was cancelled", True)
    remaining = deadline - time.monotonic()
    if remaining <= 0:
        raise StageError("model_download_failed", f"{what} download timed out", True)
    return remaining


def ensure(url: str, sha256: str, path: Path, *, what: str, timeout: float = 300.0,
           cancel_event: threading.Event | None = None) -> Path:
    """Return ``path`` holding exactly the file with ``sha256``, downloading it from ``url`` once."""
    path = Path(path)
    try:
        present = path.exists() or path.is_symlink()
    except OSError:
        raise StageError("model_unavailable", f"The {what} cache could not be accessed", False) from None
    if present:
        try:
            if path.is_file() and not path.is_symlink() and _sha256(path) == sha256:
                return path
            path.unlink()
        except OSError:
            raise StageError("model_unavailable", f"The {what} cache could not be read or cleaned", False) from None
        raise StageError("model_integrity", f"The cached {what} failed SHA-256 verification", False)
    deadline = time.monotonic() + timeout
    _check(cancel_event, deadline, what)
    try:
        path.parent.mkdir(parents=True, exist_ok=True)
    except OSError:
        raise StageError("model_unavailable", f"The {what} cache is not writable", False) from None
    partial = path.with_name(f".{path.name}.{os.getpid()}.tmp")
    try:
        partial.unlink(missing_ok=True)
        with httpx.stream("GET", url, follow_redirects=True, timeout=min(30.0, _check(cancel_event, deadline, what))) as response:
            response.raise_for_status()
            with partial.open("xb") as handle:
                for chunk in response.iter_bytes(1 << 20):
                    _check(cancel_event, deadline, what)
                    handle.write(chunk)
        if _sha256(partial) != sha256:
            raise StageError("model_integrity", f"The downloaded {what} failed SHA-256 verification", False)
        os.replace(partial, path)
        return path
    except httpx.HTTPStatusError as error:
        status = error.response.status_code
        if 400 <= status < 500 and status not in (408, 429):
            raise StageError("model_unavailable", f"The pinned {what} is not available", False) from None
        raise StageError("model_download_failed", f"The pinned {what} could not be downloaded", True) from None
    except httpx.HTTPError:
        raise StageError("model_download_failed", f"The pinned {what} could not be downloaded", True) from None
    except OSError:
        raise StageError("model_unavailable", f"The {what} could not be written to its cache", False) from None
    finally:
        try:
            partial.unlink(missing_ok=True)
        except OSError:
            pass
```

Implement `beat_this.py`. Set `CHECKPOINT_SHA256` to the digest you recorded in Step 1. It must be a 64-character lowercase hex string; the module-level `assert` guards that.

```python
"""Beat This! (CPJKU, MIT code and weights): beats and downbeats on CPU in a bounded subprocess."""
from __future__ import annotations

import json
import math
import os
import re
import sys
import threading
from dataclasses import dataclass
from importlib import metadata
from pathlib import Path

from ..lyrics import seconds_to_ms
from . import pinned_file
from .base import StageError, run_bounded

PACKAGE = "beat-this"
CHECKPOINT_NAME = "final0"
CHECKPOINT_URL = "https://cloud.cp.jku.at/public.php/dav/files/7ik4RrBKTS273gp/final0.ckpt"
CHECKPOINT_SHA256 = "<the 64-hex digest printed in Task 5 Step 1>"
assert re.fullmatch(r"[0-9a-f]{64}", CHECKPOINT_SHA256), "pin the Beat This! checkpoint SHA-256"


@dataclass(frozen=True)
class Beats:
    beats_ms: list[int]
    downbeats_ms: list[int]


def version() -> str | None:
    try:
        return metadata.version(PACKAGE)
    except metadata.PackageNotFoundError:
        return None


def provenance() -> dict:
    return {"beat_this": version(), "checkpoint": CHECKPOINT_NAME, "checkpoint_sha256": CHECKPOINT_SHA256,
            "device": "cpu", "dbn": False}


def ensure_checkpoint(cache_dir: Path, *, timeout: float = 300.0, cancel_event: threading.Event | None = None) -> Path:
    return pinned_file.ensure(CHECKPOINT_URL, CHECKPOINT_SHA256, Path(cache_dir) / CHECKPOINT_SHA256 / f"{CHECKPOINT_NAME}.ckpt",
                              what="Beat This! checkpoint", timeout=timeout, cancel_event=cancel_event)


def _times(raw, duration_ms: int, what: str) -> list[int]:
    if not isinstance(raw, list):
        raise StageError("invalid_output", f"Beat This! {what} are not a list", False)
    out = set()
    for value in raw:
        if isinstance(value, bool) or not isinstance(value, (int, float)) or not math.isfinite(value) or value < 0:
            raise StageError("invalid_output", f"Beat This! produced an invalid {what[:-1]} time", False)
        ms = seconds_to_ms(value)
        if ms < duration_ms:
            out.add(ms)
    return sorted(out)


def track(working: Path, out_dir: Path, cache_dir: Path, *, duration_ms: int, timeout: float = 1800.0,
          download_timeout: float = 300.0, cancel_event: threading.Event | None = None) -> Beats:
    """Beat and downbeat times (integer ms inside the audio) of ``working``."""
    if version() is None:
        raise StageError("model_unavailable", "The pinned beat-this package is not installed", False)
    checkpoint = ensure_checkpoint(cache_dir, timeout=download_timeout, cancel_event=cancel_event)
    out_dir = Path(out_dir)
    out_dir.mkdir(parents=True, exist_ok=True)
    output = out_dir / "beats.json"
    command = [sys.executable, "-m", "karaoke_worker.adapters.beat_this_inference", str(Path(checkpoint).resolve()),
               str(Path(working).resolve()), str(output)]
    run_bounded(command, timeout, cancel_event, env=dict(os.environ, CUDA_VISIBLE_DEVICES="-1"),
                failure_code="beat_tracking_failed")
    try:
        raw = json.loads(output.read_text(encoding="utf-8"))
    except (OSError, UnicodeDecodeError, ValueError):
        raise StageError("invalid_output", "Beat This! did not write valid beats JSON", False) from None
    if not isinstance(raw, dict) or set(raw) != {"beats", "downbeats"}:
        raise StageError("invalid_output", "Beat This! beats JSON has unexpected fields", False)
    return Beats(_times(raw["beats"], duration_ms, "beats"), _times(raw["downbeats"], duration_ms, "downbeats"))
```

Check that `run_bounded` accepts `failure_code`. `mr_mt3.py` already calls it that way. If not, wrap it as `basic_pitch.transcribe` does.

Implement `beat_this_inference.py`:

```python
"""Isolated real-model process for Beat This!; never import this module from fast unit tests."""
from __future__ import annotations

import argparse
import json
import os
from pathlib import Path


def main(argv=None):
    parser = argparse.ArgumentParser()
    parser.add_argument("checkpoint", type=Path)
    parser.add_argument("audio", type=Path)
    parser.add_argument("output", type=Path)
    args = parser.parse_args(argv)
    from beat_this.inference import File2Beats

    file2beats = File2Beats(checkpoint_path=str(args.checkpoint), device="cpu", dbn=False)
    beats, downbeats = file2beats(str(args.audio))
    payload = {"beats": [float(x) for x in beats], "downbeats": [float(x) for x in downbeats]}
    partial = args.output.with_suffix(".partial")
    partial.write_text(json.dumps(payload), encoding="utf-8")
    os.replace(partial, args.output)


if __name__ == "__main__":
    main()
```

`File2Beats` tries `torch.load(path, weights_only=True)` on a local file first, so no download happens in the subprocess.

- [ ] **Step 5: Run the tests.** Run `uv run --locked --directory worker pytest tests/test_pinned_file.py tests/test_beat_this.py -q`. Expected: PASS.

- [ ] **Step 6: Commit.**

```bash
git add worker/karaoke_worker/adapters/pinned_file.py worker/karaoke_worker/adapters/beat_this.py worker/karaoke_worker/adapters/beat_this_inference.py worker/tests/test_pinned_file.py worker/tests/test_beat_this.py
git commit -m "feat(worker): pinned Beat This! beat tracking adapter"
```

---

### Task 6: Beat grid — tempo map and quantization

**Files:**
- Create: `worker/karaoke_worker/score/beatgrid.py`
- Test: `worker/tests/test_beatgrid.py`

- [ ] **Step 1: Write the failing tests.**

```python
import pytest

from karaoke_worker.score import beatgrid


def steady(start, step, count):
    return [start + i * step for i in range(count)]


def test_steady_tempo_with_jitter_is_one_tempo():
    beats = [b + (5 if i % 2 else -5) for i, b in enumerate(steady(1000, 500, 16))]
    tempos = beatgrid.tempo_map(beats)
    assert len(tempos) == 1 and tempos[0]["time_ms"] == 0 and abs(tempos[0]["bpm"] - 120) < 1


def test_sustained_change_adds_a_tempo_at_its_first_beat():
    beats = steady(0, 500, 9) + steady(4400, 400, 8)
    assert beatgrid.tempo_map(beats) == [{"time_ms": 0, "bpm": 120.0}, {"time_ms": 4000, "bpm": 150.0}]


def test_short_deviation_is_ignored():
    beats = steady(0, 500, 8) + [3900, 4300, 4700] + steady(5200, 500, 8)
    assert len(beatgrid.tempo_map(beats)) == 1


def test_tempo_map_needs_two_beats():
    with pytest.raises(ValueError):
        beatgrid.tempo_map([1000])


def test_grid_lines_split_beats_into_sixteenths_and_cover_the_song():
    lines = beatgrid.grid_lines([1000, 1400, 1800], duration_ms=2500)
    assert lines[:4] == [0, 100, 200, 300] and 1000 in lines and 1100 in lines and lines[-1] <= 2500
    assert lines == sorted(set(lines))


def test_quantize_snaps_inside_tolerance_only():
    lines = list(range(0, 2001, 100))
    notes = [{"pitch": 60, "start_ms": 1020, "duration_ms": 180, "velocity": 90},   # 20 ms < 30 ms: snaps
             {"pitch": 62, "start_ms": 1450, "duration_ms": 200, "velocity": 90}]   # 50 ms > 30 ms: stays
    out, moved = beatgrid.quantize_notes(notes, lines, 0.30, duration_ms=2000)
    assert out[0]["start_ms"] == 1000 and out[0]["duration_ms"] == 200
    assert out[1]["start_ms"] == 1450
    assert moved == 1


def test_quantize_keeps_at_least_one_step_and_the_audio_end():
    lines = list(range(0, 1001, 100))
    out, _ = beatgrid.quantize_notes([{"pitch": 60, "start_ms": 995, "duration_ms": 5, "velocity": 90},
                                      {"pitch": 64, "start_ms": 500, "duration_ms": 20, "velocity": 90}], lines, 0.30, duration_ms=1000)
    assert out == [{"pitch": 64, "start_ms": 500, "duration_ms": 100, "velocity": 90}]  # the first started at the end


def test_same_pitch_onsets_merge_and_overlaps_clip():
    lines = list(range(0, 2001, 100))
    notes = [{"pitch": 60, "start_ms": 990, "duration_ms": 300, "velocity": 50},
             {"pitch": 60, "start_ms": 1010, "duration_ms": 100, "velocity": 90},
             {"pitch": 60, "start_ms": 1200, "duration_ms": 300, "velocity": 80}]
    out, _ = beatgrid.quantize_notes(notes, lines, 0.30, duration_ms=2000)
    assert out == [{"pitch": 60, "start_ms": 1000, "duration_ms": 200, "velocity": 50},
                   {"pitch": 60, "start_ms": 1200, "duration_ms": 300, "velocity": 80}]


def test_quantize_onsets_keeps_drum_durations():
    out = beatgrid.quantize_onsets([{"pitch": 36, "start_ms": 1020, "duration_ms": 80, "velocity": 100}],
                                   list(range(0, 2001, 100)), 0.25, duration_ms=2000)
    assert out == [{"pitch": 36, "start_ms": 1000, "duration_ms": 80, "velocity": 100}]
```

- [ ] **Step 2: Run them and confirm they fail.** Run `uv run --locked --directory worker pytest tests/test_beatgrid.py -q`. Expected: FAIL (module missing).

- [ ] **Step 3: Implement.**

```python
"""Beat grid from Beat This! beats: tempo map, sixteenth grid and gentle quantization.

A tempo change is recorded only when the local tempo differs from the
current one by more than TEMPO_CHANGE_RATIO for TEMPO_HOLD_BEATS consecutive
beat intervals. Notes snap to the nearest grid line only when they are
within the snap fraction of the local grid step, so swing and triplets stay
where they were played. After quantization same-pitch notes never share an
onset or overlap (the MIDI export needs that).
"""
from __future__ import annotations

import bisect
import statistics
from typing import Sequence

VERSION = 1
TEMPO_CHANGE_RATIO = 0.02
TEMPO_HOLD_BEATS = 4
GRID_DIVISIONS = 4
SNAP_FRACTION = 0.30
DRUM_SNAP_FRACTION = 0.25


def describe() -> dict:
    return {"version": VERSION, "tempo_change_ratio": TEMPO_CHANGE_RATIO, "tempo_hold_beats": TEMPO_HOLD_BEATS,
            "grid_divisions": GRID_DIVISIONS, "snap_fraction": SNAP_FRACTION, "drum_snap_fraction": DRUM_SNAP_FRACTION}


def _bpm(value: float) -> float:
    return round(min(400.0, max(20.0, value)), 3)


def tempo_map(beats_ms: Sequence[int]) -> list[dict]:
    if len(beats_ms) < 2:
        raise ValueError("tempo_map needs at least two beats")
    intervals = [b - a for a, b in zip(beats_ms, beats_ms[1:])]
    if any(i <= 0 for i in intervals):
        raise ValueError("beats must be strictly increasing")
    local = [60000.0 / i for i in intervals]
    current = statistics.median(local[:TEMPO_HOLD_BEATS])
    tempos = [{"time_ms": 0, "bpm": _bpm(current)}]
    run_start = None
    for i, bpm in enumerate(local):
        if abs(bpm - current) / current <= TEMPO_CHANGE_RATIO:
            run_start = None
            continue
        if run_start is None:
            run_start = i
        if i - run_start + 1 < TEMPO_HOLD_BEATS:
            continue
        candidate = statistics.median(local[run_start:i + 1])
        if abs(candidate - current) / current > TEMPO_CHANGE_RATIO:
            current = candidate
            time_ms = beats_ms[run_start]
            if time_ms > tempos[-1]["time_ms"]:
                tempos.append({"time_ms": time_ms, "bpm": _bpm(current)})
            else:
                tempos[-1]["bpm"] = _bpm(current)
        run_start = None
    merged = [tempos[0]]
    for t in tempos[1:]:
        if t["bpm"] != merged[-1]["bpm"]:
            merged.append(t)
    return merged


def grid_lines(beats_ms: Sequence[int], duration_ms: int, divisions: int = GRID_DIVISIONS) -> list[int]:
    """Sorted unique grid times in [0, duration_ms]; beats extended to cover the whole song."""
    if len(beats_ms) < 2:
        raise ValueError("grid_lines needs at least two beats")
    beats = [float(b) for b in beats_ms]
    first, last = beats[1] - beats[0], beats[-1] - beats[-2]
    while beats[0] > 0:
        beats.insert(0, beats[0] - first)
    while beats[-1] < duration_ms:
        beats.append(beats[-1] + last)
    lines = set()
    for a, b in zip(beats, beats[1:]):
        for j in range(divisions):
            lines.add(int(a + j * (b - a) / divisions + 0.5))
    lines.add(int(beats[-1] + 0.5))
    return sorted(t for t in lines if 0 <= t <= duration_ms)


def _snap(t: int, lines: Sequence[int], fraction: float) -> tuple[int, int]:
    """(snapped time, local grid step); unchanged when outside the tolerance."""
    if len(lines) < 2:
        return t, 0
    i = bisect.bisect_left(lines, t)
    candidates = [j for j in (i - 1, i) if 0 <= j < len(lines)]
    k = min(candidates, key=lambda j: (abs(lines[j] - t), lines[j]))
    step = lines[k + 1] - lines[k] if k + 1 < len(lines) else lines[k] - lines[k - 1]
    return (lines[k] if abs(lines[k] - t) <= fraction * step else t), step


def resolve_same_pitch(notes: list[dict]) -> list[dict]:
    """Merge same-pitch notes sharing an onset (keep the longest, then loudest) and clip same-pitch overlaps."""
    ordered = sorted(notes, key=lambda n: (n["start_ms"], n["pitch"], -n["duration_ms"], -n["velocity"]))
    unique, seen = [], set()
    for n in ordered:
        if (n["start_ms"], n["pitch"]) not in seen:
            seen.add((n["start_ms"], n["pitch"]))
            unique.append(dict(n))
    last_by_pitch: dict[int, dict] = {}
    for n in unique:
        prev = last_by_pitch.get(n["pitch"])
        if prev is not None and prev["start_ms"] + prev["duration_ms"] > n["start_ms"]:
            prev["duration_ms"] = n["start_ms"] - prev["start_ms"]
        last_by_pitch[n["pitch"]] = n
    return [n for n in unique if n["duration_ms"] > 0]


def quantize_notes(notes: Sequence[dict], lines: Sequence[int], fraction: float, *, duration_ms: int) -> tuple[list[dict], int]:
    out, moved = [], 0
    for n in notes:
        start0, end0 = n["start_ms"], n["start_ms"] + n["duration_ms"]
        start, step = _snap(start0, lines, fraction)
        end, _ = _snap(end0, lines, fraction)
        if step:
            end = max(end, start + step)
        end = min(end, duration_ms)
        if start >= duration_ms or end <= start:
            continue
        moved += start != start0 or end != end0
        out.append({**n, "start_ms": start, "duration_ms": end - start})
    return resolve_same_pitch(out), moved


def quantize_onsets(notes: Sequence[dict], lines: Sequence[int], fraction: float, *, duration_ms: int) -> list[dict]:
    out = []
    for n in notes:
        start, _ = _snap(n["start_ms"], lines, fraction)
        if start >= duration_ms:
            continue
        out.append({**n, "start_ms": start, "duration_ms": max(1, min(n["duration_ms"], duration_ms - start))})
    return resolve_same_pitch(out)
```

- [ ] **Step 4: Run the tests.** Run `uv run --locked --directory worker pytest tests/test_beatgrid.py -q`. Expected: PASS. If a hand-computed expectation disagrees with the documented rule, fix the code, not the rule. Change a test only if the arithmetic in the test itself is wrong, and explain why in the commit message.

- [ ] **Step 5: Commit.**

```bash
git add worker/karaoke_worker/score/beatgrid.py worker/tests/test_beatgrid.py
git commit -m "feat(worker): beat grid tempo map and gentle quantization"
```

---

### Task 7: Band-split drum classifier

**Files:**
- Create: `worker/karaoke_worker/adapters/drum_bands.py`
- Test: `worker/tests/test_drum_bands.py`

- [ ] **Step 1: Write the failing tests.**

```python
import numpy as np
import pytest

from karaoke_worker.adapters import drum_bands

SR = drum_bands.SAMPLE_RATE


def burst(kind, at_s, total_s=2.0, seed=0):
    y = np.zeros(int(total_s * SR))
    n = int(0.2 * SR)
    t = np.arange(n) / SR
    rng = np.random.default_rng(seed)
    if kind == "kick":
        sig = np.sin(2 * np.pi * 60 * t) * np.exp(-t / 0.08)
    else:
        lo, hi, decay = {"snare": (1500, 5000, 0.06), "hat": (8000, 15000, 0.03)}[kind]
        spec = np.fft.rfft(rng.standard_normal(n))
        f = np.fft.rfftfreq(n, 1 / SR)
        spec[(f < lo) | (f > hi)] = 0
        sig = np.fft.irfft(spec, n) * np.exp(-t / decay)
        sig /= np.abs(sig).max()
    start = int(at_s * SR)
    y[start:start + n] += 0.8 * sig
    return y


def classes(y):
    return [(t, p) for t, p, _ in drum_bands.detect(y, SR)]


def near(found, want, tol=30):
    return len(found) == len(want) and all(p == wp and abs(t - wt) <= tol for (t, p), (wt, wp) in zip(found, want))


def test_each_band_is_one_class():
    y = burst("kick", 0.25) + burst("snare", 0.75) + burst("hat", 1.25)
    assert near(classes(y), [(250, 36), (750, 38), (1250, 42)])


def test_simultaneous_kick_and_hat_are_both_found():
    found = classes(burst("kick", 0.5) + burst("hat", 0.5, seed=1))
    assert sorted(p for _, p in found) == [36, 42] and all(abs(t - 500) <= 30 for t, _ in found)


def test_silence_has_no_hits():
    assert drum_bands.detect(np.zeros(SR), SR) == []


def test_weak_hat_next_to_snare_is_suppressed():
    hits = {38: [(1000, 0.9)], 42: [(1010, 0.5), (1500, 0.5), (990, 0.95)]}
    assert drum_bands.suppress_hats(hits)[42] == [(1500, 0.5), (990, 0.95)]


def test_drum_notes_maps_strength_to_velocity_and_clips_to_audio(monkeypatch, tmp_path):
    monkeypatch.setattr(drum_bands, "_load", lambda path: (np.zeros(10), SR))
    monkeypatch.setattr(drum_bands, "detect", lambda y, sr: [(100, 36, 1.0), (995, 42, 0.0), (1000, 38, 0.5)])
    notes = drum_bands.drum_notes(tmp_path / "drums.wav", duration_ms=1000)
    assert notes == [{"pitch": 36, "start_ms": 100, "duration_ms": 80, "velocity": 120},
                     {"pitch": 42, "start_ms": 995, "duration_ms": 5, "velocity": 40}]
```

- [ ] **Step 2: Run them and confirm they fail.** Run `uv run --locked --directory worker pytest tests/test_drum_bands.py -q`. Expected: FAIL (module missing).

- [ ] **Step 3: Implement.**

```python
"""In-house drum transcription: energy rises in three frequency bands of the drums stem.

kick 36 = 30-150 Hz, snare 38 = 1.5-5 kHz, closed hi-hat 42 = 7-16 kHz. Each
band's compressed energy flux is normalised per song, peak-picked with a
per-class threshold and minimum gap; a hi-hat within HAT_SNARE_WINDOW_MS of a
snare is snare bleed unless it is at least HAT_KEEP_STRENGTH strong. No model
weights are involved.
"""
from __future__ import annotations

from pathlib import Path

import numpy as np

from .base import StageError

VERSION = 1
SAMPLE_RATE = 44100
N_FFT = 2048
HOP = 441  # 10 ms
BANDS = {36: (30.0, 150.0), 38: (1500.0, 5000.0), 42: (7000.0, 16000.0)}
THRESHOLDS = {36: 0.30, 38: 0.30, 42: 0.25}
MIN_GAP_MS = {36: 60, 38: 60, 42: 40}
PEAK_RADIUS = 3
HAT_SNARE_WINDOW_MS = 30
HAT_KEEP_STRENGTH = 0.8
DRUM_NOTE_MS = 80


def describe() -> dict:
    return {"version": VERSION, "bands": {str(k): list(v) for k, v in BANDS.items()},
            "thresholds": {str(k): v for k, v in THRESHOLDS.items()}, "min_gap_ms": {str(k): v for k, v in MIN_GAP_MS.items()},
            "hat_snare_window_ms": HAT_SNARE_WINDOW_MS, "hat_keep_strength": HAT_KEEP_STRENGTH}


def _frames(y: np.ndarray) -> np.ndarray:
    if len(y) < N_FFT:
        y = np.pad(y, (0, N_FFT - len(y)))
    count = 1 + (len(y) - N_FFT) // HOP
    idx = np.arange(N_FFT)[None, :] + HOP * np.arange(count)[:, None]
    return y[idx] * np.hanning(N_FFT)[None, :]


def band_strengths(y: np.ndarray, sr: int) -> dict[int, np.ndarray]:
    spec = np.abs(np.fft.rfft(_frames(np.asarray(y, dtype=np.float64)), axis=1)) ** 2
    freqs = np.fft.rfftfreq(N_FFT, 1.0 / sr)
    out = {}
    for pitch, (lo, hi) in BANDS.items():
        energy = spec[:, (freqs >= lo) & (freqs < hi)].sum(axis=1)
        peak = float(energy.max()) if len(energy) else 0.0
        if peak <= 0.0:
            out[pitch] = np.zeros(len(energy))
            continue
        c = np.log1p(100.0 * energy / peak)
        flux = np.maximum(0.0, np.diff(c, prepend=c[0]))
        scale = max(float(np.percentile(flux, 99)), 0.5 * float(flux.max()), 1e-9)
        out[pitch] = flux / scale
    return out


def pick_peaks(strength: np.ndarray, threshold: float, min_gap_frames: int) -> list[tuple[int, float]]:
    peaks: list[tuple[int, float]] = []
    for i, v in enumerate(strength):
        if v < threshold:
            continue
        if v < strength[max(0, i - PEAK_RADIUS):i + PEAK_RADIUS + 1].max():
            continue
        if peaks and i - peaks[-1][0] < min_gap_frames:
            if v > peaks[-1][1]:
                peaks[-1] = (i, float(v))
            continue
        peaks.append((i, float(v)))
    return peaks


def suppress_hats(hits: dict[int, list[tuple[int, float]]]) -> dict[int, list[tuple[int, float]]]:
    snares = [t for t, _ in hits.get(38, [])]
    kept = [(t, s) for t, s in hits.get(42, [])
            if s >= HAT_KEEP_STRENGTH or all(abs(t - st) > HAT_SNARE_WINDOW_MS for st in snares)]
    return {**hits, 42: kept}


def detect(y: np.ndarray, sr: int) -> list[tuple[int, int, float]]:
    """Sorted (time_ms, pitch, strength 0..1+) hits; time is the analysis frame centre."""
    frame_ms = HOP * 1000.0 / sr
    centre_ms = N_FFT * 500.0 / sr
    hits = {}
    for pitch, strength in band_strengths(y, sr).items():
        gap = max(1, int(round(MIN_GAP_MS[pitch] / frame_ms)))
        hits[pitch] = [(int(round(i * frame_ms + centre_ms)), v) for i, v in pick_peaks(strength, THRESHOLDS[pitch], gap)]
    hits = suppress_hats(hits)
    return sorted((t, p, s) for p, items in hits.items() for t, s in items)


def _load(path: Path):
    try:
        import librosa
    except ImportError:
        raise StageError("tool_unavailable", "librosa is not installed (install the media extra)", False) from None
    try:
        return librosa.load(str(path), sr=SAMPLE_RATE, mono=True)
    except Exception:
        raise StageError("invalid_input", "The drums stem could not be decoded", False) from None


def drum_notes(path: Path, *, duration_ms: int) -> list[dict]:
    y, sr = _load(path)
    notes = []
    for t, pitch, strength in detect(y, sr):
        if t < 0 or t >= duration_ms:
            continue
        velocity = int(round(40 + 80 * min(1.0, max(0.0, strength))))
        notes.append({"pitch": pitch, "start_ms": t, "duration_ms": min(DRUM_NOTE_MS, duration_ms - t), "velocity": velocity})
    return sorted(notes, key=lambda n: (n["start_ms"], n["pitch"]))
```

- [ ] **Step 4: Run the tests.** Run `uv run --locked --directory worker pytest tests/test_drum_bands.py -q`. Expected: PASS.
  - If a synthetic timing test misses the 30 ms tolerance by a systematic offset, check the frame-centre arithmetic in `detect`.
  - Do not loosen the tolerance.
  - Thresholds may be tuned only if the test signals remain as written, and the change must be recorded in the commit message.

- [ ] **Step 5: Commit.**

```bash
git add worker/karaoke_worker/adapters/drum_bands.py worker/tests/test_drum_bands.py
git commit -m "feat(worker): band-split kick, snare and hi-hat classifier"
```

---

### Task 8: Basic Pitch options and per-stem presets

**Files:**
- Modify: `worker/karaoke_worker/adapters/basic_pitch.py` (`transcribe`)
- Create: `worker/karaoke_worker/score/stem_presets.py`
- Test: `worker/tests/test_basic_pitch.py`, `worker/tests/test_stem_presets.py`

- [ ] **Step 1: Write the failing tests.** Append to `worker/tests/test_basic_pitch.py`. Reuse that file's existing pattern for a fake executable and a fake `run_bounded`; the assertion is what matters:

```python
def test_options_become_cli_flags(tmp_path, monkeypatch):
    seen = []
    monkeypatch.setattr(basic_pitch, "executable", lambda: "basic-pitch")

    def fake_run(command, timeout, cancel_event, **kwargs):
        seen.append(command)
        (Path(command[1]) / "stem_basic_pitch.mid").write_bytes(b"MThd")

    monkeypatch.setattr(basic_pitch, "run_bounded", fake_run)
    stem = tmp_path / "stem.wav"
    stem.write_bytes(b"RIFF")
    opts = basic_pitch.Options(onset_threshold=0.6, frame_threshold=0.4, minimum_note_length_ms=80.0,
                               minimum_frequency=30.0, maximum_frequency=400.0)
    basic_pitch.transcribe(stem, tmp_path / "out", options=opts)
    assert seen[0][-10:] == ["--onset-threshold", "0.6", "--frame-threshold", "0.4", "--minimum-note-length", "80.0",
                             "--minimum-frequency", "30.0", "--maximum-frequency", "400.0"]


def test_default_command_is_unchanged_without_options(tmp_path, monkeypatch):
    seen = []
    monkeypatch.setattr(basic_pitch, "executable", lambda: "basic-pitch")
    monkeypatch.setattr(basic_pitch, "run_bounded",
                        lambda c, t, e, **k: seen.append(c) or (Path(c[1]) / "s_basic_pitch.mid").write_bytes(b"MThd"))
    stem = tmp_path / "s.wav"
    stem.write_bytes(b"RIFF")
    basic_pitch.transcribe(stem, tmp_path / "out")
    assert seen[0][3:] == ["--save-midi", "--save-note-events"]
```

Create `worker/tests/test_stem_presets.py`:

```python
from karaoke_worker.score import stem_presets as sp


def n(pitch, start, dur, vel=90):
    return {"pitch": pitch, "start_ms": start, "duration_ms": dur, "velocity": vel}


def test_monophonic_keeps_the_loudest_and_truncates_by_a_louder_later_note():
    out = sp.monophonic([n(40, 0, 500, 60), n(52, 100, 200, 40), n(43, 300, 400, 100)])
    assert out == [n(40, 0, 300, 60), n(43, 300, 400, 100)]


def test_octave_slip_between_neighbours_is_folded_back():
    out = sp.fix_octaves([n(40, 0, 400), n(52, 400, 100), n(41, 500, 400)])
    assert [x["pitch"] for x in out] == [40, 40, 41]


def test_long_octave_jump_is_kept():
    out = sp.fix_octaves([n(40, 0, 400), n(52, 400, 300), n(41, 700, 400)])
    assert [x["pitch"] for x in out] == [40, 52, 41]


def test_cap_polyphony_drops_the_quietest():
    notes = [n(60 + i, 0, 1000, 50 + i) for i in range(8)]
    out = sp.cap_polyphony(notes, 6)
    assert sorted(x["pitch"] for x in out) == [62, 63, 64, 65, 66, 67]


def test_apply_bass_and_other_presets_report_removals():
    bass, warnings = sp.apply("bass", [n(40, 0, 500, 60), n(52, 100, 200, 40)])
    assert bass == [n(40, 0, 500, 60)] and warnings[0]["code"] == "notes_filtered"
    other, _ = sp.apply("other", [n(60, 0, 500, 10), n(64, 0, 500, 90)])
    assert other == [n(64, 0, 500, 90)]


def test_presets_are_described_for_provenance():
    d = sp.describe()
    assert d["version"] == sp.STEM_PRESETS_VERSION and set(d["stems"]) == {"bass", "guitar", "piano", "other", "vocals"}
```

- [ ] **Step 2: Run them and confirm they fail.** Run `uv run --locked --directory worker pytest tests/test_basic_pitch.py tests/test_stem_presets.py -q`. Expected: the new tests fail.

- [ ] **Step 3: Implement the options.** In `basic_pitch.py`:

```python
from dataclasses import dataclass


@dataclass(frozen=True)
class Options:
    """Basic Pitch CLI thresholds; None keeps the CLI default."""
    onset_threshold: float | None = None
    frame_threshold: float | None = None
    minimum_note_length_ms: float | None = None
    minimum_frequency: float | None = None
    maximum_frequency: float | None = None

    def args(self) -> list[str]:
        flags = (("--onset-threshold", self.onset_threshold), ("--frame-threshold", self.frame_threshold),
                 ("--minimum-note-length", self.minimum_note_length_ms), ("--minimum-frequency", self.minimum_frequency),
                 ("--maximum-frequency", self.maximum_frequency))
        out: list[str] = []
        for flag, value in flags:
            if value is not None:
                out += [flag, str(float(value))]
        return out

    def describe(self) -> dict:
        return {k: v for k, v in self.__dict__.items() if v is not None}
```

Give `transcribe` the keyword `options: Options | None = None`, and build the command as `[exe, str(out_dir), str(stem), "--save-midi", "--save-note-events", *(options.args() if options else [])]`. Task 17 verifies the flag names against `basic-pitch --help` in the image.

- [ ] **Step 4: Implement `score/stem_presets.py`.**

```python
"""Per-stem Basic Pitch options and note post-filters of the stem_ensemble transcriber.

Starting values; tune them with scripts/evaluate_score_models.py and bump
STEM_PRESETS_VERSION on every change (it is part of the score reuse identity).
"""
from __future__ import annotations

from dataclasses import dataclass, field

from ..adapters.basic_pitch import Options

STEM_PRESETS_VERSION = 1
OCTAVE_SLIP_MAX_MS = 150


@dataclass(frozen=True)
class Preset:
    options: Options = field(default_factory=Options)
    mono: bool = False
    octave_fix: bool = False
    min_velocity: int = 0
    max_polyphony: int | None = None
    quantize: bool = True


PRESETS = {
    "bass": Preset(Options(0.6, 0.4, 80.0, 30.0, 400.0), mono=True, octave_fix=True),
    "guitar": Preset(Options(0.55, 0.35, 100.0, 80.0, 1400.0)),
    "piano": Preset(Options(0.5, 0.3, 80.0, 27.0, 4200.0)),
    "other": Preset(Options(0.6, 0.4, 120.0), min_velocity=25, max_polyphony=6),
    "vocals": Preset(Options(), quantize=False),
}


def _key(note):
    return (note["start_ms"], note["pitch"], note["duration_ms"], note["velocity"])


def monophonic(notes: list[dict]) -> list[dict]:
    out: list[dict] = []
    for note in sorted(notes, key=_key):
        if out and note["start_ms"] < out[-1]["start_ms"] + out[-1]["duration_ms"]:
            active = out[-1]
            if note["velocity"] <= active["velocity"]:
                continue
            active["duration_ms"] = note["start_ms"] - active["start_ms"]
            if active["duration_ms"] <= 0:
                out.pop()
        out.append(dict(note))
    return out


def fix_octaves(notes: list[dict]) -> list[dict]:
    out = [dict(x) for x in sorted(notes, key=_key)]
    for i in range(1, len(out) - 1):
        prev, cur, nxt = out[i - 1], out[i], out[i + 1]
        if (cur["duration_ms"] < OCTAVE_SLIP_MAX_MS and abs(cur["pitch"] - prev["pitch"]) == 12
                and abs(cur["pitch"] - nxt["pitch"]) in (11, 12, 13) and abs(prev["pitch"] - nxt["pitch"]) <= 12
                and (prev["pitch"] < cur["pitch"]) == (nxt["pitch"] < cur["pitch"])):
            moved = cur["pitch"] - 12 if prev["pitch"] < cur["pitch"] else cur["pitch"] + 12
            if 0 <= moved <= 127:
                cur["pitch"] = moved
    return out


def cap_polyphony(notes: list[dict], limit: int) -> list[dict]:
    kept: list[dict] = []
    for note in sorted(notes, key=_key):
        active = [k for k in kept if k["start_ms"] + k["duration_ms"] > note["start_ms"]]
        if len(active) < limit:
            kept.append(dict(note))
            continue
        weakest = min([*active, note], key=lambda x: (x["velocity"], x["pitch"]))
        if weakest is note:
            continue
        weakest["duration_ms"] = note["start_ms"] - weakest["start_ms"]
        if weakest["duration_ms"] <= 0:
            kept.remove(weakest)
        kept.append(dict(note))
    return sorted(kept, key=_key)


def apply(stem: str, notes: list[dict]) -> tuple[list[dict], list[dict]]:
    preset = PRESETS[stem]
    out = [dict(x) for x in notes]
    if preset.min_velocity:
        out = [x for x in out if x["velocity"] >= preset.min_velocity]
    if preset.mono:
        out = monophonic(out)
    if preset.octave_fix:
        out = fix_octaves(out)
    if preset.max_polyphony:
        out = cap_polyphony(out, preset.max_polyphony)
    removed = len(notes) - len(out)
    warnings = [{"code": "notes_filtered", "message": f"{stem} stem: {removed} note(s) removed by the {stem} preset"}] if removed else []
    return out, warnings


def describe() -> dict:
    return {"version": STEM_PRESETS_VERSION,
            "stems": {name: {"options": p.options.describe(), "mono": p.mono, "octave_fix": p.octave_fix,
                             "min_velocity": p.min_velocity, "max_polyphony": p.max_polyphony, "quantize": p.quantize}
                      for name, p in PRESETS.items()}}
```

`fix_octaves` accepts a neighbour that is 11, 12 or 13 semitones from the slipped note, so `40 → 52 → 41` folds back. This matches the spec: the neighbours are within an octave of each other and on the same side of the slipped note.

- [ ] **Step 5: Run the tests.** Run `uv run --locked --directory worker pytest tests/test_basic_pitch.py tests/test_stem_presets.py -q`. Expected: PASS.

- [ ] **Step 6: Commit.**

```bash
git add worker/karaoke_worker/adapters/basic_pitch.py worker/karaoke_worker/score/stem_presets.py worker/tests/test_basic_pitch.py worker/tests/test_stem_presets.py
git commit -m "feat(worker): per-stem Basic Pitch options and note filters"
```

---

### Task 9: Builder ensemble layout and tempo map

**Files:**
- Modify: `worker/karaoke_worker/score/builder.py`
- Test: `worker/tests/test_score_builder.py`

- [ ] **Step 1: Write the failing tests.** Append:

```python
def test_ensemble_layout_tracks_channels_and_programs():
    score, _ = builder.build_score(seed="ab" * 32, duration_ms=2000, tempo_bpm=120.0, layout="ensemble",
                                   tempos=[{"time_ms": 0, "bpm": 120.0}, {"time_ms": 1000, "bpm": 150.0}],
                                   stem_notes={"guitar": [{"pitch": 64, "start_ms": 0, "duration_ms": 500, "velocity": 80}]})
    got = [(t["name"], t["channel"], t["program"], t["muted"]) for t in score["tracks"]]
    assert got == [("Bass", 0, 33, False), ("Guitar", 1, 27, False), ("Piano", 3, 0, False), ("Other", 4, 48, False),
                   ("Drums", 9, 0, False), ("Vocal melody (reference)", 2, 53, True)]
    assert score["tempos"] == [{"time_ms": 0, "bpm": 120.0}, {"time_ms": 1000, "bpm": 150.0}]


def test_classic_layout_is_unchanged():
    score, _ = builder.build_score(seed="ab" * 32, duration_ms=2000, tempo_bpm=120.0, stem_notes={})
    assert [t["name"] for t in score["tracks"]] == ["Bass", "Other", "Drums", "Vocal melody (reference)"]
    assert score["tempos"] == [{"time_ms": 0, "bpm": 120.0}]
```

- [ ] **Step 2: Run them and confirm they fail.** Run `uv run --locked --directory worker pytest tests/test_score_builder.py -q`. Expected: FAIL (unexpected keyword `layout`).

- [ ] **Step 3: Implement.** Replace `ROLES` and `_layout`:

```python
ROLES = ("bass", "other", "drums", "vocals")  # classic layout order
ENSEMBLE_ROLES = ("bass", "guitar", "piano", "other", "drums", "vocals")


def _layout(other_program: int, layout: str = "classic") -> dict[str, dict[str, Any]]:
    if layout == "ensemble":
        return {
            "bass": {"name": "Bass", "kind": "pitched", "channel": 0, "program": 33, "muted": False},
            "guitar": {"name": "Guitar", "kind": "pitched", "channel": 1, "program": 27, "muted": False},
            "piano": {"name": "Piano", "kind": "pitched", "channel": 3, "program": 0, "muted": False},
            "other": {"name": "Other", "kind": "pitched", "channel": 4, "program": 48, "muted": False},
            "drums": {"name": "Drums", "kind": "drums", "channel": 9, "program": 0, "muted": False},
            "vocals": {"name": "Vocal melody (reference)", "kind": "pitched", "channel": 2, "program": 53, "muted": True},
        }
    if layout != "classic":
        raise ValueError(f"unknown score layout {layout!r}")
    return {
        "bass": {"name": "Bass", "kind": "pitched", "channel": 0, "program": 33, "muted": False},
        "other": {"name": "Other", "kind": "pitched", "channel": 1, "program": other_program, "muted": False},
        "drums": {"name": "Drums", "kind": "drums", "channel": 9, "program": 0, "muted": False},
        "vocals": {"name": "Vocal melody (reference)", "kind": "pitched", "channel": 2, "program": 53, "muted": True},
    }
```

Change `build_score` to:

```python
def build_score(*, seed: str, duration_ms: int, tempo_bpm: float, stem_notes: Mapping[str, list[dict]],
                other_program: int = 0, layout: str = "classic", tempos: list[dict] | None = None) -> tuple[dict, list[dict]]:
    specs = _layout(other_program, layout)
    roles = ENSEMBLE_ROLES if layout == "ensemble" else ROLES
```

Loop `for role in roles: spec = specs[role]`. Set `"tempos": [dict(t) for t in tempos] if tempos else [{"time_ms": 0, "bpm": tempo_bpm}]`. Extend the module docstring table with the ensemble layout.

- [ ] **Step 4: Run the tests.** Run `uv run --locked --directory worker pytest tests/test_score_builder.py tests/test_midi.py tests/test_musicxml.py -q`. Expected: PASS.

- [ ] **Step 5: Commit.**

```bash
git add worker/karaoke_worker/score/builder.py worker/tests/test_score_builder.py
git commit -m "feat(worker): ensemble score layout with a tempo map"
```

---

### Task 10: Pipeline `stem_ensemble` branch and settings

**Files:**
- Modify: `worker/karaoke_worker/pipeline.py` (Settings, `_score_transcriber`, `_score_model`, `_transcribe_score`, `_score_expect`, module docstring)
- Test: `worker/tests/test_pipeline.py`

- [ ] **Step 1: Write the failing tests.** Append to `worker/tests/test_pipeline.py`:

```python
from karaoke_worker.adapters import basic_pitch, beat_this, drum_bands

ENSEMBLE_PARAMS = {"demucs_model": "htdemucs_6s", "whisper_model": "small", "score_transcriber": "stem_ensemble"}


@pytest.fixture
def separated6(client, settings, ingested, fake_separate):
    job = make_job("separate", input_hash="ce" * 32,
                   input={"source_key": SOURCE_KEY, "ingest": {"working_wav": ingested, "duration_ms": 2000}},
                   parameters={"demucs_model": "htdemucs_6s"})
    _, result = run("separate", client, settings, job)
    return ingested, result.output


@pytest.fixture
def fake_ensemble(monkeypatch):
    calls = {"bp": [], "beats": 0}

    def transcribe(stem, out_dir, *, timeout, cancel_event, options=None):
        out_dir = Path(out_dir)
        out_dir.mkdir(parents=True)
        calls["bp"].append((Path(stem).read_bytes(), options))
        midi = out_dir / "x_basic_pitch.mid"
        midi.write_bytes(b"MThd" + Path(stem).read_bytes())
        return midi

    def read_notes(midi, *, duration_ms):
        name = Path(midi).read_bytes()[len(b"MThdRIFF "):].decode()
        return [{"pitch": {"bass": 40, "guitar": 64, "piano": 60, "other": 67, "vocals": 72}[name],
                 "start_ms": 1020, "duration_ms": 300, "velocity": 90}], []

    def track(working, out_dir, cache_dir, **kwargs):
        calls["beats"] += 1
        return beat_this.Beats([0, 500, 1000, 1500], [0])

    monkeypatch.setattr(basic_pitch, "transcribe", transcribe)
    monkeypatch.setattr(basic_pitch, "read_notes", read_notes)
    monkeypatch.setattr(basic_pitch, "version", lambda: "0.4.0")
    monkeypatch.setattr(beat_this, "track", track)
    monkeypatch.setattr(beat_this, "version", lambda: "1.1.0")
    monkeypatch.setattr(drum_bands, "drum_notes",
                        lambda path, *, duration_ms: [{"pitch": 38, "start_ms": 510, "duration_ms": 80, "velocity": 100}])
    return calls


def test_stem_ensemble_builds_six_tracks_on_the_beat_grid(client, storage, settings, separated6, fake_ensemble):
    _, result = run("transcribe_score", client, settings, score_job(separated6, parameters=ENSEMBLE_PARAMS))
    out = result.output
    assert out["score_transcriber"] == "stem_ensemble" and out["track_count"] == 6
    score = json.loads(storage.objects[out["score"]["storage_key"]])
    by_name = {t["name"]: t for t in score["tracks"]}
    assert by_name["Guitar"]["notes"][0]["start_ms"] == 1000        # quantized (20 ms off a 125 ms step)
    assert by_name["Vocal melody (reference)"]["notes"][0]["start_ms"] == 1020  # vocals never quantized
    assert by_name["Drums"]["notes"][0]["start_ms"] == 500
    assert score["tempos"] == [{"time_ms": 0, "bpm": 120.0}]
    assert {o.describe().get("maximum_frequency") for _, o in fake_ensemble["bp"]} >= {400.0, 1400.0, 4200.0}
    assert sorted(a["storage_key"].rsplit("/", 1)[1] for a in result.assets if a["kind"] == "transcriber_midi") == \
        ["bass.raw.mid", "guitar.raw.mid", "other.raw.mid", "piano.raw.mid", "vocals.raw.mid"]
    assert out["model"]["stem_presets"]["version"] == 1 and out["model"]["beat_this"]["checkpoint"] == "final0"
    assert out["drum_onsets"] == 1


def test_stem_ensemble_requires_six_stem_demucs(client, settings, separated, fake_ensemble):
    with pytest.raises(StageError) as err:
        run("transcribe_score", client, settings,
            score_job(separated, parameters={**ENSEMBLE_PARAMS, "demucs_model": "htdemucs"}))
    assert err.value.code == "invalid_parameter"


def test_stem_ensemble_without_beats_uses_one_tempo_and_warns(client, storage, settings, separated6, fake_ensemble,
                                                              fake_rhythm, monkeypatch):
    monkeypatch.setattr(beat_this, "track", lambda *a, **k: beat_this.Beats([700], []))
    _, result = run("transcribe_score", client, settings, score_job(separated6, parameters=ENSEMBLE_PARAMS))
    score = json.loads(storage.objects[result.output["score"]["storage_key"]])
    assert score["tempos"] == [{"time_ms": 0, "bpm": 128.0}]
    assert "beats_insufficient" in [w["code"] for w in result.warnings]
    assert {t["name"]: t for t in score["tracks"]}["Guitar"]["notes"][0]["start_ms"] == 1020


def test_settings_accept_stem_ensemble():
    assert Settings.from_env({"SCORE_TRANSCRIBER": "stem_ensemble"}).score_transcriber == "stem_ensemble"
```

If `result.warnings` is not a field of `HandlerResult`, read the warnings from `result.output["warnings"]`; the output always carries them.

- [ ] **Step 2: Run them and confirm they fail.** Run `uv run --locked --directory worker pytest tests/test_pipeline.py -q -k "ensemble"`. Expected: FAIL.

- [ ] **Step 3: Implement the settings.** In `Settings`, add:

```python
    beat_this_timeout: float = 1800.0
    beat_this_download_timeout: float = 300.0
    beat_this_cache_dir: Path = Path("/models/beat-this")
```

In `from_env`, change the transcriber check to `if score_transcriber not in ("basic_pitch", "mr_mt3", "stem_ensemble"): raise SystemExit("SCORE_TRANSCRIBER must be basic_pitch, mr_mt3 or stem_ensemble")`. Read `KARAOKE_BEAT_THIS_TIMEOUT_S` and `KARAOKE_BEAT_THIS_DOWNLOAD_TIMEOUT_S` with `positive(...)`, read `KARAOKE_BEAT_THIS_CACHE_DIR` as `mr_mt3_cache_dir` is read, and pass all three to `cls(...)`.

- [ ] **Step 4: Implement the selection and provenance.** Add the imports `beat_this, drum_bands` to the adapters import line and `beatgrid, stem_presets` to the score import line.

```python
TRANSCRIBERS = ("basic_pitch", "mr_mt3", "stem_ensemble")
ENSEMBLE_STEMS = ("bass", "guitar", "piano", "other", "vocals")  # Basic Pitch; drums come from drum_bands


def _score_transcriber(job: Any, settings: Settings) -> str:
    """Select only from the immutable job; missing legacy values always mean Basic Pitch."""
    selected = job.parameters.get("score_transcriber")
    if selected is None or selected == "":
        return "basic_pitch"
    if selected not in TRANSCRIBERS:
        raise StageError("invalid_parameter", "score_transcriber must be basic_pitch, mr_mt3 or stem_ensemble", False)
    if selected == "stem_ensemble" and (job.parameters.get("demucs_model") or settings.demucs_model) != "htdemucs_6s":
        raise StageError("invalid_parameter", "stem_ensemble requires demucs_model htdemucs_6s", False)
    return selected


def _score_model(settings: Settings, transcriber: str) -> dict[str, Any]:
    """Everything besides the input that decides the score: tool versions and layout."""
    if transcriber == "stem_ensemble":
        return {"basic_pitch": basic_pitch.version(), "librosa": rhythm_version(), "score_builder": SCORE_BUILDER_VERSION,
                "layout": "ensemble", "beat_this": beat_this.provenance(), "stem_presets": stem_presets.describe(),
                "drum_bands": drum_bands.describe(), "beatgrid": beatgrid.describe()}
    model = {"basic_pitch": basic_pitch.version(), "librosa": rhythm_version(), "other_program": settings.other_program,
             "score_builder": SCORE_BUILDER_VERSION}
    if transcriber == "mr_mt3":
        model.update(mr_mt3.provenance())
    return model
```

In `_score_expect`, return `None` also when `transcriber == "stem_ensemble" and model["beat_this"]["beat_this"] is None`.

- [ ] **Step 5: Implement the branch.** In `_transcribe_score`:
  - Choose the input stems with `stem_names = demucs.stems_for("htdemucs_6s") if transcriber == "stem_ensemble" else demucs.STEMS`, and build `inputs` from `stem_names`. Call `_score_transcriber` before building `inputs`.
  - Missing piano or guitar artifacts raise `StageError("stem_missing", f"transcribe_score input has no valid {name} stem", False)` when `transcriber == "stem_ensemble"`. Keep `invalid_input` for the classic transcribers.
  - Move `rhythm.estimate_tempo` into the two existing branches (the code is unchanged; only its position moves).
  - Add the new branch before `if transcriber == "mr_mt3":`, and turn the existing `if` into an `elif`:

```python
    if transcriber == "stem_ensemble":
        beats = beat_this.track(local["working"], stage.ws / "beat_this", settings.beat_this_cache_dir, duration_ms=duration_ms,
                                timeout=settings.beat_this_timeout, download_timeout=settings.beat_this_download_timeout,
                                cancel_event=stage.ctx.lease_lost)
        stage.ctx.check()
        lines = None
        if len(beats.beats_ms) >= 2:
            tempos = beatgrid.tempo_map(beats.beats_ms)
            lines = beatgrid.grid_lines(beats.beats_ms, duration_ms)
        else:
            bpm, tempo_warnings = rhythm.estimate_tempo(local["working"])
            tempos = [{"time_ms": 0, "bpm": bpm}]
            warnings += tempo_warnings
            warnings.append({"code": "beats_insufficient", "message": "Beat This! found fewer than two beats; one tempo, no quantization"})
        tempo_bpm = tempos[0]["bpm"]
        stage.checkpoint(20)
        stem_notes: dict[str, list[dict]] = {}
        raw_assets = []
        for i, name in enumerate(ENSEMBLE_STEMS):
            preset = stem_presets.PRESETS[name]
            midi = basic_pitch.transcribe(local[name], stage.ws / "basic_pitch" / name, timeout=settings.basic_pitch_timeout,
                                          cancel_event=stage.ctx.lease_lost, options=preset.options)
            stage.ctx.check()
            notes, stem_warnings = basic_pitch.read_notes(midi, duration_ms=duration_ms)
            warnings += [{"code": w["code"], "message": f"{name} stem: {w['message']}"} for w in stem_warnings]
            raw_assets.append(stage.upload(f"{name}.raw.mid", midi, "audio/midi", "transcriber_midi"))
            notes, preset_warnings = stem_presets.apply(name, notes)
            warnings += preset_warnings
            if lines is not None and preset.quantize:
                notes, _ = beatgrid.quantize_notes(notes, lines, beatgrid.SNAP_FRACTION, duration_ms=duration_ms)
            stem_notes[name] = notes
            stage.checkpoint(25 + 10 * i)
        drums = drum_bands.drum_notes(local["drums"], duration_ms=duration_ms)
        drum_onsets = len(drums)
        if lines is not None:
            drums = beatgrid.quantize_onsets(drums, lines, beatgrid.DRUM_SNAP_FRACTION, duration_ms=duration_ms)
        stem_notes["drums"] = drums
        stage.ctx.check()
        try:
            score, score_warnings = builder.build_score(seed=job.input_hash, duration_ms=duration_ms, tempo_bpm=tempo_bpm,
                                                        stem_notes=stem_notes, layout="ensemble", tempos=tempos)
            paths = builder.write_exports(score, stage.ws / "exports")
        except ValueError:
            raise StageError("invalid_output", "The ensemble score does not satisfy the score contract", False) from None
        warnings += score_warnings
```

  - After the exports upload, append `raw_assets` to `artifacts` the same way `raw_asset` is appended.
  - Treat `stem_ensemble` like `basic_pitch` for `resources` (stage wall time).
  - When the transcriber is `stem_ensemble`, add `output["drum_onsets"] = drum_onsets`.
  - Update the module docstring with a `stem_ensemble` paragraph.

- [ ] **Step 6: Run the worker suite.** Run `uv run --locked --directory worker pytest -q -m "not slow"`. Expected: PASS.

- [ ] **Step 7: Commit.**

```bash
git add worker/karaoke_worker/pipeline.py worker/tests/test_pipeline.py
git commit -m "feat(worker): stem_ensemble score transcriber"
```

---

### Task 11: Config allowed lists and `GET /v1/pipeline/options`

**Files:**
- Modify: `internal/config/config.go` (around lines 54-60 and 281-292)
- Modify: `cmd/api/main.go:127`
- Modify: `internal/productions/model.go`, `service.go`, `handler.go`
- Test: `internal/config/config_test.go`, `internal/productions/options_test.go` (create; no database)

- [ ] **Step 1: Write the failing tests.** Append to `internal/config/config_test.go`. The test sets only the variables it needs, after the file's existing helper that provides a valid base environment. Use whatever that helper is called in the file:

```go
func TestPipelineAllowedLists(t *testing.T) {
	setValidEnv(t) // existing helper name in this file
	t.Setenv("SCORE_TRANSCRIBER", "basic_pitch")
	t.Setenv("PIPELINE_SCORE_TRANSCRIBERS", "basic_pitch, stem_ensemble")
	t.Setenv("PIPELINE_DEMUCS_MODELS", "htdemucs,htdemucs_6s")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(c.PipelineScoreTranscribers, []string{"basic_pitch", "stem_ensemble"}) ||
		!reflect.DeepEqual(c.PipelineDemucsModels, []string{"htdemucs", "htdemucs_6s"}) ||
		!reflect.DeepEqual(c.PipelineWhisperModels, []string{c.WhisperModel}) {
		t.Fatalf("lists %v %v %v", c.PipelineScoreTranscribers, c.PipelineDemucsModels, c.PipelineWhisperModels)
	}
	for name, env := range map[string][2]string{
		"default missing":         {"PIPELINE_SCORE_TRANSCRIBERS", "stem_ensemble"},
		"unknown transcriber":     {"PIPELINE_SCORE_TRANSCRIBERS", "basic_pitch,magic"},
		"ensemble without 6s":     {"PIPELINE_DEMUCS_MODELS", "htdemucs"},
		"bad demucs name":         {"PIPELINE_DEMUCS_MODELS", "htdemucs,Bad Name"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(env[0], env[1])
			if _, err := Load(); err == nil {
				t.Fatal("accepted")
			}
		})
	}
}
```

Create `internal/productions/options_test.go`:

```go
package productions

import (
	"context"
	"reflect"
	"testing"

	"karaoke/internal/auth"
)

func TestPipelineOptionsListsDefaultsAndAllowed(t *testing.T) {
	s := NewService(nil, nil, Options{WhisperModel: "medium", DemucsModel: "htdemucs", ScoreTranscriber: "basic_pitch",
		AllowedDemucsModels: []string{"htdemucs", "htdemucs_6s"}, AllowedScoreTranscribers: []string{"basic_pitch", "stem_ensemble"}})
	got, err := s.PipelineOptions(context.Background(), auth.User{ID: "u", Role: auth.RoleEditor})
	if err != nil {
		t.Fatal(err)
	}
	want := PipelineOptions{
		WhisperModel:     ModelChoice{Default: "medium", Allowed: []string{"medium"}},
		DemucsModel:      ModelChoice{Default: "htdemucs", Allowed: []string{"htdemucs", "htdemucs_6s"}},
		ScoreTranscriber: ModelChoice{Default: "basic_pitch", Allowed: []string{"basic_pitch", "stem_ensemble"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v", got)
	}
	if _, err := s.PipelineOptions(context.Background(), auth.User{ID: "p", Role: "participant"}); err != ErrForbidden {
		t.Fatalf("participant: %v", err)
	}
}
```

If the participant role constant is named differently in `internal/auth`, use that constant.

- [ ] **Step 2: Run them and confirm they fail.** Run `go test ./internal/config/ ./internal/productions/ -run "PipelineAllowed|PipelineOptions" -count=1`. Expected: compile failure or FAIL.

- [ ] **Step 3: Implement the config.** In `config.go`, add the fields after `ScoreTranscriber`:

```go
	// PipelineWhisperModels, PipelineDemucsModels and PipelineScoreTranscribers
	// are what an editor may choose for a manual reprocess
	// (PIPELINE_WHISPER_MODELS, PIPELINE_DEMUCS_MODELS,
	// PIPELINE_SCORE_TRANSCRIBERS; comma-separated, default: just the
	// configured default). Each list contains its default; list only models
	// installed on the worker.
	PipelineWhisperModels     []string
	PipelineDemucsModels      []string
	PipelineScoreTranscribers []string
```

Add the helper:

```go
var scoreTranscribers = map[string]bool{"basic_pitch": true, "mr_mt3": true, "stem_ensemble": true}

func modelList(name, def string, valid func(string) bool) ([]string, error) {
	raw := os.Getenv(name)
	if strings.TrimSpace(raw) == "" {
		return []string{def}, nil
	}
	var out []string
	seen := map[string]bool{}
	for _, part := range strings.Split(raw, ",") {
		v := strings.TrimSpace(part)
		if v == "" || !valid(v) {
			return nil, fmt.Errorf("%s has an invalid entry %q", name, v)
		}
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	if !seen[def] {
		return nil, fmt.Errorf("%s must contain the default %q", name, def)
	}
	return out, nil
}
```

Replace the `SCORE_TRANSCRIBER` check and add the lists:

```go
	c.ScoreTranscriber = withDefault("SCORE_TRANSCRIBER", "basic_pitch")
	if !scoreTranscribers[c.ScoreTranscriber] {
		return Config{}, fmt.Errorf("SCORE_TRANSCRIBER must be basic_pitch, mr_mt3 or stem_ensemble")
	}
	if c.ScoreTranscriber == "stem_ensemble" && c.DemucsModel != "htdemucs_6s" {
		return Config{}, fmt.Errorf("SCORE_TRANSCRIBER=stem_ensemble requires DEMUCS_MODEL=htdemucs_6s")
	}
	if c.PipelineWhisperModels, err = modelList("PIPELINE_WHISPER_MODELS", c.WhisperModel, func(v string) bool {
		return whisperModelRe.MatchString(v) && !strings.Contains(v, "..")
	}); err != nil {
		return Config{}, err
	}
	if c.PipelineDemucsModels, err = modelList("PIPELINE_DEMUCS_MODELS", c.DemucsModel, demucsModelRe.MatchString); err != nil {
		return Config{}, err
	}
	if c.PipelineScoreTranscribers, err = modelList("PIPELINE_SCORE_TRANSCRIBERS", c.ScoreTranscriber, func(v string) bool { return scoreTranscribers[v] }); err != nil {
		return Config{}, err
	}
	if slices.Contains(c.PipelineScoreTranscribers, "stem_ensemble") && !slices.Contains(c.PipelineDemucsModels, "htdemucs_6s") {
		return Config{}, fmt.Errorf("PIPELINE_SCORE_TRANSCRIBERS with stem_ensemble requires htdemucs_6s in PIPELINE_DEMUCS_MODELS")
	}
```

Import `slices`. If `err` is not declared at that point of `Load`, declare it with `var err error`.

- [ ] **Step 4: Implement the service options.** In `productions/model.go`:

```go
// ModelChoice is one reprocess setting: its configured default and what an editor may pick.
type ModelChoice struct {
	Default string   `json:"default"`
	Allowed []string `json:"allowed"`
}

type PipelineOptions struct {
	WhisperModel     ModelChoice `json:"whisper_model"`
	DemucsModel      ModelChoice `json:"demucs_model"`
	ScoreTranscriber ModelChoice `json:"score_transcriber"`
}
```

Add `PipelineOptions(ctx context.Context, actor auth.User) (PipelineOptions, error)` to the `API` interface. Add no-op methods to every test fake that implements `API`, if any exist.

In `service.go`, extend `Options` with `AllowedWhisperModels, AllowedDemucsModels, AllowedScoreTranscribers []string`. At the end of `NewService`'s defaults:

```go
	if len(opts.AllowedWhisperModels) == 0 {
		opts.AllowedWhisperModels = []string{opts.WhisperModel}
	}
	if len(opts.AllowedDemucsModels) == 0 {
		opts.AllowedDemucsModels = []string{opts.DemucsModel}
	}
	if len(opts.AllowedScoreTranscribers) == 0 {
		opts.AllowedScoreTranscribers = []string{opts.ScoreTranscriber}
	}
```

Then add:

```go
// PipelineOptions lists the reprocess choices (admins and editors).
func (s *Service) PipelineOptions(_ context.Context, actor auth.User) (PipelineOptions, error) {
	if !isStaff(actor) {
		return PipelineOptions{}, ErrForbidden
	}
	return PipelineOptions{
		WhisperModel:     ModelChoice{Default: s.opts.WhisperModel, Allowed: slices.Clone(s.opts.AllowedWhisperModels)},
		DemucsModel:      ModelChoice{Default: s.opts.DemucsModel, Allowed: slices.Clone(s.opts.AllowedDemucsModels)},
		ScoreTranscriber: ModelChoice{Default: s.opts.ScoreTranscriber, Allowed: slices.Clone(s.opts.AllowedScoreTranscribers)},
	}, nil
}
```

In `handler.go`, register `mux.Handle("GET /v1/pipeline/options", staff(h.pipelineOptions))` and add:

```go
func (h *Handler) pipelineOptions(w http.ResponseWriter, r *http.Request) {
	o, err := h.api.PipelineOptions(r.Context(), actor(r))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, o)
}
```

`writeError` must map `ErrForbidden` the way the other routes already do; reuse the existing mapping.

In `cmd/api/main.go`, pass `AllowedWhisperModels: cfg.PipelineWhisperModels, AllowedDemucsModels: cfg.PipelineDemucsModels, AllowedScoreTranscribers: cfg.PipelineScoreTranscribers` into `productions.Options`.

- [ ] **Step 5: Run the tests.** Run `go vet ./... && go test ./internal/config/ ./internal/productions/ ./cmd/... -count=1`. Expected: PASS.

- [ ] **Step 6: Commit.**

```bash
git add internal/config cmd/api/main.go internal/productions
git commit -m "feat(api): pipeline model options and stem_ensemble config"
```

---

### Task 12: `POST /v1/productions/{id}/reprocess`

**Files:**
- Modify: `internal/productions/model.go`, `service.go`, `repository.go`, `handler.go`
- Test: `internal/productions/reprocess_test.go` (create; integration, uses `newEnv`)

- [ ] **Step 1: Write the failing tests.**

```go
package productions

import (
	"context"
	"testing"
)

// attached uploads and attaches a source, then finishes its ingest job so no
// pipeline job is active.
func (e *env) attached(t *testing.T) (Production, string) {
	t.Helper()
	u := e.user(t, "editor")
	p := e.production(t, u)
	tk := e.upload(t, u, p, []byte("ID3 reprocess source"))
	if _, err := e.svc.CompleteUpload(context.Background(), u, p.ID, tk.Key); err != nil {
		t.Fatal(err)
	}
	if _, err := e.pool.Exec(context.Background(), `UPDATE jobs SET status='succeeded', completed_at=now() WHERE production_id=$1::uuid`, p.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.pool.Exec(context.Background(), `UPDATE productions SET status='needs_editing' WHERE id=$1::uuid`, p.ID); err != nil {
		t.Fatal(err)
	}
	return p, u.ID
}

func reprocessEnv(t *testing.T) *env {
	e := newEnv(t)
	e.svc.opts.AllowedDemucsModels = []string{"htdemucs", "htdemucs_6s"}
	e.svc.opts.AllowedScoreTranscribers = []string{"basic_pitch", "stem_ensemble"}
	return e
}

func TestReprocessQueuesIngestWithChosenModels(t *testing.T) {
	e := reprocessEnv(t)
	p, uid := e.attached(t)
	actor := e.userByID(t, uid)
	keep := false
	job, err := e.svc.Reprocess(context.Background(), actor, p.ID, ReprocessInput{DemucsModel: "htdemucs_6s", ScoreTranscriber: "stem_ensemble", KeepLyrics: &keep})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"demucs_model": "htdemucs_6s", "score_transcriber": "stem_ensemble", "whisper_model": e.svc.opts.WhisperModel,
		"language": p.Language, "keep_lyrics": "false", "reprocess": "true"}
	for k, v := range want {
		if job.Parameters[k] != v {
			t.Errorf("%s = %q, want %q", k, job.Parameters[k], v)
		}
	}
	if job.Kind != "ingest" || job.Status != "queued" {
		t.Fatalf("job %#v", job)
	}
	if got := e.status(t, p.ID); got != "needs_editing" {
		t.Fatalf("status changed to %s", got)
	}
	if _, err := e.svc.Reprocess(context.Background(), actor, p.ID, ReprocessInput{}); codeOf(err) != "job_active" {
		t.Fatalf("second reprocess: %v", err)
	}
}

func TestReprocessDefaultsKeepLyricsAndRevivesFailedProduction(t *testing.T) {
	e := reprocessEnv(t)
	p, uid := e.attached(t)
	if _, err := e.pool.Exec(context.Background(), `UPDATE productions SET status='failed' WHERE id=$1::uuid`, p.ID); err != nil {
		t.Fatal(err)
	}
	job, err := e.svc.Reprocess(context.Background(), e.userByID(t, uid), p.ID, ReprocessInput{})
	if err != nil {
		t.Fatal(err)
	}
	if job.Parameters["keep_lyrics"] != "true" || job.Parameters["score_transcriber"] != "basic_pitch" {
		t.Fatalf("params %v", job.Parameters)
	}
	if got := e.status(t, p.ID); got != "processing" {
		t.Fatalf("status %s", got)
	}
}

func TestReprocessRejections(t *testing.T) {
	e := reprocessEnv(t)
	p, uid := e.attached(t)
	actor := e.userByID(t, uid)
	cases := map[string]ReprocessInput{
		"invalid_model":       {DemucsModel: "htdemucs_ft"},
		"invalid_combination": {ScoreTranscriber: "stem_ensemble"},
	}
	for code, in := range cases {
		if _, err := e.svc.Reprocess(context.Background(), actor, p.ID, in); codeOf(err) != code {
			t.Errorf("%s: %v", code, err)
		}
	}
	if _, err := e.pool.Exec(context.Background(), `UPDATE sources SET deleted_at=now() WHERE production_id=$1::uuid`, p.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Reprocess(context.Background(), actor, p.ID, ReprocessInput{}); codeOf(err) != "no_source" {
		t.Fatalf("deleted source: %v", err)
	}
	other := e.user(t, "editor")
	if _, err := e.svc.Reprocess(context.Background(), other, p.ID, ReprocessInput{}); err != ErrNotFound {
		t.Fatalf("foreign editor: %v", err)
	}
}
```

Add two helpers in the same test file if `env` lacks them:

```go
func (e *env) status(t *testing.T, id string) string {
	t.Helper()
	var s string
	if err := e.pool.QueryRow(context.Background(), `SELECT status::text FROM productions WHERE id=$1::uuid`, id).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

func (e *env) userByID(t *testing.T, id string) auth.User {
	t.Helper()
	var role string
	if err := e.pool.QueryRow(context.Background(), `SELECT role::text FROM users WHERE id=$1::uuid`, id).Scan(&role); err != nil {
		t.Fatal(err)
	}
	return auth.User{ID: id, Role: role}
}
```

If `auth.User.Role` is a named type, convert it. Import `karaoke/internal/auth`.

- [ ] **Step 2: Run them and confirm they fail.** Run `go test ./internal/productions/ -run Reprocess -count=1`, with the test database and S3 set. Expected: compile failure (no `Reprocess`).

- [ ] **Step 3: Implement the model and service.** In `model.go`:

```go
// ReprocessInput selects the models of a manual full reprocess; empty fields
// mean the configured default and a nil KeepLyrics means true.
type ReprocessInput struct {
	WhisperModel     string `json:"whisper_model"`
	DemucsModel      string `json:"demucs_model"`
	ScoreTranscriber string `json:"score_transcriber"`
	KeepLyrics       *bool  `json:"keep_lyrics"`
}
```

Add `Reprocess(ctx context.Context, actor auth.User, id string, in ReprocessInput) (Job, error)` to `API`.

In `service.go`:

```go
var (
	errNoLiveSource = conflict("no_source", "The production has no source to reprocess")
	errJobActive    = conflict("job_active", "The production is already being processed")
)

func pick(value, def string, allowed []string) (string, error) {
	if value == "" {
		value = def
	}
	if !slices.Contains(allowed, value) {
		return "", invalid("invalid_model", "Model "+value+" is not allowed for reprocessing")
	}
	return value, nil
}

// Reprocess queues a full pipeline run of the live source with the chosen
// models. The result becomes a new draft revision (see jobs attachDraftRevision).
func (s *Service) Reprocess(ctx context.Context, actor auth.User, id string, in ReprocessInput) (Job, error) {
	p, err := s.load(ctx, actor, id)
	if err != nil {
		return Job{}, err
	}
	whisper, err := pick(in.WhisperModel, s.opts.WhisperModel, s.opts.AllowedWhisperModels)
	if err != nil {
		return Job{}, err
	}
	demucs, err := pick(in.DemucsModel, s.opts.DemucsModel, s.opts.AllowedDemucsModels)
	if err != nil {
		return Job{}, err
	}
	score, err := pick(in.ScoreTranscriber, s.opts.ScoreTranscriber, s.opts.AllowedScoreTranscribers)
	if err != nil {
		return Job{}, err
	}
	if score == "stem_ensemble" && demucs != "htdemucs_6s" {
		return Job{}, invalid("invalid_combination", "stem_ensemble needs the htdemucs_6s separation")
	}
	keep := in.KeepLyrics == nil || *in.KeepLyrics
	job, err := s.repo.Reprocess(ctx, p.ID, whisper, demucs, score, keep)
	if errors.Is(err, errNoRows) {
		return Job{}, ErrNotFound
	}
	return job, err
}
```

- [ ] **Step 4: Implement the repository.** In `repository.go`:

```go
// Reprocess enqueues a reprocess ingest job of the live source in one
// transaction holding the production row lock. It refuses a missing source
// (no_source) and an active pipeline or package job (job_active); previews do
// not block. A failed or cancelled production moves to processing so the run
// can finish in needs_editing; other statuses do not change.
func (r *Repository) Reprocess(ctx context.Context, productionID, whisper, demucs, score string, keepLyrics bool) (Job, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return Job{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var status, language string
	err = tx.QueryRow(ctx, `SELECT status::text, language FROM productions WHERE id = $1::uuid FOR UPDATE`, productionID).Scan(&status, &language)
	if errors.Is(err, pgx.ErrNoRows) {
		return Job{}, errNoRows
	}
	if err != nil {
		return Job{}, err
	}
	src, err := liveSource(ctx, tx, productionID)
	if errors.Is(err, errNoRows) {
		return Job{}, errNoLiveSource
	}
	if err != nil {
		return Job{}, err
	}
	var active bool
	if err := tx.QueryRow(ctx, `
SELECT EXISTS (SELECT 1 FROM jobs WHERE production_id = $1::uuid AND status IN ('queued','leased')
  AND kind IN ('ingest','separate','transcribe_lyrics','transcribe_score','render_package'))`, productionID).Scan(&active); err != nil {
		return Job{}, err
	}
	if active {
		return Job{}, errJobActive
	}
	params := ingestParameters(attachment{WhisperModel: whisper, DemucsModel: demucs, ScoreTranscriber: score}, language)
	params["keep_lyrics"] = strconv.FormatBool(keepLyrics)
	params["reprocess"] = "true"
	job, err := scanJob(tx.QueryRow(ctx, `
INSERT INTO jobs (production_id, kind, input_hash, input, parameters) VALUES ($1::uuid, 'ingest', $2, $3, $4)
RETURNING `+jobCols, productionID, src.SHA256, map[string]string{"source_key": src.StorageKey}, params))
	if err != nil {
		var pe *pgconn.PgError
		if errors.As(err, &pe) && pe.Code == "23505" {
			return Job{}, errJobActive
		}
		return Job{}, err
	}
	if status == "failed" || status == "cancelled" {
		if _, err := tx.Exec(ctx, `UPDATE productions SET status = 'processing', last_error = NULL, updated_at = now() WHERE id = $1::uuid`, productionID); err != nil {
			return Job{}, err
		}
	}
	return job, tx.Commit(ctx)
}
```

Import `strconv` and `github.com/jackc/pgx/v5/pgconn` if they are missing. Move the `errNoLiveSource`/`errJobActive` declarations here if that suits the package layout better; they are package-level either way.

- [ ] **Step 5: Implement the handler.** Register `mux.Handle("POST /v1/productions/{id}/reprocess", staff(h.reprocess))`:

```go
func (h *Handler) reprocess(w http.ResponseWriter, r *http.Request) {
	var in ReprocessInput
	if !decode(w, r, &in) {
		return
	}
	job, err := h.api.Reprocess(r.Context(), actor(r), r.PathValue("id"), in)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusAccepted, job)
}
```

- [ ] **Step 6: Run the tests.** Run `go vet ./... && go test ./internal/productions/ -count=1`. Expected: PASS.

- [ ] **Step 7: Commit.**

```bash
git add internal/productions
git commit -m "feat(api): manual full reprocess of a production's live source"
```

---

### Task 13: Keep current lyrics, reprocess summary, cancel semantics

**Files:**
- Modify: `internal/jobs/repository.go` (`attachDraftRevision` around lines 567-628, `cancel` around lines 762-786)
- Test: `internal/jobs/reprocess_test.go` (create; integration)

- [ ] **Step 1: Write the failing tests.**

```go
package jobs

import (
	"context"
	"strings"
	"testing"
)

// enqueueScoreWith is enqueueScore with explicit job parameters.
func (e *env) enqueueScoreWith(t *testing.T, p prod, lyrics []byte, params string) string {
	t.Helper()
	id := e.enqueueScore(t, p, lyrics)
	if _, err := e.pool.Exec(context.Background(), `UPDATE jobs SET parameters = $2::jsonb WHERE id = $1::uuid`, id, params); err != nil {
		t.Fatal(err)
	}
	return id
}

const reprocessParams = `{"demucs_model":"htdemucs_6s","score_transcriber":"stem_ensemble","whisper_model":"medium","reprocess":"true","keep_lyrics":"%s"}`

func TestReprocessKeepsCurrentLyrics(t *testing.T) {
	e := newEnv(t)
	owner := e.user(t, "editor")
	p := e.production(t, owner)
	if err := e.completeScore(t, p, e.enqueueScore(t, p, testLyrics("Edited")), testScore(60)); err != nil {
		t.Fatal(err)
	}
	id := e.enqueueScoreWith(t, p, testLyrics("Recognized"), strings.Replace(reprocessParams, "%s", "true", 1))
	if err := e.completeScore(t, p, id, testScore(62)); err != nil {
		t.Fatal(err)
	}
	revs := e.revisions(t, p.ID)
	last := revs[len(revs)-1]
	if !jsonEqual(t, last.Lyrics, testLyrics("Edited")) || !jsonEqual(t, last.Score, testScore(62)) {
		t.Fatalf("lyrics %v score %v", last.Lyrics, last.Score)
	}
	if last.Summary != "Повторная обработка: demucs=htdemucs_6s, score=stem_ensemble, whisper=medium, текст сохранён" {
		t.Fatalf("summary %q", last.Summary)
	}
}

func TestReprocessWithoutKeepUsesRecognizedLyrics(t *testing.T) {
	e := newEnv(t)
	owner := e.user(t, "editor")
	p := e.production(t, owner)
	if err := e.completeScore(t, p, e.enqueueScore(t, p, testLyrics("Edited")), testScore(60)); err != nil {
		t.Fatal(err)
	}
	id := e.enqueueScoreWith(t, p, testLyrics("Recognized"), strings.Replace(reprocessParams, "%s", "false", 1))
	if err := e.completeScore(t, p, id, testScore(60)); err != nil {
		t.Fatal(err)
	}
	last := e.revisions(t, p.ID)[len(e.revisions(t, p.ID))-1]
	if !jsonEqual(t, last.Lyrics, testLyrics("Recognized")) || !strings.HasSuffix(last.Summary, "текст новый") {
		t.Fatalf("lyrics %v summary %q", last.Lyrics, last.Summary)
	}
}

func TestCancellingReprocessKeepsAnEditableProduction(t *testing.T) {
	e := newEnv(t)
	owner := e.user(t, "editor")
	p := e.production(t, owner)
	if err := e.completeScore(t, p, e.enqueueScore(t, p, testLyrics("Edited")), testScore(60)); err != nil {
		t.Fatal(err)
	}
	id := e.enqueueScoreWith(t, p, testLyrics("x"), strings.Replace(reprocessParams, "%s", "true", 1))
	if _, err := e.svc.Cancel(context.Background(), owner, id); err != nil {
		t.Fatal(err)
	}
	if status, _ := e.productionStatus(t, p.ID); status != "needs_editing" {
		t.Fatalf("status %s", status)
	}
	// A reprocess that revived a failed production returns it to needs_editing on cancel.
	if _, err := e.pool.Exec(context.Background(), `UPDATE productions SET status='processing' WHERE id=$1::uuid`, p.ID); err != nil {
		t.Fatal(err)
	}
	id2 := e.enqueueScoreWith(t, p, testLyrics("y"), strings.Replace(reprocessParams, "%s", "true", 1))
	if _, err := e.svc.Cancel(context.Background(), owner, id2); err != nil {
		t.Fatal(err)
	}
	if status, _ := e.productionStatus(t, p.ID); status != "needs_editing" {
		t.Fatalf("revived status %s", status)
	}
}
```

The first `completeScore` leaves the production in `needs_editing`, because `e.production` creates it in `processing`. If the existing helpers differ (for example `productionStatus` returns other values), adapt the helper calls but keep the asserted statuses.

- [ ] **Step 2: Run them and confirm they fail.** Run `go test ./internal/jobs/ -run "Reprocess|CancellingReprocess" -count=1`. Expected: FAIL.

- [ ] **Step 3: Implement the attachment.** In `repository.go`, add:

```go
// reprocessParams are the job parameters attachDraftRevision and cancel read.
type reprocessParams struct {
	Reprocess        string `json:"reprocess"`
	KeepLyrics       string `json:"keep_lyrics"`
	DemucsModel      string `json:"demucs_model"`
	ScoreTranscriber string `json:"score_transcriber"`
	WhisperModel     string `json:"whisper_model"`
}

func parseReprocess(raw json.RawMessage) reprocessParams {
	var p reprocessParams
	_ = json.Unmarshal(raw, &p)
	return p
}

func reprocessSummary(p reprocessParams) string {
	lyrics := "текст новый"
	if p.KeepLyrics == "true" {
		lyrics = "текст сохранён"
	}
	return fmt.Sprintf("Повторная обработка: demucs=%s, score=%s, whisper=%s, %s", p.DemucsModel, p.ScoreTranscriber, p.WhisperModel, lyrics)
}
```

In `attachDraftRevision`, after the `current` query and before `if current == nil`:

```go
	rp := parseReprocess(l.Parameters)
	summary := newSourceSummary
	if rp.Reprocess == "true" {
		summary = reprocessSummary(rp)
		if rp.KeepLyrics == "true" && current != nil {
			var kept []byte
			if err := tx.QueryRow(ctx, `SELECT lyrics FROM revisions WHERE id = $1::uuid`, *current).Scan(&kept); err != nil {
				return err
			}
			d.Lyrics = kept
		}
	}
```

In the child INSERT, pass `summary` instead of `newSourceSummary`. Extend the doc comment: "A reprocess job (parameters reprocess=true) uses a summary naming its models, and with keep_lyrics=true it takes the lyrics of the current revision instead of the recognized lyrics."

- [ ] **Step 4: Implement cancel.** In `cancel`, replace the pipeline status update:

```go
		if pipelineKinds[kind] {
			var params []byte
			if err := tx.QueryRow(ctx, `SELECT parameters FROM jobs WHERE id = $1::uuid`, id).Scan(&params); err != nil {
				return Job{}, err
			}
			if parseReprocess(params).Reprocess == "true" {
				// A reprocess never cancels an editable production: one it revived
				// to processing goes back to needs_editing (or cancelled without any revision).
				if _, err := tx.Exec(ctx, `
UPDATE productions SET status = CASE WHEN current_revision_id IS NULL THEN 'cancelled'::production_status ELSE 'needs_editing'::production_status END,
  updated_at = now()
WHERE id = $1::uuid AND status = 'processing'`, productionID); err != nil {
					return Job{}, err
				}
			} else if _, err := tx.Exec(ctx, `UPDATE productions SET status = 'cancelled', updated_at = now() WHERE id = $1::uuid AND status <> 'published'`, productionID); err != nil {
				return Job{}, err
			}
		}
```

- [ ] **Step 5: Run the tests.** Run `go vet ./... && go test ./internal/jobs/ -count=1`. Expected: PASS.

- [ ] **Step 6: Commit.**

```bash
git add internal/jobs/repository.go internal/jobs/reprocess_test.go
git commit -m "feat(jobs): reprocess keeps current lyrics and never cancels an editable production"
```

---

### Task 14: `GET /v1/productions/{id}/recognized-lyrics`

**Files:**
- Modify: `internal/productions/model.go`, `service.go`, `repository.go`, `handler.go`
- Test: `internal/productions/recognized_test.go` (create; integration)

- [ ] **Step 1: Write the failing test.**

```go
package productions

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"testing"
)

func (e *env) finishedLyricsJob(t *testing.T, p Production, keep string, lines ...string) {
	t.Helper()
	var ls []map[string]any
	for i, text := range lines {
		ls = append(ls, map[string]any{"id": newUUIDForTest(t), "text": text, "start_ms": i * 1000, "end_ms": i*1000 + 900,
			"confidence": 0.9, "words": []any{}})
	}
	doc, _ := json.Marshal(map[string]any{"schema_version": 1, "duration_ms": 9000, "language": "ru", "lines": ls})
	sum := sha256.Sum256(doc)
	key := "productions/" + p.ID + "/working/transcribe_lyrics/" + hex.EncodeToString(sum[:]) + "/lyrics.json"
	e.put(t, key, "application/json", doc) // see Step 3 note
	e.keys = append(e.keys, key)
	var src struct{ key string }
	if err := e.pool.QueryRow(context.Background(), `SELECT s.storage_key FROM sources s JOIN productions p ON p.source_id = s.id WHERE p.id=$1::uuid`, p.ID).Scan(&src.key); err != nil {
		t.Fatal(err)
	}
	out, _ := json.Marshal(map[string]any{"lyrics": map[string]any{"kind": "lyrics", "storage_key": key, "mime": "application/json",
		"size_bytes": len(doc), "sha256": hex.EncodeToString(sum[:])}})
	in, _ := json.Marshal(map[string]any{"source_key": src.key})
	params, _ := json.Marshal(map[string]string{"reprocess": "true", "keep_lyrics": keep})
	if _, err := e.pool.Exec(context.Background(), `
INSERT INTO jobs (production_id, kind, status, input_hash, input, parameters, output, completed_at)
VALUES ($1::uuid, 'transcribe_lyrics', 'succeeded', $2, $3, $4, $5, now())`, p.ID, hex.EncodeToString(sum[:]), in, params, out); err != nil {
		t.Fatal(err)
	}
}

func TestRecognizedLyricsReturnsTheLatestKeptReprocessText(t *testing.T) {
	e := reprocessEnv(t)
	p, uid := e.attached(t)
	actor := e.userByID(t, uid)
	if _, err := e.svc.RecognizedLyrics(context.Background(), actor, p.ID); codeOf(err) != "recognized_lyrics_not_found" {
		t.Fatalf("before any reprocess: %v", err)
	}
	e.finishedLyricsJob(t, p, "false", "Не тот")
	e.finishedLyricsJob(t, p, "true", "Первая строка", "Вторая строка")
	got, err := e.svc.RecognizedLyrics(context.Background(), actor, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal([]byte(got.Text), []byte("Первая строка\nВторая строка")) {
		t.Fatalf("text %q", got.Text)
	}
}
```

- [ ] **Step 2: Run it and confirm it fails.** Run `go test ./internal/productions/ -run RecognizedLyrics -count=1`. Expected: compile failure.

- [ ] **Step 3: Implement.**

Test helper: if `env` has no `put`, add one in the test file that writes the object through the same S3 client the tests already use (`e.store`). Use the same call `integrity_test.go`'s `overwrite` uses: copy its body with the key, content type and body as arguments.

In `model.go`:

```go
// RecognizedLyrics is the plain text of the newest reprocess run that kept
// the edited lyrics: what speech recognition heard, one line per lyrics line.
type RecognizedLyrics struct {
	Text string `json:"text"`
}
```

Add `RecognizedLyrics(ctx context.Context, actor auth.User, id string) (RecognizedLyrics, error)` to `API`.

In `repository.go`:

```go
// recognizedLyricsAsset returns the lyrics artifact of the newest succeeded
// transcribe_lyrics job of a keep_lyrics reprocess of the live source.
func (r *Repository) recognizedLyricsAsset(ctx context.Context, productionID string) (key, sha string, size int64, err error) {
	err = r.pool.QueryRow(ctx, `
SELECT j.output->'lyrics'->>'storage_key', j.output->'lyrics'->>'sha256', (j.output->'lyrics'->>'size_bytes')::bigint
FROM jobs j
JOIN productions p ON p.id = j.production_id
JOIN sources s ON s.id = p.source_id AND s.deleted_at IS NULL
WHERE j.production_id = $1::uuid AND j.kind = 'transcribe_lyrics' AND j.status = 'succeeded'
  AND j.parameters->>'reprocess' = 'true' AND j.parameters->>'keep_lyrics' = 'true'
  AND j.input->>'source_key' = s.storage_key
ORDER BY j.completed_at DESC NULLS LAST, j.created_at DESC
LIMIT 1`, productionID).Scan(&key, &sha, &size)
	if errors.Is(err, pgx.ErrNoRows) {
		err = errNoRows
	}
	return key, sha, size, err
}
```

In `service.go`:

```go
const maxRecognizedLyricsBytes = 16 << 20

var errNoRecognizedLyrics = &Error{Kind: KindNotFound, Code: "recognized_lyrics_not_found", Message: "No reprocess has kept edited lyrics yet"}

func (s *Service) RecognizedLyrics(ctx context.Context, actor auth.User, id string) (RecognizedLyrics, error) {
	p, err := s.load(ctx, actor, id)
	if err != nil {
		return RecognizedLyrics{}, err
	}
	key, sum, size, err := s.repo.recognizedLyricsAsset(ctx, p.ID)
	if errors.Is(err, errNoRows) {
		return RecognizedLyrics{}, errNoRecognizedLyrics
	}
	if err != nil {
		return RecognizedLyrics{}, err
	}
	if !strings.HasPrefix(key, "productions/"+p.ID+"/working/transcribe_lyrics/") || size <= 0 || size > maxRecognizedLyricsBytes {
		return RecognizedLyrics{}, errNoRecognizedLyrics
	}
	rc, err := s.store.Open(ctx, key, "")
	if errors.Is(err, storage.ErrNotFound) {
		return RecognizedLyrics{}, errNoRecognizedLyrics
	}
	if err != nil {
		return RecognizedLyrics{}, err
	}
	defer rc.Close()
	body, err := io.ReadAll(io.LimitReader(rc, maxRecognizedLyricsBytes+1))
	if err != nil {
		return RecognizedLyrics{}, err
	}
	digest := sha256.Sum256(body)
	if int64(len(body)) != size || hex.EncodeToString(digest[:]) != sum {
		return RecognizedLyrics{}, errNoRecognizedLyrics
	}
	var doc struct {
		Lines []struct {
			Text string `json:"text"`
		} `json:"lines"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return RecognizedLyrics{}, errNoRecognizedLyrics
	}
	lines := make([]string, 0, len(doc.Lines))
	for _, l := range doc.Lines {
		lines = append(lines, l.Text)
	}
	return RecognizedLyrics{Text: strings.Join(lines, "\n")}, nil
}
```

Import `crypto/sha256`, `encoding/hex` and `encoding/json` as needed. In `handler.go`, register `mux.Handle("GET /v1/productions/{id}/recognized-lyrics", staff(h.recognizedLyrics))`. The handler mirrors `get`: it calls `h.api.RecognizedLyrics` and responds 200 with the JSON. Add the header `Cache-Control: no-store` before writing.

- [ ] **Step 4: Run the tests.** Run `go vet ./... && go test ./internal/productions/ -count=1`. Expected: PASS.

- [ ] **Step 5: Commit.**

```bash
git add internal/productions
git commit -m "feat(api): recognized lyrics of the latest keep-lyrics reprocess"
```

---

### Task 15: Web reprocess panel

**Files:**
- Create: `web/src/api/pipeline.ts`, `web/src/api/pipeline.test.ts`
- Create: `web/src/productions/ReprocessPanel.tsx`, `web/src/productions/ReprocessPanel.test.tsx`
- Modify: `web/src/productions/ProductionPage.tsx`

- [ ] **Step 1: Write the failing tests.** Create `web/src/api/pipeline.test.ts`:

```ts
import { afterEach, describe, expect, it, vi } from 'vitest'
import { callsTo, stubFetch } from '../test/fetchRoutes'
import { getPipelineOptions, getRecognizedLyrics, reprocessProduction } from './pipeline'

const P = '11111111-1111-4111-8111-111111111111'

afterEach(() => vi.unstubAllGlobals())

describe('pipeline api', () => {
  it('reads options and posts a reprocess', async () => {
    const opts = { whisper_model: { default: 'medium', allowed: ['medium'] }, demucs_model: { default: 'htdemucs', allowed: ['htdemucs', 'htdemucs_6s'] },
      score_transcriber: { default: 'basic_pitch', allowed: ['basic_pitch', 'stem_ensemble'] } }
    const mock = stubFetch({ 'GET /v1/pipeline/options': { status: 200, body: opts },
      [`POST /v1/productions/${P}/reprocess`]: { status: 202, body: { id: 'j1', kind: 'ingest', status: 'queued' } } })
    expect(await getPipelineOptions()).toEqual(opts)
    await reprocessProduction(P, { whisper_model: 'medium', demucs_model: 'htdemucs_6s', score_transcriber: 'stem_ensemble', keep_lyrics: true })
    const [, init] = callsTo(mock, 'POST', `/v1/productions/${P}/reprocess`)[0]
    expect(JSON.parse(String(init?.body))).toEqual({ whisper_model: 'medium', demucs_model: 'htdemucs_6s', score_transcriber: 'stem_ensemble', keep_lyrics: true })
  })

  it('treats a missing recognized text as null', async () => {
    stubFetch({ [`GET /v1/productions/${P}/recognized-lyrics`]: { status: 404, body: { code: 'recognized_lyrics_not_found', message: 'x' } } })
    expect(await getRecognizedLyrics(P)).toBeNull()
  })
})
```

Create `web/src/productions/ReprocessPanel.test.tsx`:

```tsx
import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { callsTo, stubFetch } from '../test/fetchRoutes'
import { ReprocessPanel } from './ReprocessPanel'

const P = '11111111-1111-4111-8111-111111111111'
const OPTIONS = { whisper_model: { default: 'medium', allowed: ['small', 'medium'] }, demucs_model: { default: 'htdemucs', allowed: ['htdemucs', 'htdemucs_6s'] },
  score_transcriber: { default: 'basic_pitch', allowed: ['basic_pitch', 'stem_ensemble'] } }

afterEach(() => vi.unstubAllGlobals())

describe('ReprocessPanel', () => {
  it('starts a reprocess with the chosen models and keeps lyrics by default', async () => {
    const started = vi.fn()
    const mock = stubFetch({ 'GET /v1/pipeline/options': { status: 200, body: OPTIONS },
      [`POST /v1/productions/${P}/reprocess`]: { status: 202, body: { id: 'j1', kind: 'ingest', status: 'queued' } } })
    render(<ReprocessPanel productionId={P} onStarted={started} />)
    await userEvent.click(screen.getByRole('button', { name: 'Повторная обработка' }))
    await userEvent.selectOptions(await screen.findByLabelText('Разделение (Demucs)'), 'htdemucs_6s')
    await userEvent.selectOptions(screen.getByLabelText('Распознавание нот'), 'stem_ensemble')
    expect(screen.getByLabelText('Сохранить текущий текст')).toBeChecked()
    await userEvent.click(screen.getByRole('button', { name: 'Запустить' }))
    const [, init] = callsTo(mock, 'POST', `/v1/productions/${P}/reprocess`)[0]
    expect(JSON.parse(String(init?.body))).toEqual({ whisper_model: 'medium', demucs_model: 'htdemucs_6s', score_transcriber: 'stem_ensemble', keep_lyrics: true })
    expect(started).toHaveBeenCalled()
    expect(await screen.findByRole('status')).toHaveTextContent('Повторная обработка запущена')
  })

  it('selecting stem_ensemble switches separation to htdemucs_6s', async () => {
    stubFetch({ 'GET /v1/pipeline/options': { status: 200, body: OPTIONS } })
    render(<ReprocessPanel productionId={P} onStarted={() => {}} />)
    await userEvent.click(screen.getByRole('button', { name: 'Повторная обработка' }))
    await userEvent.selectOptions(await screen.findByLabelText('Распознавание нот'), 'stem_ensemble')
    expect(screen.getByLabelText('Разделение (Demucs)')).toHaveValue('htdemucs_6s')
  })

  it('explains a busy production', async () => {
    stubFetch({ 'GET /v1/pipeline/options': { status: 200, body: OPTIONS },
      [`POST /v1/productions/${P}/reprocess`]: { status: 409, body: { code: 'job_active', message: 'busy' } } })
    render(<ReprocessPanel productionId={P} onStarted={() => {}} />)
    await userEvent.click(screen.getByRole('button', { name: 'Повторная обработка' }))
    await userEvent.click(await screen.findByRole('button', { name: 'Запустить' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('Уже идёт обработка — дождитесь её окончания')
  })
})
```

If `@testing-library/user-event` is not a dependency (check `web/package.json`), use `fireEvent` from `@testing-library/react` with the same assertions.

- [ ] **Step 2: Run them and confirm they fail.** WEBTEST with `src/api/pipeline.test.ts src/productions/ReprocessPanel.test.tsx`. Expected: FAIL (modules missing).

- [ ] **Step 3: Implement `web/src/api/pipeline.ts`.**

```ts
import { ApiError, apiFetch } from './client'
import type { Job } from './jobs'

// Shapes mirror internal/productions (PipelineOptions, ReprocessInput, RecognizedLyrics).

export interface ModelChoice {
  default: string
  allowed: string[]
}

export interface PipelineOptions {
  whisper_model: ModelChoice
  demucs_model: ModelChoice
  score_transcriber: ModelChoice
}

export interface ReprocessRequest {
  whisper_model: string
  demucs_model: string
  score_transcriber: string
  keep_lyrics: boolean
}

export function getPipelineOptions(signal?: AbortSignal): Promise<PipelineOptions> {
  return apiFetch<PipelineOptions>('/v1/pipeline/options', { signal })
}

export function reprocessProduction(productionId: string, body: ReprocessRequest): Promise<Job> {
  return apiFetch<Job>(`/v1/productions/${encodeURIComponent(productionId)}/reprocess`, { method: 'POST', body: JSON.stringify(body) })
}

/** The recognized text of the latest keep-lyrics reprocess, or null when there is none. */
export async function getRecognizedLyrics(productionId: string, signal?: AbortSignal): Promise<string | null> {
  try {
    const res = await apiFetch<{ text?: unknown }>(`/v1/productions/${encodeURIComponent(productionId)}/recognized-lyrics`, { signal })
    return typeof res?.text === 'string' && res.text.trim() !== '' ? res.text : null
  } catch (err) {
    if (err instanceof ApiError && err.status === 404) return null
    throw err
  }
}
```

- [ ] **Step 4: Implement `web/src/productions/ReprocessPanel.tsx`.**

```tsx
import { useEffect, useId, useState } from 'react'
import { ApiError, isAbort } from '../api/client'
import { getPipelineOptions, reprocessProduction, type PipelineOptions } from '../api/pipeline'

const TRANSCRIBER_LABELS: Record<string, string> = {
  basic_pitch: 'Basic Pitch (как раньше)',
  mr_mt3: 'MR-MT3',
  stem_ensemble: 'По инструментам (новый)',
}

function errorText(err: unknown): string {
  if (err instanceof ApiError) {
    if (err.code === 'job_active') return 'Уже идёт обработка — дождитесь её окончания'
    if (err.code === 'no_source') return 'У постановки нет исходника'
    if (err.code === 'invalid_combination') return 'Для распознавания по инструментам нужно разделение htdemucs_6s'
    if (err.code === 'invalid_model') return 'Эта модель недоступна на сервере'
  }
  return 'Не удалось запустить повторную обработку'
}

/** Manual full reprocess from the source with chosen models (editors and admins). */
export function ReprocessPanel({ productionId, onStarted }: { productionId: string; onStarted(): void }) {
  const ids = useId()
  const [open, setOpen] = useState(false)
  const [options, setOptions] = useState<PipelineOptions | null>(null)
  const [whisper, setWhisper] = useState('')
  const [demucs, setDemucs] = useState('')
  const [score, setScore] = useState('')
  const [keep, setKeep] = useState(true)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [message, setMessage] = useState('')

  useEffect(() => {
    if (!open || options) return
    const ctrl = new AbortController()
    getPipelineOptions(ctrl.signal).then(
      (o) => {
        setOptions(o)
        setWhisper(o.whisper_model.default)
        setDemucs(o.demucs_model.default)
        setScore(o.score_transcriber.default)
      },
      (err) => {
        if (!isAbort(err)) setError('Не удалось загрузить список моделей')
      },
    )
    return () => ctrl.abort()
  }, [open, options])

  const chooseScore = (value: string) => {
    setScore(value)
    if (value === 'stem_ensemble' && options?.demucs_model.allowed.includes('htdemucs_6s')) setDemucs('htdemucs_6s')
  }

  const start = async () => {
    setBusy(true)
    setError('')
    setMessage('')
    try {
      await reprocessProduction(productionId, { whisper_model: whisper, demucs_model: demucs, score_transcriber: score, keep_lyrics: keep })
      setMessage('Повторная обработка запущена. Результат станет новой ревизией.')
      onStarted()
    } catch (err) {
      setError(errorText(err))
    } finally {
      setBusy(false)
    }
  }

  return (
    <section className="card reprocess-panel">
      <button type="button" aria-expanded={open} onClick={() => setOpen(!open)}>
        Повторная обработка
      </button>
      {open && options && (
        <div className="reprocess-body">
          <p className="hint">Песня будет заново разделена, распознаны текст и ноты. Старые ревизии сохранятся.</p>
          <label htmlFor={`${ids}-demucs`}>Разделение (Demucs)</label>
          <select id={`${ids}-demucs`} value={demucs} onChange={(e) => setDemucs(e.target.value)}>
            {options.demucs_model.allowed.map((m) => <option key={m} value={m}>{m}</option>)}
          </select>
          <label htmlFor={`${ids}-score`}>Распознавание нот</label>
          <select id={`${ids}-score`} value={score} onChange={(e) => chooseScore(e.target.value)}>
            {options.score_transcriber.allowed.map((m) => <option key={m} value={m}>{TRANSCRIBER_LABELS[m] ?? m}</option>)}
          </select>
          <label htmlFor={`${ids}-whisper`}>Распознавание текста (Whisper)</label>
          <select id={`${ids}-whisper`} value={whisper} onChange={(e) => setWhisper(e.target.value)}>
            {options.whisper_model.allowed.map((m) => <option key={m} value={m}>{m}</option>)}
          </select>
          <label>
            <input type="checkbox" checked={keep} onChange={(e) => setKeep(e.target.checked)} /> Сохранить текущий текст
          </label>
          <div className="actions">
            <button type="button" className="primary" onClick={() => void start()} disabled={busy}>Запустить</button>
          </div>
        </div>
      )}
      {error && <p className="field-error" role="alert">{error}</p>}
      <p role="status" aria-live="polite">{message}</p>
    </section>
  )
}
```

`getByLabelText('Сохранить текущий текст')` must find the checkbox. The wrapping `<label>` provides that; keep its text exactly.

- [ ] **Step 5: Mount the panel.** In `ProductionPage.tsx`, add `const [progressKey, setProgressKey] = useState(0)`. Render the panel only for staff and only when the production has a source:

```tsx
          {production.source_id && auth?.user && auth.user.role !== 'participant' && (
            <ReprocessPanel productionId={production.id} onStarted={() => setProgressKey((k) => k + 1)} />
          )}
```

Read the role field exactly as `useOptionalAuth` exposes it (check `AuthProvider.tsx`). Give `<JobProgress key={progressKey} …/>` the key, so polling restarts after a start. Add a test in `ProductionPage.test.tsx`: an editor with a production whose `source_id` is `'s1'` sees the "Повторная обработка" button, and with `source_id: null` does not.

- [ ] **Step 6: Run the tests.** WEBTEST with `src/api/pipeline.test.ts src/productions`. Expected: PASS.

- [ ] **Step 7: Commit.**

```bash
git add web/src/api/pipeline.ts web/src/api/pipeline.test.ts web/src/productions
git commit -m "feat(web): reprocess panel on the production page"
```

---

### Task 16: Reference panel source "Распознано при повторной обработке"

**Files:**
- Modify: `web/src/editor/ReferencePanel.tsx`
- Test: `web/src/editor/ReferencePanel.test.tsx`

- [ ] **Step 1: Write the failing tests.** Append to `ReferencePanel.test.tsx`, reusing that file's render helper and its routes for `GET /v1/lyrics-search/status`:

```tsx
it('offers the recognized text of the last reprocess as a source', async () => {
  stubFetch({
    'GET /v1/lyrics-search/status': { status: 200, body: { enabled: false } },
    [`GET /v1/productions/${PRODUCTION}/recognized-lyrics`]: { status: 200, body: { text: 'Распознанная строка' } },
  })
  renderPanel() // existing helper of this file
  await userEvent.click(screen.getByRole('button', { name: 'Эталонный текст' }))
  await userEvent.click(await screen.findByRole('button', { name: 'Распознано при повторной обработке' }))
  expect(screen.getByLabelText('Эталонный текст песни')).toHaveValue('Распознанная строка')
})

it('hides the recognized source when there is none', async () => {
  stubFetch({
    'GET /v1/lyrics-search/status': { status: 200, body: { enabled: false } },
    [`GET /v1/productions/${PRODUCTION}/recognized-lyrics`]: { status: 404, body: { code: 'recognized_lyrics_not_found', message: 'x' } },
  })
  renderPanel()
  await userEvent.click(screen.getByRole('button', { name: 'Эталонный текст' }))
  await screen.findByLabelText('Эталонный текст песни')
  expect(screen.queryByRole('button', { name: 'Распознано при повторной обработке' })).toBeNull()
})
```

If the existing tests rely on the default 404 for unknown routes, add a `recognized-lyrics` 404 route only where a test asserts `fetch` call counts.

- [ ] **Step 2: Run them and confirm they fail.** WEBTEST with `src/editor/ReferencePanel.test.tsx`. Expected: the first new test fails.

- [ ] **Step 3: Implement.** In `ReferencePanel.tsx`:
  - Import `getRecognizedLyrics` and add the state `const [recognized, setRecognized] = useState<string | null | undefined>(undefined)`.
  - Add an effect like the status effect:

```tsx
  useEffect(() => {
    if (!open || recognized !== undefined) return
    const ctrl = new AbortController()
    getRecognizedLyrics(productionId, ctrl.signal).then(setRecognized, (err) => {
      if (!isAbort(err)) setRecognized(null)
    })
    return () => ctrl.abort()
  }, [open, recognized, productionId])
```

  - Render it before the LRCLIB search block:

```tsx
          {recognized && (
            <div className="reference-recognized">
              <button type="button" onClick={() => { setText(recognized); clearCheck() }}>
                Распознано при повторной обработке
              </button>
              <p className="hint">Текст, который распознала последняя повторная обработка с сохранённым текстом</p>
            </div>
          )}
```

  - Update the file's header comment so it names the third source.

- [ ] **Step 4: Run the tests.** WEBTEST with `src/editor`. Expected: PASS.

- [ ] **Step 5: Commit.**

```bash
git add web/src/editor/ReferencePanel.tsx web/src/editor/ReferencePanel.test.tsx
git commit -m "feat(web): recognized reprocess text as a reference source"
```

---

### Task 17: Packaging, environment, licenses and the real-model smoke test

**Files:**
- Modify: `worker/pyproject.toml`, `worker/uv.lock`
- Modify: `deploy/worker.Dockerfile`, `deploy/docker-compose.yml`
- Modify: `docs/model-licenses.md`
- Create: `worker/tests/test_ensemble_real.py` (marked `slow`)

- [ ] **Step 1: Add the dependencies.** In `worker/pyproject.toml` `media`, add after the mt3-infer block:

```toml
  # Beat This! (CPJKU; MIT code and weights). Its README asks for these
  # runtime packages to be installed explicitly.
  "beat-this==1.1.0; sys_platform == 'linux'",
  "einops>=0.8,<1; sys_platform == 'linux'",
  "rotary-embedding-torch>=0.8,<1; sys_platform == 'linux'",
  "soxr>=0.5,<1; sys_platform == 'linux'",
  "tqdm>=4.66,<5; sys_platform == 'linux'",
```

Run `uv lock --directory worker`. Read the diff of `worker/uv.lock`: only the new packages and their dependencies may be added, and torch must stay on the CPU index. If uv tries to change the torch, torchaudio or transformers pins, stop and report it.

- [ ] **Step 2: Update the image.** In `deploy/worker.Dockerfile`:
  - Add `/models/beat-this` to the `mkdir -p` line.
  - Add `KARAOKE_BEAT_THIS_CACHE_DIR=/models/beat-this` to `ENV`.
  - Add `beat_this.inference, karaoke_worker.adapters.beat_this_inference, karaoke_worker.adapters.drum_bands` to the import self-check.
  - After `basic-pitch --help > /dev/null`, add:

```dockerfile
    && basic-pitch --help | grep -q -- "--onset-threshold" && basic-pitch --help | grep -q -- "--minimum-frequency" \
```

- [ ] **Step 3: Update compose.** In `deploy/docker-compose.yml`:
  - **api service:**

```yaml
      PIPELINE_WHISPER_MODELS: ${KARAOKE_PIPELINE_WHISPER_MODELS:-}
      PIPELINE_DEMUCS_MODELS: ${KARAOKE_PIPELINE_DEMUCS_MODELS:-}
      PIPELINE_SCORE_TRANSCRIBERS: ${KARAOKE_PIPELINE_SCORE_TRANSCRIBERS:-}
```

  - **worker service:** `KARAOKE_BEAT_THIS_CACHE_DIR: /models/beat-this`.

  Empty values keep the single-default behaviour, because `modelList` treats blank as unset.

- [ ] **Step 4: Build the image.** Run `docker compose -f deploy/docker-compose.yml build worker`. This is the only container command running; it does not start any service. Expected: the build succeeds, including the new self-checks. If the Basic Pitch flag grep fails, read `basic-pitch --help` in the image and fix `Options.args`. Never drop the check.

- [ ] **Step 5: Real smoke test.** Create `worker/tests/test_ensemble_real.py`:

```python
"""Real CPU check of the stem_ensemble models; run in the worker image only."""
import os
from pathlib import Path

import numpy as np
import pytest
import soundfile as sf

from karaoke_worker.adapters import beat_this, drum_bands

pytestmark = pytest.mark.slow


def test_beat_this_and_drum_bands_on_a_click_track(tmp_path):
    sr = 44100
    y = np.zeros(sr * 8)
    for k in range(16):  # 120 bpm kicks
        start = int(k * 0.5 * sr)
        t = np.arange(int(0.15 * sr)) / sr
        y[start:start + len(t)] += 0.8 * np.sin(2 * np.pi * 60 * t) * np.exp(-t / 0.08)
    wav = tmp_path / "click.wav"
    sf.write(wav, y, sr)
    cache = Path(os.environ.get("KARAOKE_BEAT_THIS_CACHE_DIR", "/models/beat-this"))
    beats = beat_this.track(wav, tmp_path / "bt", cache, duration_ms=8000)
    intervals = np.diff(beats.beats_ms)
    assert len(beats.beats_ms) >= 8 and abs(float(np.median(intervals)) - 500) < 25
    kicks = [n for n in drum_bands.drum_notes(wav, duration_ms=8000) if n["pitch"] == 36]
    assert len(kicks) >= 14
```

Run it in the built image with the model volume:

```bash
docker compose -f deploy/docker-compose.yml run --rm --no-deps -v "$(pwd -W)/worker/tests:/app/worker/tests:ro" worker sh -c 'cd /app/worker && python -m pytest tests/test_ensemble_real.py -m slow -q -s'
```

Expected: PASS, with one checkpoint download on the first run only. Then run the slow Demucs check with `DEMUCS_MODEL=htdemucs_6s` (the `test_demucs.py -m slow` pattern from the README) in the same image. Afterwards find the downloaded `htdemucs_6s` weight file in `/models` and record its name and SHA-256 with `sha256sum`.

`--no-deps` starts no other service. Do not touch the stand's running containers.

- [ ] **Step 6: Record the licenses.** Add to `docs/model-licenses.md`:
  - **Beat This!:** code MIT, weights MIT; source `https://cloud.cp.jku.at/public.php/dav/files/7ik4RrBKTS273gp/final0.ckpt`; the SHA-256 from Task 5; size about 78 MB; package `beat-this==1.1.0`.
  - **Demucs `htdemucs_6s`:** code MIT; weights as downloaded by demucs 4.1 from its official source; the file name and SHA-256 from Step 5. Note that the upstream repository is archived and the guitar and piano stems are documented as weaker.
  - **Drum classifier:** project code, no third-party weights.
  - **ADTOF:** "not used: the PyTorch port has no license (checked 2026-12-12)".

- [ ] **Step 7: Commit.**

```bash
git add worker/pyproject.toml worker/uv.lock deploy/worker.Dockerfile deploy/docker-compose.yml docs/model-licenses.md worker/tests/test_ensemble_real.py
git commit -m "build(worker): Beat This! dependency, model cache and reprocess options env"
```

---

### Task 18: Evaluation runner and results

**Files:**
- Modify: `worker/karaoke_worker/score/evaluation.py`
- Modify: `scripts/evaluate_score_models.py`
- Modify: `docs/score-evaluation.md`
- Test: `worker/tests/test_score_evaluation.py`, `worker/tests/test_evaluate_score_models.py`

- [ ] **Step 1: Write the failing tests.** Append to `worker/tests/test_score_evaluation.py`:

```python
def test_drum_classes_report_per_pitch_onset_metrics():
    def score(notes):
        return {"tracks": [{"id": "d", "channel": 9, "program": 0, "muted": False,
                            "notes": [{"id": str(i), "pitch": p, "start_ms": t, "duration_ms": 80} for i, (p, t) in enumerate(notes)]}]}
    reference = score([(36, 0), (38, 500), (42, 250)])
    predicted = score([(36, 10), (36, 500), (42, 260)])
    report = evaluation.drum_classes(reference, predicted)
    assert report["36"]["tp"] == 1 and report["38"]["fn"] == 1 and report["42"]["tp"] == 1
```

Add a test to `worker/tests/test_evaluate_score_models.py` that `"stem_ensemble" in MODEL_NAMES`. Import `MODEL_NAMES` the way the file already imports the script module.

- [ ] **Step 2: Run them and confirm they fail.** Run `uv run --locked --directory worker pytest tests/test_score_evaluation.py tests/test_evaluate_score_models.py -q`. Expected: FAIL.

- [ ] **Step 3: Implement the drum classes.** In `evaluation.py`:

```python
DRUM_CLASSES = (36, 38, 42)


def drum_classes(reference, predicted) -> dict[str, dict]:
    """Onset metrics per drum class (GM pitch) of the unmuted channel-9 tracks."""
    ref = [n for n in notes_from_score(reference) if n.family == "Drums"]
    pred = [n for n in notes_from_score(predicted) if n.family == "Drums"]
    return {str(p): match_onset([n for n in ref if n.pitch == p], [n for n in pred if n.pitch == p]) for p in DRUM_CLASSES}
```

Then call it from `evaluate_scores`, adding `"drum_classes": drum_classes(reference, predicted)` to the returned dict. `notes_from_score` reads `track["id"]`, `note["id"]`, pitch, start and duration; the test score provides exactly those. If it also needs `velocity`, add `"velocity": 90` to the test notes.

- [ ] **Step 4: Implement the runner.** In `scripts/evaluate_score_models.py`:
  - Set `MODEL_NAMES = ("basic_pitch", "mr_mt3", "stem_ensemble")`.
  - Add `transcribe_ensemble(working, stems6, duration_ms, out_dir, seed, settings)`. It runs the same steps as the pipeline branch (Beat This!, presets, quantization, drum classifier, ensemble builder).

  To keep a single code path, first refactor the Task 10 branch body into a pipeline-level function:

```python
def ensemble_score(local: Mapping[str, Path], ws: Path, *, seed: str, duration_ms: int, settings: Settings,
                   cancel_event, upload=None) -> tuple[dict, dict[str, Path], list[dict], dict]:
    """(score, export paths, warnings, extras with tempos and drum_onsets); upload(name, path) is called per raw MIDI."""
```

  Then call it from both `_transcribe_score` (with `upload` creating the `transcriber_midi` assets) and the runner (with `upload=None`). Rerun the Task 10 tests after this refactor.

  - In `run_case`, when `"stem_ensemble" in models`, separate a second time with `model="htdemucs_6s"` into `out_dir / "stems6"`, run `transcribe_ensemble`, and store the result under `case["models"]["stem_ensemble"]` with `evaluation` when there is a reference.
  - Add a `stem_ensemble` vs `basic_pitch` comparison next to the existing `default_gate` block: it reports the gate result without changing the default.

- [ ] **Step 5: Run the tests.** Run `uv run --locked --directory worker pytest tests/test_score_evaluation.py tests/test_evaluate_score_models.py tests/test_pipeline.py -q`. Expected: PASS.

- [ ] **Step 6: Run the synthetic evaluation in the image.** Use the same `docker compose run --rm --no-deps` pattern as Task 17, mounting the repository's `scripts/` read-only, with `--models basic_pitch stem_ensemble` and the SoundFont path the stand already uses. Pass no `--song` arguments; user songs are for the user's manual A/B. Then add a section "## stem_ensemble (2026-12)" to `docs/score-evaluation.md` with the aggregate onset F1, the Bass, Drums and Keyboard family metrics, per-drum-class metrics, and the gate result versus basic_pitch. Report numbers only. State plainly which of the spec's targets were met and which were not:
  - drums F1 above 0.30;
  - keyboard false positives below true positives;
  - bass at least 0.75.

- [ ] **Step 7: Commit.**

```bash
git add worker/karaoke_worker/score/evaluation.py worker/karaoke_worker/pipeline.py scripts/evaluate_score_models.py worker/tests docs/score-evaluation.md
git commit -m "feat(eval): stem_ensemble in the score evaluation runner"
```

---

### Task 19: Full verification (the stand only after user confirmation)

- [ ] **Step 1: Run every suite** in the worktree with the test environment:

```bash
go vet ./... && go test ./... -count=1
uv run --locked --directory worker pytest -q -m "not slow"
```

Then run WEBTEST as `sh -c "npm test -- --pool=vmThreads --maxWorkers=2 && npm run build"`. Expected: all pass. Report the counts.

- [ ] **Step 2: Check the spec coverage.** Walk through each section of the spec and the amendments, and name the commit that implements each one. List any gap and fix it before you finish.

- [ ] **Step 3: Stop for the user.** Report the results and ask whether to merge and update the local stand.

  The stand update, which happens only after the user says yes:
  - rebuild `karaoke-api` and `karaoke-worker`;
  - set `KARAOKE_PIPELINE_DEMUCS_MODELS=htdemucs,htdemucs_6s` and `KARAOKE_PIPELINE_SCORE_TRANSCRIBERS=basic_pitch,stem_ensemble` in the stand env file;
  - keep `SCORE_TRANSCRIBER=basic_pitch`;
  - never touch postgres, minio, the volumes or any foreign container, and never use `down -v`.
