# Demucs No-Vocals Accompaniment Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Add preview and publication of an original-instrumental accompaniment mixed from immutable Demucs `drums`, `bass`, and `other` stems, while preserving the existing synthesized path and v1 packages.

**Architecture:** Preview/render requests select `synth` or `demucs_no_vocals`. The Go API resolves a source-bound separation under the production lock and snapshots exact stem descriptors into immutable job input; the worker verifies and mixes only those objects with bounded FFmpeg. Synth packages remain format v1, while separated packages use an independent strict v2 manifest with the same nine files and no SoundFont.

**Tech Stack:** Go, PostgreSQL/pgx, Python 3.11, FFmpeg, existing worker bounded subprocesses, React 19/TypeScript, Vitest, Playwright, JSON Schema Draft 2020-12.

---

## Canonical values shared by every task

Use these exact values; do not invent parallel names or nest the descriptors differently.

```text
mode synth:      synth
mode separated:  demucs_no_vocals
mix version:     demucs-no-vocals-f32sum-alimiter-1db-v1
stem order:      drums, bass, other
limiter ceiling: 0.8912509381337456 (-1 dBFS)
sample contract: 44100 Hz, stereo, pcm_s16le, exact round-half-up frames
```

A separated stem descriptor has this exact shape in immutable job input:

```json
{
  "kind": "stem_drums",
  "storage_key": "productions/{production}/working/separate/{input_hash}/drums.wav",
  "mime": "audio/wav",
  "size_bytes": 123,
  "sha256": "64 lowercase hex characters"
}
```

A separated preview input contains `revision_id`, `accompaniment_mode`, `source_sha256`, `demucs_model`, `mix_version`, `stems`, `start_ms`, `end_ms`, and `renderer_version`. A separated package input additionally retains the existing source/production/cover/package fields. Neither separated input contains `soundfont` or `vocals`.

The legacy synth input and synth config maps remain byte-for-byte unchanged. In particular, do not add `accompaniment_mode: synth` to their hashes.

## File responsibility map

- `migrations/000007_accompaniment_modes.sql`: immutable revision source hash and package mode/SoundFont invariant.
- `internal/packages/separation.go`: source-bound separation SQL and strict descriptor parsing.
- `internal/packages/{model,service,repository,handler}.go`: request modes, immutable hashes, package responses, and exact-config behavior.
- `internal/jobs/{service,repository,model}.go`: draft source identity, exact separated signing scope, package publication mode.
- `contracts/manifest_v2.schema.json`: closed separated-package contract; v1 schema remains untouched.
- `worker/karaoke_worker/separated.py`: input parsing and real FFmpeg no-vocals mixer.
- `worker/karaoke_worker/{render,manifest}.py`: mode-specific orchestration and v2 output.
- `web/src/accompaniment.ts`: shared mode labels and safe browser-local preference.
- `web/src/editor/PreviewPanel.tsx`: three preview choices with request-mode-tagged results.
- `web/src/packages/PublishDialog.tsx`: conditional publication and exact-config package opening.
- `web/src/packages/{PackagesPage,KaraokePlayer}.tsx`: mode metadata without an audio switcher.
- Real acceptance remains in existing worker and Playwright suites; no public working-stem endpoint is added.

### Task 1: Persist revision source identity and package accompaniment mode

**Files:**

- Create: `migrations/000007_accompaniment_modes.sql`
- Modify: `internal/jobs/service.go`, `internal/jobs/repository.go`, `internal/revisions/repository.go`
- Test: `internal/jobs/revision_test.go`, `internal/revisions/service_test.go`, `internal/packages/service_test.go`

- [ ] **Step 1: Write failing source-identity and database-constraint tests**

Add this test using the existing `newEnv`, `user`, `production`, `enqueueScore`, and `completeScore` helpers:

```go
func TestScoreCompletionPersistsSourceIdentity(t *testing.T) {
    e := newEnv(t)
    owner := e.user(t, "editor")
    p := e.production(t, owner)
    id := e.enqueueScore(t, p, testLyrics("Hello"))
    if err := e.completeScore(t, p, id, testScore(60)); err != nil { t.Fatal(err) }
    var got *string
    if err := e.pool.QueryRow(context.Background(),
        `SELECT source_sha256 FROM revisions WHERE production_id=$1::uuid`, p.ID).Scan(&got); err != nil {
        t.Fatal(err)
    }
    if got == nil || *got != p.SHA { t.Fatalf("source_sha256=%v, want %s", got, p.SHA) }
}
```

Extend the existing same-draft test by replacing the attached source key/SHA in `sources`, updating `p.SourceKey`/`p.SHA`, and completing another equal score/lyrics draft. Assert a new revision is created with the new SHA; equal documents from the same SHA still suppress duplicates. In `internal/revisions/service_test.go`, set a known parent SHA with SQL, create a child through the existing service/input helpers, and assert the child SELECT returns the same SHA.

Add migration integration cases proving old package rows default to `synth`, separated NULL SoundFont is accepted, synth NULL SoundFont and separated non-NULL SoundFont are rejected.

- [ ] **Step 2: Run the tests and verify RED**

Run: `go test ./internal/jobs ./internal/revisions ./internal/packages -count=1`

Expected: failures because `revisions.source_sha256` and `packages.accompaniment_mode` do not exist.

- [ ] **Step 3: Add the complete migration**

```sql
-- +goose Up
ALTER TABLE revisions
  ADD COLUMN source_sha256 text CHECK (source_sha256 ~ '^[0-9a-f]{64}$');

ALTER TABLE packages
  ADD COLUMN accompaniment_mode text NOT NULL DEFAULT 'synth'
    CHECK (accompaniment_mode IN ('synth', 'demucs_no_vocals')),
  ALTER COLUMN soundfont_id DROP NOT NULL,
  ADD CONSTRAINT packages_mode_soundfont CHECK (
    (accompaniment_mode = 'synth' AND soundfont_id IS NOT NULL)
    OR (accompaniment_mode = 'demucs_no_vocals' AND soundfont_id IS NULL)
  );

-- +goose Down
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM packages WHERE accompaniment_mode = 'demucs_no_vocals') THEN
    RAISE EXCEPTION 'cannot downgrade while separated packages exist';
  END IF;
END $$;
ALTER TABLE packages
  DROP CONSTRAINT packages_mode_soundfont,
  DROP COLUMN accompaniment_mode,
  ALTER COLUMN soundfont_id SET NOT NULL;
ALTER TABLE revisions DROP COLUMN source_sha256;
```

Do not backfill historical revisions from the live source. NULL remains fail-closed for separated requests; synth remains available.

- [ ] **Step 4: Persist and inherit immutable source SHA**

