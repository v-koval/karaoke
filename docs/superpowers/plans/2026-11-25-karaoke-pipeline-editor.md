# Karaoke Pipeline and Editor Implementation Plan

<!-- markdownlint-disable MD010 MD032 -->

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Build the approved CPU-only pipeline and web editor that turns user-supplied audio/video into reviewed, versioned karaoke packages with synthesized accompaniment, video and timed lyrics.

**Architecture:** A Go modular monolith owns auth, PostgreSQL metadata, job leases, revisions and publication. A single Python worker performs media/ML stages through narrow adapters and stores artifacts in MinIO using signed URLs. A React/TypeScript SPA provides staff-only upload, monitoring, score/lyrics editing, preview, publication and package playback; JSON Schema contracts keep package data consistent across all three codebases.

**Tech Stack:** Go 1.26+, PostgreSQL 16, MinIO/S3, Python 3.11, uv, FFmpeg, Demucs, faster-whisper, Basic Pitch, librosa, mido, music21, FluidSynth, React 19, TypeScript, Vite, Vitest, Playwright, Docker Compose.

**Source specification:** `docs/superpowers/specs/2026-11-25-karaoke-pipeline-editor-design.md`

---

## Delivery strategy

Build one tested vertical slice first, then deepen the editor. Tasks 1–11 produce a CLI/API-testable package pipeline. Tasks 12–15 add the complete browser workflow. Task 16 verifies failure recovery and the two real-model acceptance fixtures.

Each task ends with a green focused test run and a commit. Do not start a task while the previous task's tests are red. Slow model tests are explicitly separated from fast unit tests.

For every commit command below, add a second message argument: `-m "Co-Authored-By: Claude Code <noreply@anthropic.com>"`. This attribution line is mandatory; do not amend earlier commits merely to add it.

## File map

```text
cmd/api/main.go                         Go process composition and graceful shutdown
internal/config/config.go               Validated environment configuration
internal/database/migrate.go            Embedded PostgreSQL migrations
internal/httpapi/router.go              Public/internal routes and common errors
internal/auth/                          Argon2id, sessions, roles, auth handlers
internal/productions/                   Productions, source upload, S3 signing
internal/jobs/                          PostgreSQL queue, leases, worker protocol
internal/revisions/                     Immutable revisions and optimistic concurrency
internal/packages/                      Previews, rendering jobs, package validation/publication
migrations/                             Versioned SQL up/down migrations
contracts/                              Score, lyrics, visualizer and manifest JSON Schemas
worker/karaoke_worker/main.py           Worker polling loop and cancellation
worker/karaoke_worker/api_client.py     Typed Go internal API client
worker/karaoke_worker/pipeline.py       Stage dispatch and checkpoints
worker/karaoke_worker/domain.py         Score/lyrics dataclasses and validation
worker/karaoke_worker/adapters/         FFmpeg, Demucs, Whisper, Basic Pitch, FluidSynth
worker/karaoke_worker/score/            Tempo conversion, MIDI and MusicXML export
worker/karaoke_worker/package.py        Audio/video rendering and manifest creation
worker/tests/                           Python unit, contract and slow integration tests
web/src/api/                            Typed browser API clients
web/src/auth/                           Session and role guards
web/src/productions/                    Upload, jobs and metadata screens
web/src/editor/                         Score/lyrics state and editor components
web/src/packages/                       Publication and karaoke player
web/e2e/                                Playwright browser workflows
scripts/generate_fixtures.py             Synthetic/free test media generator
deploy/docker-compose.yml               Local single-venue deployment
```

## Shared contracts used by later tasks

Use these exact statuses everywhere:

```text
Production: uploaded, processing, needs_editing, rendering, published, failed, cancelled
Job: queued, leased, succeeded, failed, cancelled
Job kind: ingest, separate, transcribe_lyrics, transcribe_score, render_preview, render_package
Role: admin, editor
```

Canonical score and lyrics timestamps are integer milliseconds. MIDI conversion alone uses ticks at PPQ 480. All IDs are UUID strings. All persisted revision writes require `base_version`; a stale write returns HTTP 409.

Worker claim response:

```json
{
  "id": "7d8fd0e4-86ca-46c2-92db-1a3708b1e99d",
  "kind": "ingest",
  "lease_token": "opaque-random-token",
  "production_id": "e0af75c1-b57f-4a24-b2ff-a0f775aaf37f",
  "revision_id": null,
  "input_hash": "<sha256>",
  "input": {"source_key": "sources/e0af75c1-b57f-4a24-b2ff-a0f775aaf37f/<sha256>"},
  "parameters": {"whisper_model": "small", "demucs_model": "htdemucs", "language": "ru"},
  "attempt": 1
}
```

`parameters` are set when the source completes and copied unchanged to every later automatic stage. `language` (`ru`/`en`) is the production's operator-set language at that moment; the lyrics stage passes it to Whisper as the recognition language instead of auto-detection (a job without it, e.g. created before this field, auto-detects). Editing the production language later does not change queued jobs.

The claim request is `{"worker_id": "...", "kinds": ["ingest", "separate"]}`: `kinds` (required, at least one value of the job kind enum) lists the kinds the worker has handlers for, and the API leases only queued jobs of those kinds; other kinds stay queued, untouched, for a worker that supports them (added in Task 7 so a media-only worker never fails `transcribe_lyrics` before Task 8 exists). `input_hash` (added in Task 7) is the job's idempotency hash, the source SHA-256 for ingest and `sha256(canonical {"kind","input"})` for later stages; workers use it for deterministic artifact keys instead of re-implementing the Go hashing.

`input` is the job's explicit, deterministic `jobs.input` column (migration `000004_job_inputs.sql`), never derived at claim time and never a mutable upload key. Ingest input is `{"source_key": <immutable sources/{production}/{sha256} key>}`. Each later automatic stage receives the completed stage's input plus that stage's output under the completed kind, e.g. `separate` gets `{"source_key": ..., "ingest": {...}}` and `transcribe_score` gets `source_key`, `ingest`, `separate` and `transcribe_lyrics`. `attempt` is the 1-based attempt number (for worker logs). An empty queue answers `204 No Content`.

Worker error body:

```json
{
  "lease_token": "opaque-random-token",
  "code": "unsupported_media",
  "message": "FFprobe could not decode an audio stream",
  "retryable": false
}
```

---

### Task 1: Repository, development environment and CI

**Files:**
- Create: `.gitignore`, `.env.example`, `README.md`, `Makefile`
- Create: `deploy/docker-compose.yml`
- Create: `.github/workflows/ci.yml`
- Create: `go.mod`, `worker/pyproject.toml`, `web/package.json`

- [ ] **Step 1: Create the repository and feature branch**

Run:

```bash
git init -b main
git checkout -b feat/pipeline-editor
```

Expected: `git status --short` shows the approved spec, this plan and no committed files.

- [ ] **Step 2: Add ignore rules and reproducible project manifests**

Create `.gitignore`:

```gitignore
.env
.data/
.dist/
node_modules/
dist/
coverage/
__pycache__/
.pytest_cache/
.venv/
*.wav
*.flac
*.mp4
*.sf2
!web/e2e/fixtures/.gitkeep
```

Create `go.mod`:

```go
module karaoke

go 1.26.0
```

Create `worker/pyproject.toml`:

```toml
[project]
name = "karaoke-worker"
version = "0.1.0"
requires-python = ">=3.11,<3.12"
dependencies = [
  "httpx>=0.28,<1",
  "jsonschema>=4.23,<5",
  "mido>=1.3,<2",
  "music21>=9.3,<10",
  "numpy>=1.26,<3",
]

[project.optional-dependencies]
dev = ["pytest>=8.3,<9", "pytest-cov>=6,<7"]
media = [
  "demucs>=4.0,<5",
  "faster-whisper>=1.1,<2",
  # Basic Pitch needs TensorFlow (tensorflow-io-gcs-filesystem has Linux wheels
  # only), so it is installed in the Linux worker image, not on native Windows.
  "basic-pitch>=0.3,<1; sys_platform == 'linux'",
  "librosa>=0.11,<1",
  "pretty-midi>=0.2,<1",
]

[tool.pytest.ini_options]
testpaths = ["tests"]
markers = ["slow: real CPU model or media integration"]

[build-system]
requires = ["hatchling>=1.26,<2"]
build-backend = "hatchling.build"

[tool.hatch.build.targets.wheel]
packages = ["karaoke_worker"]
```

Create `web/package.json`:

```json
{
  "name": "karaoke-web",
  "private": true,
  "type": "module",
  "scripts": {
    "dev": "vite",
    "build": "tsc -b && vite build",
    "test": "vitest run",
    "test:e2e": "playwright test"
  }
}
```

- [ ] **Step 3: Define local infrastructure**

Create `deploy/docker-compose.yml`:

```yaml
name: karaoke
services:
  postgres:
    image: postgres:16-alpine
    environment:
      POSTGRES_USER: karaoke
      POSTGRES_PASSWORD: karaoke
      POSTGRES_DB: karaoke
    healthcheck:
      test: ["CMD-SHELL", "pg_isready -U karaoke"]
      interval: 2s
      timeout: 2s
      retries: 30
    ports: ["127.0.0.1:${KARAOKE_POSTGRES_PORT:-15433}:5432"]
    volumes: ["postgres-data:/var/lib/postgresql/data"]
  minio:
    image: minio/minio:latest
    command: server /data --console-address ":9001"
    environment:
      MINIO_ROOT_USER: karaoke
      MINIO_ROOT_PASSWORD: karaoke-local-only
      MINIO_API_CORS_ALLOW_ORIGIN: http://localhost:8080
    ports: ["9000:9000", "9001:9001"]
    volumes: ["minio-data:/data"]
volumes:
  postgres-data:
  minio-data:
```

Create `.env.example`:

```dotenv
DATABASE_URL=postgres://karaoke:karaoke@127.0.0.1:15433/karaoke?sslmode=disable
S3_ENDPOINT=http://localhost:9000
S3_PUBLIC_ENDPOINT=http://localhost:9000
S3_REGION=us-east-1
S3_BUCKET=karaoke
S3_ACCESS_KEY=karaoke
S3_SECRET_KEY=karaoke-local-only
WORKER_TOKEN=0123456789abcdef0123456789abcdef
SESSION_TTL=24h
MAX_SOURCE_BYTES=1073741824
MAX_DURATION_MS=1200000
```

Run:

```bash
docker compose -f deploy/docker-compose.yml up -d postgres minio
docker compose -f deploy/docker-compose.yml ps
```

Expected: both services are running and PostgreSQL becomes healthy.

- [ ] **Step 4: Add CI gates**

Create `.github/workflows/ci.yml`:

```yaml
name: ci
on: [push, pull_request]
jobs:
  go:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
      - uses: actions/setup-go@v5
        with: {go-version: '1.26.x'}
      - run: go test ./...
  python:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
      - uses: astral-sh/setup-uv@v5
        with: {python-version: '3.11'}
      - run: uv sync --locked --project worker --extra dev
      - run: uv run --locked --directory worker pytest -m 'not slow'
  web:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
      - uses: actions/setup-node@v4
        with: {node-version: 22, cache: npm, cache-dependency-path: web/package-lock.json}
      - run: npm ci
        working-directory: web
      - run: npm test && npm run build
        working-directory: web
```

Create `Makefile`:

```make
.PHONY: test test-go test-worker test-web up down
up:
	docker compose -f deploy/docker-compose.yml up -d postgres minio
down:
	docker compose -f deploy/docker-compose.yml down
test-go:
	go test ./...
test-worker:
	uv run --locked --directory worker pytest -m "not slow"
test-web:
	cd web && npm test && npm run build
test: test-go test-worker test-web
```

- [ ] **Step 5: Install and lock dependencies**

Run:

```bash
uv lock --project worker
cd web && npm install react react-dom react-router-dom && npm install -D typescript vite @vitejs/plugin-react @types/react @types/react-dom vitest @testing-library/react @testing-library/user-event @testing-library/jest-dom json-schema-to-typescript jsdom @playwright/test && cd ..
go mod tidy
```

Expected: `uv.lock` and `web/package-lock.json` are reproducible lock artifacts; `go.sum` appears when the first external Go dependency is added in Task 3. Resolve dependency compatibility before continuing; never hide a dependency failure by deleting a test.

- [ ] **Step 6: Document and commit the baseline**

Create `README.md` with prerequisites (Docker, Go 1.26, Python 3.11, uv, Node 22, FFmpeg, FluidSynth), exact `make up` and `make test` commands, and a warning that real models are CPU-intensive.

Run:

```bash
git add . && git commit -m "chore: bootstrap karaoke development environment"
```

Expected: one baseline commit containing the approved spec and plan.

---

### Task 2: Versioned JSON contracts and domain validation

**Files:**
- Create: `contracts/score.schema.json`, `contracts/lyrics.schema.json`, `contracts/visualizer.schema.json`, `contracts/contracts.go`
- Create: `worker/karaoke_worker/domain.py`, `worker/karaoke_worker/contracts.py`
- Test: `worker/tests/test_domain.py`, `worker/tests/fixtures/score_valid.json`, `worker/tests/fixtures/lyrics_valid.json`

- [ ] **Step 1: Write failing domain tests**

Create `worker/tests/test_domain.py`:

```python
import json
from pathlib import Path
import pytest
from karaoke_worker.domain import validate_score, validate_lyrics

FIXTURES = Path(__file__).parent / "fixtures"

def test_valid_score_and_lyrics():
    score = json.loads((FIXTURES / "score_valid.json").read_text())
    lyrics = json.loads((FIXTURES / "lyrics_valid.json").read_text())
    validate_score(score)
    validate_lyrics(lyrics)

def test_rejects_word_outside_its_line():
    lyrics = json.loads((FIXTURES / "lyrics_valid.json").read_text())
    lyrics["lines"][0]["words"][0]["end_ms"] = 2000
    with pytest.raises(ValueError, match="word outside line"):
        validate_lyrics(lyrics)

def test_rejects_note_outside_production():
    score = json.loads((FIXTURES / "score_valid.json").read_text())
    score["tracks"][0]["notes"][0]["start_ms"] = 5000
    with pytest.raises(ValueError, match="note outside duration"):
        validate_score(score)
```

Create `worker/tests/fixtures/score_valid.json`:

```json
{
  "schema_version": 1,
  "duration_ms": 4000,
  "ppq": 480,
  "tempos": [{"time_ms": 0, "bpm": 120.0}],
  "tracks": [{
    "id": "d0f43cf6-fb6c-4f17-b5fd-366084c2a502",
    "name": "Bass", "kind": "pitched", "channel": 1, "program": 33,
    "volume": 100, "pan": 64, "muted": false,
    "notes": [{
      "id": "8b2c7048-23ef-45aa-9767-efabf17fbf55",
      "pitch": 48, "start_ms": 0, "duration_ms": 500, "velocity": 90
    }]
  }]
}
```

Create `worker/tests/fixtures/lyrics_valid.json`:

```json
{
  "schema_version": 1,
  "duration_ms": 4000,
  "language": "ru",
  "lines": [{
    "id": "219f3c3b-99b0-4970-a1ed-315f1630bb6b",
    "text": "Привет", "start_ms": 0, "end_ms": 500, "confidence": 0.9,
    "words": [{"text": "Привет", "start_ms": 0, "end_ms": 500, "confidence": 0.9}]
  }]
}
```

- [ ] **Step 2: Run the tests and verify the failure**

Run: `uv run --locked --directory worker pytest tests/test_domain.py -q`
Expected: FAIL because `karaoke_worker.domain` does not exist.

- [ ] **Step 3: Define the score schema**

Create `contracts/score.schema.json` requiring all shown fields and rejecting additional properties:

```json
{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "$id": "https://karaoke.local/contracts/score.schema.json",
  "type": "object",
  "required": ["schema_version", "duration_ms", "ppq", "tempos", "tracks"],
  "additionalProperties": false,
  "properties": {
    "schema_version": {"const": 1},
    "duration_ms": {"type": "integer", "minimum": 1},
    "ppq": {"const": 480},
    "tempos": {
      "type": "array", "minItems": 1,
      "items": {"$ref": "#/$defs/tempo"}
    },
    "tracks": {"type": "array", "items": {"$ref": "#/$defs/track"}}
  },
  "$defs": {
    "tempo": {
      "type": "object", "required": ["time_ms", "bpm"], "additionalProperties": false,
      "properties": {"time_ms": {"type": "integer", "minimum": 0}, "bpm": {"type": "number", "minimum": 20, "maximum": 400}}
    },
    "note": {
      "type": "object", "required": ["id", "pitch", "start_ms", "duration_ms", "velocity"], "additionalProperties": false,
      "properties": {
        "id": {"type": "string", "format": "uuid", "pattern": "^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$"},
        "pitch": {"type": "integer", "minimum": 0, "maximum": 127},
        "start_ms": {"type": "integer", "minimum": 0},
        "duration_ms": {"type": "integer", "minimum": 1},
        "velocity": {"type": "integer", "minimum": 1, "maximum": 127}
      }
    },
    "track": {
      "type": "object",
      "required": ["id", "name", "kind", "channel", "program", "volume", "pan", "muted", "notes"],
      "additionalProperties": false,
      "properties": {
        "id": {"type": "string", "format": "uuid", "pattern": "^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$"},
        "name": {"type": "string", "minLength": 1},
        "kind": {"enum": ["pitched", "drums"]},
        "channel": {"type": "integer", "minimum": 0, "maximum": 15},
        "program": {"type": "integer", "minimum": 0, "maximum": 127},
        "volume": {"type": "integer", "minimum": 0, "maximum": 127},
        "pan": {"type": "integer", "minimum": 0, "maximum": 127},
        "muted": {"type": "boolean"},
        "notes": {"type": "array", "items": {"$ref": "#/$defs/note"}}
      }
    }
  }
}
```

Create `contracts/lyrics.schema.json`:

```json
{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "$id": "https://karaoke.local/contracts/lyrics.schema.json",
  "type": "object",
  "required": ["schema_version", "duration_ms", "language", "lines"],
  "additionalProperties": false,
  "properties": {
    "schema_version": {"const": 1},
    "duration_ms": {"type": "integer", "minimum": 1},
    "language": {"enum": ["ru", "en"]},
    "lines": {"type": "array", "items": {"$ref": "#/$defs/line"}}
  },
  "$defs": {
    "word": {
      "type": "object", "required": ["text", "start_ms", "end_ms", "confidence"],
      "additionalProperties": false,
      "properties": {
        "text": {"type": "string"},
        "start_ms": {"type": "integer", "minimum": 0},
        "end_ms": {"type": "integer", "minimum": 1},
        "confidence": {"type": "number", "minimum": 0, "maximum": 1}
      }
    },
    "line": {
      "type": "object", "required": ["id", "text", "start_ms", "end_ms", "confidence", "words"],
      "additionalProperties": false,
      "properties": {
        "id": {"type": "string", "format": "uuid", "pattern": "^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$"},
        "text": {"type": "string"},
        "start_ms": {"type": "integer", "minimum": 0},
        "end_ms": {"type": "integer", "minimum": 1},
        "confidence": {"type": "number", "minimum": 0, "maximum": 1},
        "words": {"type": "array", "items": {"$ref": "#/$defs/word"}}
      }
    }
  }
}
```

Create `contracts/visualizer.schema.json`:

```json
{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "$id": "https://karaoke.local/contracts/visualizer.schema.json",
  "type": "object",
  "required": ["schema_version", "theme", "background", "foreground", "show_wave"],
  "additionalProperties": false,
  "properties": {
    "schema_version": {"const": 1},
    "theme": {"enum": ["dark", "light"]},
    "background": {"type": "string", "minLength": 7, "maxLength": 7, "pattern": "^#[0-9A-Fa-f]{6}$"},
    "foreground": {"type": "string", "minLength": 7, "maxLength": 7, "pattern": "^#[0-9A-Fa-f]{6}$"},
    "show_wave": {"type": "boolean"},
    "cover_asset": {"type": "string", "format": "uuid", "pattern": "^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$"}
  }
}
```

- [ ] **Step 4: Implement schema and semantic validation**

Create `contracts/contracts.go` so Go can embed schemas without parent-directory `go:embed` patterns:

```go
package contracts

import "embed"

//go:embed *.schema.json
var FS embed.FS
```

Create `contracts.py`:

```python
import json
from functools import lru_cache
from pathlib import Path
from jsonschema import Draft202012Validator, FormatChecker

ROOT = Path(__file__).resolve().parents[2] / "contracts"
CONTRACT_NAMES = frozenset({"score", "lyrics", "visualizer", "manifest"})

@lru_cache
def validator(name: str) -> Draft202012Validator:
    if name not in CONTRACT_NAMES:
        raise ValueError(f"unknown contract: {name!r}")
    schema = json.loads((ROOT / f"{name}.schema.json").read_text(encoding="utf-8"))
    return Draft202012Validator(schema, format_checker=FormatChecker())

def validate_contract(name: str, value: dict) -> None:
    errors = sorted(validator(name).iter_errors(value), key=lambda e: list(e.path))
    if errors:
        error = errors[0]
        path = ".".join(str(part) for part in error.path)
        raise ValueError(f"{name} contract at {path}: {error.message}")

def contract_json_dumps(value: object) -> str:
    """Serialize contract JSON; NaN/Infinity are rejected (ValueError)."""
    return json.dumps(value, ensure_ascii=False, allow_nan=False)
```

