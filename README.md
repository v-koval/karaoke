# Karaoke

CPU-only, single-venue karaoke system (Go API, Python ML worker, PostgreSQL, MinIO, React).

## Prerequisites

- Docker
- Go 1.26
- Python 3.11
- uv
- Node 22
- FFmpeg
- FluidSynth

## Getting started

```sh
cp .env.example .env
make up      # starts PostgreSQL (127.0.0.1:15433) and MinIO (API 9100, console 9101)
make test    # runs Go, worker and web tests
make down    # stops local services
```

## Warnings

- Real models (Demucs, Whisper, Basic Pitch) are CPU-intensive and slow. Tests marked `slow` run them; the default `make test-worker` skips them.
- `deploy/docker-compose.yml` is for local development only. Its credentials (`karaoke`, `karaoke-local-only`) and the sample `WORKER_TOKEN` in `.env.example` are not production secrets.

MinIO host ports default to 9100 (API) and 9101 (console) to avoid clashing with other local MinIO instances. Override with `KARAOKE_MINIO_API_PORT` and `KARAOKE_MINIO_CONSOLE_PORT`; if you change the API port, update `S3_ENDPOINT` and `S3_PUBLIC_ENDPOINT` in `.env`.

PostgreSQL is published on loopback only, host port 15433 by default (the usual 5432 often collides with a native PostgreSQL). Override with `KARAOKE_POSTGRES_PORT`; if you change it, update `DATABASE_URL` in `.env`.

## Integration tests

PostgreSQL and MinIO integration tests are skipped unless these are set (values below match `deploy/docker-compose.yml`):

```sh
make up
go run ./cmd/api -migrate-only   # with .env loaded; migrates the compose database
export KARAOKE_TEST_DATABASE_URL='postgres://karaoke:karaoke@127.0.0.1:15433/karaoke?sslmode=disable'
export KARAOKE_TEST_S3_ENDPOINT=http://localhost:9100
export KARAOKE_TEST_S3_PUBLIC_ENDPOINT=http://127.0.0.1:9100   # optional; defaults to the endpoint
go test ./... -count=1
```

The `internal/jobs` queue tests create their own scratch database next to `KARAOKE_TEST_DATABASE_URL` (the role needs `CREATEDB`; the compose superuser has it), migrate it to the latest version and drop it afterwards, so claims never pick up jobs from other packages' tests. They need only `KARAOKE_TEST_DATABASE_URL`; the MinIO signing round-trip additionally uses `KARAOKE_TEST_S3_ENDPOINT`.

Optional: `KARAOKE_TEST_S3_BUCKET` (default `karaoke-test`, created if missing), `KARAOKE_TEST_S3_ACCESS_KEY` / `KARAOKE_TEST_S3_SECRET_KEY` (default `karaoke` / `karaoke-local-only`). Production tests need both the database and S3 variables. Tests delete only the users, productions and objects they create; the `karaoke-test` bucket itself is kept.

## Worker media tests

The fast worker suite (`make test-worker`) mocks FFmpeg/Demucs at the `run_bounded` boundary and also runs a real FFmpeg smoke test (a generated two-second tone; skipped when `ffmpeg`/`ffprobe` are not on `PATH`). The real CPU Demucs test is marked `slow`:

```sh
uv sync --locked --project worker --extra dev --extra media
export TORCH_HOME=/path/outside/git/torch HF_HOME=/path/outside/git/hf   # model cache (htdemucs, about 80 MB on first run)
uv run --locked --directory worker pytest tests/test_demucs.py -m slow -q -s
```

The same locked commands work on the Windows development host and in the Linux worker container. `basic-pitch` is declared `sys_platform == 'linux'` only: its TensorFlow chain (`tensorflow-io-gcs-filesystem`) has Linux wheels only and cannot be installed on native Windows. On Windows the `media` extra therefore installs Demucs, faster-whisper, librosa and pretty-midi but not Basic Pitch; real Basic Pitch transcription (and its slow tests) runs in the Linux worker container, which installs it from the same lock.

The real faster-whisper lyrics tests (`tiny` model, CPU, int8) transcribe generated Russian and English speech, check that the normalized document passes the lyrics contract in the expected language, and print the recognized text, confidence and CPU time (text is probabilistic and never asserted):

```sh
export HF_HOME=/path/outside/git/hf   # faster-whisper weights (tiny about 75 MB, small about 460 MB) download on first use
uv run --locked --directory worker pytest tests/test_whisper.py -m slow -q -s
```

- Auto-detection cases use an already-installed Windows SAPI voice (Microsoft Irina `ru-RU`, Zira `en-US`) and are skipped where none exists.
- Explicit-language cases (`language=ru`/`en`) use `espeak-ng` inside a throwaway `debian:bookworm-slim` container (`docker run --rm ...`; nothing is installed on the host; override the image with `KARAOKE_ESPEAK_IMAGE`). This is the portable path for Linux and the worker container.