Add `SourceSHA256 string` to `revisionDraft`. In `attachDraftRevision`, insert the verified live source SHA only after checking the score job input `source_key` is still attached. Change duplicate-draft suppression so equal score/lyrics suppress a revision only when `source_sha256` also matches.

In `Repository.createChild`, copy the parent value in the same transaction:

```sql
INSERT INTO revisions (
  production_id, parent_id, number, version, base_version,
  score, lyrics, visualizer, settings, change_summary, created_by, source_sha256
)
SELECT $1::uuid, p.id, m.number + 1, m.version + 1, $3,
       $4::jsonb, $5::jsonb, $6::jsonb, p.settings, $7, $8::uuid, p.source_sha256
FROM revisions p,
  (SELECT max(number) AS number, max(version) AS version
   FROM revisions WHERE production_id = $1::uuid) m
WHERE p.id = $2::uuid;
```

Keep the existing parameters `$1..$8`, returning fields, and conflict/number handling unchanged; the only new selected value is `p.source_sha256`, never the current live source.

- [ ] **Step 5: Run focused tests and commit**

Run: `go test ./internal/jobs ./internal/revisions ./internal/packages -count=1`

Expected: PASS, including equal documents from a new source creating a distinct child.

```bash
git add migrations/000007_accompaniment_modes.sql internal/jobs internal/revisions internal/packages/service_test.go
git commit -m "feat: bind revisions and packages to accompaniment inputs"
```

### Task 2: Resolve source-bound stems and add request-scoped modes

**Files:**

- Create: `internal/packages/separation.go`
- Modify: `internal/packages/model.go`, `internal/packages/service.go`, `internal/packages/repository.go`, `internal/packages/handler.go`
- Test: `internal/packages/separation_test.go`, `internal/packages/service_test.go`

- [ ] **Step 1: Write failing parser and request tests**

```go
func separationOutput(productionID, inputHash, sha string) map[string]any {
    out := map[string]any{"model": "htdemucs"}
    for _, name := range []string{"vocals", "drums", "bass", "other"} {
        out[name] = map[string]any{
            "kind": "stem_" + name, "mime": "audio/wav", "size_bytes": int64(1), "sha256": sha,
            "storage_key": "productions/" + productionID + "/working/separate/" + inputHash + "/" + name + ".wav",
        }
    }
    return out
}

func TestParseSeparationSnapshotRequiresExactSourceStems(t *testing.T) {
    production, inputHash, sha := "85ed175b-2677-4093-8b61-700fd0c975eb", strings.Repeat("a", 64), strings.Repeat("b", 64)
    got, err := parseSeparationSnapshot(production, inputHash, sha, "htdemucs", separationOutput(production, inputHash, sha))
    if err != nil { t.Fatal(err) }
    if got.MixVersion != DemucsNoVocalsMixVersion { t.Fatalf("mix=%q", got.MixVersion) }
    if len(got.Stems) != 3 || got.Stems["drums"].Kind != "stem_drums" { t.Fatalf("%#v", got.Stems) }
    if _, ok := got.Stems["vocals"]; ok { t.Fatal("persisted vocals leaked into immutable accompaniment input") }
}

func TestParseSeparationSnapshotRejectsForeignOrIncompleteOutput(t *testing.T) {
    production, inputHash, sha := "85ed175b-2677-4093-8b61-700fd0c975eb", strings.Repeat("a", 64), strings.Repeat("b", 64)
    for _, mutate := range []func(map[string]any){
        func(v map[string]any){ delete(v, "bass") },
        func(v map[string]any){ v["unexpected"] = v["other"] },
        func(v map[string]any){ v["model"] = "other-model" },
        func(v map[string]any){ v["drums"].(map[string]any)["storage_key"] = "productions/other/key.wav" },
    } {
        in := separationOutput(production, inputHash, sha)
        mutate(in)
        if _, err := parseSeparationSnapshot(production, inputHash, sha, "htdemucs", in); err == nil {
            t.Fatal("expected rejection")
        }
    }
}
```

Add service tests for absent mode preserving synth, unknown mode/mode-SoundFont conflicts returning HTTP 400, missing or legacy NULL identity returning `409 separation_unavailable`, exact separated snapshots/coalescing, empty score without SoundFont, mandatory `reviewed`, and a newer separation affecting only new requests.

- [ ] **Step 2: Verify RED**

Run: `go test ./internal/packages -count=1`

Expected: undefined mode/parser symbols and no separated request behavior.

- [ ] **Step 3: Implement the canonical mode and strict separation resolver**

In `model.go` define:

```go
const (
    AccompanimentSynth = "synth"
    AccompanimentDemucsNoVocals = "demucs_no_vocals"
    DemucsNoVocalsMixVersion = "demucs-no-vocals-f32sum-alimiter-1db-v1"
)

type PreviewRequest struct {
    StartMS *int64 `json:"start_ms"`
    EndMS *int64 `json:"end_ms"`
    SoundFontID *string `json:"soundfont_id"`
    AccompanimentMode string `json:"accompaniment_mode"`
}

type RenderRequest struct {
    SoundFontID *string `json:"soundfont_id"`
    Reviewed bool `json:"reviewed"`
    AllowEmptyScore bool `json:"allow_empty_score"`
    AccompanimentMode string `json:"accompaniment_mode"`
}

func accompanimentMode(raw string) (string, bool) {
    if raw == "" { return AccompanimentSynth, true }
    return raw, raw == AccompanimentSynth || raw == AccompanimentDemucsNoVocals
}
```

Use pointers so separated requests containing even an empty `soundfont_id` are rejected. Add a narrow bad-request error kind mapped to 400 for these new cross-field cases; leave existing synth range/review/empty-score 422 behavior unchanged.

In `separation.go`, define immutable descriptors and this query:

```go
type stemDescriptor struct {
    Kind string `json:"kind"`
    StorageKey string `json:"storage_key"`
    MIME string `json:"mime"`
    SizeBytes int64 `json:"size_bytes"`
    SHA256 string `json:"sha256"`
}

type separationSnapshot struct {
    SourceSHA256 string `json:"source_sha256"`
    DemucsModel string `json:"demucs_model"`
    MixVersion string `json:"mix_version"`
    Stems map[string]stemDescriptor `json:"stems"`
}

const separationQuery = `
SELECT j.output, j.parameters, j.input_hash
FROM revisions r
JOIN productions p ON p.id=r.production_id
JOIN sources s ON s.id=p.source_id AND s.deleted_at IS NULL
JOIN jobs j ON j.production_id=p.id AND j.kind='separate' AND j.status='succeeded'
 AND j.input->>'source_key'=s.storage_key