Superseded by Task 10 (canonical field paths): the dotted `tracks.0.id` path above is ambiguous and no longer used. `validate_contract` now raises `ContractError(ValueError)` with `.contract`, `.path`, `.message` and the text `"{contract} contract at {path}: {message}"`, where `path` uses the canonical form shared with Go: `$` root, `.key` members, `[i]` array items (e.g. `$.tracks[0].notes[0].start_ms`); schema errors are ordered by path (indexes numerically, before member names) and a root error is `$`. Every semantic error in `domain.py` is a `ContractError` with its path and unchanged phrase. See Task 10.

All code that persists or uploads contract JSON must call `contract_json_dumps` so non-standard NaN/Infinity never cross Go/JS boundaries. Tempo `bpm` is bounded to 20..400 (MIDI-safe) and `domain.py` additionally rejects non-finite bpm and line/word confidence with `math.isfinite`. UUID fields use `format: uuid` plus the lowercase canonical pattern, so case-variant duplicate IDs are rejected by schema; visualizer colours have `minLength`/`maxLength` 7.

Create `domain.py`:

```python
import math

from karaoke_worker.contracts import validate_contract

def validate_score(score: dict) -> None:
    validate_contract("score", score)
    tempos = score["tempos"]
    if any(not math.isfinite(t["bpm"]) for t in tempos):
        raise ValueError("tempo bpm must be finite")
    if tempos[0]["time_ms"] != 0:
        raise ValueError("first tempo must start at zero")
    if any(a["time_ms"] >= b["time_ms"] for a, b in zip(tempos, tempos[1:])):
        raise ValueError("tempo times must be strictly increasing")
    track_ids = set()
    note_ids = set()
    for track in score["tracks"]:
        if track["id"] in track_ids:
            raise ValueError("duplicate track id")
        track_ids.add(track["id"])
        if (track["kind"] == "drums") != (track["channel"] == 9):
            raise ValueError("drums require channel 9 and pitched tracks reject it")
        for note in track["notes"]:
            if note["id"] in note_ids:
                raise ValueError("duplicate note id")
            note_ids.add(note["id"])
            if note["start_ms"] + note["duration_ms"] > score["duration_ms"]:
                raise ValueError("note outside duration")

def validate_lyrics(lyrics: dict) -> None:
    validate_contract("lyrics", lyrics)
    previous_end = 0
    line_ids = set()
    for line in lyrics["lines"]:
        if line["id"] in line_ids:
            raise ValueError("duplicate line id")
        line_ids.add(line["id"])
        if line["start_ms"] >= line["end_ms"] or line["end_ms"] > lyrics["duration_ms"]:
            raise ValueError("invalid line timing")
        if line["start_ms"] < previous_end:
            raise ValueError("overlapping lines")
        if not math.isfinite(line["confidence"]):
            raise ValueError("line confidence must be finite")
        previous_end = line["end_ms"]
        previous_word_end = line["start_ms"]
        for word in line["words"]:
            if not math.isfinite(word["confidence"]):
                raise ValueError("word confidence must be finite")
            if word["start_ms"] >= word["end_ms"]:
                raise ValueError("invalid word timing")
            if word["start_ms"] < line["start_ms"] or word["end_ms"] > line["end_ms"]:
                raise ValueError("word outside line")
            if word["start_ms"] < previous_word_end:
                raise ValueError("overlapping words")
            previous_word_end = word["end_ms"]
```

- [ ] **Step 5: Verify and commit**

Run: `uv run --locked --directory worker pytest tests/test_domain.py -q`
Expected: 57 passed.

Run:

```bash
git add contracts worker && git commit -m "feat: add versioned score and lyrics contracts"
```

---

### Task 3: Go configuration, health endpoint and migrations

**Files:**
- Create: `internal/config/config.go`, `internal/config/config_test.go`
- Create: `internal/httpapi/router.go`, `internal/httpapi/router_test.go`, `cmd/api/main.go`
- Create: `internal/database/migrate.go`, `migrations/migrations.go`, `migrations/000001_initial.sql`

- [ ] **Step 1: Write failing configuration and health tests**

Create `internal/config/config_test.go`:

```go
package config

import "testing"

func setValidEnv(t *testing.T) {
	t.Helper()
	t.Setenv("DATABASE_URL", "postgres://test")
	t.Setenv("WORKER_TOKEN", "0123456789abcdef0123456789abcdef")
	t.Setenv("S3_ENDPOINT", "http://localhost:9000")
	t.Setenv("S3_REGION", "us-east-1")
	t.Setenv("S3_BUCKET", "karaoke")
	t.Setenv("S3_ACCESS_KEY", "karaoke")
	t.Setenv("S3_SECRET_KEY", "karaoke-local-only")
}

func TestLoadRejectsShortWorkerToken(t *testing.T) {
	setValidEnv(t)
	t.Setenv("WORKER_TOKEN", "short")
	if _, err := Load(); err == nil {
		t.Fatal("expected invalid worker token error")
	}
}

func TestLoadDefaults(t *testing.T) {
	setValidEnv(t)
	cfg, err := Load()
	if err != nil { t.Fatal(err) }
	if cfg.MaxSourceBytes != 1073741824 || cfg.MaxDurationMS != 1200000 {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}
}
```

Create `internal/httpapi/router_test.go` asserting `GET /healthz` returns 200 and `{"status":"ok"}` with content type `application/json`.

- [ ] **Step 2: Verify tests fail**

Run: `go test ./internal/config ./internal/httpapi`
Expected: compile failure because `Load` and `NewRouter` are undefined.

- [ ] **Step 3: Implement configuration and health route**

Install the first external Go dependencies:

```bash
go get github.com/jackc/pgx/v5 github.com/pressly/goose/v3
```

`Config` contains `DatabaseURL`, `S3Endpoint`, `S3PublicEndpoint`, `S3Region`, `S3Bucket`, `S3AccessKey`, `S3SecretKey`, `WorkerToken`, `SessionTTL`, `MaxSourceBytes`, `MaxDurationMS`, `ListenAddress`. Parse durations and integers with `time.ParseDuration` and `strconv.ParseInt`; require worker tokens of at least 32 characters and all S3 values except `S3PublicEndpoint`, which defaults to `S3Endpoint`. Default `ListenAddress` to `:8080`.

Implement:

```go
func NewRouter() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})
	return mux
}
```

`cmd/api/main.go` loads config, opens pgxpool, runs migrations, constructs the router and shuts down on SIGINT/SIGTERM with a 10-second timeout.

- [ ] **Step 4: Add the initial migration**

Create a single combined `migrations/000001_initial.sql` (goose treats separate `.up.sql`/`.down.sql` files with the same version as a duplicate and panics). It holds the `-- +goose Up` section followed by the `-- +goose Down` section:

```sql
-- +goose Up
CREATE EXTENSION IF NOT EXISTS pgcrypto;
CREATE TYPE production_status AS ENUM
  ('uploaded','processing','needs_editing','rendering','published','failed','cancelled');
CREATE TYPE job_status AS ENUM ('queued','leased','succeeded','failed','cancelled');
CREATE TYPE job_kind AS ENUM
  ('ingest','separate','transcribe_lyrics','transcribe_score','render_preview','render_package');
CREATE TYPE user_role AS ENUM ('admin','editor');

CREATE TABLE users (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  email text NOT NULL,
  password_hash text NOT NULL,
  role user_role NOT NULL,
  active boolean NOT NULL DEFAULT true,
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX users_email_unique ON users (lower(email));

CREATE TABLE sessions (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  user_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  token_hash bytea NOT NULL UNIQUE CHECK (octet_length(token_hash) = 32),
  csrf_hash bytea NOT NULL CHECK (octet_length(csrf_hash) = 32),
  expires_at timestamptz NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE productions (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  title text NOT NULL CHECK (length(trim(title)) > 0),
  artist text NOT NULL DEFAULT '',
  language text NOT NULL CHECK (language IN ('ru','en')),
  status production_status NOT NULL DEFAULT 'uploaded',
  created_by uuid NOT NULL REFERENCES users(id),
  current_revision_id uuid,
  published_revision_id uuid,
  source_id uuid,
  duration_ms bigint CHECK (duration_ms > 0),
  last_error jsonb,
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE sources (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  production_id uuid NOT NULL UNIQUE REFERENCES productions(id) ON DELETE CASCADE,
  storage_key text NOT NULL UNIQUE,
  sha256 text NOT NULL CHECK (sha256 ~ '^[0-9a-f]{64}$'),
  size_bytes bigint NOT NULL CHECK (size_bytes > 0),
  mime text NOT NULL,
  media_kind text CHECK (media_kind IN ('audio','video')),
  duration_ms bigint CHECK (duration_ms > 0),
  technical jsonb NOT NULL DEFAULT '{}',
  deleted_at timestamptz,
  created_at timestamptz NOT NULL DEFAULT now()
);
ALTER TABLE productions ADD CONSTRAINT productions_source_fk
  FOREIGN KEY (source_id) REFERENCES sources(id);

CREATE TABLE soundfonts (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  name text NOT NULL,
  version text NOT NULL,
  license_text text NOT NULL,
  storage_key text NOT NULL UNIQUE,
  sha256 text NOT NULL UNIQUE CHECK (sha256 ~ '^[0-9a-f]{64}$'),
  created_by uuid NOT NULL REFERENCES users(id),
  created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE revisions (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  production_id uuid NOT NULL REFERENCES productions(id) ON DELETE CASCADE,
  parent_id uuid REFERENCES revisions(id),
  number bigint NOT NULL,
  version bigint NOT NULL,
  base_version bigint,
  score jsonb NOT NULL,
  lyrics jsonb NOT NULL,
  visualizer jsonb NOT NULL,
  settings jsonb NOT NULL DEFAULT '{}',
  change_summary text NOT NULL DEFAULT '',
  created_by uuid NOT NULL REFERENCES users(id),
  created_at timestamptz NOT NULL DEFAULT now(),
  UNIQUE (production_id, number),
  UNIQUE (production_id, version)
);
ALTER TABLE productions ADD CONSTRAINT productions_current_revision_fk
  FOREIGN KEY (current_revision_id) REFERENCES revisions(id);
ALTER TABLE productions ADD CONSTRAINT productions_published_revision_fk
  FOREIGN KEY (published_revision_id) REFERENCES revisions(id);

CREATE TABLE jobs (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  production_id uuid NOT NULL REFERENCES productions(id) ON DELETE CASCADE,
  revision_id uuid REFERENCES revisions(id),
  kind job_kind NOT NULL,
  status job_status NOT NULL DEFAULT 'queued',
  input_hash text NOT NULL,
  parameters jsonb NOT NULL DEFAULT '{}',
  progress integer NOT NULL DEFAULT 0 CHECK (progress BETWEEN 0 AND 100),
  attempts integer NOT NULL DEFAULT 0,
  max_attempts integer NOT NULL DEFAULT 3 CHECK (max_attempts = 3),
  available_at timestamptz NOT NULL DEFAULT now(),
  lease_owner text,
  lease_token_hash bytea,
  lease_expires_at timestamptz,
  heartbeat_at timestamptz,
  warnings jsonb NOT NULL DEFAULT '[]',
  error jsonb,
  output jsonb,
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now(),
  completed_at timestamptz
);
CREATE UNIQUE INDEX jobs_idempotency_idx
  ON jobs (production_id, COALESCE(revision_id, '00000000-0000-0000-0000-000000000000'::uuid), kind, input_hash);
CREATE INDEX jobs_claim_idx ON jobs (status, available_at, created_at) WHERE status = 'queued';

CREATE TABLE assets (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  production_id uuid NOT NULL REFERENCES productions(id) ON DELETE CASCADE,
  revision_id uuid REFERENCES revisions(id),
  kind text NOT NULL,
  storage_key text NOT NULL UNIQUE,
  mime text NOT NULL,
  size_bytes bigint NOT NULL CHECK (size_bytes >= 0),
  sha256 text NOT NULL CHECK (sha256 ~ '^[0-9a-f]{64}$'),
  created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE packages (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  production_id uuid NOT NULL REFERENCES productions(id),
  revision_id uuid NOT NULL REFERENCES revisions(id),
  version bigint NOT NULL,
  render_config_hash text NOT NULL CHECK (render_config_hash ~ '^[0-9a-f]{64}$'),
  manifest_asset_id uuid NOT NULL REFERENCES assets(id),
  created_by uuid NOT NULL REFERENCES users(id),
  created_at timestamptz NOT NULL DEFAULT now(),
  UNIQUE (production_id, version)
);
CREATE UNIQUE INDEX packages_revision_config_idx ON packages (revision_id, render_config_hash);

CREATE TABLE deletion_tasks (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  storage_key text NOT NULL UNIQUE,
  requested_by uuid NOT NULL REFERENCES users(id),
  attempts integer NOT NULL DEFAULT 0,
  last_error text,
  created_at timestamptz NOT NULL DEFAULT now()
);
```

Note: Task 6's `migrations/000004_job_inputs.sql` adds `jobs.input jsonb NOT NULL DEFAULT '{}'` (CHECK object), back-fills existing ingest jobs with `{"source_key": "sources/{production}/{input_hash}"}` (the immutable key derives from the source hash) and leaves other existing rows at `{}`; Down drops the column without touching rows.

Note: `jobs_idempotency_idx` above is the initial (000001) form. Task 5's `migrations/000003_attachment_integrity.sql` replaces it with the partial unique index `jobs_active_idempotency_idx` on the same columns `WHERE status IN ('queued','leased')`: idempotency applies to active jobs only, terminal jobs (`succeeded`, `failed`, `cancelled`) remain as history, and a genuinely new attachment may enqueue a fresh job with the same input hash. Its Down restores the all-status index and intentionally fails if terminal history now contains duplicates.

Then, in the same file, after the Up section:

```sql
-- +goose Down
DROP TABLE IF EXISTS deletion_tasks;
DROP TABLE IF EXISTS packages;
DROP TABLE IF EXISTS assets;
DROP TABLE IF EXISTS jobs;
ALTER TABLE productions DROP CONSTRAINT IF EXISTS productions_current_revision_fk;
ALTER TABLE productions DROP CONSTRAINT IF EXISTS productions_published_revision_fk;
ALTER TABLE productions DROP CONSTRAINT IF EXISTS productions_source_fk;
DROP TABLE IF EXISTS revisions;
DROP TABLE IF EXISTS soundfonts;
DROP TABLE IF EXISTS sources;
DROP TABLE IF EXISTS productions;
DROP TABLE IF EXISTS sessions;
DROP TABLE IF EXISTS users;
DROP TYPE IF EXISTS user_role;
DROP TYPE IF EXISTS job_kind;
DROP TYPE IF EXISTS job_status;
DROP TYPE IF EXISTS production_status;
```

Create `migrations/migrations.go`:

```go
package migrations

import "embed"

//go:embed *.sql
var FS embed.FS
```

`internal/database/migrate.go` calls `goose.SetBaseFS(migrations.FS)` and `goose.Up` during API startup. Use a `cmd/api -migrate-down` development-only flag guarded by `ALLOW_MIGRATION_DOWN=true`, which rolls back all migrations to version 0, for the down/up verification. `-migrate-only` runs Up and exits.

- [ ] **Step 5: Verify and commit**

Run: `go test ./...`
Expected: all Go tests pass.

Apply migration to Docker PostgreSQL, then run down/up once and verify no error. Commit:

```bash
git add cmd internal migrations go.mod go.sum && git commit -m "feat: add api foundation and initial schema"
```

---

### Task 4: Staff authentication, sessions and role authorization

**Files:**
- Create: `internal/auth/password.go`, `internal/auth/service.go`, `internal/auth/repository.go`
- Create: `internal/auth/handler.go`, `internal/auth/middleware.go`, `internal/auth/service_test.go`
- Modify: `internal/httpapi/router.go`, `cmd/api/main.go`

- [ ] **Step 1: Write failing auth tests**

Test password hashing, opaque-token hashing and role gates:

```go
func TestPasswordRoundTrip(t *testing.T) {
	hash, err := HashPassword("correct horse battery staple")
	if err != nil { t.Fatal(err) }
	if !VerifyPassword(hash, "correct horse battery staple") { t.Fatal("valid password rejected") }
	if VerifyPassword(hash, "wrong") { t.Fatal("wrong password accepted") }
}

func TestRequireEditorRejectsAnonymous(t *testing.T) {
	next := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Fatal("must not run") })
	r := httptest.NewRequest(http.MethodGet, "/v1/productions", nil)
	w := httptest.NewRecorder()
	RequireEditor(next).ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized { t.Fatalf("got %d", w.Code) }
}
```

Add service tests using pgxmock or a real PostgreSQL transaction: login sets `HttpOnly`, `SameSite=Lax` cookie; invalid credentials return the same 401 error; logout deletes the session; expired sessions are rejected.

- [ ] **Step 2: Verify auth tests fail**

Run: `go test ./internal/auth -v`
Expected: compile failure for missing auth functions.

- [ ] **Step 3: Implement passwords and database-backed sessions**

Install cryptography support:

```bash
go get golang.org/x/crypto
```

Encode Argon2id hashes using the standard modular-crypt representation with version 19, memory 65536 KiB, three iterations and parallelism 1. Use `golang.org/x/crypto/argon2`; compare decoded hashes with `subtle.ConstantTimeCompare`.

Generate sessions from 32 crypto-random bytes, store only SHA-256(token), and set:

```go
http.SetCookie(w, &http.Cookie{
	Name: "karaoke_session", Value: rawToken, Path: "/", HttpOnly: true,
	SameSite: http.SameSiteLaxMode, Secure: request.TLS != nil,
	Expires: time.Now().Add(ttl),
})
```

Add a double-submit CSRF cookie `karaoke_csrf` with `HttpOnly: false`; mutating `/v1/` requests must match its value to `X-CSRF-Token`. Login is limited to five attempts per IP and normalized email per rolling minute using an in-memory limiter suitable for the single API process. Each attempt atomically reserves a slot under the limiter mutex before any store lookup or Argon2 work, so concurrent attempts count toward the limit and at most five password evaluations can begin; a successful login resets the key. All Argon2 work (hashing, verification, the unknown-user dummy verification and bootstrap) is bounded by a process-wide semaphore of 2 with a 2-second bounded wait; on timeout login returns 503 `password_service_busy`.

- [ ] **Step 4: Add routes and bootstrap admin**

Routes: `POST /v1/auth/login`, `POST /v1/auth/logout`, `GET /v1/auth/me`. `GET /v1/auth/me` returns `{id,email,role}`. `RequireRole("admin")` guards soundfont routes; `RequireRole("admin","editor")` guards production/revision/package routes.

On startup, if `ADMIN_EMAIL` and `ADMIN_PASSWORD` are set and no admin exists, create one; otherwise do not create a default account. Never log passwords, raw session tokens or CSRF tokens.

- [ ] **Step 5: Verify and commit**

Run: `go test ./...`
Expected: PASS, including CSRF and expired-session tests.

Commit:

```bash
git add cmd internal go.mod go.sum && git commit -m "feat: secure staff authentication and authorization"
```

---

### Task 5: Productions and direct S3 source upload

**Files:**
- Create: `internal/storage/s3.go`, `internal/storage/s3_test.go`
- Create: `internal/productions/model.go`, `internal/productions/repository.go`
- Create: `internal/productions/service.go`, `internal/productions/handler.go`, `internal/productions/service_test.go`
- Create: `migrations/000002_source_uploads.sql`, `migrations/000003_attachment_integrity.sql`
- Test: `internal/productions/integrity_test.go`, `internal/productions/handler_test.go`

- [ ] **Step 1: Write failing upload workflow tests**

Cover:

1. `POST /v1/productions` creates `uploaded` metadata with title, artist and language `ru`/`en`.
2. `POST /v1/productions/{id}/source-upload` accepts declared MIME/size and returns a five-minute presigned PUT URL.
3. Declared size over `MaxSourceBytes` returns 413.
4. `POST /v1/productions/{id}/source-complete` requires the expected S3 object, verifies actual size and SHA-256, then creates an `ingest` job.
5. Repeating `source-complete` with the same SHA-256 returns the existing ingest job instead of duplicating it.
6. A user cannot access another production by guessing its UUID unless they are an admin or its creator.

Use MinIO integration for object existence and hash; use repository fakes for handler error mapping.

- [ ] **Step 2: Verify the new tests fail**

Run: `go test ./internal/productions ./internal/storage -v`
Expected: missing package implementation failure.

- [ ] **Step 3: Implement S3 storage**

Install the S3 SDK:

```bash
go get github.com/aws/aws-sdk-go-v2 github.com/aws/aws-sdk-go-v2/config github.com/aws/aws-sdk-go-v2/credentials github.com/aws/aws-sdk-go-v2/service/s3
```

Use AWS SDK Go v2 with `BaseEndpoint`, path-style addressing and static credentials. Build `aws.Config` explicitly rather than with `config.LoadDefaultConfig`: the `aws-sdk-go-v2/config` module is intentionally not a dependency (`go mod tidy` drops it after the install step), because static explicit configuration prevents ambient AWS environment variables or shared config/credential files from leaking into the client. Expose only:

```go
type Store interface {
	PresignPut(ctx context.Context, aud Audience, key, contentType string, size int64, ttl time.Duration) (PresignedRequest, error)
	PresignGet(ctx context.Context, aud Audience, key string, ttl time.Duration) (PresignedRequest, error)
	Head(ctx context.Context, key string) (ObjectInfo, error)
	StreamSHA256(ctx context.Context, key, ifMatch string) (Digest, error)
	Copy(ctx context.Context, src, dst, ifMatch string) error
	Delete(ctx context.Context, key string) error
}
```

Construct two presigning clients over the same bucket: the internal client uses `S3Endpoint` for worker URLs and the public client uses `S3PublicEndpoint` for browser URLs. `Head` and streaming hash verification use the internal client. Browser upload/source-preview handlers use public URLs; `/internal/v1/assets/sign` uses internal URLs. Never change the host of an already signed URL, because that invalidates its signature.

`ObjectInfo` contains `Size`, `ContentType` and `ETag`: S3 HEAD cannot compute a content SHA-256. `StreamSHA256` streams the object through SHA-256 with `io.Copy` (never loading the whole source into memory), conditional on `IfMatch` = the HEAD ETag, and returns the digest and byte count. `Copy` is a server-side `CopyObject` on the internal endpoint with a per-segment escaped `bucket/key` copy source and `CopySourceIfMatch`; a 412 maps to `ErrPreconditionFailed`.

Two key kinds exist. The browser's presigned PUT targets the mutable upload key `sources/{production_uuid}/uploads/{ticket_uuid}` (the hash is unknown before upload). After verification the server copies the exact verified bytes to the immutable final key `sources/{production_uuid}/{sha256}`; no presigned URL ever covers a final key, so reusing a still-valid upload URL can only create an orphan upload object, never change an attached source. `sources.storage_key` and the ticket's `final_key` hold the final key, `sources.sha256` the hash. Keys reject empty, absolute, backslashed and `..` forms, and completion requires the exact `sources/{production_uuid}/uploads/` prefix.

- [ ] **Step 4: Implement production handlers**

Endpoints:

```text
POST   /v1/productions
GET    /v1/productions
GET    /v1/productions/{id}
PATCH /v1/productions/{id}
POST   /v1/productions/{id}/source-upload
POST   /v1/productions/{id}/source-complete
DELETE /v1/productions/{id}/source
GET    /v1/productions/{id}/source-url
```

Source upload tickets are persisted in `source_uploads` (`migrations/000002_source_uploads.sql`, extended by `000003_attachment_integrity.sql`) so completion can prove the server issued the key and reload the declared state. Each ticket records the production, the upload key (unique), the declared size and content type (both signed into the presigned PUT), the original filename, the requesting user, the presigned-URL expiry, and on consumption `consumed_at`, `final_key` and `sha256` (all three set together or not at all). Tickets are consumed, never deleted. Ticket expiry governs only the presigned upload request: completion may happen after a large upload that started before expiry has finished, so completion does not reject expired tickets. Sweeping abandoned tickets and their objects is outside this task.

`source-complete` (body: only `key`):