The production's `language` (set by the operator, `ru` or `en`) is copied into the pipeline job parameters when the source upload completes and is passed to Whisper as the recognition language, so lyrics do not depend on Whisper's language detection (which `tiny` gets wrong on synthetic Russian speech, e.g. `da`/`sv`). Jobs without the parameter auto-detect and fail with `unsupported_language` unless Russian or English is detected. Zero-length Whisper words are merged with a neighbouring word (warning `word_timing_merged`); cancellation and the time limit are checked between Whisper segments only.

### Score drafts (Basic Pitch, librosa, MIDI, MusicXML)

`transcribe_score` builds the editable score draft: one initial tempo from `working.wav` (librosa, rounded to 3 decimals, clamped to 20–400 bpm), Basic Pitch run separately on the bass, other and vocals stems (vocals become a muted "Vocal melody (reference)" track that never sounds in exports), and drum onsets as channel-9 kicks (pitch 36, 80 ms). It uploads `score.json` (the canonical source of truth), `score.mid` (PPQ 480) and `score.musicxml` under `productions/{id}/working/transcribe_score/{input_hash}/`. Empty stems give valid empty tracks with warning `notes_empty`. When the job completes, the API reads `score.json` and the lyrics stage's `lyrics.json` (at most 16 MiB each) and makes them the production's current draft revision (revision 1, or a child "Automatic draft from new source" when a new source produces different content; identical content is not duplicated), then sets the production to `needs_editing`.

The fast suite mocks the Basic Pitch CLI at the `run_bounded` boundary and runs the real librosa analysis on generated clicks. Basic Pitch itself (TensorFlow) is Linux-only; its slow test runs in a throwaway Linux container, never in the host `.venv` (the worktree is mounted read-only and copied without `.venv`; Torch/CUDA/Demucs are skipped because this test does not need them; nothing persists after `--rm`):

```sh
docker run --rm -v "$PWD:/src:ro" python:3.11-slim-bookworm sh -c '
  set -eu; pip install -q uv==0.8.22; mkdir /work
  tar -C /src --exclude=worker/.venv --exclude=__pycache__ -cf - worker contracts | tar -C /work -xf -
  cd /work/worker
  skip=""; for p in torch torchaudio demucs triton cuda-bindings cuda-pathfinder cuda-toolkit nvidia-cublas nvidia-cuda-cccl \
    nvidia-cuda-cupti nvidia-cuda-nvrtc nvidia-cuda-runtime nvidia-cudnn-cu13 nvidia-cufft nvidia-cufile nvidia-cusolver \
    nvidia-cusparse nvidia-cusparselt-cu13 nvidia-nccl-cu13 nvidia-nvjitlink nvidia-nvshmem-cu13 nvidia-nvtx; do
    skip="$skip --no-install-package $p"; done
  uv sync --locked --extra dev --extra media $skip
  .venv/bin/python -m pytest tests/test_basic_pitch.py -m slow -q -s'
```

On a generated C-major sine scale (8 notes of 0.5 s) Basic Pitch 0.4.0 found all 8 pitches with onsets within 20 ms; the Basic Pitch call took 31–47 s on 12 CPUs (mostly TensorFlow start-up) and the whole command above about 200 s from a cold start (image pull plus a 2-minute locked install). The test asserts only structure and timing bounds (and at least one note), never an exact transcription. On Linux the lock pins NumPy 1.26 and setuptools < 81 for Basic Pitch's TensorFlow 2.14 and resampy; other platforms are unaffected.

Worker settings (environment): `MAX_DURATION_MS`, `MAX_SOURCE_BYTES`, `DEMUCS_MODEL` (default `htdemucs`), `WHISPER_MODEL` (default `small`; the job parameter `whisper_model` takes precedence), `KARAOKE_WHISPER_CPU_THREADS` (default the CPU count, at most 8), `KARAOKE_FFMPEG_TIMEOUT_S` (900), `KARAOKE_DEMUCS_TIMEOUT_S` (3600), `KARAOKE_WHISPER_TIMEOUT_S` (3600), `KARAOKE_BASIC_PITCH_TIMEOUT_S` (1800, per stem), `KARAOKE_OTHER_PROGRAM` (General MIDI program 0–127 of the "Other" score track, default 0), `KARAOKE_WORKSPACE_DIR` (per-job temporary workspaces; default the system temp directory). Audio is transcribed in-process; only the first load of a model reaches the network (the Hugging Face hub).

## Object storage

The API ensures `S3_BUCKET` exists at startup and exits with an error if storage is unreachable. `S3_ENDPOINT` is used for API/worker traffic and signing worker URLs; `S3_PUBLIC_ENDPOINT` signs browser URLs (source upload and preview). Source uploads go straight from the browser to S3 with a five-minute presigned PUT whose `Content-Type` and `Content-Length` are signed, to the server-generated upload key `sources/{production_id}/uploads/{ticket_id}`. The API then verifies size and type, streams the object to compute its SHA-256 (conditional on its ETag), and server-side copies those exact bytes (`CopySourceIfMatch`) to the immutable key `sources/{production_id}/{sha256}` before enqueuing ingest. No presigned URL ever covers the immutable key.