WHERE r.id=$1::uuid AND r.source_sha256=s.sha256
ORDER BY j.completed_at DESC NULLS LAST, j.created_at DESC, j.id DESC
LIMIT 1`
```

`parseSeparationSnapshot` must require output model == `parameters.demucs_model`, exactly `drums,bass,other` from the canonical stem set, `kind=stem_<name>`, `mime=audio/wav`, positive non-boolean size, lowercase SHA, and the exact key `productions/{id}/working/separate/{job.input_hash}/{name}.wav`. Ignore the persisted vocals output entirely; reject malformed extra accompaniment descriptors rather than copying them.

- [ ] **Step 4: Add separated hashes while preserving synth maps**

For separated preview, add this canonical block to the existing revision/range/renderer fields before `inputHash`:

```go
input["accompaniment_mode"] = AccompanimentDemucsNoVocals
input["source_sha256"] = snapshot.SourceSHA256
input["demucs_model"] = snapshot.DemucsModel
input["mix_version"] = DemucsNoVocalsMixVersion
input["stems"] = snapshot.Stems
```

For separated package config/input, add the same fields and omit `soundfont`. Run resolution inside the preview/package production lock. Keep the existing synth config map unchanged so old idempotency hashes do not change. Apply the audible-score requirement only to synth; `reviewed` remains unconditional.

- [ ] **Step 5: Verify immutable coalescing/retry and commit**

Run: `go test ./internal/packages -count=1`

Expected: PASS. Changing mode, source, any key/hash/size, model, or mix version changes the hash. Failed retry retains the exact row/input after a newer separation.

```bash
git add internal/packages
git commit -m "feat: snapshot source-bound no-vocals render inputs"
```

### Task 3: Restrict separated worker signing to exact stem descriptors

**Files:**

- Modify: `internal/jobs/service.go`
- Test: `internal/jobs/render_test.go`

- [ ] **Step 1: Add failing sign-scope tests**

```go
func TestSeparatedRenderPreviewSignScope(t *testing.T) {
    e := newEnv(t)
    ctx := context.Background()
    editor := e.user(t, "editor")
    p := e.production(t, editor)
    rev := e.revision(t, p, editor, 1)
    id, inputHash := e.enqueueRender(t, p, rev, "render_preview")
    stems := map[string]any{}
    stemKey := func(name string) string {
        return WorkingPrefix(p.ID) + "separate/" + inputHash + "/" + name + ".wav"
    }
    for _, name := range []string{"drums", "bass", "other"} {
        stems[name] = map[string]any{"kind":"stem_"+name, "storage_key":stemKey(name), "mime":"audio/wav", "size_bytes":1, "sha256":strings.Repeat("ab", 32)}
    }
    raw, _ := json.Marshal(map[string]any{"revision_id":rev, "accompaniment_mode":"demucs_no_vocals", "stems":stems, "start_ms":0, "end_ms":1000})
    e.exec(t, `UPDATE jobs SET input=$2 WHERE id=$1::uuid`, id, raw)
    token := e.lease(t, id)
    sign := func(key, operation string) error {
        _, err := e.svc.Sign(ctx, SignInput{JobID:id, LeaseToken:token, Key:key, Operation:operation, ContentType:"audio/wav", Size:1})
        return err
    }
    for _, name := range []string{"drums", "bass", "other"} {
        if err := sign(stemKey(name), "GET"); err != nil { t.Errorf("GET %s: %v", name, err) }
    }
    for _, key := range []string{
        stemKey("vocals"), WorkingPrefix(p.ID)+"render_preview/other/job.m4a",
        WorkingPrefix(p.ID)+"separate/other/input/drums.wav", "soundfonts/any/value.sf2",
    } {
        if err := sign(key, "GET"); err == nil { t.Errorf("unexpected GET access: %s", key) }
    }
    if err := sign(stemKey("drums"), "PUT"); err == nil { t.Fatal("unexpected stem PUT") }
}
```

Add the package equivalent retaining source picture, cover, and own staging access, denying arbitrary working GET, SoundFont, vocals, sibling separation, stem PUT, and final `packages/` PUT. Keep all existing synth scope tests unchanged.

- [ ] **Step 2: Verify RED**

Run: `go test ./internal/jobs -run 'TestSeparatedRender(Preview|Package)SignScope' -count=1`

Expected: separated jobs currently have either broad preview working access or missing package stem access.

- [ ] **Step 3: Implement exact descriptor matching**

Parse only the three immutable input descriptors when mode is separated. For each requested GET require both exact key equality and this prefix defense:

```go
func separatedStemAllowed(l leased, key string) bool {
    if !underPrefix(key, WorkingPrefix(l.ProductionID)+"separate/") { return false }
    var input struct {
        Stems map[string]struct {
            StorageKey string `json:"storage_key"`
        } `json:"stems"`
    }
    if json.Unmarshal(l.Input, &input) != nil { return false }
    for _, name := range []string{"drums", "bass", "other"} {
        if input.Stems[name].StorageKey == key { return true }
    }
    return false
}
```

Use this in a mode-specific `allowedKeys` branch. Separated preview retains PUT/GET for its own deterministic `preview.m4a` but loses broad working GET; separated package retains only existing source/cover/staging plus exact stems. Do not add any final-package PUT rule.

- [ ] **Step 4: Run all job tests and commit**

Run: `go test ./internal/jobs -count=1`

Expected: PASS, including every prior synth and retry test.

```bash
git add internal/jobs/service.go internal/jobs/render_test.go
git commit -m "fix: limit separated renders to immutable stem reads"
```

### Task 4: Add strict manifest v2 and Go publication support

**Files:**

- Create: `contracts/manifest_v2.schema.json`
- Modify: `internal/contracts/validate.go`, `internal/packages/verify.go`, `internal/packages/model.go`, `internal/packages/repository.go`, `internal/jobs/model.go`, `internal/jobs/repository.go`
- Test: `internal/contracts/manifest_test.go`, `internal/packages/service_test.go`, `internal/packages/publication_integration_test.go`

- [ ] **Step 1: Add failing v1/v2 contract and publication tests**

Keep the current v1 golden test unchanged. Add valid v2 fixtures and rejection cases for missing `accompaniment`, SoundFont presence, storage-key leakage, vocals/extra stems, wrong model/mix/hash/size, missing FFmpeg/worker/mix provenance, wrong file count/MIME, and extra fields. Publication tests must prove v2 NULL SoundFont, ten final assets, list/detail/files/ZIP, exact-config reuse, no final assets after provenance tampering, and distinct immutable synth/separated versions of one revision.

- [ ] **Step 2: Verify RED**

Run: `go test ./internal/contracts ./internal/packages -count=1`