1. Load the ticket for this production and key, else 422 `unknown_upload`.
2. Consumed ticket (fast path, no S3 access): return the latest ingest job for its hash (whatever its status) only while the live source has exactly the ticket's `final_key` and `sha256`; otherwise 409 `upload_consumed` and nothing is mutated.
3. A different live source: 409 `source_exists`.
4. HEAD the upload key (exists, declared size and type, ETag), stream SHA-256 with `IfMatch` ETag, re-check the byte count. A changed object is 409 `object_changed`; nothing in the database changes.
5. One transaction: lock the production `FOR UPDATE`; consume with `UPDATE source_uploads SET consumed_at = now(), final_key = $final, sha256 = $sha WHERE id = $ticket AND production_id = $production AND consumed_at IS NULL`. Zero rows means another request consumed it first: answer as in step 2 and never upsert. Then refuse a different attached source, delete any pending `deletion_tasks` row for the final key (its row lock serializes with a running deletion), `CopyObject` upload key to final key with `CopySourceIfMatch`, upsert the source, set `source_id` and status `processing`, insert the ingest job (`input_hash` = SHA-256, `input` = `{"source_key": <final key>}` once Task 6's migration 000004 exists, `whisper_model=small`, `demucs_model=htdemucs`, `language=<productions.language read under the same row lock>`) with `ON CONFLICT DO NOTHING` against the active-job index, and insert a deletion task for the upload key. Any failure rolls back everything, including consumption.
6. After commit, delete the upload object through its deletion task; a failure keeps the task (attempts, last error) and does not fail the valid attachment.

Deletion requires admin and succeeds only when no package depends on the production (409 `has_packages`). One transaction: lock the production, cancel every `queued`/`leased` job of the production and clear `lease_owner`, `lease_token_hash`, `lease_expires_at` and `heartbeat_at` (so a stale worker lease can never validate), mark the source deleted, clear `source_id`, return `processing`/`failed` status to `uploaded`, and insert a deletion task for the final key. After commit each pending task for the production prefix is processed while holding its row lock: a key that is a live source again is dropped without touching S3; otherwise the object is deleted and the task removed, or on S3 failure the attempt count and error are kept (202 `cleanup_pending`) and a later DELETE retries. Re-uploading identical bytes after deletion consumes a new ticket, re-creates the same final key, and enqueues a fresh queued ingest job; terminal jobs remain history. Source preview is a ten-minute GET URL available only to authorized staff.

`PATCH` accepts only title, artist and ru/en language; render copies these values into the new package manifest without mutating old manifests. Source upload accepts only filenames ending in `.mp3`, `.wav`, `.flac`, `.ogg`, `.m4a`, `.mp4`, `.mkv` or `.webm` (case-insensitive). MIME and declared size are preliminary checks; FFprobe remains authoritative. Reject path separators in the original filename and use only the server-generated object key.

- [ ] **Step 5: Verify and commit**

Run PostgreSQL/MinIO integration tests, then `go test ./...`.
Expected: PASS and no duplicate ingest job after two completion calls. Also verify `migrations/000003_attachment_integrity.sql` Down and Up on a scratch database, and cover: stale completion after source deletion does not reattach; identical bytes re-attached after deletion get a new active ingest job; detach cancels active jobs and clears leases; bytes changed between HEAD/hash/copy (including swap-and-restore) fail with no database change; re-PUT after completion does not change the final source.

Commit:

```bash
git add internal migrations && git commit -m "feat: ingest productions through direct s3 uploads"
```

---

### Task 6: Durable jobs, leases and worker protocol

**Files:**
- Create: `internal/jobs/model.go`, `internal/jobs/repository.go`, `internal/jobs/service.go`
- Create: `internal/jobs/handler.go`, `internal/jobs/service_test.go`, `internal/jobs/handler_test.go`
- Create: `worker/karaoke_worker/api_client.py`, `worker/karaoke_worker/main.py`
- Create: `migrations/000004_job_inputs.sql`; Modify: `internal/productions/repository.go` (ingest input), `internal/httpapi/router.go`, `cmd/api/main.go`
- Test: `worker/tests/test_api_client.py`, `internal/jobs/flow_test.go` (source-complete to claim to complete, detach, migration Down/Up, MinIO signing), `internal/jobs/main_test.go` (scratch database)

- [ ] **Step 1: Write failing lease and stale-worker tests**

Go tests must prove:

- Two concurrent claims return different jobs using `FOR UPDATE SKIP LOCKED`.
- Claim sets `leased`, a 15-minute expiry and a random 256-bit lease token hash.
- Heartbeat with the correct token extends expiry; a stale token returns 409.
- Each successful claim increments `attempts` once. `RequeueExpired` changes expired leased jobs to queued without changing attempts; the next claim performs the increment.
- A retryable failure is requeued with exponential delay until three attempts, then becomes failed and marks production failed.
- A non-retryable failure becomes failed immediately.
- Completion with a stale token cannot modify artifacts or production state.
- A job cancelled by source deletion (status `cancelled`, lease fields cleared) rejects heartbeat, checkpoint, complete and fail with its old lease token (409).
- Enqueue is idempotent only among active (`queued`/`leased`) jobs; a terminal job with the same input hash does not block a new one.

- [ ] **Step 2: Run tests and verify failure**

Run: `go test ./internal/jobs -v`
Expected: undefined job repository/service failure.

- [ ] **Step 3: Implement the queue and routes**

Routes:

```text
GET  /v1/jobs?production_id=...
POST /v1/jobs/{id}/cancel
POST /v1/jobs/{id}/retry
POST /internal/v1/jobs/claim
POST /internal/v1/jobs/{id}/heartbeat
POST /internal/v1/jobs/{id}/checkpoint
POST /internal/v1/jobs/{id}/complete
POST /internal/v1/jobs/{id}/fail
POST /internal/v1/assets/sign
```

Implemented contract (corrections recorded during Task 6):

- Internal routes accept only `Authorization: Bearer <WORKER_TOKEN>` (SHA-256 of both sides, then constant-time compare); a staff session is not a worker credential and the worker token is not a staff session. Bodies are strict JSON (unknown fields 400); internal bodies are limited to 1 MiB.
- Claim body `{"worker_id", "kinds"}` (`worker_id` 1-128 of `[A-Za-z0-9._:@-]`; `kinds` corrected in Task 7: required, non-empty, every value a `job_kind`, else 422 `invalid_kinds`; the claim query adds `kind = ANY(kinds)`, so unsupported queued jobs are neither leased nor failed, and the response carries `input_hash`). Claim first requeues expired leases, then in one statement leases the oldest available queued job (`ORDER BY available_at, created_at, id ... FOR UPDATE SKIP LOCKED`), sets `attempts = attempts + 1`, `lease_owner`, `heartbeat_at = now()`, `lease_expires_at = now() + 15 min` and stores only `sha256(lease_token)`. The raw 256-bit token (raw URL base64) exists only in the response. All lease times use the database clock.
- Every lease mutation (heartbeat, checkpoint, complete, fail, sign) locks the production row (`FOR NO KEY UPDATE`) and then the job row, the same order as source detachment, and requires `status = 'leased'`, an unexpired lease and a constant-time hash match. Anything else, including unknown or malformed job IDs, is 409 `lease_lost`.
- Expired leases are requeued (`attempts` unchanged, lease fields cleared) by `RequeueExpired`, which runs on every claim and every 30 s in the API (stopped and awaited on shutdown). An expired lease with `attempts >= 3` fails the job with `{"code":"lease_expired",...}` and, for pipeline kinds, the production.
- Fail body `{lease_token, code (snake_case, at most 64), message (at most 2000 bytes), retryable}` is stored as the job `error`. Retryable with `attempts < 3`: requeue with `available_at = now() + Backoff(attempts)`, `Backoff(n) = 2^n s` capped at 30 s. Otherwise the job fails and a pipeline kind sets the production `failed` with `last_error` (only while it is `processing`). Render kinds never change production status here (Task 11).
- Checkpoint `{lease_token, progress 0..100, warnings[{code,message}], assets[{kind,storage_key,mime,size_bytes,sha256}]}` sets progress, appends warnings and upserts assets by `storage_key` (metadata updated in place, never across productions) in one transaction. Asset keys must pass `storage.ValidateKey` and lie under `productions/{production}/working/`; sha256 is lowercase hex, size >= 0, MIME parseable. Complete takes `{lease_token, output (JSON object, at most 1 MiB), warnings, assets}`.
- Complete marks the job `succeeded`, progress 100, stores `output`, clears the lease and, in the same transaction, inserts the next stage (`ingest -> separate -> transcribe_lyrics -> transcribe_score`) with the composed input described under the claim contract, `input_hash = sha256(canonical {"kind","input"})`, the same parameters, and `ON CONFLICT DO NOTHING` on `jobs_active_idempotency_idx`. `transcribe_score` completion sets the production `needs_editing` (initial revision creation is wired by Tasks 9/10). A duplicate completion is 409 and enqueues nothing.
- Staff: `GET /v1/jobs?production_id=` (422 when missing; malformed, unknown and foreign IDs 404), cancel and retry follow production ownership (admin all, editor own). Cancel is allowed for queued/leased jobs only (else 409 `not_cancellable`), clears the lease, and a pipeline kind cancels the production. Retry is allowed for failed jobs only (else 409 `not_retryable`); it requeues the same row with attempts 0, clears error, output, progress and lease, and sets the production `processing`. Under the production and job locks a pipeline retry is refused when any newer pipeline job exists for the production (409 `stale_job`; render jobs are ignored), so an old failed row cannot be revived after a newer chain, for example after deleting and re-attaching identical bytes; it requires the production to be `failed` (409 `invalid_production_state`, also the predicate of the production UPDATE, which must affect exactly one row) and the job input's `source_key` to be the live source (409 `source_changed`). A render retry refuses when an identical job is already active (409 `already_active`). Terminal rows are otherwise kept as history.
- `POST /internal/v1/assets/sign` `{job_id, lease_token, key, operation GET|PUT, content_type, size}` signs with the internal endpoint for at most 15 minutes. GET is allowed for the job input's immutable source key or keys under `productions/{production}/working/`; PUT only under that working prefix, with positive size and content type signed. Package prefixes arrive in Task 11. Other productions, upload keys and traversal are refused (403 `key_not_allowed` / 422) before signing.

Use constant-time worker-token comparison and separate lease-token verification. Job progress is an integer 0–100. Checkpoints store structured warnings and asset metadata in a transaction. `complete` enqueues the next automatic stage; `transcribe_score` instead sets production to `needs_editing`. Cancelling the active pipeline job sets its production to `cancelled`; retry resets it to `processing`. Cancelling a preview does not cancel the production. Job idempotency uses the partial unique index `jobs_active_idempotency_idx` (`WHERE status IN ('queued','leased')`): enqueueing uses `ON CONFLICT DO NOTHING` and returns the existing active job; terminal jobs are history, so retry may requeue or insert a new job for the same input hash. Source deletion (Task 5) cancels queued/leased jobs and clears their lease fields; heartbeat, checkpoint, complete and fail must therefore reject a job that is not `leased` or whose lease token hash does not match, returning 409.

- [ ] **Step 4: Add the typed Python client and polling loop**

Create `api_client.py` using `httpx.Client`, bounded retries for connection errors only, and methods `claim`, `heartbeat`, `checkpoint`, `complete`, `fail`, `sign`, `download`, `upload`, `interruptible_sleep`. Only `ConnectError`/`ConnectTimeout` are retried (`connect_retries`, default 3); read timeouts and other transport failures raise `ApiUnavailable` without retry; 409 `lease_lost` raises `LeaseLost`; other 4xx raise `RequestRejected` (never retried); 5xx raise `ServerError`. Presigned storage requests use a separate client without the bearer header, and presigned URLs never appear in errors. A storage HTTP error raises `StorageError` with structured `code`/`message`/`retryable`: 5xx `storage_unavailable`, 408 `storage_timeout`, 429 `storage_throttled` and 403 `storage_access_denied` (usually an expired presign; the next job attempt signs fresh URLs) are retryable; 404 `storage_not_found` and other 4xx `storage_rejected` are not. There is no inner same-URL retry; retryable faults consume the job's three-attempt budget. `classify_error` preserves these fields. Build the `Authorization` header as `"Bearer " + config.worker_token` and never include tokens in exception strings.

Create `main.py`:

```python
def run_forever(config, client, dispatcher) -> None:
    while not client.stopped:
        job = client.claim(dispatcher.supported_kinds)  # kinds added in Task 7
        if job is None:
            client.interruptible_sleep(2.0)
            continue
        try:
            dispatcher.dispatch(job)
        except Exception as exc:
            client.fail(job, classify_error(exc))
```

The dispatcher heartbeat runs in a background thread every 30 seconds; a lost heartbeat raises `LeaseLost` and stops further publication. `run_forever` does not report a failure for a lost lease, and claim errors from an unavailable API back off instead of crashing. `classify_error` keeps any exception's `code`/`message`/`retryable` attributes (the Task 7 `StageError` shape), marks connection/API availability errors retryable, and maps everything else to nonretryable `internal_error` naming only the exception type. Log job ID, kind, attempt and elapsed time, never credentials.

- [ ] **Step 5: Test client and commit**

Use `httpx.MockTransport` to verify 204 claim polling, 409 lease handling and non-retryable 400 handling. Run:

```bash
go test ./...
uv run --locked --directory worker pytest tests/test_api_client.py -q
```

The job queue tests create a scratch database next to `KARAOKE_TEST_DATABASE_URL` (the role needs CREATEDB; the compose superuser has it), migrate it to the latest version and drop it afterwards, because `Claim` takes the oldest job in the whole database and would race with productions tests on a shared database.

Expected: PASS. Commit Go and Python queue changes with `feat: add durable cpu worker job protocol`.

---

### Task 7: FFmpeg ingest and Demucs separation

**Files:**
- Create: `worker/karaoke_worker/adapters/ffmpeg.py`, `worker/karaoke_worker/adapters/demucs.py`
- Create: `worker/karaoke_worker/adapters/base.py`, `worker/karaoke_worker/pipeline.py`
- Test: `worker/tests/test_ffmpeg.py`, `worker/tests/test_demucs.py`, `worker/tests/test_adapters_base.py`, `worker/tests/test_pipeline.py`, `internal/jobs/media_test.go`
- Modify: `worker/karaoke_worker/main.py`, `worker/karaoke_worker/api_client.py` (claim kinds, `Job.input_hash`), `internal/jobs/*` (claim kind filter, `input_hash` in claims, ingest metadata persistence), `cmd/api/main.go` (`MaxDurationMS`)

- [ ] **Step 1: Write failing subprocess contract tests**

Mock the shared `run_bounded` adapter boundary and assert FFprobe uses JSON output, ingest limits duration to `MAX_DURATION_MS`, and normalized output is 44.1 kHz stereo PCM. A missing audio stream raises `StageError("missing_audio", retryable=False)`.

Demucs test:

```python
import subprocess
import sys
from karaoke_worker.adapters.demucs import separate

def test_demucs_cpu_command(tmp_path, monkeypatch):
    source = tmp_path / "source.wav"
    source.write_bytes(b"test")
    calls = []
    def fake_run(command, timeout, cancel_event):
        calls.append(command)
        stem_dir = tmp_path / "out" / "htdemucs" / "source"
        stem_dir.mkdir(parents=True)
        for name in ("vocals", "drums", "bass", "other"):
            (stem_dir / f"{name}.wav").write_bytes(b"RIFF")
        return subprocess.CompletedProcess(command, 0, b"", b"")
    monkeypatch.setattr("karaoke_worker.adapters.demucs.run_bounded", fake_run)
    separate(source, tmp_path / "out", model="htdemucs")
    assert calls[0][:3] == [sys.executable, "-m", "demucs"]
    assert "--device" in calls[0] and "cpu" in calls[0]
    assert calls[0][calls[0].index("-n") + 1] == "htdemucs"
```

Also test that all four expected stems are required and stem paths cannot escape the job workspace.

- [ ] **Step 2: Run adapter tests and verify failure**

Run: `uv run --locked --directory worker pytest tests/test_ffmpeg.py tests/test_demucs.py -q`
Expected: import failure.

- [ ] **Step 3: Implement bounded media adapters**

Create `base.py` with `StageError(code,message,retryable)` and `run_bounded(command,timeout,cancel_event)` using process groups, captured bounded logs and cancellation termination. Never invoke a shell.

FFmpeg ingest:

```text
ffprobe -v error -show_streams -show_format -of json source.wav
ffmpeg -nostdin -y -i source.wav -map 0:a:0 -ar 44100 -ac 2 -sample_fmt s16 -t <(MAX_DURATION_MS + 1000) / 1000> working.wav
```

Demucs:

```text
python -m demucs -n htdemucs --device cpu -o stems working.wav
```

Return typed artifacts with relative key, MIME, size and SHA-256. FFmpeg exits, model import failures and invalid outputs become structured `StageError` values; only timeout/process interruption may be retryable.

- [ ] **Step 4: Implement stage orchestration**

`pipeline.py` dispatches `ingest` and `separate`, downloads source artifacts into a per-job temporary directory, uploads results to deterministic keys `productions/{id}/working/{stage}/{input_hash}/{filename}`, checkpoints warnings and completes with stage output. Existing output with matching hash is reused.

On `ingest.complete`, Go stores duration and enqueues `separate`; on `separate.complete`, Go enqueues `transcribe_lyrics`. `transcribe_lyrics.complete` enqueues `transcribe_score`.

Implemented contract (corrections recorded during Task 7):

- `run_bounded(command, timeout, cancel_event, *, failure_code="process_failed", cwd, env, max_capture=64 KiB)` uses `subprocess.Popen` with an argument list (never a shell), its own process group (`start_new_session` on POSIX, `CREATE_NEW_PROCESS_GROUP` on Windows) and kills only that group/tree on timeout or cancellation (`killpg` TERM then KILL; `taskkill /T /F` on Windows). stdout/stderr are captured up to `max_capture` bytes each (FFprobe JSON uses 1 MiB) and never copied into error messages. Errors: `tool_unavailable` (cannot start, not retryable), `process_timeout` and `process_cancelled` (retryable), `process_interrupted` (POSIX signal death not sent by us, retryable), otherwise `failure_code` (not retryable). `StageError(code, message, retryable=False)` requires a snake_case code and strips control characters, truncating the message to 2000 bytes; `classify_error` keeps all three fields.
- FFmpeg ingest: size over the limit `source_too_large`; FFprobe nonzero exit `unsupported_media`; unparsable/odd JSON `invalid_probe`; no audio stream `missing_audio`; unknown or non-positive duration `invalid_duration`; header duration over the limit `duration_exceeded` (an early rejection before decoding only); FFmpeg failure `decode_failed`; output that is not one 44.1 kHz stereo `pcm_s16le` stream `invalid_output`. All are not retryable. `media_kind` is `video` when a video stream other than attached cover art exists. `technical` holds only scalar fields (`format_name`, `duration_ms`, `bit_rate`, `size_bytes`, `audio_streams`, `audio{codec_name,sample_rate,channels,channel_layout}`, optional `video{codec_name,width,height}`), never container tags. Limits: `MAX_DURATION_MS` / `MAX_SOURCE_BYTES` from the worker environment (same names and defaults as the API); job parameters `max_duration_ms` / `max_source_bytes` may only tighten them.
- Decoded duration is authoritative (correction from Task 7 review): container/header durations can be far too short (a VBR MP3 without a Xing header concatenated from 5 s at 320 kb/s and 300 s at 32 kb/s probes as about 35 s but decodes to 305 s), so they are never the final duration. The normalize command carries an output cap `-t (max_duration_ms + 1000) ms`, bounding work and output even when the header lies, and `working.wav` is probed again: it must be one `pcm_s16le`, 44.1 kHz, 2-channel stream with time base `1/44100`, and its `duration_ts` (exact sample frames) gives `duration_ms = (frames * 1000 + 22050) // 44100` (rounded half up). 0 ms is `invalid_duration`, a missing/odd sample count `invalid_output`, and more than `max_duration_ms` (including a source truncated by the cap) `duration_exceeded` before Demucs. Media exactly at the limit is accepted. This decoded value is the returned `duration_ms`, `technical.duration_ms` and what the API persists. Real-FFmpeg regressions build that MP3 with libmp3lame (skipped only without libmp3lame).
- Demucs: `[sys.executable, "-m", "demucs", "-n", model, "--device", "cpu", "-o", out, working.wav]`; model from job parameter `demucs_model`, else `DEMUCS_MODEL`, default `htdemucs`, validated as `^[a-z0-9][a-z0-9_]{0,31}$` (`invalid_parameter`). A nonzero exit is `separation_failed`; a missing, empty, symlinked or out-of-workspace stem is `invalid_output`. Weights download on first use into the Torch/Hugging Face cache (`TORCH_HOME`/`HF_HOME`; demucs 4.1 uses the Hugging Face hub), which deployments mount as a volume.
- Artifact: `{"kind","storage_key","mime","size_bytes","sha256"}` with sha256/size streamed from the local file. Key: `productions/{production_id}/working/{stage}/{input_hash}/{filename}` (UUID, snake_case stage, 64 lowercase hex, `^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$` file name without `..`). Kinds: `normalized_audio`, `stem_vocals|drums|bass|other`, `stage_manifest`.
- Stage outputs: ingest `{"working_wav": artifact, "duration_ms": int > 0, "media_kind": "audio"|"video", "technical": object}`; separate `{"vocals", "drums", "bass", "other": artifact, "model": str}`. Next-stage inputs therefore read `input.ingest.working_wav` and `input.separate.vocals`.
- Each stage uploads its artifacts, checkpoints them, then uploads `stage.json` (`{"version":1,"stage","input_hash","output","artifacts"}`, `contract_json_dumps`) last, and completes with artifacts plus the manifest as assets. A re-run first downloads the manifest and every listed artifact; when all exist under their deterministic keys with matching size and SHA-256, and the stored output carries every parameter-sensitive field with the value resolved for this job, the stored output is completed again without FFmpeg/Demucs. The job `input_hash` intentionally covers only kind and input, so the manifest guards parameter-sensitive reuse: `separate` requires `output.model` == the resolved Demucs model (job `demucs_model`, else `DEMUCS_MODEL`); ingest has no such fields. A missing or different field recomputes and overwrites the same keys. A 404 or any mismatch recomputes and overwrites the same keys (assets upsert by key, so nothing duplicates). Ingest also verifies the downloaded source against the SHA-256 in its key (`source_integrity`), separate verifies `working_wav` (`input_integrity`); malformed inputs are `invalid_input`. All not retryable.
- Each job runs in its own `tempfile.mkdtemp` workspace (under `KARAOKE_WORKSPACE_DIR` if set), removed in `finally`. The dispatcher heartbeat runs throughout; `ctx.lease_lost` is the subprocess cancel event, a cancelled subprocess or lost lease raises `LeaseLost` (no completion, no failure report) and every upload/checkpoint checks the lease first. Timeouts: `KARAOKE_FFMPEG_TIMEOUT_S` (900), `KARAOKE_DEMUCS_TIMEOUT_S` (3600).
- `default_handlers()` registers `ingest` and `separate` only, and the worker claims with exactly those kinds.
- Go ingest completion validates the output above (`working_wav` under the job production's working prefix, integer `duration_ms` in `1..MAX_DURATION_MS`, `media_kind`, object `technical`; else 422 `invalid_output`, nothing changes) and, in the completion transaction before enqueueing `separate`, sets `productions.duration_ms` and the live source's `duration_ms`, `media_kind` and `technical` (the source must still be the job's `source_key`, else 409 `source_changed`).
- `basic-pitch` is a Linux-only media dependency (`"basic-pitch>=0.3,<1; sys_platform == 'linux'"`): it pulls `tensorflow-io-gcs-filesystem`, which has Linux wheels only. `uv sync --locked --project worker --extra dev --extra media` therefore succeeds on the Windows development host (Demucs, faster-whisper, librosa, pretty-midi installed; Basic Pitch skipped) and installs Basic Pitch in the Linux worker container from the same lock. Real Basic Pitch runs and its slow tests (Task 9) run in that container.

- [ ] **Step 5: Run real media smoke test and commit**

Generate a two-second tone using FFmpeg and run ingest + Demucs on CPU. Mark Demucs `slow`; assert four non-empty WAV files with matching duration within 20 ms.

Run fast tests plus the slow test once, then commit:

```bash
uv sync --locked --project worker --extra dev --extra media
uv run --locked --directory worker pytest -m 'not slow' --strict-markers
uv run --locked --directory worker pytest tests/test_demucs.py -m slow -q
go test ./... -count=1   # with KARAOKE_TEST_DATABASE_URL and KARAOKE_TEST_S3_ENDPOINT
git add worker internal cmd docs README.md && git commit -m "feat: add cpu media ingest and stem separation"
```

---

### Task 8: Russian/English lyrics with word timing

**Files:**
- Create: `worker/karaoke_worker/adapters/whisper.py`, `worker/karaoke_worker/lyrics.py`
- Test: `worker/tests/test_whisper.py`, `worker/tests/test_lyrics.py`

- [ ] **Step 1: Write failing transcription normalization tests**

Use fake whisper segments with two words. Assert the output contract, rounded integer milliseconds, language and confidence. Tests must cover empty words, unsupported `language=de`, out-of-order words and text preservation.

Example:

```python
from dataclasses import dataclass
from karaoke_worker.domain import validate_lyrics
from karaoke_worker.lyrics import normalize_transcription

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
    words: list[FakeWord]

def test_words_become_versioned_lyrics():
    result = normalize_transcription(FakeInfo("ru"), [FakeSegment("Привет", 0.01, 0.49, [
        FakeWord("Привет", 0.01, 0.49, 0.82)
    ])], duration_ms=1000)
    assert result["schema_version"] == 1
    assert result["lines"][0]["words"][0] == {
        "text": "Привет", "start_ms": 10, "end_ms": 490, "confidence": 0.82
    }
    validate_lyrics(result)
```

- [ ] **Step 2: Verify failure**

Run: `uv run --locked --directory worker pytest tests/test_whisper.py tests/test_lyrics.py -q`
Expected: import failure.

- [ ] **Step 3: Implement faster-whisper adapter**

Instantiate once per worker process:

```python
WhisperModel(model_name, device="cpu", compute_type="int8", cpu_threads=cpu_threads)
segments, info = model.transcribe(
    str(vocals_path), word_timestamps=True, vad_filter=True,
    condition_on_previous_text=False,
)
```

Reject detected languages other than `ru` and `en` with `unsupported_language`. Consume segments only once. Empty transcription creates `lines: []` and warning `lyrics_empty`; a segment without words creates one segment-sized word only when its text is non-empty and adds `word_timing_estimated`. Clamp rounding to production duration and reject rather than silently repair inverted intervals.

- [ ] **Step 4: Persist lyrics draft and warnings**

On completion, store `lyrics/draft.json` at `productions/{id}/working/transcribe_lyrics/{input_hash}/lyrics.json`. Create or update the initial working revision only after the score stage also completes. Preserve ASR warnings on the job and revision.

Add a slow test using a short generated Russian speech file and `tiny` model. Assert contract validity and report detected language/confidence; do not snapshot probabilistic text.

- [ ] **Step 5: Verify and commit**

Run:

```bash
uv run --locked --directory worker pytest -m 'not slow'
uv run --locked --directory worker pytest tests/test_whisper.py -m slow -q
```

Expected: fast tests pass and the real CPU test produces a valid document. Commit with `feat: transcribe russian and english lyrics with word timing`.

Implemented contract (Task 8):

- `lyrics.transcription_to_lyrics(info, segments, *, duration_ms, seed) -> (document, warnings)`; `normalize_transcription(...)` returns the document only. `info.language` must be `ru`/`en` (else `unsupported_language`, not retryable, checked before any segment is consumed). Seconds become integer ms rounded half up on the decimal value (`Decimal(repr(s))`). One segment is one line with id `uuid5(LINE_NAMESPACE, f"{seed}:{segment_index}")` (seed = the job input hash, so recomputation keeps ids); line/word text is trimmed of outer whitespace only. Words (`word`/`text`, `start`, `end`, `probability`) give the line span; confidence = finite probability clamped to [0,1], line confidence = mean of its words. Only an end overflow of at most 20 ms past `duration_ms` is clamped; negative, inverted, nonfinite, out-of-order/overlapping words or lines and larger overflows are `invalid_transcription` (not retryable). Empty-text words are dropped; a zero-length word is merged into the next (else previous) word, text joined by a space, warning `word_timing_merged`. A segment with text and no words gets one segment-sized word with confidence `exp(avg_logprob)` (0 if unavailable), warning `word_timing_estimated`. No lines: `lines: []` and `lyrics_empty`. Lines with confidence < 0.5 are kept and counted in `low_confidence`. The document is checked with `validate_lyrics` before it is returned.
- `adapters/whisper.py`: `WhisperTranscriber(cpu_threads)` (positive int) caches one `WhisperModel(name, device="cpu", compute_type="int8", cpu_threads=N)` per model name, loaded lazily under a lock (a failed load is not cached). `transcribe(path, model=, cancel_event=, timeout=)` calls `model.transcribe(str(path), word_timestamps=True, vad_filter=True, condition_on_previous_text=False)` and consumes the generator once, checking cancellation (`process_cancelled`, retryable) and the time limit (`process_timeout`, retryable) between segments; returns `Transcription(info, segments, model, language)`. Model names match `^[a-z0-9][a-z0-9.-]{0,47}$` (no paths or repo ids; `invalid_parameter`). Load errors with fixed messages: faster-whisper `ValueError` (unknown size) `invalid_parameter`, hub `RepositoryNotFound`/`Revision`/`Gated`/`EntryNotFound` `model_unavailable` (not retryable), `LocalEntryNotFoundError`/HTTP/connection/timeout errors `model_download_failed` (retryable), anything else `model_load_failed`; decode errors `transcription_failed` (not retryable).
- Stage `transcribe_lyrics` (registered in `default_handlers`, so claims are `ingest`, `separate`, `transcribe_lyrics`; `transcribe_score` stays unclaimed until Task 9): input `input.separate.vocals` (artifact under the production working prefix, else `invalid_input`; bytes verified against size/SHA-256, else `input_integrity`) and `input.ingest.duration_ms` (positive int, else `invalid_input`). Model: job parameter `whisper_model`, else `WHISPER_MODEL`, default `small`. Language: job parameter `language` (`ru`/`en`, from `productions.language` at source completion) is passed to faster-whisper as `language=` and becomes the document language (Whisper must report the same language, else `invalid_transcription`); absent means auto-detection. A value other than ru/en is `unsupported_language`, a malformed one `invalid_parameter` (both not retryable, checked before download or model load). Uploads UTF-8 `contract_json_dumps` bytes to `productions/{id}/working/transcribe_lyrics/{input_hash}/lyrics.json` (kind `lyrics`, `application/json`), checkpoints progress 90 with the asset only (no warnings, since the API appends checkpoint and completion warnings), and completes with output `{"lyrics": artifact, "language", "line_count", "model", "warnings"}` and the same warnings on the completion, so each warning is recorded on the job exactly once for fresh and reused runs alike. `stage.json` manifests now carry `warnings`, restored on reuse. Reuse additionally requires `output.model` == the resolved Whisper model and `output.language` == the job's explicit `language`. A job without `language` (auto-detection) never reuses stored lyrics and always runs Whisper: this is intentionally conservative, because a manifest does not record whether its language was requested or detected, so an auto job must not inherit an explicit-language result. A missing or different field runs Whisper again and overwrites the same keys, so e.g. the same input first with `language=en` then `ru` yields a Russian document. A matching re-run verifies the bytes and skips the model. Settings: `KARAOKE_WHISPER_CPU_THREADS` (default min(CPU count, 8)), `KARAOKE_WHISPER_TIMEOUT_S` (3600). Revision creation from the lyrics draft remains for after Task 9.
- Slow tests `tests/test_whisper.py -m slow` use `tiny`: auto-detection (no language) on installed natural Windows SAPI voices (`ru-RU`/`en-US`; skipped where none exist), and explicit `language=ru`/`en` on espeak-ng speech generated in a throwaway Docker container (the portable Linux/container path). `tiny` misidentifies espeak-ng Russian when auto-detecting (observed `da`, `sv`, `la`), which is why the production language is used as the ASR hint. Zero-length words are merged with a neighbour (`word_timing_merged`) as an accepted normalization; cancellation and the time limit are checked only between Whisper segments, since one segment's decoding cannot be interrupted in-process.

---

### Task 9: Score transcription, tempo map, MIDI and MusicXML

**Files:**
- Create: `worker/karaoke_worker/adapters/basic_pitch.py`, `worker/karaoke_worker/adapters/rhythm.py`
- Create: `worker/karaoke_worker/score/timing.py`, `worker/karaoke_worker/score/midi.py`, `worker/karaoke_worker/score/musicxml.py`
- Create: `worker/karaoke_worker/score/builder.py`
- Test: `worker/tests/test_score_timing.py`, `worker/tests/test_midi.py`, `worker/tests/test_score_builder.py`

- [ ] **Step 1: Write failing tempo and round-trip tests**

`test_score_timing.py`:

```python
def test_tempo_map_converts_across_tempo_change():
    tempos = [Tempo(0, 120.0), Tempo(1000, 60.0)]
    assert ms_to_tick(0, tempos, 480) == 0
    assert ms_to_tick(1000, tempos, 480) == 960
    assert ms_to_tick(2000, tempos, 480) == 1440
    assert tick_to_ms(1440, tempos, 480) == 2000
```

MIDI tests assert note-off precedes note-on at equal ticks, drums use channel 9, program/volume/pan are written and MIDI→canonical score preserves pitch/start/duration/velocity. MusicXML tests parse output with music21 and compare note count and pitches.

- [ ] **Step 2: Run score tests and verify failure**

Run: `uv run --locked --directory worker pytest tests/test_score_timing.py tests/test_midi.py -q`
Expected: import failure.

- [ ] **Step 3: Implement deterministic score exports**

Implement `score/timing.py`:

```python
from dataclasses import dataclass

@dataclass(frozen=True)
class Tempo:
    time_ms: int
    bpm: float

def ms_to_tick(ms: int, tempos: list[Tempo], ppq: int) -> int:
    if ms < 0 or ppq <= 0 or not tempos or tempos[0].time_ms != 0:
        raise ValueError("invalid tempo conversion input")
    ticks = 0.0
    for index, tempo in enumerate(tempos):
        if ms <= tempo.time_ms:
            break
        next_ms = tempos[index + 1].time_ms if index + 1 < len(tempos) else ms
        end_ms = min(ms, next_ms)
        ticks += ppq * tempo.bpm * (end_ms - tempo.time_ms) / 60000.0
    return round(ticks)

def tick_to_ms(tick: int, tempos: list[Tempo], ppq: int) -> int:
    if tick < 0 or ppq <= 0 or not tempos or tempos[0].time_ms != 0:
        raise ValueError("invalid tempo conversion input")
    remaining = float(tick)
    for index, tempo in enumerate(tempos):
        if index + 1 == len(tempos):
            return round(tempo.time_ms + remaining * 60000.0 / (ppq * tempo.bpm))
        next_tempo = tempos[index + 1]
        segment_ticks = ppq * tempo.bpm * (next_tempo.time_ms - tempo.time_ms) / 60000.0
        if remaining <= segment_ticks:
            return round(tempo.time_ms + remaining * 60000.0 / (ppq * tempo.bpm))
        remaining -= segment_ticks
    raise AssertionError("unreachable tempo map")
```

Implement piecewise conversion using `ticks = ppq * bpm * delta_ms / 60000`, rounding only at segment boundaries. MIDI writer uses mido, absolute event ordering by `(tick, event_priority, pitch)` where note-off priority is 0 and note-on priority is 1. Use a tempo meta track, one track per canonical track and explicit end-of-track events.

MusicXML writer uses music21 `Score`, `Part`, `Note`, `MetronomeMark` and instrument metadata; offsets and quarter lengths derive from the same tempo conversion. Drum tracks use `Unpitched` with the stored MIDI display pitch. Never export muted tracks as sounding notes; retain them in canonical JSON.

- [ ] **Step 4: Implement Basic Pitch and rhythm drafts**

Run Basic Pitch CLI without a shell:

```text
basic-pitch basic-pitch-output bass.wav --save-midi --save-note-events
```

Locate exactly one generated MIDI per stem and read note start/end seconds through pretty_midi. Create separate tracks for bass and other; vocals creates a muted reference-melody track. Empty output adds `notes_empty` and keeps a valid empty track.

Use librosa on `working.wav` for a single initial tempo rounded to three decimals. On drums, `onset_detect` produces channel-9 notes with pitch 36, duration 80 ms and velocity scaled from onset strength to 1–127. Every generated note/track ID uses UUIDv5 with job input hash and stable index, making regeneration deterministic.

Combine into score version 1, validate it and save MIDI, MusicXML and JSON under deterministic stage keys. Completion creates the initial revision from both score and lyrics, then sets `needs_editing`.

- [ ] **Step 5: Verify and commit**

Run unit tests and one slow Basic Pitch test on a generated scale. Confirm detected notes are reported but assert only structure/duration, not an unrealistic exact transcription. Commit with `feat: create editable score drafts and notation exports`.

Implemented contract (Task 9):

- `score/timing.py`: `Tempo(time_ms: int, bpm: float)` (frozen). A tempo map is non-empty, starts at 0 ms, strictly increasing, bpm finite in [20, 400]; positions and `ppq` are non-negative/positive ints (bools refused); anything else is `ValueError`. Arithmetic is exact (`Fraction` of the float bpm, `ticks = ppq * bpm * delta_ms / 60000`). Rounding (half up) happens only at segment boundaries — each tempo change's tick (`tempo_ticks`, cumulative, so tempo events sit on integer ticks and both directions share segment starts) — and once for the converted position relative to its segment. Conversions are deterministic and monotonic; ms→tick→ms is within 1 ms while a tick is shorter than ~3 ms (bpm > ~42 at PPQ 480), tick→ms→tick is exact whenever a tick is longer than a millisecond.
- `score/midi.py` (`score_to_midi_bytes`, plus `midi_bytes_to_score` for round trips): domain validation first (duplicate ids, notes past the duration, invalid tempo maps, drums off channel 9 are `ValueError` before anything is written). Type 1, PPQ 480, UTF-8 meta text. Track 0: name, 4/4, one `set_tempo` per tempo (µs/beat rounded half up) at its boundary tick. One track per unmuted canonical track: `track_name`, `program_change`, CC7 volume, CC10 pan at tick 0, then notes on the track channel. Events sort by `(tick, priority, pitch)` with note-off 0 before note-on 1; a note is at least one tick. Every track has exactly one `end_of_track` at the score end (or its last event). Muted tracks emit nothing. Same score, same bytes.
- `score/musicxml.py` (`score_to_musicxml_bytes`): music21 `Score` with one `Part` per unmuted track (part name = track name, GM instrument from program with MIDI channel/program; drums use `UnpitchedPercussion`, percussion clef and `Unpitched` notes whose display step/octave come from the stored MIDI pitch). There is no musical grid: each note start/end is its exact quarter position on the canonical tempo map (`timing.ms_to_quarters`, exact `Fraction`, unrounded tempo boundaries; inverse `quarters_to_ms`), rounded only to the MusicXML resolution of 1/10080 quarter (at most 0.08 ms at 20 bpm), so a parsed note maps back to its canonical start, end and duration within 1 ms (tested with off-grid notes, a 1 ms note and three tempo changes). Measures (4/4) and voices are built explicitly: overlaps go to separate voices, gaps become rests, barline crossings become tied pieces, and every rest/note length that is not a plain named value (optionally single-dotted, no tuplet) is written as one quarter note with the explicit exact tuplet ratio `denominator:numerator` (unusual-looking but exact notation). music21's own choice for such lengths (nested or 2048th-based tuplets, complex durations) cannot be exported and is never used, which fixed a crash on e.g. 97.531 bpm notes at 28989+185 ms and 29185+223 ms (a 1/56 rest followed by a 29/80 note). Inconsistent lengths raise `ValueError` (no assertions), and any music21 export exception becomes `StageError("invalid_output", ..., retryable=False)` with a fixed message, as a safety net only. Deterministic property tests (120 seeds of up to 6 notes per track plus a 60-notes-per-track case: random ms starts/durations, overlaps, rests, barline crossings, 20–400 bpm and up to three tempos) all export and map back within 1 ms; ties are joined per voice and pitch, since music21's `stripTies` pairs ties across voices. Tempos are `MetronomeMark`s in the first part at their exact positions; no sounding track exports one silent part. Bytes are deterministic (encoding date removed, music21's random part/instrument ids renumbered P1.., I..). Drum sounds: music21 writes no per-note drum instruments, so the exported XML is post-processed: each drum part gets one `score-instrument` + `midi-instrument` (id `{part}-I{midi+1}`, GM percussion name, `midi-channel` 10, `midi-unpitched` = MIDI pitch + 1 because MusicXML counts 1..128) per distinct pitch, and every drum note (each tied piece) carries `<instrument id>` for its own pitch, so sharps such as 42 keep their sound while the staff display and timing stay unchanged. music21's parser does not read `midi-unpitched` back into `Unpitched` notes, so tests check these mappings in the XML itself (36, 42, 45, 38, a tied 42 and overlapping voices; unique ids; deterministic bytes).
- `adapters/basic_pitch.py`: `basic-pitch <fresh empty out_dir> <stem.wav> --save-midi --save-note-events` through `run_bounded` (argument list, no shell, own process group, timeout/cancel), env `CUDA_VISIBLE_DEVICES=-1`, `TF_CPP_MIN_LOG_LEVEL=2`. The console script of the running environment (else PATH); missing → `tool_unavailable`; nonzero exit → `transcription_failed` (both not retryable); timeout/cancel stay retryable. Exactly one regular `.mid/.midi` directly in the output directory (no symlinks/subdirectories), else `invalid_output`. `read_notes` parses with pretty_midi (unreadable → `invalid_output`): seconds → integer ms half up; only production boundaries are clamped (end past the duration shortened, <1 ms → 1 ms, velocity to 1..127; `notes_clamped` with a count); start at/after the end, negative/inverted/nonfinite times or pitch outside 0..127 are dropped with `notes_rejected`. `version()` is the installed `basic-pitch` version (it pins the bundled model). Basic Pitch is Linux-only (TensorFlow wheels); native Windows tests mock the CLI at `run_bounded`.
- `adapters/rhythm.py` (librosa, in-process): `estimate_tempo(working.wav)` is one global tempo (`onset_strength` + `librosa.feature.tempo`), rounded half up to 3 decimals; outside 20..400 it is clamped (`tempo_clamped`); unusable (silence/nonfinite/≤0) becomes 120 (`tempo_default`). `drum_notes(drums.wav)` maps `onset_detect` onsets to pitch 36, 80 ms (shortened at the end), velocity `127 * strength / max` half up in 1..127 (64 if all strengths are zero); onsets at/after the end, negative, nonfinite or duplicate ms are dropped. Undecodable audio is `invalid_input`.
- `score/builder.py`: fixed layout — Bass (bass stem, pitched, ch 0, GM 33), Other (other stem, ch 1, `KARAOKE_OTHER_PROGRAM`, default 0), Drums (onsets, drums, ch 9, program 0), Vocal melody (reference) (vocals stem, ch 2, GM 53, muted); volume 100, pan 64. Notes sorted by `(start_ms, pitch, duration_ms, velocity)`; ids are UUIDv5 of the job input hash with `track:{role}` / `note:{role}:{index}`. One tempo at 0 ms; `duration_ms` from ingest; PPQ 480; domain-validated. Empty stems keep valid empty tracks with one `notes_empty` each; an all-empty draft is valid (the intentional-silence publication rule is Task 11). `write_exports` writes `score.json` (UTF-8, `allow_nan=False`), `score.mid`, `score.musicxml`.
- Stage `transcribe_score` (registered in `default_handlers`, so claims now name ingest, separate, transcribe_lyrics and transcribe_score; render kinds stay unclaimed): input `ingest.working_wav`, `ingest.duration_ms` and `separate.{vocals,drums,bass,other}` (artifacts under the production working prefix, else `invalid_input`; all bytes verified, else `input_integrity`) before any analysis. Tempo from `working.wav`, Basic Pitch separately on bass, other and vocals (each into its own empty directory; adapter warnings prefixed with the stem), drums from onsets. Uploads to `productions/{id}/working/transcribe_score/{input_hash}/`: `score.json` (kind `score`, `application/json`), `score.mid` (`midi`, `audio/midi`), `score.musicxml` (`musicxml`, `application/vnd.recordare.musicxml+xml`); checkpoint 90 carries the assets only. Output `{"score","midi","musicxml": artifact, "tempo_bpm", "track_count", "note_count", "model": {"basic_pitch", "librosa", "other_program", "score_builder"}, "warnings"}`, warnings also on the completion only. Reuse requires the manifest stage/input hash, every artifact's bytes and `output.model` to match exactly; without an installed Basic Pitch a stored score is never reused. Settings: `KARAOKE_BASIC_PITCH_TIMEOUT_S` (1800), `KARAOKE_OTHER_PROGRAM` (0..127, default 0).
- API, `transcribe_score` completion: the lease is verified (`leaseView`) before any storage read. Output must hold `score`/`midi`/`musicxml` artifacts of those kinds under `productions/{id}/working/transcribe_score/{job input_hash}/`, and the job input `transcribe_lyrics.lyrics` (kind `lyrics`, under `.../working/transcribe_lyrics/`). `score.json` and `lyrics.json` are read through the internal S3 client with `storage.ReadSmall` (cap `Options.MaxDraftBytes`, default 16 MiB, body always closed, ctx-bound; no audio/video is read) and must match their recorded size/SHA-256 and be UTF-8 JSON objects. Any violation, a missing object or an oversized draft is 422 `invalid_output` with no job, asset, revision or production change; other storage errors are 500, which the worker reports as a retryable failure (`api_error`) so the job is requeued. `Options.ValidateDraft` is the hook for Go JSON Schema/semantic validation; since Task 10 it defaults to the full `internal/contracts` validator (and `cmd/api` wires the same validator explicitly), so a contract violation is 422 `invalid_output` with `fields` and nothing is written.
- In the completion transaction (production row locked; rolls back as a whole): no current revision → revision number 1, version 1, no parent/base, summary `Automatic draft`; current revision with jsonb-equal score and lyrics (e.g. identical media re-attached) → unchanged, no duplicate; otherwise a child of the current revision with `max(number)+1`, `max(version)+1`, `base_version` = parent version and summary `Automatic draft from new source` (existing revisions, edits included, are never modified). Draft revisions are authored by `productions.created_by`, visualizer `{"schema_version":1,"theme":"dark","background":"#101828","foreground":"#F4F4F5","show_wave":true}`, settings `{}`. Then `current_revision_id` is set and a processing production moves to `needs_editing`. A stale, completed or cancelled lease is 409 `lease_lost` and changes nothing.
- Dependencies: on Linux the `media` extra now pins `numpy>=1.26,<2` (basic-pitch 0.4.0 pins TensorFlow 2.14 on Python 3.11, whose extensions fail to import under NumPy 2) and `setuptools>=70,<81` (resampy 0.4 imports `pkg_resources`); other platforms keep NumPy 2 and setuptools 84, so the Windows environment is unchanged. Without these two pins the locked Linux install could not start `basic-pitch` at all.
- Verified: real Basic Pitch 0.4.0 (TensorFlow 2.14.0 CPU, librosa 0.11.0) in a throwaway `python:3.11-slim-bookworm` container (worktree mounted read-only, copied without `.venv`; `uv sync --locked --extra dev --extra media` skipping only torch/torchaudio/demucs/triton/CUDA packages) on a generated 8-note C-major sine scale (0.5 s per note): 8 notes, pitches exactly 48..60, starts 11/500/998/1509/2020/2498/2998/3507 ms, durations 452–489 ms; Basic Pitch wall time 47.1 s and 31.5 s in two runs (12 CPUs, includes TensorFlow start-up; the README command takes about 200 s cold); librosa tempo 117.454 bpm; the draft validates and its exports are byte-identical across runs. The 186 score/adapter/pipeline fast tests also pass on Linux.

---

### Task 10: Immutable revisions and optimistic editing API

**Files:**
- Create: `internal/revisions/model.go`, `internal/revisions/repository.go`
- Create: `internal/revisions/service.go`, `internal/revisions/handler.go`
- Test: `internal/revisions/service_test.go`, `internal/revisions/handler_test.go`
- Create: `internal/contracts/validate.go`, `internal/contracts/validate_test.go`

- [x] **Step 1: Write failing revision tests**

Cover:

- Reading a revision returns score, lyrics, visualizer, metadata and numeric version.
- Saving with current `base_version` creates a new child revision and increments version.
- Two saves with the same version: one succeeds and one returns 409 with `current_version`.
- Score/lyrics failing JSON Schema or semantic invariants returns 422 with a stable field path.
- Published revisions cannot be mutated; editing one creates a separate draft child.
- Revision comparison returns changed tracks, notes and lyric lines by UUID, not array position.
- `POST /v1/revisions/{id}/children` authorizes the revision before reading the body: foreign, unknown and malformed IDs are 404 even for malformed, unknown-field or oversized bodies (tested through the real service, mux and PostgreSQL).

- [x] **Step 2: Verify failure**

Run: `go test ./internal/revisions ./internal/contracts -v`
Expected: missing implementation.

- [x] **Step 3: Implement contract validation in Go**

Install the validator:

```bash
go get github.com/santhosh-tekuri/jsonschema/v6
```

Use `github.com/santhosh-tekuri/jsonschema/v6` (the module path `santhosh-tek` does not exist) with `contracts.FS` from Task 2. Implement semantic checks matching Task 2 exactly. Add cross-language fixture tests so the same invalid word and note return equivalent field paths in Python and Go.

- [x] **Step 4: Implement revision routes**

```text
GET /v1/productions/{id}/revisions
GET /v1/revisions/{id}
POST /v1/revisions/{id}/children
GET /v1/revisions/{id}/diff?against=8b2c7048-23ef-45aa-9767-efabf17fbf55
```

Child request contains `base_version`, `score`, `lyrics`, `visualizer` and `change_summary`. Use a serializable transaction or row lock on the parent/current production revision. Store canonical JSON as `jsonb`; assign server UUID/time and never trust client-created revision IDs.

- [x] **Step 5: Verify and commit**

Run: `go test ./...` and Python contract tests.
Expected: all contract and concurrency tests pass. Commit with `feat: version score and lyrics edits safely`.

Implemented contract (Task 10):

- Canonical validation errors (Go and Python): a field path is `$` (document root) followed by `.key` for object members and `[i]` for array items, e.g. `$.tracks[0].notes[0].start_ms`, `$.lines[0].words[0].end_ms`. Paths are relative to one document; Go's `contracts.FieldError{Document, Path, Message}` names the document (`score`, `lyrics`, `visualizer`, or `request` for `$.base_version`, `$.change_summary`, `$.against`). Python raises `ContractError` (a `ValueError`) with `contract`, `path`, `message` and text `"{contract} contract at {path}: {message}"`; existing phrases are unchanged. Semantic paths: non-finite bpm `$.tempos[i].bpm`; first tempo `$.tempos[0].time_ms`; non-increasing tempo `$.tempos[i].time_ms` (the later one); duplicate track/note/line id `...id`; drums/channel 9 mismatch `$.tracks[i].channel`; note outside duration `...notes[j].start_ms` when the start is at/after the duration, else `...notes[j].duration_ms`; line timing `$.lines[i].end_ms`; overlapping lines `$.lines[i].start_ms`; non-finite confidence `...confidence`; word end <= start `...words[k].end_ms`; word before its line `...words[k].start_ms`, after its line `...words[k].end_ms`; overlapping words `...words[k].start_ms`; NUL text (`text must not contain NUL characters`, because PostgreSQL jsonb cannot store U+0000) at the string's path. Order: Go numeric preflight, schema, then NUL scan (members in sorted order), then semantics in the Python order. Schema errors are sorted by path (array indexes numerically, before member names); Go reports every schema leaf error, Python the first; semantics stop at the first violation in both. `contracts/testdata/validation_errors.json` (30 cases: note/word/line/tempo/track semantics, additional properties, invalid and uppercase UUIDs, root errors, NUL, visualizer, overflowing number literals; both test suites assert the count) runs in both `internal/contracts` and `worker/tests/test_domain.py` and must yield the same first path (and the same message for semantic errors). `contract_json_dumps` is unchanged (`allow_nan=False`, UTF-8).
- Numeric preflight (Go): immediately after the strict decode and before the schema library sees the document, every `json.Number` is walked (object members in sorted order, arrays in order) and a literal outside the float64 range, i.e. one that `strconv.ParseFloat` reports as out of range / +-Inf (`1e9999999`, `-1e100000`, `1E999`) or a nonzero literal that underflows to zero (`1e-999999`), is one field error `number is out of range` at its exact path (`$.duration_ms`, `$.tracks[0].notes[0].start_ms`, also inside unknown members). So is any literal longer than 64 characters (`contracts.MaxNumberLiteral`; intentionally stricter than JSON, ample for every contract value, e.g. `120.` followed by a million zeros and `1`); a 64-character literal such as `0.` plus 62 nines is still a number. Rationale: the schema library parses each number with `big.Rat.SetString` and ignores its `ok` result (`numValidate` in `santhosh-tekuri/jsonschema/v6` v6.0.3); `SetString` returns `nil` when the decimal exponent, fraction digits included, exceeds 1e6 (`math/big/ratconv.go`), and the following `minimum`/`maximum` `Cmp` dereferences that `nil` (a nil-pointer panic, reproduced with the long bpm mantissa, about 1.3 s of parsing first). Below that limit exact `big.Rat` arithmetic (in the library and in the semantic checks) still costs time and memory proportional to the exponent or digit count (before these fixes a long `duration_ms` mantissa took about 1.35 s, `start_ms: 1e999999` about 60 ms, and `1e-999999` was accepted), and PostgreSQL `numeric` cannot store such values (SQLSTATE 22003). With the preflight both long-mantissa documents are rejected in about 6 ms (mostly JSON decoding). Python parses overflowing literals as `inf`, which its schema checks reject at the same path (cross-language cases); it reads underflowing literals as `0.0` and long mantissas as the nearest float, which `json.dumps` never writes, so those two rules are Go-only (Go regression tests, no shared fixture). Ordinary integers, decimals, exponents such as `1.2e2`, large in-range integers and subnormals stay valid. As a backstop, a 22003 on a revision write is a 422 (`validation_failed`, field `request` `$` in revisions; `invalid_output`, document `draft`, in the transcribe_score completion), never a 500.
- `internal/contracts`: compiles the three embedded schemas (`karaoke/contracts.FS`, Draft 2020-12, formats asserted) once (`New`, shared `Default`). A document is decoded with `UseNumber` and must be exactly one UTF-8 JSON object; unpaired UTF-16 surrogate escapes are refused (Go would silently replace them and jsonb rejects them); a malformed document is one field error at `$`. Numbers are compared exactly (`big.Rat`); non-finite numbers cannot occur in JSON. `Validate` returns canonical JSON (sorted keys, numbers verbatim, no HTML escaping), which revisions store as `jsonb`.
- Task 9 integration: `jobs.Options.ValidateDraft` defaults to `contracts.Default().ValidateDraft` and `cmd/api` passes its validator explicitly. A `*contracts.ValidationError` becomes `jobs.Error{422, invalid_output, Fields}`; the worker API answers `{"code":"invalid_output","message":...,"fields":[...]}` (the worker treats 4xx as non-retryable) before any job, asset, revision or production write, NUL worker text included (tested with drafts read from real MinIO).
- Routes (admin: every production; editor: own productions only; foreign, unknown and malformed IDs are all 404; no session 401, non-staff 403): `GET /v1/productions/{id}/revisions` (`{"items":[...]}`, oldest first, metadata only), `GET /v1/revisions/{id}` (`id`, `production_id`, `number`, `version`, `parent_id`, `base_version`, `change_summary`, `created_by`, `created_at`, `current`, `published`, `score`, `lyrics`, `visualizer`, `settings`), `POST /v1/revisions/{id}/children` (201 with the new revision), `GET /v1/revisions/{id}/diff?against=<uuid>`. There is no update-in-place route (PUT/PATCH/DELETE on a revision are 405).
- Child request: exactly one JSON object with no unknown fields (400 `invalid_request`, so `settings`, client IDs and versions cannot be sent; the child inherits the parent's settings), at most 48 MiB (413 `too_large`): `base_version` (required), `score`, `lyrics`, `visualizer` (all required and fully validated), `change_summary` (at most 1000 characters, no control characters other than newline and tab). Validation failures are 422 `{"code":"validation_failed","message":"The revision is invalid","fields":[{"document","path","message"}]}`. Route ordering: the handler first calls the read-only `Authorize` preflight (same revision/production ownership resolution as every revision route, no state change) and only then wraps the body in `MaxBytesReader` and decodes it, so foreign, unknown and malformed IDs are 404 for malformed JSON, unknown fields and over-limit bodies alike; authorized requests keep 400/413/422. `CreateChild` authorizes again and re-checks ownership under the production row lock in its transaction (a change after the preflight is still 404). Errors are always `{code, message}` plus `fields` (422) or `current_revision_id`/`current_version` (409); internal errors are logged and answered as a generic 500.
- Saving: one transaction locks the production row (`FOR UPDATE`, the same row the draft-revision completion locks). The parent must be the production's current revision, else 409 `stale_revision` (editing a historical revision never branches or overwrites); `base_version` must equal its version, else 409 `version_conflict`; both include `current_revision_id` and `current_version`. Of two concurrent saves from the same version exactly one succeeds; the other gets 409 with the new `current_version` (no lost update). The child gets `max(number)+1`, `max(version)+1`, `parent_id`, `base_version`, the parent's `settings`, `created_by` = the acting user (not the production creator), and becomes `current_revision_id`. Existing revision rows are never updated; the unique `(production_id, number|version)` constraints are a backstop mapped to 409. A failure inside the transaction rolls back the child and the pointer together.
- Status behaviour: a `published` production goes to `needs_editing` while `published_revision_id`, its packages and assets stay unchanged (the published package keeps serving until a new render is published); every other status is kept. In particular `rendering` stays `rendering`, and render jobs keep their immutable `revision_id` input.
- Diff (`against` required, else 422; both revisions of the same production, else 404): `{"revision_id","against_id","score":{"fields","tracks","notes"},"lyrics":{"fields","lines"},"visualizer":{"fields"}}` describes `revision_id` relative to `against_id`. Tracks, notes and lyric lines are matched by UUID into `added`, `removed`, `changed` (each `{id, track_id?, fields?, words?}`; added/changed in the newer order, removed in the older order), so a pure array reorder is no change and a note moved to another track is `changed` with field `track_id`. Compared fields: tracks `name, kind, channel, program, volume, pan, muted`; notes `track_id, pitch, start_ms, duration_ms, velocity`; lines `text, start_ms, end_ms, confidence`, plus `words` with `words` = positions of differing words (words have no IDs; they are compared by position and content); score `schema_version, duration_ms, ppq, tempos`; lyrics `schema_version, duration_ms, language`; every visualizer member. Numbers compare by value.

---

### Task 11: SoundFonts, previews, rendering and package publication

**Files:**
- Create: `worker/karaoke_worker/adapters/fluidsynth.py`, `worker/karaoke_worker/package.py`, `worker/karaoke_worker/adapters/video.py`
- Create: `worker/karaoke_worker/manifest.py`
- Create: `internal/packages/model.go`, `internal/packages/repository.go`, `internal/packages/service.go`, `internal/packages/handler.go`
- Create: `contracts/manifest.schema.json`
- Test: `worker/tests/test_fluidsynth.py`, `worker/tests/test_package.py`, `internal/packages/service_test.go`

- [x] **Step 1: Write failing rendering and publication tests**

Test exact FluidSynth arguments, missing SoundFont as non-retryable, no shell invocation and bounded rendering. Package tests create a tiny valid score/lyrics and assert all required files, relative paths, MIME, size and SHA-256. Reject duration drift greater than `round(1000 / video_fps)` ms, missing files and `..` paths.

Go publication tests prove:

- Only an editor/admin can request render.
- Render input is an immutable revision plus a configuration hash.
- Publishing twice for the same revision/config returns the same package.
- Missing/failed validation never changes production to published.
- A new draft does not alter the currently published package.
- A score containing zero audible notes returns 422 unless the render request explicitly contains `allow_empty_score: true`; the UI requires a separate intentional-silence confirmation in that case.

- [x] **Step 2: Run tests and verify failure**

Run:

```bash
uv run --locked --directory worker pytest tests/test_fluidsynth.py tests/test_package.py -q
go test ./internal/packages -v
```

Expected: missing renderer/package implementation.

- [x] **Step 3: Implement SoundFont management and previews**

Admin routes:

```text
GET /v1/soundfonts
POST /v1/soundfonts/upload
POST /v1/soundfonts/complete
GET /v1/soundfonts/{id}/url
```

Store name, version, license text, SHA-256 and immutable S3 key. Reject duplicate hashes. Preview request `POST /v1/revisions/{id}/previews` contains `start_ms`, `end_ms` (maximum 30 seconds), `soundfont_id` and track volumes. FluidSynth renders the selected range by exporting a clipped temporary MIDI whose events are shifted to zero; the saved revision and its timestamps remain unchanged.

FluidSynth command:

```text
fluidsynth -ni -F preview.wav -r 44100 soundfont.sf2 score.mid
```

- [x] **Step 4: Implement final audio and video**

The object layout is exactly:

```text
manifest.json
cover.jpg
audio/accompaniment.flac
audio/accompaniment.m4a
video/final.mp4
score/score.mid
score/score.musicxml
lyrics/cues.vtt
lyrics/words.json
visualizer.json
```

The manifest's `files` array lists every file except `manifest.json` itself, avoiding a self-referential hash.

Render the full MIDI to WAV, then create:

```text
ffmpeg -i rendered.wav -c:a flac accompaniment.flac
ffmpeg -i rendered.wav -c:a aac -b:a 192k accompaniment.m4a
```

For audio sources, generate 1280×720 30-fps `final.mp4` using a solid theme background and `showwaves`, overlaying the cover and mapping synthesized audio. For compatible H.264 video sources, copy the video stream and replace audio. Otherwise transcode with libx264 at no more than 1920×1080. All commands use `-shortest`, AAC 192k, yuv420p and faststart.

Create `contracts/manifest.schema.json`:

```json
{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "$id": "https://karaoke.local/contracts/manifest.schema.json",
  "type": "object",
  "required": ["format_version", "package_id", "revision_id", "title", "artist", "language", "duration_ms", "soundfont", "renderer_versions", "files"],
  "additionalProperties": false,
  "properties": {
    "format_version": {"const": 1},
    "package_id": {"type": "string", "format": "uuid", "pattern": "^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$"},
    "revision_id": {"type": "string", "format": "uuid", "pattern": "^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$"},
    "title": {"type": "string", "minLength": 1},
    "artist": {"type": "string"},
    "language": {"enum": ["ru", "en"]},
    "duration_ms": {"type": "integer", "minimum": 1},
    "soundfont": {
      "type": "object", "required": ["id", "version", "sha256"], "additionalProperties": false,
      "properties": {
        "id": {"type": "string", "format": "uuid", "pattern": "^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$"},
        "version": {"type": "string", "minLength": 1},
        "sha256": {"type": "string", "pattern": "^[0-9a-f]{64}$"}
      }
    },
    "renderer_versions": {"type": "object", "minProperties": 1, "additionalProperties": {"type": "string"}},
    "files": {
      "type": "array", "minItems": 9,
      "items": {
        "type": "object", "required": ["path", "mime", "size_bytes", "sha256"], "additionalProperties": false,
        "properties": {
          "path": {"type": "string", "pattern": "^[^/\\\\]+(/[^/\\\\]+)*$"},
          "mime": {"type": "string", "pattern": "^[^/]+/[^/]+$"},
          "size_bytes": {"type": "integer", "minimum": 0},
          "sha256": {"type": "string", "pattern": "^[0-9a-f]{64}$"}
        }
      }
    }
  }
}
```

Save `cues.vtt`, `words.json`, `score.mid`, `score.musicxml`, `visualizer.json`, `cover.jpg` and manifest. Use an uploaded cover or generate `cover.jpg` from the visualizer theme when none was supplied. Include model/renderer versions and SoundFont hash in render configuration.

- [x] **Step 5: Implement publication and verify**

Routes:

```text
POST /v1/revisions/{id}/render
GET  /v1/productions/{id}/packages
GET  /v1/packages/{id}
GET  /v1/packages/{id}/files/{path}
GET  /v1/packages/{id}/download
```

`files` returns signed S3 redirects and validates the path against manifest entries. `download` streams a ZIP built from manifest files without writing another package copy. Publish DB state only after every object and invariant passes.

Run Go/Python tests and render a five-second fixture. Expected: package validation passes and FFprobe detects H.264/AAC with no original source audio. Commit with `feat: render and publish reproducible karaoke packages`.

Implemented contract (Task 11):

- Migration `000005_render_packages.sql` (earlier migrations unchanged): `soundfont_uploads` tickets (`storage_key` `soundfonts/uploads/{ticket}`, declared name/version/licence/size/MIME, `consumed_at` + `sha256` and, when it created one, `soundfont_id`); `soundfonts.size_bytes` and non-empty name/version/licence; `packages.soundfont_id`, `duration_ms`, `manifest` (verified canonical manifest, a JSON object) and `packages_production_idx`; triggers reject UPDATE/DELETE of `packages` and of `assets` whose key starts with `packages/` (published packages are immutable). The existing `packages_revision_config_idx (revision_id, render_config_hash)` is the publication idempotency key.
- SoundFonts (`internal/packages`): `GET /v1/soundfonts` (admin and editor; no storage keys), `POST /v1/soundfonts/upload` (admin; `filename` plain `*.sf2`, `size` 1..`MAX_SOUNDFONT_BYTES` (default 2 GiB, else 413), non-empty `name` (<= 200), `version` (<= 100), `license_text` (<= 64 KiB, newlines allowed); 201 with a 15-minute public presigned PUT, `Content-Type: application/octet-stream` and size signed), `POST /v1/soundfonts/complete` (admin; `{key}`: HEAD size and type must match the ticket, the RIFF `sfbk` structure is validated with ETag-conditional ranged reads (RIFF size = object size, top-level chunks tile the object, INFO/sdta/pdta lists present, at most 64 chunks) else 422 `invalid_soundfont`; SHA-256 streamed conditionally on the ETag; then one transaction locks the ticket row and an advisory lock on the hash: a stored hash consumes the ticket and answers 409 `duplicate_soundfont` with `existing_id`, otherwise the conditional server-side copy to `soundfonts/{uuid}/{sha256}.sf2` runs and the row is inserted (201). The upload object always gets a durable deletion task, executed after commit. A repeated completion answers from the consumed ticket (200 or the same 409); an object changed during verification is 409 `object_changed`), `GET /v1/soundfonts/{id}/url` (admin, ten-minute public GET). No ambient AWS configuration; no presigned PUT ever covers the final key.
- Previews: `POST /v1/revisions/{id}/previews` (owner editor or admin; the revision is authorized before the body is read, foreign/unknown/malformed 404) `{start_ms, end_ms, soundfont_id}` with `0 <= start < end <= score duration_ms`, `end - start <= 30000` (else 422 `invalid_range`) and an existing SoundFont (else 422 `invalid_soundfont`) queues `render_preview` for that exact revision with input `{"revision_id", "soundfont": {id, version, sha256, storage_key}, "start_ms", "end_ms", "renderer_version"}` and `input_hash = sha256(canonical {"kind","input"})`; 202 with the new job, 200 with an identical active one. The production status never changes (cancel, failure and retry included). Completion requires `output.preview` = artifact of kind `preview`, MIME `audio/mp4`, key `productions/{id}/working/render_preview/{input_hash}/preview.m4a` (else 422 `invalid_output`). `GET /v1/jobs/{id}/preview-url` (owner/admin): ten-minute public GET for a succeeded preview; queued, leased, failed or cancelled previews are 409 `preview_unavailable`; other job kinds 404.
- Render requests: `POST /v1/revisions/{id}/render` `{soundfont_id, reviewed, allow_empty_score}` (owner editor or admin). `reviewed` must be true (422 `review_required`); then, under the production row lock: the revision must be the current revision (historical 409 `stale_revision`), the production `needs_editing`, `published` or `rendering` (409 `invalid_production_state`) with an ingested live source (409 `source_missing`); no audible notes (unmuted, volume > 0) without `allow_empty_score: true` is 422 `empty_score`; a visualizer `cover_asset` must be a `image/jpeg`/`image/png` asset of the production (422 `invalid_cover`). `render_config_hash = sha256` of the canonical JSON `{revision_id, revision_sha256 (sha256 of the jsonb text of score, lyrics, visualizer, settings), source_sha256, soundfont {id, version, sha256}, production {title, artist, language, duration_ms}, cover_sha256, renderer_version}` (`RENDERER_VERSION`, default `karaoke-render-1`). An existing package for (revision, hash) is returned with 200 and no job; otherwise a `render_package` job with a server-chosen UUID (= `package_id`), `input_hash` = the config hash and input `{package_id, revision_id, revision_sha256, render_config_hash, renderer_version, source_key, source {key, sha256, media_kind, duration_ms}, soundfont {id, version, sha256, storage_key}, production {...}, cover (asset or null), allow_empty_score, model_versions (latest succeeded transcribe_score output.model flattened, plus whisper), requested_by}` is inserted (202) or the identical active job returned (200), and the production becomes `rendering`. Later edits never change the queued input.
- Worker protocol additions: `POST /internal/v1/jobs/{id}/revision {lease_token}` returns the leased render job's exact revision (`id, production_id, number, version, score, lyrics, visualizer, settings`), never the newer current revision; other kinds 422 `no_revision`. Signing scope per kind: `render_preview` may PUT only under its preview prefix and GET under the working prefix and its input SoundFont key; `render_package` may PUT only under its staging prefix `productions/{production}/working/render_package/{job id}/` (`jobs.StagingPrefix`; input `package_id` must be the job id) and GET that prefix, its input source, SoundFont and cover keys; the final `packages/` prefix is never signed for PUT or GET; pipeline kinds are unchanged. Everything else is 403 `key_not_allowed` before signing; URLs use the internal endpoint.
- Production status for `render_package` (`jobs.restoreRenderStatus`, production row locked): `rendering` while any `render_package` job of the production is queued or leased; otherwise `published` when `published_revision_id = current_revision_id`, else `needs_editing`. Applied on request, completion, non-retryable or exhausted failure, expired last lease, cancel and manual retry (which therefore sets `rendering`); only productions in `rendering`, `needs_editing` or `published` are touched. A retryable failure keeps `rendering`. Deleting the source cancels active render jobs and moves a `rendering` production to `needs_editing`.
- Publication (`render_package` completion): the lease is verified, then `packages.Verifier` (wired as `jobs.Options.VerifyPackage`) checks the output `{package_id = job id, revision_id = job revision, render_config_hash = input hash, duration_ms, manifest artifact at the staging prefix + manifest.json}` against the job input, reads the staged manifest (at most 1 MiB, size and SHA-256 as reported), validates it against `contracts/manifest.schema.json` in Go, requires identity, title/artist/language/duration and SoundFont `{id, version, sha256}` equal to the job input and exactly the nine files with their MIME types and safe paths, then HEADs every staged file (size and content type) and streams its SHA-256 conditionally on the ETag, recording that ETag. Any violation is 422 `invalid_output` (manifest contract errors carry `fields`) and nothing changes; storage outages are 500 (retryable for the worker). All object-storage I/O runs outside any SQL transaction (no row locks held), in the order lease check (`leaseView`) → existing-package check → Verify → Finalize → short publication transaction: if a package for (revision, config) already exists, nothing is verified or copied; otherwise `Finalize` copies the nine files and then the manifest server-side from staging to `packages/{production}/{package_id}/{path}` with `CopySourceIfMatch` on the verified ETag and re-verifies each final object's size, type and SHA-256 (an unpublished final object that already has the expected content, e.g. from a failed earlier attempt, is kept; any other leftover is replaced). A copy or final-verification failure (e.g. staging changed after verification) leaves no package row and is a 500 the worker retries (re-rendering the staging objects). Final keys are job-scoped, so only the leased job writes its own final prefix. Then the completion transaction locks the production and job rows, re-verifies the lease (a cancel, source deletion or lost lease during finalization is 409 `lease_lost`), that the input source is still the live source (409 `source_changed`) and whether a package for (revision, config) now exists (then only its ID is recorded in the job output as `published_package_id`), and otherwise performs only short writes: the manifest and nine file assets (final keys only), the `packages` row (`id` = job id, `version` = the production's next version, `created_by` = the requester) and `published_revision_id` (moved only forward by revision number; `current_revision_id` is never touched) are written, then the status rule above runs. Duplicate completions of one lease publish once (the rest are `lease_lost`). Tests prove Finalize runs with no open transaction in the database (`pg_stat_activity`) while the production and job rows are lockable (`NOWAIT`), in the order verify → finalize → publish, and that a cancel or source detachment during a blocked Finalize completes immediately and publishes nothing (no status or published-revision regression). The worker's `render_package` completion call uses `KARAOKE_PACKAGE_COMPLETE_TIMEOUT_S` (default 1800 s) as its read/write timeout; all other calls keep 30 s, and a timeout remains a retryable `ApiUnavailable`.
- Package routes (owner editor or admin; foreign/unknown/malformed 404): `GET /v1/productions/{id}/packages` (`{"items": [...]}` by version, no manifest), `GET /v1/packages/{id}` (with the verified manifest), `GET /v1/packages/{id}/files/{path...}` (302 to a ten-minute public signed GET, `Cache-Control: no-store`; only manifest-listed paths, else 404), `GET /v1/packages/{id}/download` (`application/zip` streamed from storage, no stored copy: `manifest.json` first, then the files in manifest order, media stored and text deflated, each entry hashed while streaming; a mismatch aborts the response).
- Contracts: `contracts/manifest.schema.json` (Draft 2020-12, `$id https://karaoke.local/contracts/manifest.schema.json`), compiled by `internal/contracts` (`Names` now includes `manifest`) and the worker. Root: exactly `format_version` (1), `package_id`, `revision_id` (lowercase UUIDs), `title` (non-empty), `artist`, `language` (`ru`/`en`), `duration_ms` (>= 1), `soundfont {id, version (non-empty), sha256}`, `renderer_versions` (string values, `fluidsynth`, `ffmpeg`, `worker_format` required), `files` (exactly 9 items of exactly `path`, `mime`, `size_bytes` >= 0, `sha256` lowercase hex). Paths are relative `/`-separated with no empty, `.` or `..` segments, backslashes or control characters (RE2-compatible pattern, no lookaheads).
- Worker (`karaoke_worker.render`, `package`, `manifest`, `adapters.fluidsynth`, `adapters.video`; registered in `default_handlers`, so claims now include `render_preview` and `render_package`): FluidSynth runs exactly `fluidsynth -ni -F out.wav -r 44100 soundfont.sf2 score.mid` through `run_bounded` (`KARAOKE_FLUIDSYNTH_TIMEOUT_S`, default 1800); a missing SoundFont is `soundfont_missing`, a non-RIFF-`sfbk` file `soundfont_invalid`, both non-retryable; the downloaded SoundFont, source and cover are SHA-256-checked (`input_integrity`). Previews clip notes intersecting the range, shift them to 0 and rebase the tempo map (tempo active at the start at 0 ms, later changes shifted). Every rendered WAV is normalized to 44.1 kHz stereo s16 of exactly `round(duration_ms * 44.1)` frames (`apad` + `atrim`), checked by the PCM frame count; FLAC and AAC 192k (`+faststart`) are encoded from it and checked to be within one 30 fps frame (33 ms). Video: compatible H.264 (`yuv420p`, <= 1920x1080) is copied (re-encoded once if the copy fails the output check), anything else is re-encoded with libx264 (scaled to fit 1920x1080, even dimensions, `yuv420p`); audio sources get a 1280x720 30 fps visualizer (theme background, cover, `showwaves` in the foreground colour when `show_wave`); maps are only `0:v:0`/`[v]` plus the synthesized audio, never source audio; `final.mp4` must hold exactly one H.264 and one AAC stream within one frame (`round(1000 / fps)` ms) of the duration (`duration_drift` otherwise). `cover.jpg` is the authorized cover asset letterboxed to 720x720, or generated from the theme colours (no generative AI). `cues.vtt` has one cue per lyric line (line UUID as identifier, `HH:MM:SS.mmm`, `&`, `<`, `>` escaped, newlines collapsed), `words.json` is exactly the revision lyrics, `visualizer.json` the revision visualizer, all UTF-8 with `allow_nan=False`. Zero audible notes without `allow_empty_score` is `empty_score`. `manifest.json` lists the nine files with sizes and SHA-256 and `renderer_versions` `{fluidsynth, ffmpeg, worker_format: "1", worker, renderer, model_*}`; every file is re-verified locally before upload, and the manifest is uploaded last, all under the staging prefix. Render stages never reuse stored outputs.
- Verified: Go `go test ./... -count=1` with real PostgreSQL and MinIO (no skips; `internal/packages` runs SoundFont upload/duplicate/structure, previews, render rules, publication, ZIP download, verification failures, duplicate completions, status transitions and immutability end to end); worker fast suite; and real FluidSynth 2.3.1 + FFmpeg 5.1.9 renders of a five-second fixture in a throwaway Debian bookworm container with `FluidR3_GM.sf2` from `fluid-soundfont-gm` 3.1-5.3 (MIT): audio-source and video-source packages pass manifest/hash validation, FFprobe reports exactly H.264 + AAC of 5.000 s, the source's 5 kHz tone drops from -25.0 dB to -104.5 dB in `final.mp4`, and a 2.5 s preview is 2.500 s AAC (see README "Real render test").
- Immutability: final package keys are written only by the API's conditional server-side copy and never presigned for PUT, so a leaked staging URL can overwrite staging bytes but not published ones (regression-tested against MinIO). Harmless leftovers: staging objects are kept (they are under the working prefix and unreferenced after publication), and a copy that fails midway, a completion rejected after finalization (cancel, source change, lost lease) or a process crash after the copy can leave an unpublished final copy under `packages/{production}/{job id}/` with no database row; a retry of the same job verifies and reuses or replaces it, and if the job is never retried the objects stay unreferenced (no route serves a package without its row). A completion that finds an existing package for its revision and configuration copies nothing.
- Known limitations: no cover upload route exists yet, so covers are generated unless an image asset is referenced by `cover_asset`; accompaniment loudness is not normalized beyond FluidSynth's default gain; a source video more than one frame shorter than its audio fails with `duration_drift`; no browser/API+worker end-to-end render has been run yet.

---

### Task 12: Web shell, login, upload and job monitoring

**Files:**
- Create: `web/index.html`, `web/vite.config.ts`, `web/vitest.setup.ts`, `web/tsconfig.json`, `web/src/main.tsx`, `web/src/App.tsx`
- Create: `web/src/api/client.ts`, `web/src/api/productions.ts`, `web/src/api/jobs.ts`
- Create: `web/src/auth/AuthProvider.tsx`, `web/src/auth/LoginPage.tsx`, `web/src/auth/RequireStaff.tsx`
- Create: `web/src/productions/UploadPage.tsx`, `web/src/productions/JobProgress.tsx`, `web/src/productions/ProductionsPage.tsx`
- Create: `internal/httpapi/spa.go`
- Modify: `internal/httpapi/router.go`, `internal/config/config.go`
- Test: `web/src/auth/LoginPage.test.tsx`, `web/src/productions/UploadPage.test.tsx`, `web/src/productions/JobProgress.test.tsx`

- [ ] **Step 1: Write failing browser-component tests**

Test successful login, invalid credentials without leaking details, CSRF header propagation, direct S3 upload with progress, 413 source rejection and polling that stops on `needs_editing`, `failed` or `cancelled`.

Example:

```tsx
it('stops polling when editing is required', async () => {
  vi.useFakeTimers()
  const jobs = vi.fn()
    .mockResolvedValueOnce({status: 'processing', progress: 40})
    .mockResolvedValueOnce({status: 'needs_editing', progress: 100})
  render(<JobProgress productionId="p1" load={jobs} />)
  await vi.advanceTimersByTimeAsync(0)
  expect(screen.getByText('Обработка 40%')).toBeInTheDocument()
  await vi.advanceTimersByTimeAsync(2000)
  expect(screen.getByText('Требуется редактирование')).toBeInTheDocument()
  await vi.advanceTimersByTimeAsync(10000)
  expect(jobs).toHaveBeenCalledTimes(2)
  vi.useRealTimers()
})
```

- [ ] **Step 2: Run tests and verify failure**

Run: `cd web && npm test -- --run`
Expected: missing component failure.

- [ ] **Step 3: Implement typed API and auth**

Create `web/vitest.setup.ts` with `import '@testing-library/jest-dom/vitest';`. Create `vite.config.ts`:

```ts
import { defineConfig } from 'vitest/config'
import react from '@vitejs/plugin-react'

export default defineConfig({
  plugins: [react()],
  server: {proxy: {'/v1': 'http://localhost:8080', '/healthz': 'http://localhost:8080'}},
  test: {environment: 'jsdom', setupFiles: ['./vitest.setup.ts'], restoreMocks: true},
})
```

Create `web/src/api/client.ts`:

```ts
export class ApiError extends Error {
  constructor(public status: number, public code: string, message: string) {
    super(message)
  }
}

function csrfToken(): string {
  return document.cookie.split('; ')
    .find((part) => part.startsWith('karaoke_csrf='))?.split('=')[1] ?? ''
}

export async function apiFetch<T>(path: string, init: RequestInit = {}): Promise<T> {
  const headers = new Headers(init.headers)
  if (init.body && !(init.body instanceof FormData)) headers.set('Content-Type', 'application/json')
  if (init.method && !['GET', 'HEAD', 'OPTIONS'].includes(init.method.toUpperCase())) {
    headers.set('X-CSRF-Token', decodeURIComponent(csrfToken()))
  }
  const response = await fetch(path, {...init, headers, credentials: 'same-origin'})
  if (!response.ok) {
    const problem = await response.json().catch(() => ({}))
    throw new ApiError(response.status, problem.code ?? 'http_error', problem.message ?? response.statusText)
  }
  if (response.status === 204) return undefined as T
  return response.json() as Promise<T>
}
```

`AuthProvider` loads `/v1/auth/me`; `RequireStaff` permits only admin/editor. Add accessible Russian labels, keyboard focus and a responsive navigation shell.

- [ ] **Step 4: Implement upload and progress**

Upload flow: metadata → create production → presign → `XMLHttpRequest` PUT with progress → source-complete. Poll current production/jobs every two seconds only while active. Display stage, percent, attempt, elapsed time and warnings. Failed jobs show the readable message and retry button only when allowed; cancellation requires confirmation.

Add `WebDist` to Go configuration with default `./web/dist`. Mount `SPAHandler(WebDist)` after API routes:

```go
func SPAHandler(dist string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.NotFound(w, r)
			return
		}
		clean := path.Clean("/" + r.URL.Path)
		candidate := filepath.Join(dist, filepath.FromSlash(clean))
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			http.ServeFile(w, r, candidate)
			return
		}
		http.ServeFile(w, r, filepath.Join(dist, "index.html"))
	})
}
```

When `web/dist` is absent during API-only tests, register only API routes; production startup requires `index.html`. Add tests for SPA fallback and rejection of a path containing `..` after URL cleaning.

Implementation corrections (as built): `http.ServeFile` answers 400 for any request path containing `..` and does not contain Windows paths (`path.Clean` keeps `\`), so the handler opens files itself (`http.ServeContent`), refuses `\`, `:` and NUL, checks `filepath.Rel` containment (and again after resolving symlinks), answers 405 with `Allow: GET, HEAD`, and returns 404 instead of `index.html` for missing paths with a file extension. The router sends `/v1`, `/internal` and `/healthz` to the API only; unmatched API paths answer JSON `{"code":"not_found"}` while wrong methods on existing routes keep the mux 405. `WEB_DIST` defaults to `./web/dist` and is served only if built; an explicit `WEB_DIST` requires `index.html`; `off` disables it. The browser PUT sends only the ticket headers a script may set (`Content-Type`); `Content-Length` is forbidden to scripts and is derived from the body, which matches the signed size. MinIO CORS must allow the Vite dev origin `http://localhost:5173` for direct uploads during development. Containment is covered by direct tests of `within` and `staticCandidate` (the pre-filesystem check), real file and directory symlinks out of `dist/assets` (skipped only when the OS refuses symlink creation), and a test that `\`, `:` and NUL paths get 404; removing the post-symlink check, the first containment check, the backslash/colon/NUL guard, or weakening `within` to a prefix check each fails a test.

- [ ] **Step 5: Verify production build and commit**

Run: `cd web && npm test && npm run build`
Expected: all tests pass and Vite emits a production bundle. Commit with `feat: add staff upload and processing web workflow`.

---

### Task 13: Piano roll, score tools and autosave

**Files:**
- Create: `web/src/editor/types.ts`, `web/src/editor/scoreReducer.ts`, `web/src/editor/geometry.ts`, `web/scripts/generate-contracts.mjs`
- Create: `web/src/editor/PianoRoll.tsx`, `web/src/editor/TrackPanel.tsx`, `web/src/editor/NoteInspector.tsx`, `web/src/editor/TempoEditor.tsx`
- Create: `web/src/editor/RevisionProvider.tsx`, `web/src/editor/EditorPage.tsx`, `web/src/editor/editor.css`
- Test: `web/src/editor/scoreReducer.test.ts`, `web/src/editor/geometry.test.ts`, `web/src/editor/RevisionProvider.test.tsx`, `web/src/editor/PianoRoll.test.tsx`

- [ ] **Step 1: Write failing editor-state tests**

Cover add/move/resize/copy/delete, velocity and program edits, quantize, mute/solo, tempo change, undo/redo and 500 ms autosave. Verify stale 409 responses preserve local edits and offer reload/copy rather than overwriting.

Example:

```ts
it('moves a note and supports undo', () => {
  const initial = makeScore()
  const moved = scoreReducer(initial, {
    type: 'note/moved', trackId: 'bass', noteId: 'n1', pitch: 45, startMs: 500,
  })
  expect(moved.present.tracks[0].notes[0]).toMatchObject({pitch: 45, start_ms: 500})
  expect(scoreReducer(moved, {type: 'history/undo'}).present).toEqual(initial)
})
```

- [ ] **Step 2: Run tests and verify failure**

Run: `cd web && npm test -- src/editor`
Expected: missing editor modules.

- [ ] **Step 3: Implement pure score state and geometry**

Create `web/scripts/generate-contracts.mjs`:

```js
import {readFile, writeFile} from 'node:fs/promises'
import {compile} from 'json-schema-to-typescript'

const output = []
for (const [name, type] of [['score', 'Score'], ['lyrics', 'Lyrics'], ['visualizer', 'Visualizer'], ['manifest', 'Manifest']]) {
  const schema = JSON.parse(await readFile(new URL(`../../contracts/${name}.schema.json`, import.meta.url), 'utf8'))
  output.push(await compile(schema, type, {bannerComment: ''}))
}
await writeFile(new URL('../src/editor/types.ts', import.meta.url), output.join('\n'))
```

Add `"generate:contracts": "node scripts/generate-contracts.mjs"` to `web/package.json`, run `cd web && npm run generate:contracts`, and commit the generated `web/src/editor/types.ts`.

`History<T>` contains `past`, `present`, `future`, limited to 100 entries. Clamp pitch 0–127, velocity 1–127 and note end to duration. Pure geometry functions convert milliseconds/pitch to canvas coordinates and back using one zoom/scroll context.

- [ ] **Step 4: Implement accessible editor interactions**

Use canvas for grid/notes and HTML controls for track/inspector fields. Pointer capture supports move and resize; Shift adds to selection, Delete removes and Ctrl/Cmd+Z undoes. Quantize uses nearest beat from tempo map and preserves note duration. Track panel edits name, program, volume, pan, channel and mute/solo. `muted` is persisted in the score; solo is an ephemeral set of track IDs in editor state and is not added to schema version 1. Tempo editor preserves chronological order.

At viewport width below 768 px, hide piano roll with a clear Russian explanation while retaining status, lyrics and preview. Tablet landscape and desktop retain full editing.

- [ ] **Step 5: Implement revision persistence and verify**

`RevisionProvider` debounces changes by 500 ms, sends `base_version`, updates version on success and exposes `saving`, `saved`, `offline`, `conflict` states. On conflict, download a local JSON copy and display current server version.

Run: `cd web && npm test -- src/editor && npm run build`
Expected: PASS. Commit with `feat: add collaborative-safe piano roll editor`.

Implementation notes (as built): `web/src/editor/types.ts` is generated (never hand-edited) by `npm run generate:contracts`; the generator names the root types, emits plain arrays for `minItems`/`maxItems` (`ignoreMinAndMaxItems`) and declares keys that a schema requires but constrains only through `additionalProperties` (manifest `renderer_versions`). `scoreReducer` is pure: note IDs come in the action (`addNoteAction`/`copyNotesAction` draw them from `crypto.randomUUID`), invalid or no-op actions return the same state object, note fields are clamped (moves keep duration and shift back inside the score), drum/pitched channel rules and the tempo map (first at 0 ms, strictly increasing, 20–400 BPM, never empty) are enforced, deletions/copies/quantize of a multi-selection are one undo step, and `history/reset` loads a revision. The route is `/productions/:id/editor`, linked from the production page for `needs_editing`, `rendering` and `published`. `RevisionProvider` loads the current revision via list+get, keeps documents locally, debounces 500 ms, serializes saves (one request in flight; later edits are saved as a child of the revision it created) and never replaces local documents with a response. A 409 stops autosave permanently until the user downloads a UTF-8 JSON copy and/or explicitly reloads the server's current revision (confirmed, discards local edits); offline keeps edits and retries on demand or on the browser `online` event; 422 lists server field errors; 401 expires the session; locally invalid scores are not sent. Drags are previewed locally and dispatched once on release; the canvas offers keyboard selection (`[`/`]`), arrows for pitch/start/duration, Delete, and Ctrl/Cmd+Z, Ctrl/Cmd+Shift+Z, Ctrl+Y outside text fields. Below 768 px (matchMedia) the piano roll and score tools are not rendered and a Russian explanation is shown; the save status stays visible. Navigation protection (review fix): the app uses a data router (`createBrowserRouter` with exported `routes`; tests use `createMemoryRouter`) so `LeaveGuard` can `useBlocker` whenever the provider is `dirty`. The dialog offers Остаться, Сохранить и выйти (only when saving is possible; awaits `saveNow()`, which resolves after all serialized saves including edits made in flight and rejects on conflict/offline/invalid/error/401), Скачать локальную копию и выйти (conflict/offline/invalid/error), and Выйти без сохранения (explicit discard). Unmounting no longer aborts an in-flight save; it only drops the timer for unsent edits and ignores later results. `RequireStaff` keeps a page that was authenticated mounted when the session expires and requests `/login` through the router (so the editor can block it), showing a Russian session-expired notice; `beforeunload` still covers full-page exits.

---

### Task 14: Lyrics timeline, metadata and synchronized preview

**Files:**
- Create: `web/src/editor/lyricsReducer.ts`, `web/src/editor/LyricsEditor.tsx`, `web/src/editor/LyricsTimeline.tsx`
- Create: `web/src/editor/VisualizerSettings.tsx`, `web/src/editor/PreviewPanel.tsx`
- Test: `web/src/editor/lyricsReducer.test.ts`, `web/src/editor/LyricsTimeline.test.tsx`, `web/src/editor/PreviewPanel.test.tsx`

- [ ] **Step 1: Write failing lyrics and preview tests**

Cover text edit, split/merge line, word timing edits, invalid overlap prevention, low-confidence highlighting and lyrics undo/redo integrated into `RevisionProvider`. Preview tests assert original/synth switching, selecting a 30-second range and current-line highlighting from media time.

- [ ] **Step 2: Verify failure**

Run: `cd web && npm test -- src/editor/lyricsReducer.test.ts src/editor/PreviewPanel.test.tsx`
Expected: missing implementation.

- [ ] **Step 3: Implement lyrics and timeline**

Use controlled text inputs and draggable timeline handles with pointer capture. Provide numeric start/end fields as keyboard-accessible alternatives. Validation runs before autosave; invalid local data remains visible and is not sent. Split allocates words by timing and places untimed words on the left line with a warning; merge joins text with one space and preserves each word's text, timing and confidence. Words deliberately have no persistent IDs in schema version 1.

- [ ] **Step 4: Implement settings and synchronized preview**

Metadata edits title, artist and ru/en language. Visualizer edits theme, background/foreground colors, wave visibility and cover. Preview panel requests a server render for selected range, shows render progress, and switches between authorized original URL and synthesized preview URL. A single media element is the timing source for both score playhead and lyric highlight; do not run an independent JavaScript clock.

- [ ] **Step 5: Verify and commit**

Run all frontend tests and build. Exercise keyboard-only line/timing editing in Playwright. Expected: PASS and no horizontal page overflow at 360, 768 and 1440 CSS px. Commit with `feat: synchronize lyrics editing and rendered preview`.

**Implemented (actual API and behaviour):**
- Cover upload (new backend, migration `000006_cover_uploads.sql`): `POST /v1/productions/{id}/cover-upload` `{content_type: image/jpeg|image/png, size ≤ 10 MiB}` → upload ticket (presigned PUT to `cover-uploads/{production}/{ticket}`, signed type/length); `POST /v1/productions/{id}/cover-complete` `{key}` → `{cover, created}` after HEAD size/type check, ETag-conditional read and server-side decode (format must match the ticket, ≤ 8000×8000 px, ≤ 40 MP), ETag-conditional SHA-256 stream and conditional copy to immutable `productions/{production}/covers/{sha256}.{jpg|png}` (assets kind `cover`; identical bytes reuse the asset; consumed tickets answer without rehashing; the upload object is deleted via a durable deletion task); `GET /v1/productions/{id}/covers` lists covers with signed preview URLs. Owner editor/admin only. No PUT is ever signed for the final key.
- Preview timing rules: one media element; synth `currentTime = relative`, original `currentTime = range start + relative`; switching/seeking keep the relative offset and play state; original playback stops at the range end; the shared media clock (score playhead, active lyric line/word) is written only from `currentTime` on `requestAnimationFrame` while playing and on seek/pause/load; pause on `visibilitychange` to hidden. Only the active `render_preview` job is polled (`GET /v1/jobs?production_id=`), `preview-url` is requested only after success.
- Provider: lyrics history (100 steps) and visualizer edits in `RevisionProvider`; every save carries all three documents; local validation of score, lyrics and visualizer blocks the save; `registerExternal` lets the metadata form participate in `dirty`, `saveNow()` and the leave guard.
- Metadata semantics: after a successful PATCH the server's (normalized, e.g. trimmed) values replace the draft only if the draft still equals what was sent; text typed while the request was in flight is kept and stays dirty. The registered external save drains: it waits for the request in flight and sends newer drafts one request at a time until the latest draft is stored, so `saveNow()`/“save and exit” proceed only after every metadata edit made during the first request is saved; a failed later save rejects, keeps navigation blocked and keeps the newer draft.

---

### Task 15: Publication UI and karaoke package player

**Files:**
- Create: `web/src/packages/PublishDialog.tsx`, `web/src/packages/PackagesPage.tsx`
- Create: `web/src/packages/KaraokePlayer.tsx`, `web/src/packages/player.css`, `web/src/api/packages.ts`
- Create: `web/playwright.config.ts`, `web/e2e/global-setup.ts`, `web/e2e/support/{media.ts,fakeApi.ts,storage-server.mjs}`
- Modify: `web/src/App.tsx` (routes `/packages`, `/packages/:id`, nav link), `web/src/editor/EditorPage.tsx` (“Опубликовать…”), `web/vite.config.ts` (`KARAOKE_API_PROXY`), `.gitignore`, `README.md`
- Test: `web/src/packages/{KaraokePlayer,PublishDialog,PackagesPage}.test.tsx`, `web/e2e/editor-to-player.spec.ts`

Implemented contract (corrections recorded during Task 15):
- There is no staff-wide package list route: `/packages` lists `GET /v1/productions` and fans out to `GET /v1/productions/{id}/packages` for every listed production, whatever its current status (packages are immutable and outlive reprocessing or a failed run); a production that disappears meanwhile (404) is skipped.
- There is no `GET /v1/jobs/{id}`: render progress polls `GET /v1/jobs?production_id=` and follows only the `render_package` job returned by the render request (or one already active when the dialog opens). The published package ID is the job's `output.published_package_id`; if absent, the newest package of the rendered revision from the package list. A render answer carrying `package` (configuration already published) links at once.
- The player is mounted on `/packages/:id` (`PackagePlayerPage`, with metadata from `GET /v1/packages/{id}` and the ZIP download) and reads `video/final.mp4` and `lyrics/words.json` through `/v1/packages/{id}/files/{path}` (302 to signed storage URLs). Word timings are absolute song times inside their line (the contract), so the active word is searched within the active line.
- Browser media answered by Playwright request interception does not play in WebKit (and redirects from interception fail in Chromium), so the E2E serves the video through `vite preview`'s proxy (`KARAOKE_API_PROXY`) to `e2e/support/storage-server.mjs` (302 to a cross-origin byte-range server); every other API call is an in-browser fake. The generated fixture lives in the ignored `web/e2e/.output`.

- [ ] **Step 1: Write failing publication/player tests**

Publication requires an explicit operator checkbox confirming listening/review and a SoundFont selection. A score with zero audible notes additionally requires the intentional-silence checkbox mapped to `allow_empty_score`. Player tests load `words.json`, highlight the active line/word from `video.currentTime`, seek without losing sync, and adapt caption size controls. No original source URL may be referenced by package-player code.

- [ ] **Step 2: Verify failure**

Run: `cd web && npm test -- src/packages`
Expected: missing package components.

- [ ] **Step 3: Implement publication and internal library**

Show render/publish status, package version, renderer/SoundFont metadata and file download. List only internal staff packages in this subproject; do not add public search, favorites or participant accounts.

- [ ] **Step 4: Implement the player**

Use one `<video controls playsInline>` for `final.mp4`. Overlay captions as HTML rather than burning them into video. Fetch `words.json`, binary-search active line and update word highlighting with `requestAnimationFrame` only while playing. Include play/pause, seek, volume, fullscreen, caption size and high-contrast mode. On `visibilitychange`, pause to avoid background playback surprises.

- [ ] **Step 5: Run browser workflow and commit**

Playwright mocks a five-second package and performs upload-state setup through API fixtures, edits one note and one cue, renders, confirms publication and plays the result. Assert `video.currentTime` advances, active word changes and package requests contain no `/source-url`.

Run: `cd web && npm test && npm run build && npm run test:e2e`
Expected: all pass in Chromium, Firefox and WebKit projects. Commit with `feat: publish and play reviewed karaoke packages`.

---

### Task 16: Failure recovery, real-model acceptance and deployment documentation

**Files:**
- Create: `scripts/generate_fixtures.py`, `worker/tests/test_real_pipeline.py`, `web/e2e/real-pipeline.spec.ts`
- Create: `internal/jobs/recovery_integration_test.go`, `internal/packages/publication_integration_test.go`
- Create: `deploy/api.Dockerfile`, `deploy/worker.Dockerfile`
- Modify: `deploy/docker-compose.yml`, `README.md`, `.github/workflows/ci.yml`
- Create: `docs/operations.md`, `docs/package-format.md`, `docs/model-licenses.md`

- [x] **Step 1: Write recovery and idempotency integration tests**

Automate these scenarios against real PostgreSQL/MinIO:

1. Claim a job, let its lease expire, claim it from another worker and verify the stale worker receives 409.
2. Interrupt a worker after checkpoint; restart and verify completed stages are reused.
3. Return retryable S3 failures twice and success on attempt three; assert exponential retry metadata.
4. Return a deterministic invalid-media error and assert no retry.
5. Submit two identical render completions concurrently and assert exactly one package row/version.
6. Create a child of a published revision and verify the old package manifest/hash remain unchanged.

Run: `go test ./internal/jobs ./internal/packages -tags=integration -v`
Expected before fixes: any discovered race fails; fix the implementation rather than weakening assertions.

- [x] **Step 2: Generate legal acceptance fixtures**

`scripts/generate_fixtures.py` uses Python `wave`/math for a short harmonic melody and locally installed `espeak-ng` for Russian and English speech. Mix speech with melody using FFmpeg. Create `ru-audio.wav` and `en-video.mp4` with a simple generated color video. Record generation commands, fixture duration and license (project-generated, CC0) in `web/e2e/fixtures/README.md`. Keep large generated media out of git and regenerate them in the slow-test job.

- [x] **Step 3: Run both real CPU pipelines**

Configure tests with `whisper_model=tiny`, CPU Demucs and Basic Pitch. For each fixture assert:

- processing reaches `needs_editing`;
- lyrics satisfy the contract, with empty-result warning allowed only if speech detection genuinely fails;
- score satisfies the contract and the harmonic melody yields at least one detected note;
- UI edits a note, SoundFont program and word boundary;
- final package passes schema/hash/duration validation;
- `final.mp4` contains synthesized audio and no source-audio stream;
- player displays the edited timing;
- job stage durations and warnings are visible.

Run:

```bash
uv run --locked --directory worker pytest tests/test_real_pipeline.py -m slow -q
cd web && npm run test:e2e -- --grep real-pipeline
```

Expected: both fixtures reach published packages on CPU and the harmonic fixture produces at least one real detected note. If the lyrics model produces an empty draft, expose the warning and use the editor to complete the package; do not fabricate recognition output. The separately tested empty-score path still requires intentional-silence confirmation.

- [x] **Step 4: Finish production containers and operations**

Create `deploy/api.Dockerfile` (the Compose build context is the repository root):

```dockerfile
FROM node:22-bookworm-slim AS web-build
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci
COPY web/ ./
COPY contracts/ /src/contracts/
RUN npm run generate:contracts && npm run build

FROM golang:1.26-bookworm AS go-build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -o /out/api ./cmd/api

FROM alpine:3.21
RUN apk add --no-cache ca-certificates
COPY --from=go-build /out/api /usr/local/bin/api
COPY --from=web-build /src/web/dist /app/web/dist
COPY migrations /app/migrations
WORKDIR /app
USER nobody
ENV WEB_DIST=/app/web/dist
ENTRYPOINT ["/usr/local/bin/api"]
```

Create `deploy/worker.Dockerfile`:

```dockerfile
FROM python:3.11-slim-bookworm
RUN apt-get update && apt-get install -y --no-install-recommends \
    ffmpeg fluidsynth espeak-ng libsndfile1 \
    && rm -rf /var/lib/apt/lists/* \
    && pip install --no-cache-dir uv
WORKDIR /app
COPY worker/pyproject.toml worker/uv.lock ./
RUN uv sync --locked --extra media --no-install-project
COPY worker/karaoke_worker ./karaoke_worker
RUN uv sync --locked --extra media && adduser --system --uid 10001 worker
USER worker
CMD ["uv", "run", "--no-sync", "python", "-m", "karaoke_worker.main"]
```

Add API, worker, PostgreSQL, MinIO and one-time MinIO bucket creation to Compose. API builds with `context: ..` and `dockerfile: deploy/api.Dockerfile`; worker uses the same context and its own Dockerfile. API gets `S3_ENDPOINT=http://minio:9000`, while browser-facing `S3_PUBLIC_ENDPOINT` is the LAN MinIO URL. Worker gets `API_URL=http://api:8080` and only the internal worker token. Worker concurrency is fixed to one; healthchecks and restart policies are explicit. Use named volumes for PostgreSQL, MinIO and model cache. Do not add a separate web container: Go serves `WEB_DIST`.

Pin the base and infrastructure images by digest using these commands:

```bash
docker buildx imagetools inspect postgres:16-alpine --format '{{json .Manifest}}'
docker buildx imagetools inspect minio/minio:latest --format '{{json .Manifest}}'
docker buildx imagetools inspect golang:1.26-bookworm --format '{{json .Manifest}}'
docker buildx imagetools inspect node:22-bookworm-slim --format '{{json .Manifest}}'
docker buildx imagetools inspect python:3.11-slim-bookworm --format '{{json .Manifest}}'
docker buildx imagetools inspect alpine:3.21 --format '{{json .Manifest}}'
```

Record each returned `sha256:` digest in the corresponding Docker `FROM` or Compose `image` reference. Never commit real `.env`, credentials, SoundFonts without redistribution rights, or commercial songs.

Document first admin creation, SoundFont import, upload limits, job retry/cancel, backup/restore, model cache, log access and source deletion. `docs/package-format.md` describes every manifest/file invariant and the version-1 extension rule: additive optional fields require a schema update; breaking changes require a new `schema_version`.

- [x] **Step 5: Run the complete verification matrix**

Run:

```bash
go test ./...
go test ./... -tags=integration
uv run --locked --directory worker pytest -m 'not slow'
cd web && npm ci && npm test && npm run build && npm run test:e2e && cd ..
docker compose -f deploy/docker-compose.yml config
```

Expected: every fast and integration check passes; Compose config is valid. Then run the two slow acceptance pipelines once on the target CPU and record actual stage timings in `docs/operations.md`.

- [x] **Step 6: Final audit and commit**

Verify against the spec:

- New synthesis, not source-separated accompaniment, is published.
- Russian/English text and word timing are editable.
- Original video is preserved or visualizer generated.
- MIDI, MusicXML, FLAC, M4A, MP4, VTT and JSON are present and hashed.
- Roles, CSRF/session security and SoundFont administration work.
- Revision conflicts, cancellation, retries, leases and idempotent publication pass tests.
- Mobile retains status/text/preview; desktop/tablet retain full score editing.
- No catalog, favorites, party queue, scoring or SaaS functionality leaks into this subproject.

Commit:

```bash
git add . && git commit -m "test: verify cpu pipeline recovery and package acceptance"
```

Expected: clean working tree and all acceptance criteria documented with actual test output.

- Verified (2026-11-26, Windows 11 host, 12 logical CPUs, Docker Desktop 16 GB):
  - `go test ./...` passes; `go test ./... -tags=integration -count=1` against real PostgreSQL 16 and MinIO passes in every package, including the new `TestRecoveryAcceptance*` (expired lease reclaimed by another worker, every stale-worker call 409 `lease_lost` over the real handler; restart after a checkpoint reuses the deterministic keys with 4 stem rows and one next stage; `storage_unavailable` twice with `available_at` ≈ 2 s/4 s then success on attempt 3; `unsupported_media` not retried; cancellation and a late stale completion keep both revisions) and `TestPublicationAcceptance*` (concurrent identical render requests share one job, concurrent identical completions give one 200 and one 409 and exactly one version-1 package with 10 asset rows; a child of the published revision publishes version 2 while the old package row, API manifest and all final object hashes stay identical; cancelled, expired and stale render workers publish nothing and lose no revision). The recovery tests confirmed existing behaviour; none required an implementation fix. The race detector was not run (no C compiler for cgo on this host).
  - `uv run --locked --directory worker pytest -m "not slow" --strict-markers`: 719 passed, 1 skipped (symlink privilege on Windows), 11 slow deselected. `cd web && npm ci && npm test && npm run build && npm run test:e2e`: 313 unit tests and 12 Playwright tests (Chromium, Firefox, WebKit) pass. `docker compose -f deploy/docker-compose.yml config` is valid; `docker compose build` builds both images.
  - Images pinned by digest; MinIO uses the Pigsty community build because `minio/minio` (Docker Hub: pull access denied) and `quay.io/minio/minio` (401) refused anonymous pulls on 2026-11-26. The worker image installs Demucs 4.1.0, faster-whisper 1.2.1, Basic Pitch 0.4.0/TensorFlow 2.14.0 and CPU-only `torch 2.15.0+cpu` together from `worker/uv.lock` and its build imports every adapter and runs librosa as the runtime user.
  - Real CPU acceptance on the isolated `karaoke-accept` stack (tiny Whisper via `ASR_WHISPER_MODEL`): `test_real_pipeline.py` 2 passed (pipelines 30–36 s, package render 6–10 s; final audio correlates ≥ 0.999 with the synthesized accompaniment and |r| ≤ 0.10 with the source); `npm run test:e2e:real` 5 passed (Chromium full UI pipeline for both fixtures, Firefox playback of both packages) and 2 skipped (WebKit on Windows sent media requests without cookies; resolved by the remediation below). Timings and details: docs/operations.md "Real acceptance".
  - Real-stack defects found and fixed with tests first: `python -m karaoke_worker.main` ran a second copy of the module, so every job failed with `TypeError` in dispatch; librosa failed in the container because numba could not cache into read-only site-packages (`NUMBA_CACHE_DIR`); `uv sync --no-editable` reused a stale cached wheel of the worker (`--reinstall-package`); the production page did not offer the editor until reload after processing; worker logs printed presigned URLs (httpx INFO) and hid internal error locations.
- Spec-review remediation (2026-11-26), each fixed test-first:
  1. Worker restart reuse with real storage: `worker/tests/test_recovery_real.py` builds and starts the API on a scratch database, runs the real Python worker (ingest with FFmpeg) against MinIO, kills it after `working.wav`/`stage.json` are stored, expires the lease and requires worker B to complete attempt 2 through `_Stage.reuse` (FFmpeg patched to fail if called, no re-upload, manifest and artifact re-read, one asset per key, one next stage, the dead worker's completion `lease_lost`). Deliberately breaking `_Stage.reuse` makes it fail.
  2. Real retryable storage failures: a fault-injecting proxy in front of MinIO answers 503 to the worker's first two signed source GETs; the real worker reports `storage_unavailable` (retryable) through `/fail`, the API answers `queued` with `available_at` about 2 s and 4 s ahead, attempt 3 succeeds.
  3. Real invalid media: garbage bytes uploaded as WAV fail FFprobe with `unsupported_media` (not retryable), one attempt, failed production, nothing claimable afterwards.
  4. `.github/workflows/acceptance.yml` (nightly 02:30 UTC + manual dispatch, never on push/PR): regenerates both fixtures, builds and starts the isolated stack with masked per-run credentials, fetches FluidR3_GM from Debian at run time, runs the recovery, real CPU and real UI suites (Chromium, Firefox, WebKit); actionlint clean, not yet run on GitHub.
  5. `scripts/generate_fixtures.py` mixes speech and melody with FFmpeg (`adelay`, `amix normalize=0`, `-bitexact`); `ru-audio.wav` regenerates bit-identically (SHA-256 `b494d1f5…80d9`); `worker/tests/test_generate_fixtures.py`.
  6. `GET /v1/packages/{id}/file-url/{path}` returns the existing ten-minute signed URL as JSON (`no-store`, staff authorization, manifest paths only); `KaraokePlayer` resolves it before setting `video.src` and again on "Перезагрузить видео"; 401 expires the session. The unconditional WebKit skip is gone and real WebKit playback passes.
  7. `test_real_pipeline.py` renders previews of the unedited draft, an identical-content control, note-only and note+program children with the same SoundFont/range and asserts from decoded PCM: control 0.0000, note 0.15–0.17, program 0.99–1.04, edited 0.98–1.03 relative difference; the package MIDI carries program 40 and the added pitch-72 note at tick 0.
  - Also: the editor's "Опубликовать…" button is anchored right so the autosave status text no longer shifts it (a WebKit fake-E2E flake clicked beside it during an autosave).
  - Fresh results on the final images: `go test ./...` and `go vet ./...` (also with `-tags=integration`) pass; migrated `go test ./... -tags=integration -count=1 -v` against real PostgreSQL/MinIO: 242 PASS, 0 FAIL, 0 SKIP; worker fast suite with `--strict-markers`: 721 passed, 1 skipped (Windows symlink privilege), 14 slow deselected; `npm ci && npm test && npm run build && npm run test:e2e`: 316 unit tests, build, 12 Playwright tests pass; `docker compose config` valid and `docker compose build` builds both images; real CPU on the isolated stack: `test_recovery_real.py` 3 passed, `test_real_pipeline.py` 2 passed, `npm run test:e2e:real` 7 passed / 0 skipped (Chromium full flows, Firefox and WebKit playback). Timings: docs/operations.md "Real acceptance". The race detector was not run (no cgo C compiler on this host).
- Code-review remediation (2026-11-26), test-first:
  - Fixture container fallback no longer mounts host directories: text in on `docker run -i` stdin, WAV out on stdout (written in the container's /tmp), so a non-root image user and a 0700 host temp dir work on Linux; `--container` forces it and the nightly uses it; unit tests pin the command/IO boundary and a slow smoke runs the real container from a 0700 directory.
  - Signed video URLs are re-resolved one minute before `expires_at`; a playing video swaps at the same position and keeps playing, a paused one keeps its source and position and swaps on resume, an expired-URL media error re-resolves once; timers/requests are cancelled on package change, manual retry and unmount; 401 expires the session; failures stay recoverable. Seven fake-timer vitest cases plus a real-browser Playwright test (Chromium, Firefox, WebKit) against a storage stand-in that refuses expired URLs. WebKit on Windows drops seeks made right after a source swap, so the restored position is re-applied until confirmed (at most three times); the E2E video fixture got a keyframe every second.
  - ProductionPage keeps the polled status separately (`liveStatus ?? production.status`), so a late initial response can no longer hide the editor link (deferred-response test).
  - The API builds its PostgreSQL DSN from raw `DB_HOST/DB_PORT/DB_USER/DB_PASSWORD/DB_NAME/DB_SSLMODE` with net/url when `DATABASE_URL` is unset; Compose passes raw values. Config tests parse the DSN with pgx for a password containing `@ : / # ? % & = + $ ' "`, and the real stack ran with such a password.
  - Backup/restore commands use the container's `POSTGRES_USER`/`POSTGRES_DB`; operations.md distinguishes publication-time verification, signed per-file redirects and ZIP re-hashing; the recovery test stack is exception-safe (partial start cleaned up, proxy shutdown/close/join, kill then wait, aggregated cleanup errors) with a cleanup test.
  - Fresh results on the final images: `go vet ./...` (+ integration tag) and `go test ./...` pass; migrated `go test ./... -tags=integration -count=1 -v`: 244 PASS, 0 FAIL, 0 SKIP; worker fast suite `--strict-markers`: 723 passed, 1 skipped (Windows symlink privilege), 16 slow deselected; `npm ci && npm test && npm run build && npm run test:e2e`: 324 unit tests, build, 15 Playwright tests pass; `docker compose config` valid, `docker compose build` builds both images; real stack with the URL-significant DB password: fixture smoke + `test_recovery_real.py` 5 passed, `test_real_pipeline.py` 2 passed, `npm run test:e2e:real` 7 passed / 0 skipped (incl. WebKit). Race detector not run (no cgo C compiler).
- Second code-review remediation (2026-11-26), test-first:
  - KaraokePlayer tracks the viewer's playback intent explicitly (player button, native play/pause, `ended`, hidden tab) instead of the element's paused flag; pause events between a source change and `loadstart` (load algorithm) or with `video.error` set do not change it; the automatic resume after a swap re-checks intent and `document.hidden` right before `play()`; the button acts on intent during a swap. A fatal error on a source that had loaded (403/revoked/expired/broken) re-resolves the URL once and resumes by intent; a second error before the new source loads is shown. Seven new vitest cases (fatal error with paused element, second error, swap-generated pause, button pause, native-controls pause, hidden tab, button resume). New real-browser test: the storage stand-in serves slow 8 KiB ranges and revokes the URL during active playback (no pending or proactive refresh) — a fresh URL is resolved and `currentTime` advances; it fails 3/3 against the previous player and passed 45/45 (15 per engine) plus 48/48 together with the expiry test at two workers.
  - Unit tests run at a fixed baseline clock (expiry never depends on the wall clock); ProductionPage orders the initial read and polled snapshots by `updated_at` (polling wins ties) with a regression for a genuinely newer late initial response; the E2E video fixture name is versioned (`final-5s-k1.mp4`); recovery cleanup aggregates a failing log close (test, mutation-checked).
  - Fresh results: `go vet ./...` (+ integration tag) and `go test ./...` pass (9 packages); worker fast suite `--strict-markers`: 723 passed, 1 skipped, 17 deselected; `npm ci && npm test && npm run build && npm run test:e2e`: 332 unit tests, build, 18 Playwright tests pass; `docker compose config` valid and images rebuilt; real stack: fixture smoke + recovery 6 passed, `test_real_pipeline.py` 2 passed, `npm run test:e2e:real` 7 passed / 0 skipped. Go integration code was unchanged since the previous full run (244 PASS).
- Final whole-branch review remediation (2026-11-26), test-first:
  - Numbers: a JSON number literal whose exponent is outside ±400 (including zero mantissas such as `0e9999999`) is rejected as `number is out of range` before parsing; worker output stays within the bound.
  - Video: the final picture is mapped by the absolute FFprobe index of the stream `video_stream()` selected (`-map 0:N`), never `0:v:0`; a real FFmpeg fixture whose stream 0 is attached cover art (moov/udta moved before the tracks) proves `0:v:0` would take the blue cover while copy and transcode outputs carry the real 160x96 red picture.
  - `SECURE_COOKIES=true` (Compose `KARAOKE_SECURE_COOKIES`) forces Secure cookies behind a TLS proxy; `X-Forwarded-Proto` is never trusted.
  - Lyrics split keeps independently edited line text when it maps one part per word and otherwise refuses with an explanation instead of regenerating the text.
  - PreviewPanel source switches are generations with abort: a slower older Original URL (success or 401) can no longer replace a newer choice (reversed-order tests).
  - Concurrent completions of identical cover bytes serialize on an advisory lock of the final key and share one asset (real PostgreSQL/MinIO test, 3 rounds x 4).
  - Production create accepts a client UUID; a retried create returns the same production, a mismatch answers `409 production_id_in_use`; the upload page keeps one id per attempt (UUID fallback for insecure HTTP contexts).
  - Deletion janitor in the API: sweeps all deletion tasks at start and every `DELETION_JANITOR_INTERVAL` (default 5m), 100 per sweep, 30 s per object, row lock with SKIP LOCKED, liveness guard over sources/assets/SoundFonts, only `sources/`, `cover-uploads/`, `soundfonts/uploads/` deletable (others refused and kept); integration tests cover fail-then-later-success without a request, live-source and package-object protection and lock skipping.
  - VisualizerSettings re-lists covers one minute before the selected cover URL expires and once after an image error (a second error shows a message, no loop), with list generations so a slow older list cannot drop a newer cover (fake-timer tests).
  - Rejected with proof (no behaviour change): "Play before URL/metadata is not honoured". Per the HTML media spec `play()` on an element without a source leaves it unpaused and the later source starts playing; the new real-browser test "Play pressed before the signed video URL arrives starts playback once it is ready" passed 9/9 (3 per engine) against the unchanged player in Chromium, Firefox and WebKit. The unit tests now model the spec behaviour and assert the player never undoes the early request.
  - Fresh results: `go vet ./...` (also `-tags=integration`) and `go test ./...` pass; migrated `go test ./... -tags=integration -count=1 -v`: 254 top-level PASS (372 including subtests), 0 FAIL, 0 SKIP; worker fast suite `--strict-markers`: 733 passed, 1 skipped (Windows symlink privilege), 17 deselected; `npm test`: 349 passed; `npm run build` ok; `npm run test:e2e`: 21 passed; `docker compose config` valid and both images rebuilt; real stack: fixture smoke + `test_recovery_real.py` 6 passed, `test_real_pipeline.py` 2 passed (280 s), `npm run test:e2e:real` 7 passed / 0 skipped (2.2 min, WebKit included). Race detector not run (no cgo C compiler).

---

## Plan self-review

### Spec coverage

- Sections 1–3 and CPU/quality limits: Tasks 1, 7–9, 11, 16.
- First-subproject architecture and narrow adapters: Tasks 3–11.
- Ingest, separation, ASR, transcription and editor workflow: Tasks 5–14.
- Versioned package and immutable SoundFont references: Tasks 2, 11, 16.
- Data model, roles, sessions, CSRF and worker isolation: Tasks 3–6, 11.
- Leases, retries, checkpoints, cancellation and idempotency: Tasks 6, 11, 16.
- Responsive editor, preview, publication and playback: Tasks 12–15.
- Two legal fixtures, browser matrix and operational evidence: Task 16.
- Later catalog/party features are explicitly excluded.

### Type and naming checks

- Millisecond fields consistently use `start_ms`, `end_ms`, `duration_ms`, `time_ms`.
- Go and Python use `lease_token` on the wire and store only its hash.
- Revision writes consistently use `base_version`; conflicts return HTTP 409.
- MIDI PPQ is fixed at 480 and drum channel is zero-based channel 9.
- Production/job statuses and job kinds match the shared contract and SQL enums.
- Publication idempotency consistently uses `(revision_id, render_config_hash)`.
