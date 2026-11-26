# Operations

Single-venue, CPU-only deployment: PostgreSQL, MinIO, the Go API (which also
serves the web UI) and exactly one media worker, all from
`deploy/docker-compose.yml`. Everything below was exercised on the
acceptance stack described in [Real acceptance](#real-acceptance).

## Deploy

```sh
# secrets live outside git, e.g. /secure/karaoke.env (chmod 600):
#   KARAOKE_DB_PASSWORD=…  KARAOKE_S3_SECRET_KEY=…  KARAOKE_WORKER_TOKEN=… (>= 32 chars)
#   KARAOKE_S3_PUBLIC_ENDPOINT=http://<venue-host>:9100   KARAOKE_CORS_ORIGINS=http://<venue-host>:8080
#   KARAOKE_ADMIN_EMAIL=… KARAOKE_ADMIN_PASSWORD=…   (first start only, see below)
docker compose -f deploy/docker-compose.yml --env-file /secure/karaoke.env up -d --build
docker compose -f deploy/docker-compose.yml --env-file /secure/karaoke.env ps   # all healthy, minio-init exited 0
```

Services: `postgres`, `minio`, `minio-init` (one-time, idempotent private
bucket creation), `api` (migrates the database on start, serves `/v1`,
`/internal` and the UI, healthcheck `GET /healthz`), `worker` (one process,
one job at a time; never scale it on one host). All restart
`unless-stopped`. Named volumes: `postgres-data`, `minio-data`,
`model-cache`.

Every default credential in the Compose file is **local test only**. Host
ports and binds are variables: `KARAOKE_API_PORT` (8080), `KARAOKE_API_BIND`
(0.0.0.0), `KARAOKE_MINIO_API_PORT` (9100), `KARAOKE_MINIO_BIND` (0.0.0.0),
`KARAOKE_MINIO_CONSOLE_PORT` (9101, loopback), `KARAOKE_POSTGRES_PORT`
(15433, loopback).

Endpoints: the API and worker reach MinIO as `http://minio:9000`
(`S3_ENDPOINT`; worker URLs are signed for it). Browsers load signed URLs from
`KARAOKE_S3_PUBLIC_ENDPOINT`, which must be reachable from the staff devices,
and `KARAOKE_CORS_ORIGINS` must list the UI origin (scheme, host, port) or
uploads, previews and package media fail in the browser.

### Image pins

Resolved with `docker buildx imagetools inspect <ref> --format '{{json .Manifest}}'`
on 2026-11-26 and written into the Dockerfiles/Compose file:

| Reference | Digest |
|---|---|
| `postgres:16-alpine` | `sha256:f2f98726820d0342055351c6e9d36e705f5bfffb3dd53ff556325114b08afb6d` |
| `pgsty/minio:RELEASE.2026-08-04T00-00-00Z` | `sha256:b6bfe7239bfc83fb90d31612d9704d86039dd714f7904b3f1ad68f211e602372` |
| `node:22-bookworm-slim` | `sha256:be979e5523c76fa4d5ca4ebd3099078f220aa47ec39c48ad5b5df9314debd6eb` |
| `golang:1.26-bookworm` | `sha256:ea47ee45f1284d60f9cc09cb2c3bb4f508c256b640bd8bb30342ff13d1adcb52` |
| `alpine:3.21` | `sha256:bc21487101ae47172509130ee1092cc273a831968d64b617776d1f69c81e42ab` |
| `python:3.11-slim-bookworm` | `sha256:ef56ae98435cc40d8a27020b0b32a9941515acd5840f0fba34858bb34dd362d1` |
| `ghcr.io/astral-sh/uv:0.8.22` | `sha256:9874eb7afe5ca16c363fe80b294fe700e460df29a55532bbfea234a0f12eddb1` |

`minio/minio` and `quay.io/minio/minio` refused anonymous pulls on 2026-11-26
(`pull access denied` / `401`), so the stack uses the Pigsty community build
of the same AGPLv3 server. PyTorch comes from the CPU-only index
`https://download.pytorch.org/whl/cpu` (`worker/pyproject.toml`
`[tool.uv.sources]`, Linux only): `torch-2.15.0+cpu-cp311-cp311-manylinux_2_28_x86_64.whl`,
SHA-256 `cee15855a32ad89a9bb27b8a9d6e07a859dcd2e11ed1b5561f3d6206e31a103b`
(locked in `worker/uv.lock`); no CUDA package is installed. The worker image
(about 6 GB, mostly TensorFlow 2.14 for Basic Pitch and PyTorch) installs
Demucs, faster-whisper and Basic Pitch together from the lock and fails its
build unless every adapter imports and librosa decodes and analyses audio as
the runtime user.

## First admin

Set `KARAOKE_ADMIN_EMAIL` and `KARAOKE_ADMIN_PASSWORD` (≥ 12 characters) for
the first start. The API creates that admin only when no active admin exists
(log line `api: bootstrap admin account created`) and never changes an
existing account or password. Remove both variables from the env file after
the first login. There is no self-registration; staff accounts are created
by an admin.

## SoundFonts

No SoundFont ships with the system or lives in git. Import one whose license
allows distributing rendered audio, e.g. `FluidR3_GM.sf2` (MIT) from Debian
`fluid-soundfont-gm`:

```sh
docker run --rm -v "$PWD/sf:/out" debian:bookworm-slim sh -c \
  'apt-get update -qq && apt-get install -y -qq fluid-soundfont-gm >/dev/null &&
   cp /usr/share/sounds/sf2/FluidR3_GM.sf2 /usr/share/doc/fluid-soundfont-gm/copyright /out/'
```

Import as an admin (three API calls; the bytes go straight to MinIO):
`POST /v1/soundfonts/upload` `{filename, size, name, version, license_text}`
→ `PUT` the file to the returned `url` with the returned `headers` →
`POST /v1/soundfonts/complete` `{key}`. The API verifies the RIFF `sfbk`
structure, hashes it and stores it immutably; a duplicate is `409
duplicate_soundfont`. `ensure_soundfont` in `worker/tests/test_real_pipeline.py`
and `ensureSoundFont` in `web/e2e/support/realStack.ts` are working examples.
Uploads are capped by `KARAOKE_MAX_SOUNDFONT_BYTES` (2 GiB).

## Limits

| Limit | Default | Setting |
|---|---|---|
| Source upload size | 1 GiB | `KARAOKE_MAX_SOURCE_BYTES` (API and worker) |
| Source duration | 20 min | `KARAOKE_MAX_DURATION_MS` (API and worker) |
| SoundFont size | 2 GiB | `KARAOKE_MAX_SOUNDFONT_BYTES` |
| Cover image | 10 MiB, ≤ 8000×8000 px and 40 MP, JPEG/PNG | fixed |
| Preview range | ≤ 30 s | fixed |
| Presigned browser URLs | upload 5 min, media 10 min | fixed |
| Job lease / heartbeat / reaper | 15 min / 30 s / 30 s | fixed |
| Automatic attempts | 3; retryable failures wait 2 s after attempt 1 and 4 s after attempt 2 (exponential, capped at 30 s) | fixed |
| Stage time limits (worker) | FFmpeg 900 s, Demucs 3600 s, Whisper 3600 s, Basic Pitch 1800 s per stem, FluidSynth 1800 s | `KARAOKE_*_TIMEOUT_S` worker variables |
| Whisper CPU threads | 4 in Compose | `KARAOKE_WHISPER_CPU_THREADS` |
| Pipeline models | Whisper `small`, Demucs `htdemucs` | `KARAOKE_ASR_WHISPER_MODEL`, `KARAOKE_DEMUCS_MODEL` (API: copied into each new pipeline's job parameters; the job outputs record the model used) |

A timed-out stage is killed and fails with a structured error; nothing loops
silently. A lost lease stops the worker's subprocesses at the next check.

## Retry and cancel

The production page shows the current stage, attempt `n из 3`, elapsed time,
progress, warnings and errors, plus the **Этапы обработки** table (every
pipeline and package job with its status, wall time from enqueue to
completion, attempts and warnings). Buttons: **Отменить обработку** (queued or
running job) and **Повторить** (the newest failed stage of a failed
production, or a failed package render). API equivalents: `POST
/v1/jobs/{id}/cancel`, `POST /v1/jobs/{id}/retry`, `GET
/v1/jobs?production_id=…`.

Retryable failures (storage 5xx/timeouts, connection problems, model
downloads) back off and retry automatically up to three attempts;
deterministic ones (`unsupported_media`, `invalid_input`, contract
violations) fail at once. A worker that dies loses its lease after 15 minutes
and the job is reclaimed (the stale worker's calls answer `409 lease_lost`);
a restarted stage re-verifies and reuses the artifacts it already stored.
Cancelling never deletes revisions; a cancelled render publishes nothing
(`internal/jobs/recovery_integration_test.go`,
`internal/packages/publication_integration_test.go`). A pipeline that was
cancelled restarts by uploading the source again.

## Backup and restore

Back up PostgreSQL and the bucket together (packages reference objects by
key and hash):

```sh
C="docker compose -f deploy/docker-compose.yml --env-file /secure/karaoke.env"
$C exec -T postgres pg_dump -U karaoke -Fc karaoke > karaoke-$(date +%F).dump
$C run --rm --no-deps --entrypoint sh -v "$PWD/backup:/backup" minio-init -c \
  'mc alias set local http://minio:9000 "$S3_ACCESS_KEY" "$S3_SECRET_KEY" >/dev/null &&
   mc mirror --overwrite "local/$S3_BUCKET" /backup/bucket'
```

Restore into an empty stack: start `postgres` and `minio` only, `mc mirror
/backup/bucket local/$S3_BUCKET`, then `pg_restore -U karaoke -d karaoke
--clean --if-exists` from the dump, then start `api` and `worker`. The
`model-cache` volume needs no backup (it is re-downloaded). Do not restore a
database without its objects: published packages are re-verified when
served and will 404 if their objects are missing.

## Model cache

`/models` in the worker (`model-cache` volume): `HF_HOME=/models/hf`
(faster-whisper and Demucs 4.1 weights from the Hugging Face hub; tiny
Whisper 2.6 MB of metadata + ~75 MB blobs, htdemucs ~80 MB, small Whisper
~460 MB), `NUMBA_CACHE_DIR=/models/numba` (librosa's compiled functions; the
installed package directory is read-only for the worker user),
`TORCH_HOME=/models/torch`. The first job of each model downloads it (needs
internet once). To prefetch:

```sh
$C run --rm worker python -c "from faster_whisper import WhisperModel; WhisperModel('small', device='cpu', compute_type='int8')"
$C run --rm worker python -c "from demucs.pretrained import get_model; get_model('htdemucs')"
```

Afterwards the stack runs offline (`HF_HUB_OFFLINE=1` may be added to the
worker environment). Deleting the volume only costs a re-download.

## Logs

```sh
$C logs -f api      # HTTP errors, migrations, bootstrap, storage problems
$C logs -f worker   # one line per job start/completion/failure with elapsed time
```

The worker logs job id, kind, attempt, elapsed time and error code; for an
unexpected `internal_error` it also logs the traceback's file/line/function
frames (never the exception text), and rhythm decode failures name the local
file and cause. It never logs tokens, request URLs (httpx is kept at
WARNING) or job payloads. Docker's `json-file` driver keeps the logs; set
`--log-opt max-size` in production.

## Source deletion

An admin removes a production's source with `DELETE
/v1/productions/{id}/source`: active jobs are cancelled, the source is
detached and its object deleted (a failed object deletion is kept as a
durable task and retried on the next call). It is refused (`409
has_packages`) while published packages depend on the production. Working
assets (stems, drafts) stay under `productions/{id}/working/` until the
production is removed.

## Real acceptance

Recorded on 2026-11-26 on the development host (12 logical CPUs, Docker
Desktop with 16 GB RAM, Windows 11), isolated Compose project
`karaoke-accept` with its own volumes and ports (API 18180, MinIO 9210,
PostgreSQL 15534), `KARAOKE_ASR_WHISPER_MODEL=tiny`, Demucs `htdemucs`,
Basic Pitch 0.4.0, FluidSynth 2.3.1 with FluidR3_GM. Model cache warm (the
first run additionally downloads htdemucs and Whisper tiny).

```sh
python scripts/generate_fixtures.py
docker compose -p karaoke-accept --env-file /secure/accept.env -f deploy/docker-compose.yml up -d --build
# API level: upload, real pipeline, edits, preview, render, package validation
KARAOKE_ACCEPT_URL=http://localhost:18180 KARAOKE_ACCEPT_ADMIN_EMAIL=… KARAOKE_ACCEPT_ADMIN_PASSWORD=… \
KARAOKE_ACCEPT_SOUNDFONT=/path/FluidR3_GM.sf2 \
  uv run --locked --directory worker pytest tests/test_real_pipeline.py -m slow -q -s
# Browser: Chromium full pipeline through the UI, then Firefox and WebKit playback
cd web && KARAOKE_REAL_URL=http://localhost:18180 KARAOKE_REAL_ADMIN_EMAIL=… KARAOKE_REAL_ADMIN_PASSWORD=… \
KARAOKE_REAL_SOUNDFONT=/path/FluidR3_GM.sf2 npm run test:e2e:real
docker compose -p karaoke-accept -f deploy/docker-compose.yml down -v   # removes only this project
```

API-level runs (`test_real_pipeline.py`; run A 2 passed in 152 s, run B with
the final images 2 passed in 145 s). Stage times are job wall times (enqueue →
completion) in seconds:

| Fixture | Run | ingest | separate | lyrics (tiny) | score | pipeline total | preview (5–10 s range) | package render + publish |
|---|---|---|---|---|---|---|---|---|
| `ru-audio.wav` (7.0 s) | A | 1.8 | 11.0 | 2.4 | 18.8 | 36.4 | 3.4 | 8.1 |
| `ru-audio.wav` (7.0 s) | B | 2.4 | 10.2 | 2.0 | 18.2 | 33.3 | 3.3 | 10.0 |
| `en-video.mp4` (9.0 s) | A | 3.0 | 9.5 | 1.0 | 18.3 | 33.3 | 2.3 | 6.4 |
| `en-video.mp4` (9.0 s) | B | 1.5 | 9.5 | 0.9 | 16.9 | 30.3 | 2.3 | 7.6 |

Score time is dominated by TensorFlow start-up for the three Basic Pitch
calls. Model output is not bit-stable across runs (Demucs/Whisper/Basic Pitch
on CPU): the note counts and the Russian text below differ slightly between
runs; the assertions check structure, never exact transcriptions.

Results (run A; run B equivalent): both reached `needs_editing` and published version 1 packages whose
manifests validate, whose nine files match their sizes and SHA-256 through
the signed redirects, whose media last the package duration (±100 ms) and
whose `final.mp4` has exactly one H.264 and one AAC stream. The final audio
correlates 0.9992 / 0.9997 with `accompaniment.flac` and −0.022 / −0.101 with
the source audio (synthesized only). The audio source got the 1280×720
visualizer, the video source kept its 640×360 picture. Basic Pitch found 33
and 48 notes in the audible pitched tracks (Bass 19/30, Other 14/18; vocal
reference 12/22, drums onsets 34/42). English lyrics were recognized
verbatim with no warnings ("We sing this happy song together, let the music
play."); Russian robotic speech was recognized wrongly by `tiny` («Но
по-моему, это не умеется.») with confidences 0.12–0.80 and the visible
warnings `word_timing_estimated`, `word_timing_merged`, `low_confidence` —
allowed, shown to the operator, and corrected in the editor, never
fabricated.

Browser run with the final images (`npm run test:e2e:real`: 5 passed, 2
skipped, 1.7 min; Chromium pipeline tests 46 s each). Chromium signed in through the
login page, uploaded each fixture through the UI, waited for `needs_editing`
(the editor link appears without a reload), read the stage table (ru:
0:01 / 0:10 / 0:01 / 0:16, warnings «Zero-length words were merged…; 2 lyric
line(s) have confidence below 0.5»; en: 0:02 / 0:09 / 0:01 / 0:16, no
warnings), added a note on the transcribed "Other" track and set its pitch to
74, changed that track to GM program 41 (Violin), moved the end of word 1 of
line 1 (ru «Но» 1250 → 920 ms; en "We" 1260 → 940 ms), rendered and played a
0–5 s synth preview of the saved revision, switched to the original source,
published with FluidR3_GM after the explicit review checkbox, verified every
manifest file (302 to a MinIO-signed URL on another origin, size and SHA-256)
and FFprobe streams/duration of `final.mp4`, and played the package: the
edited word is active halfway through its new span and no longer active
between the new and the old end (captions from the real `words.json` through
the signed redirect). Firefox then played both packages with the same
caption-timing checks. WebKit playback is reported as **skipped**: the
Playwright WebKit build for Windows sends media requests without cookies, so
the session-authenticated video route answers 401 (seen through a logging
proxy: `cookie=false … -> 401` for the media request, while fetches carry the
cookie); the same signed MinIO URL plays in that WebKit when set directly
(`readyState` 3–4, durations 7 s and 9 s). Real Safari sends cookies with
same-origin media requests; it was not available on this host.

## Troubleshooting

| Symptom | Cause / fix |
|---|---|
| Upload fails in the browser, CORS error in the console | `KARAOKE_CORS_ORIGINS` lacks the UI origin, or `KARAOKE_S3_PUBLIC_ENDPOINT` is not reachable from the device. Recreate `minio` after changing CORS. |
| `transcribe_score` fails with "The audio could not be decoded for rhythm analysis" | The worker log names the cause. `cannot cache function … no locator available` means numba cannot write its cache: keep `NUMBA_CACHE_DIR` on a writable path (the image uses `/models/numba`). |
| `internal_error` "Unexpected worker error (TypeError)" right after a stage | Started the worker some other way than the image `CMD`; `python -m karaoke_worker.main` is supported since the entry point delegates to the package module. The log shows the failing frames. |
| Jobs fail or flap although the worker looks idle | Another worker process (for example a forgotten `docker run` debug container) is claiming jobs: `docker ps --filter ancestor=karaoke-worker:local`. Exactly one worker per stack. |
| `model_download_failed` (retryable) | No internet on first use of a model; prefetch into `model-cache` (see above). |
| Stage stays at the same progress | Long CPU stage; the job's heartbeat keeps it leased. Check `$C logs worker`; a dead worker's job is reclaimed after 15 min. |
| `409 duplicate_soundfont` | The same SoundFont is already imported (`existing_id` in the answer). |
| API exits at start: `object storage unavailable` | MinIO not healthy or wrong credentials; `minio-init` must have exited 0. |
| Race detector | `go test -race` needs a C toolchain (cgo); it was not available on the Windows development host and has not been run there. |