Expected: `manifest_v2` is unknown and package responses cannot represent NULL SoundFont.

- [ ] **Step 3: Create the independent closed v2 schema**

Use `format_version: {const: 2}`, top-level `additionalProperties:false`, and these required fields:

```json
{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "$id": "https://karaoke.local/contracts/manifest_v2.schema.json",
  "type": "object",
  "required": ["format_version","package_id","revision_id","title","artist","language","duration_ms","accompaniment","renderer_versions","files"],
  "additionalProperties": false,
  "properties": {
    "format_version": {"const": 2},
    "package_id": {"type":"string","format":"uuid","pattern":"^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$"},
    "revision_id": {"type":"string","format":"uuid","pattern":"^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$"},
    "title": {"type":"string","minLength":1},
    "artist": {"type":"string"},
    "language": {"enum":["ru","en"]},
    "duration_ms": {"type":"integer","minimum":1},
    "accompaniment": {
      "type":"object",
      "required":["mode","demucs_model","mix_version","stems"],
      "additionalProperties":false,
      "properties": {
        "mode":{"const":"demucs_no_vocals"},
        "demucs_model":{"type":"string","minLength":1},
        "mix_version":{"const":"demucs-no-vocals-f32sum-alimiter-1db-v1"},
        "stems":{
          "type":"object","required":["drums","bass","other"],"additionalProperties":false,
          "properties":{
            "drums":{"$ref":"#/$defs/publicStem"},
            "bass":{"$ref":"#/$defs/publicStem"},
            "other":{"$ref":"#/$defs/publicStem"}
          }
        }
      }
    },
    "renderer_versions":{
      "type":"object","required":["ffmpeg","worker_format","mix"],"additionalProperties":{"type":"string","minLength":1}
    },
    "files":{"type":"array","minItems":9,"maxItems":9,"items":{"$ref":"#/$defs/file"}}
  },
  "$defs": {
    "publicStem":{
      "type":"object","required":["sha256","size_bytes"],"additionalProperties":false,
      "properties":{"sha256":{"type":"string","pattern":"^[0-9a-f]{64}$"},"size_bytes":{"type":"integer","minimum":1}}
    },
    "file":{
      "type":"object","required":["path","mime","size_bytes","sha256"],"additionalProperties":false,
      "properties":{
        "path":{"type":"string","maxLength":255,"pattern":"^(?:[^./\\\\\\x00-\\x1f][^/\\\\\\x00-\\x1f]*|\\.[^./\\\\\\x00-\\x1f][^/\\\\\\x00-\\x1f]*|\\.\\.[^/\\\\\\x00-\\x1f]+)(?:/(?:[^./\\\\\\x00-\\x1f][^/\\\\\\x00-\\x1f]*|\\.[^./\\\\\\x00-\\x1f][^/\\\\\\x00-\\x1f]*|\\.\\.[^/\\\\\\x00-\\x1f]+))*$"},
        "mime":{"type":"string","pattern":"^[^/]+/[^/]+$"},
        "size_bytes":{"type":"integer","minimum":0},
        "sha256":{"type":"string","pattern":"^[0-9a-f]{64}$"}
      }
    }
  }
}
```

Register contract name `manifest_v2`. The schema above retains the exact lowercase UUID and safe-path patterns from v1; semantic verification still checks the fixed nine paths and MIME values.

- [ ] **Step 4: Dispatch verification by version and persist mode**

Read only `format_version` first. Version 1 uses the unchanged v1 branch and requires synth/empty mode. Version 2 uses `manifest_v2` and requires separated input. Other versions fail `invalid_output`.

V2 semantic checks compare mode, Demucs model, mix version, every public stem hash/size, and `renderer_versions.mix` with immutable job input, and require `renderer_versions.worker_format == "2"`. Keep common exact nine files, object hash/size/MIME checks, ETag conditional copies, and manifest-last finalization shared.

Add `AccompanimentMode string` to `Package`/`PackagePublication`; change response `SoundFontID` to `*string json:"soundfont_id,omitempty"`. Existing empty publication mode defaults to synth for old fakes. Enforce mode/SoundFont agreement before SQL as well as through the migration constraint.

- [ ] **Step 5: Run contract/publication tests and commit**

Run: `go test ./internal/contracts ./internal/packages ./internal/jobs -count=1`

Expected: PASS; v1 behavior and bytes remain unchanged.

```bash
git add contracts/manifest_v2.schema.json internal/contracts internal/packages internal/jobs
git commit -m "feat: verify and publish separated package v2"
```

### Task 5: Implement strict separated input parsing and the real FFmpeg mixer

**Files:**

- Create: `worker/karaoke_worker/separated.py`
- Modify: `worker/karaoke_worker/adapters/ffmpeg.py`, `worker/karaoke_worker/render.py`
- Test: `worker/tests/test_separated.py`, `worker/tests/test_score_timing.py`

- [ ] **Step 1: Write failing parser and real-media tests**

```python
PRODUCTION = "85ed175b-2677-4093-8b61-700fd0c975eb"
INPUT_HASH = "ab" * 32
SHA256 = "cd" * 32

def separated_input():
    stems = {}
    for name in ("drums", "bass", "other"):
        stems[name] = {
            "kind": f"stem_{name}", "mime": "audio/wav", "size_bytes": 1, "sha256": SHA256,
            "storage_key": f"productions/{PRODUCTION}/working/separate/{INPUT_HASH}/{name}.wav",
        }
    return {"accompaniment_mode":"demucs_no_vocals", "source_sha256":SHA256,
            "demucs_model":"htdemucs", "mix_version":separated.MIX_VERSION, "stems":stems}

def mutated_separated_input(mutation):
    value = copy.deepcopy(separated_input())
    if mutation == "vocals": value["stems"]["vocals"] = value["stems"]["other"]
    elif mutation == "missing": del value["stems"]["bass"]
    elif mutation == "soundfont": value["soundfont"] = {"id":"unexpected"}
    elif mutation == "foreign_key": value["stems"]["drums"]["storage_key"] = "productions/other/key.wav"
    elif mutation == "wrong_mix": value["mix_version"] = "other"
    return value

def test_parse_separated_input_requires_exact_descriptors():
    spec = separated.parse_separated_input(separated_input(), production_id=PRODUCTION)
    assert spec.mix_version == separated.MIX_VERSION
    assert tuple(s.name for s in spec.stems) == ("drums", "bass", "other")

@pytest.mark.parametrize("mutation", ["vocals", "missing", "soundfont", "foreign_key", "wrong_mix"])
def test_parse_separated_input_rejects_invalid_snapshots(mutation):
    with pytest.raises(StageError) as exc:
        separated.parse_separated_input(mutated_separated_input(mutation), production_id=PRODUCTION)
    assert exc.value.code == "invalid_input"
```

Use local FFmpeg-generated WAV fixtures to test independent equal-weight sums below the limiter, peaks at/below the ceiling without makeup gain, a vocals-only file never being passed to FFmpeg, exact trim/pad frames, 1 ms ranges, empty/short stems, and absolute preview offsets. Assert `decoded_pcm_frames(probe(wav)) == frames_for(duration_ms)` and repeat the mix to confirm deterministic PCM under fixed FFmpeg provenance.

- [ ] **Step 2: Verify RED**

Run: `uv run --locked --directory worker pytest tests/test_separated.py -q`

Expected: `karaoke_worker.separated` and `decoded_pcm_frames` are missing.

- [ ] **Step 3: Implement the immutable input parser**

```python
STEM_NAMES = ("drums", "bass", "other")
MIX_VERSION = "demucs-no-vocals-f32sum-alimiter-1db-v1"
LIMITER_CEILING = 0.8912509381337456

@dataclass(frozen=True)
class StemDescriptor:
    name: str
    storage_key: str
    sha256: str
    size_bytes: int

@dataclass(frozen=True)
class SeparatedSpec:
    source_sha256: str
    demucs_model: str
    mix_version: str
    stems: tuple[StemDescriptor, StemDescriptor, StemDescriptor]


def accompaniment_mode(job_input: Mapping[str, Any]) -> str:
    mode = job_input.get("accompaniment_mode", "synth")
    if mode not in ("synth", "demucs_no_vocals"):
        raise StageError("invalid_input", "Unknown accompaniment mode", False)
    return mode
```

`parse_separated_input` requires mode separated, no `soundfont`, a lowercase 64-hex `source_sha256`, nonempty model, exact `MIX_VERSION`, exact stem-name set, `kind=stem_<name>`, `mime=audio/wav`, positive `type(size) is int`, lowercase SHA, and a key matching `productions/{production}/working/separate/{64 lowercase hex}/{name}.wav`. Package mode additionally requires the snapshot source SHA to equal the existing immutable source descriptor. Return stems in canonical order. Never return vocals or arbitrary additional keys.

- [ ] **Step 4: Add exact PCM-frame probing and size-verified downloads**

Refactor the existing probe checks without changing millisecond rounding:

```python
def decoded_pcm_frames(body: dict) -> int:
    streams = audio_streams(body)
    ok = (len(streams) == 1 and streams[0].get("codec_name") == "pcm_s16le"
          and _int(streams[0].get("sample_rate")) == SAMPLE_RATE
          and _int(streams[0].get("channels")) == CHANNELS)
    if not ok:
        raise StageError("invalid_output", "The working audio is not 44.1 kHz stereo 16-bit PCM", False)
    frames = streams[0].get("duration_ts")
    if streams[0].get("time_base") != f"1/{SAMPLE_RATE}" or not isinstance(frames, int) or isinstance(frames, bool) or frames < 0:
        raise StageError("invalid_output", "The working audio has no exact PCM sample count", False)
    return frames


def decoded_duration_ms(body: dict) -> int:
    frames = decoded_pcm_frames(body)
    ms = (frames * 1000 + SAMPLE_RATE // 2) // SAMPLE_RATE
    if ms <= 0:
        raise StageError("invalid_duration", "The decoded audio is empty", False)
    return ms
```

This preserves the current half-up formula `(frames * 1000 + 22050) // 44100`. Extend `_Render.download_verified` with optional `expected_size`; when provided, check `dest.stat().st_size` before SHA and raise deterministic `input_integrity` on mismatch. Existing callers remain SHA-only.

- [ ] **Step 5: Implement one bounded FFmpeg mix command**

Create exactly three inputs in `drums,bass,other` order. For each input use:

```text
aresample=44100,aformat=sample_fmts=flt:channel_layouts=stereo,
atrim=start_sample={frames_for(start_ms)},asetpts=PTS-STARTPTS
```

Then use this fixed chain:

```text
[a0][a1][a2]amix=inputs=3:duration=longest:dropout_transition=0:normalize=0:weights=1 1 1,
alimiter=limit=0.8912509381337456:level=false:attack=5:release=50:latency=true,
aresample=44100,aformat=sample_fmts=s16:channel_layouts=stereo,
apad=whole_len={frames},atrim=end_sample={frames}
```

Map only the filter output, encode `pcm_s16le` to `workdir/accompaniment.wav`, and execute with `run_bounded(command, timeout=timeout, cancel_event=cancel_event)`. Verify exact frames with `decoded_pcm_frames`; a probe/command failure is `invalid_output`, never a fallback. The complete graph is owned by `MIX_VERSION`.

- [ ] **Step 6: Run mixer tests and commit**

Run: `uv run --locked --directory worker pytest tests/test_separated.py -q`

Expected: all parser, command, real-media, limiter, vocals-exclusion, offset, and exact-frame tests PASS.

```bash
git add worker/karaoke_worker/separated.py worker/karaoke_worker/adapters/ffmpeg.py worker/karaoke_worker/render.py worker/tests/test_separated.py
git commit -m "feat: mix immutable Demucs stems without vocals"
```

### Task 6: Add separated preview orchestration

**Files:**

- Modify: `worker/karaoke_worker/render.py`
- Test: `worker/tests/test_render_pipeline.py`

- [ ] **Step 1: Write failing preview isolation tests**

Add tests proving separated preview downloads exactly three stems, never fetches revision score/SoundFont/source, never invokes FluidSynth/Demucs, uses requested absolute stem offsets, produces clip-relative AAC, and has no fallback or uploads after size/hash/mix failure. Existing synth preview tests remain unchanged.

- [ ] **Step 2: Verify RED**

Run: `uv run --locked --directory worker pytest tests/test_render_pipeline.py -k separated_preview -q`

Expected: separated input currently follows the SoundFont/score path and fails.

- [ ] **Step 3: Add separated provenance and preview branch**

```python
def separated_renderer_versions(job_input: Mapping[str, Any], spec: separated.SeparatedSpec) -> dict[str, str]:
    ff = video.ffmpeg_version()
    if not ff:
        raise StageError("tool_unavailable", "FFmpeg must be installed to render", False)
    versions = {"ffmpeg": ff, "worker_format": "2", "worker": worker_version(), "mix": spec.mix_version}
    renderer = job_input.get("renderer_version")
    if isinstance(renderer, str) and renderer:
        versions["renderer"] = renderer
    return versions
```

After common range validation, branch on `separated.accompaniment_mode`. Parse the spec, download descriptors in fixed order into `{name}.wav` using both expected size and SHA, and call:

```python
wav = separated.mix_no_vocals(
    paths, r.ws, start_ms=start, duration_ms=end-start,
    timeout=settings.ffmpeg_timeout_s, cancel_event=r.cancel,
)
```

Reuse existing `package.encode_aac`, AAC probe/check, preview key, and upload. Output includes mode, `mix_version`, range/duration, preview artifact, and separated renderer versions. Do not call `r.revision()`, `r.soundfont()`, `clip_score`, `renderer_versions`, FluidSynth, or Demucs in this branch.

- [ ] **Step 4: Verify both modes and commit**

Run: `uv run --locked --directory worker pytest tests/test_render_pipeline.py tests/test_separated.py -q`

Expected: PASS, including all synth regressions and no separated fallback.

```bash
git add worker/karaoke_worker/render.py worker/tests/test_render_pipeline.py
git commit -m "feat: render no-vocals accompaniment previews"
```

### Task 7: Build v2 manifests and separated packages

**Files:**

- Modify: `worker/karaoke_worker/contracts.py`, `worker/karaoke_worker/manifest.py`, `worker/karaoke_worker/render.py`, `deploy/worker.Dockerfile`
- Test: `worker/tests/test_manifest.py`, `worker/tests/test_render_pipeline.py`, `worker/tests/test_video.py`

- [ ] **Step 1: Add failing v2 builder/package tests**

Test that v2 contains only public stem SHA/size, never storage keys/vocals/SoundFont, and retains exact nine files. Package tests must prove empty score still exports MIDI/MusicXML/lyrics, the same mixed WAV feeds FLAC/M4A/final video, audio sources use the visualizer, video sources map only picture, and FluidSynth is never called. Add score-edit tests showing identical separated PCM for identical stems/mix despite a new revision identity.

- [ ] **Step 2: Verify RED**

Run: `uv run --locked --directory worker pytest tests/test_manifest.py tests/test_render_pipeline.py -k 'v2 or separated_package' -q`

Expected: v2 contract/builder and separated package branch are missing.

- [ ] **Step 3: Implement independent v2 manifest output**

Register `manifest_v2` in Python contract names. Leave v1 `FORMAT_VERSION`, `build_manifest`, and validation untouched. Add:

```python
def build_manifest_v2(*, package_id: str, revision_id: str, title: str, artist: str,
                      language: str, duration_ms: int, demucs_model: str, mix_version: str,
                      stems: Mapping[str, Mapping[str, Any]], renderer_versions: Mapping[str, str],
                      root: Path) -> dict:
    public_stems = {
        name: {"sha256": stems[name]["sha256"], "size_bytes": stems[name]["size_bytes"]}
        for name in ("drums", "bass", "other")
    }
    body = {
        "format_version": 2, "package_id": package_id, "revision_id": revision_id,
        "title": title, "artist": artist, "language": language, "duration_ms": duration_ms,
        "accompaniment": {"mode": "demucs_no_vocals", "demucs_model": demucs_model,
                          "mix_version": mix_version, "stems": public_stems},
        "renderer_versions": dict(renderer_versions),
        "files": [file_entry(root, path) for path in PACKAGE_FILES],
    }
    validate_contract("manifest_v2", body)
    return body
```

Reuse the existing `file_entry` and `PACKAGE_FILES` definitions exactly as shown. `validate_manifest` dispatches strictly by `format_version`; `verify_files` and manifest-last writing remain shared.

- [ ] **Step 4: Branch package audio only, preserving score exports**

For separated package mode:

1. Parse/download/verify stems and call `mix_no_vocals(start_ms=0, duration_ms=production.duration_ms)`.
2. Skip SoundFont download/check, audible-note rejection, MIDI-for-audio, and FluidSynth.
3. Still fetch/validate the exact revision and export score MIDI, MusicXML, VTT, words, and visualizer.
4. Pass the one mixed WAV to existing `encode_audio` and `_final_video`.
5. Use `separated_renderer_versions` and `build_manifest_v2`; upload nine files then manifest to the existing job staging prefix.

Keep the current synth branch and v1 builder calls unchanged. Add `manifest_v2` import validation to the worker image smoke without removing the image's FluidSynth capability check.

- [ ] **Step 5: Run worker regressions and commit**

Run: `uv run --locked --directory worker pytest tests/test_manifest.py tests/test_render_pipeline.py tests/test_video.py tests/test_separated.py -q`

Expected: PASS; every existing v1/source-exclusion assertion remains intact.

```bash
git add worker/karaoke_worker/contracts.py worker/karaoke_worker/manifest.py worker/karaoke_worker/render.py worker/tests deploy/worker.Dockerfile
git commit -m "feat: render separated accompaniment package v2"
```

### Task 8: Add shared web modes, request types, and safe local preference

**Files:**

- Create: `web/src/accompaniment.ts`, `web/src/accompaniment.test.ts`
- Modify: `web/src/api/previews.ts`, `web/src/api/packages.ts`, `web/src/api/client.ts`
- Test: `web/src/api/productions.test.ts`, `web/src/accompaniment.test.ts`

- [ ] **Step 1: Write failing preference and request-type tests**

```tsx
it('accompaniment preference defaults to synth when missing', () => {
    expect(readAccompanimentPreference()).toBe('synth')
})
it('accompaniment preference rejects corrupt values and defaults to synth', () => {
    localStorage.setItem(ACCOMPANIMENT_STORAGE_KEY, 'vocals')
    expect(readAccompanimentPreference()).toBe('synth')
})
it('accompaniment preference returns synth when storage access throws', () => {
    vi.spyOn(Storage.prototype, 'getItem').mockImplementation(() => { throw new Error('denied') })
    expect(readAccompanimentPreference()).toBe('synth')
})
it('accompaniment preference does not throw when saving is denied', () => {
    vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => { throw new Error('denied') })
    expect(() => writeAccompanimentPreference('demucs_no_vocals')).not.toThrow()
})
```

- [ ] **Step 2: Verify RED**

Run: `npm --prefix web test -- src/accompaniment.test.ts`

Expected: the shared module does not exist.

- [ ] **Step 3: Implement shared mode and request unions**

```tsx
export type AccompanimentMode = 'synth' | 'demucs_no_vocals'
export const ACCOMPANIMENT_STORAGE_KEY = 'karaoke.accompaniment-mode'
export const accompanimentLabels: Record<AccompanimentMode, string> = {
    synth: 'Синтез', demucs_no_vocals: 'Оригинал без вокала',
}
export function readAccompanimentPreference(): AccompanimentMode {
    try {
        return window.localStorage.getItem(ACCOMPANIMENT_STORAGE_KEY) === 'demucs_no_vocals'
            ? 'demucs_no_vocals' : 'synth'
    } catch { return 'synth' }
}
export function writeAccompanimentPreference(mode: AccompanimentMode): void {
    try { window.localStorage.setItem(ACCOMPANIMENT_STORAGE_KEY, mode) } catch { /* in-memory selection remains usable */ }
}
```

Model preview/render requests as discriminated unions: synth requires `soundfont_id`; separated has no SoundFont property. Browser separated render sends `allow_empty_score:false` and `reviewed:true`. Extend `Package` with `accompaniment_mode` and optional `soundfont_id`, preserving a discriminated response union where practical. Narrow the `api/client.ts` storage comment to authentication data; login storage behavior remains unchanged.

- [ ] **Step 4: Verify and commit**

Run: `npm --prefix web test -- src/accompaniment.test.ts src/api/productions.test.ts`

Expected: PASS.

```bash
git add web/src/accompaniment.ts web/src/accompaniment.test.ts web/src/api
git commit -m "feat: add web accompaniment mode contracts"
```

### Task 9: Add three preview modes with request-mode-tagged results

**Files:**

- Modify: `web/src/editor/PreviewPanel.tsx`, `web/src/editor/EditorPage.lyrics.test.tsx`
- Test: `web/src/editor/PreviewPanel.test.tsx`

- [ ] **Step 1: Add failing preview behavior tests**

Cover exact synth/separated bodies, no SoundFont requirement/list-error blocker for separated, restored preference, corrupt/denied storage, original not writing preference, clip-relative vs absolute clocks, async result tagged by request mode, no cross-mode URL reuse, separated URL refresh, and `separation_unavailable` without a synth request.

For the async race, start with the existing deferred preview-request fixture. Select separated, start the request, switch the radio to synth before resolving it, then resolve job `job-separated`. Assert the loaded audio URL and loaded mode are both the separated request snapshot; assert no synth URL is fetched. Keep this fixture alongside the existing deferred polling tests so the same abort/timer cleanup applies.

- [ ] **Step 2: Verify RED**

Run: `npm --prefix web test -- src/editor/PreviewPanel.test.tsx`

Expected: current two-mode implementation fails the new body/mode/clock/race cases.

- [ ] **Step 3: Implement separate accompaniment selection and playback mode**

Use playback union `'synth' | 'demucs_no_vocals' | 'original'`. Labels are `Синтез`, `Оригинал без вокала`, `Оригинал с вокалом`. Keep persistent accompaniment selection distinct from original reference playback. Only explicit synth/separated selections write preference.

Snapshot request mode in `startRender`, pass it through polling, and store:

```tsx
type RenderedPreview = {
    jobId: string
    mode: 'synth' | 'demucs_no_vocals'
    range: Range
    url: string
}
```

SoundFont guards/UI apply only to synth. Treat only original as absolute in `relOf`, shared clock, seeking, and range-end handling. A URL is usable only when `rendered.mode` equals the selected accompaniment; never label a late response using a later radio selection or reuse another mode's URL. Refresh the separated URL through its own job ID. Preserve aborts, play intent, transient polling retries, and 401 handling.

- [ ] **Step 4: Run focused tests and commit**

Run: `npm --prefix web test -- src/editor/PreviewPanel.test.tsx src/editor/EditorPage.lyrics.test.tsx`

Expected: PASS, including all existing original/synth behavior under the renamed original label.

```bash
git add web/src/editor/PreviewPanel.tsx web/src/editor/PreviewPanel.test.tsx web/src/editor/EditorPage.lyrics.test.tsx
git commit -m "feat: preview synthesized and no-vocals accompaniments"
```

### Task 10: Add conditional publication and exact-config package opening

**Files:**

- Modify: `web/src/packages/PublishDialog.tsx`
- Test: `web/src/packages/PublishDialog.test.tsx`

- [ ] **Step 1: Add failing publication tests**

Cover separated review requirement without SoundFont/silence confirmation, exact body without `soundfont_id`, unchanged synth requirements, restored preference, and no synth fallback on 409. Add two packages for the same revision with different hashes and give the wrong one the higher version; only the exact requested `render_config_hash` may open.

- [ ] **Step 2: Verify RED**

Run: `npm --prefix web test -- src/packages/PublishDialog.test.tsx`

Expected: SoundFont/silence gates and arbitrary-latest fallback fail the new cases.

- [ ] **Step 3: Implement conditional submission**

Initialize mode from the shared preference and persist only synth/separated radio changes. Hide SoundFont errors/UI for separated while preserving its selected value. `canSubmit` always requires `reviewed`; only synth requires SoundFont and `silenceOk` when silent.

```tsx
const request = mode === 'synth'
    ? { accompaniment_mode: 'synth' as const, soundfont_id: soundFontId,
        reviewed: true, allow_empty_score: silent && silenceOk }
    : { accompaniment_mode: 'demucs_no_vocals' as const,
        reviewed: true, allow_empty_score: false }
```

Keep save/latest-revision/poll/cancel/retry behavior unchanged and never retry a separated failure as synth.

- [ ] **Step 4: Remove arbitrary package fallbacks**

Store `RenderResult.render_config_hash` with the tracked job. `finish` first uses `output.published_package_id`; otherwise select only a package matching both job revision and exact config hash. A reopened render reads `output.render_config_hash`. If neither exact package ID nor exact hash exists, show the existing not-found error. Remove both highest-version fallbacks; never guess from current preference.

- [ ] **Step 5: Verify and commit**

Run: `npm --prefix web test -- src/packages/PublishDialog.test.tsx`

Expected: PASS, including retry/resume/focus/editor integration.

```bash
git add web/src/packages/PublishDialog.tsx web/src/packages/PublishDialog.test.tsx
git commit -m "feat: publish the selected accompaniment configuration"
```

### Task 11: Generate v1/v2 types and add package metadata without switching

**Files:**

- Modify: `web/scripts/generate-contracts.mjs`, generated `web/src/editor/types.ts`, `web/src/api/packages.ts`
- Modify: `web/src/packages/PackagesPage.tsx`, `web/src/packages/KaraokePlayer.tsx`
- Test: `web/src/packages/PackagesPage.test.tsx`, `web/src/packages/KaraokePlayer.test.tsx`, `web/e2e/editor-to-player.spec.ts`, `web/e2e/support/fakeApi.ts`

- [ ] **Step 1: Add failing v1/v2 label and single-video tests**

Test list/detail labels for both API modes, v1 SoundFont details, v2 absence of SoundFont details, exactly one `video/final.mp4`, no source URL, and no accompaniment switcher. Keep the existing mocked synth editor-to-player test and add a separated workflow with omitted SoundFont and v2 manifest.

- [ ] **Step 2: Verify RED**

Run: `npm --prefix web test -- src/packages/PackagesPage.test.tsx src/packages/KaraokePlayer.test.tsx`

Expected: v2 types/labels are missing and SoundFont is unconditionally dereferenced.

- [ ] **Step 3: Generate independent types and narrow metadata**

Add `['manifest_v2', 'ManifestV2']` to the generator, run it, and commit generated types; never hand-edit them. `Package.manifest` becomes `Manifest | ManifestV2`. Narrow by `manifest.format_version` before reading SoundFont. Add a `Фонограмма` metadata field using shared labels in list/detail. Do not add props, audio mode state, source access, or a switcher to `KaraokePlayer`.

- [ ] **Step 4: Run web regression and commit**

Run:

```bash
npm --prefix web run generate:contracts
npm --prefix web test
npm --prefix web run build
npm --prefix web run test:e2e -- e2e/editor-to-player.spec.ts --project=chromium
```

Expected: all PASS; login still writes no auth data to local storage.

```bash
git add web/scripts/generate-contracts.mjs web/src/editor/types.ts web/src/api/packages.ts web/src/packages web/e2e
git commit -m "feat: display v1 and v2 accompaniment metadata"
```

### Task 12: Real v1/v2 acceptance, operations docs, and full regression

**Files:**

- Modify: `worker/tests/test_real_pipeline.py`, `worker/tests/test_render_real.py`, `worker/tests/test_recovery_real.py`
- Modify: `web/e2e/real-pipeline.spec.ts`, `web/e2e/real-player.spec.ts`, `web/e2e/support/realStack.ts`
- Modify: `docs/package-format.md`, `docs/operations.md`, `README.md`, `.github/workflows/acceptance.yml`
- Outputs only locally: ignored acceptance reports/media; no user songs or public packages

- [ ] **Step 1: Add real separated acceptance without weakening synth guards**

For both generated audio and video fixtures, publish v2 from actual persisted stems. Fetch the exact three objects through isolated acceptance storage credentials and independently compute the control mix; do not add a public working-stem endpoint. Assert:

```python
assert manifest["format_version"] == 2
assert manifest["accompaniment"]["mode"] == "demucs_no_vocals"
assert "soundfont" not in manifest
assert len(manifest["files"]) == 9
assert correlation(final_audio, control_mix) > 0.999
assert final_duration_ms == expected_duration_ms
```

Verify FLAC/M4A/MP4 hashes/sizes/codecs/durations, ZIP, captions, visualizer/picture behavior, and unchanged separated PCM after a score-only child revision. The known vocals-only fixture test belongs to the real mixer suite and proves exclusion without claiming universal Demucs quality.

Scope existing source-exclusion and note/program audible-edit assertions explicitly to synth; do not delete or relax them. Add separated v1/v2 publication recovery, duplicate completion, cancellation, finalization failure, and live-source-change rejection.

- [ ] **Step 2: Extend real Playwright with mode-keyed results**

Keep existing synth flows. Add Chromium separated upload → preview → publication without SoundFont. Generalize `verifyPackage` to expect the requested format/mode while retaining exact files/hashes/media checks. Key saved results by fixture + mode so v1/v2 do not overwrite each other. Firefox/WebKit consume v2 results explicitly while retaining synth playback.

- [ ] **Step 3: Document both formats and operations**

Update package documentation with independent v1/v2 tables, conditional SoundFont/provenance, unchanged nine files, and immutable behavior. Operations must document the preview/publication choice, browser-local preference, lack of player switching/vocal slider/fallback, `separation_unavailable`, source-bound retry, and the fact that Demucs residual leakage is possible. Update acceptance workflow to run both modes without exposing working stems or user media.

- [ ] **Step 4: Run the complete fast and integration regression**

Run from repository root:

```bash
go test ./... -count=1
go test ./... -tags=integration -count=1
uv run --locked --directory worker pytest -m 'not slow' --strict-markers
docker compose -f deploy/docker-compose.yml config --quiet
docker build -f deploy/api.Dockerfile -t karaoke-api:test .
docker build -f deploy/worker.Dockerfile -t karaoke-worker:test .
```

Run frontend using the established pinned Node 22 environment, not host Node 24:

```bash
npm --prefix web test
npm --prefix web run build
npm --prefix web run test:e2e
```

Expected: all commands exit 0.

- [ ] **Step 5: Run real media, recovery, and browser gates**

With the documented isolated Compose environment and local SoundFont:

```bash
uv run --locked --directory worker pytest tests/test_separated.py -q
uv run --locked --directory worker pytest tests/test_render_real.py -m slow -q -s
uv run --locked --directory worker pytest tests/test_real_pipeline.py -m slow -q -s
uv run --locked --directory worker pytest tests/test_recovery_real.py -m slow -q -s
npm --prefix web run test:e2e:real
```

Expected: v1 synth and v2 separated cases PASS for audio/video sources; Chromium completes both workflows and Firefox/WebKit play both formats. Stop only isolated projects without deleting volumes. Do not touch ProdFlow or unrelated services.

- [ ] **Step 6: Review the complete diff and commit**

Run `git diff --check`, `git status --short`, and the final spec checklist. Confirm no new stage, permanent mixed artifact, extra package audio file, browser object-key input, broad working GET, source fallback, external inference API, user media, or public package.

```bash
git add worker/tests web/e2e docs/package-format.md docs/operations.md README.md .github/workflows/acceptance.yml
git commit -m "test: accept synthesized and no-vocals package formats"
```

## Final acceptance checklist

- [ ] Existing synth requests without a mode and all v1 package hashes/manifests remain compatible.
- [ ] Revision source SHA is immutable and inherited; legacy/unprovable source identity fails separated requests closed.
- [ ] Separated jobs contain exact source-bound drums/bass/other descriptors; retry never re-resolves them.
- [ ] Worker can GET only those three stems; vocals/arbitrary working/final-package writes remain denied.
- [ ] FFmpeg receives no vocals/full-source input, uses the canonical mix version, and emits exact 44.1 kHz stereo frames.
- [ ] Separated preview bypasses score/SoundFont; package still exports score/lyrics/visualizer and uses one WAV for all media.
- [ ] V1 and v2 validators/publication paths are independent; both retain exact nine files and immutable verified publication.
- [ ] UI restores safe local preference, tags async preview results by request mode, and opens only exact-config packages.
- [ ] Player supports v1/v2 metadata and one final video without an accompaniment switcher.
- [ ] Synth source-exclusion/edit assertions remain intact; separated real acceptance compares against actual stored stems.
- [ ] No automatic fallback, external inference API, public working-stem endpoint, user-song disclosure, or public A/B package exists.
