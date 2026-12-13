# Karaoke

CPU-only, single-venue karaoke system (Go API, Python ML worker, PostgreSQL, MinIO, React).

Documentation: [operations](docs/operations.md) (deployment, first admin, SoundFonts, limits, retry/cancel, backup/restore, model cache, logs, source deletion, real acceptance timings, troubleshooting), [package format](docs/package-format.md), [model and library licenses](docs/model-licenses.md).

## Quick start (production stack)

```sh
# secrets in an uncommitted env file (see docs/operations.md, "Deploy")
docker compose -f deploy/docker-compose.yml --env-file /secure/karaoke.env up -d --build
# open http://<host>:8080, sign in as KARAOKE_ADMIN_EMAIL, import a SoundFont, upload a song
```

`deploy/docker-compose.yml` runs PostgreSQL, MinIO (+ one-time bucket creation), the API (`deploy/api.Dockerfile`: Node 22 web build, Go 1.26 binary, Alpine runtime serving the UI) and one CPU worker (`deploy/worker.Dockerfile`: Python 3.11, FFmpeg, FluidSynth, espeak-ng, CPU-only PyTorch, Demucs, faster-whisper and Basic Pitch from `worker/uv.lock`). Images are pinned by digest; every default credential is local-test-only.

## Prerequisites (development)

- Docker
- Go 1.26
- Python 3.11
- uv
- Node 22
- FFmpeg
- FluidSynth

## Getting started (development)

```sh
cp .env.example .env
make up      # starts only PostgreSQL (127.0.0.1:15433) and MinIO (API 9100, console 9101)
make test    # runs Go, worker and web tests
make down    # stops local services
```

## Web UI

The staff UI (React, `web/`) covers login, source upload, processing progress, the score editor, publication and the internal package player. Use Node 22.

```sh
cd web && npm ci
npm run dev     # Vite on http://localhost:5173, proxies /v1 and /healthz to the API on localhost:8080
npm test        # Vitest component and API-client tests
npm run build   # type-checks and writes web/dist
npm run generate:contracts   # regenerates src/editor/types.ts from contracts/*.schema.json
npx playwright install chromium firefox webkit   # once: browsers for the E2E
npm run test:e2e   # Playwright: Chromium, Firefox and WebKit against a `vite preview` build
```

- Browser E2E (`web/e2e`, `web/playwright.config.ts`): `npm run test:e2e` builds the UI into `web/e2e/.output/dist`, serves it with `vite preview` and runs `editor-to-player.spec.ts` in the `chromium`, `firefox` and `webkit` projects (`npx playwright test --project=chromium` for one). It edits one note and one word timing, reviews, renders and publishes, opens the package, clicks play and asserts that `video.currentTime` advances, the active word follows seeks, hiding the page pauses, no request contains `/source-url` and there are no console/page errors; it also checks the package page at 360, 768 and 1440 px for horizontal overflow and the video's aspect ratio. The API is a stateful in-test fake (`e2e/support/fakeApi.ts`); the video takes the real network path — the player asks the faked authenticated `GET /v1/packages/{id}/file-url/video/final.mp4` for a signed URL and the `<video>` element loads it from `e2e/support/storage-server.mjs` on another origin with byte ranges and no cookies (browsers, WebKit in particular, do not play intercepted media). The five-second 320x180 H.264/AAC fixture is generated at runtime by FFmpeg (`FFMPEG` selects the binary; libx264 and AAC required) into the ignored `web/e2e/.output`; no media is committed. To use an already installed browser set `PW_CHROMIUM_EXECUTABLE`, `PW_FIREFOX_EXECUTABLE` or `PW_WEBKIT_EXECUTABLE`; `E2E_PORT` (4173) and `E2E_STORAGE_PORT` (4180) move the servers.

- Production page: the current stage with attempts, elapsed time and warnings, plus an "Этапы обработки" table listing every pipeline and package job with its state, wall time, attempts and warnings; the editor link appears as soon as polling sees `needs_editing`.
- Development: run the Go API (`go run ./cmd/api` with `.env` loaded) and `npm run dev`; open http://localhost:5173.
- Production: `npm run build`, then the API serves `web/dist` itself on `LISTEN_ADDRESS` (`WEB_DIST`, default `./web/dist` relative to the API's working directory). Client routes fall back to `index.html`; `/v1`, `/internal` and `/healthz` never do (unknown API paths answer JSON 404). If `WEB_DIST` is set explicitly the API refuses to start without `index.html`; with the default it serves the API only and logs that the UI is not built. `WEB_DIST=off` disables the UI.
- Sources are uploaded by the browser straight to MinIO with a presigned PUT, so the MinIO API must allow the UI origin via CORS (`MINIO_API_CORS_ALLOW_ORIGIN` in `deploy/docker-compose.yml` allows `http://localhost:8080` and `http://localhost:5173`; recreate the `minio` container after changing it) and `S3_PUBLIC_ENDPOINT` must be reachable from the browser.
- Sessions are HttpOnly cookies; the UI never stores tokens in browser storage.
- Score editor (`/productions/{id}/editor`, linked from the production page): piano roll with tracks (name, General MIDI program, MIDI channel — drums only on channel 10, pitched never — volume, pan, mute; solo is editor-only and never saved), note add/move/resize/copy/delete, velocity, quantize to the tempo map, tempo events, undo/redo (100 steps). Edits autosave 500 ms after the last change as a new immutable child revision with the loaded `base_version`; the published revision and its packages are never modified. If someone else saved first (409), autosave stops and your edits stay in the tab: download them as JSON or explicitly reload the server's current revision (which discards them) — nothing is overwritten silently. Offline edits are kept and retried. While edits are not yet stored in a revision (pending, saving, conflict, offline, invalid or failed), every in-app navigation — editor and shell links, programmatic redirects and the login redirect after a session expires (401) — is held by a Russian dialog: stay, save and exit (waits until every edit, including those made during an in-flight save, is stored; a failed save never counts as saved), download a local JSON copy and exit (when saving is impossible), or explicitly leave without saving. A save already in flight is never aborted by leaving. Reloading or closing the tab triggers the browser's own prompt. The UI uses a React Router data router (`createBrowserRouter`), which this blocking requires. Below 768 px the piano roll is hidden (edit notes on a tablet or desktop), but lyrics, timing, preview, appearance and metadata stay available. Publication starts from the editor's “Опубликовать…” button (see below).
- Lyrics and timing (same editor page): a proportional timeline (overview of every line over the song, plus a detail track of the selected line with draggable start/end handles for the line and each word — pointer capture, one undo step per drag, clamped so the document stays valid; the handles are sliders: ←/→ 10 ms, Shift 100 ms, Home/End to the limits) and a list of lines with text fields and numeric start/end fields for lines and words (the keyboard alternative to dragging). A value that would overlap a neighbour, leave the song duration or put words outside their line is refused: it stays visible in its field with the reason and is never saved. Split a line before a word (words are allocated by timing; untimed words stay on the first line with a warning; the new line gets a fresh lowercase UUID) and merge a line with the next (texts joined with one space, every word's text/timing/confidence kept). Words have no IDs in schema version 1 and are addressed by position. Lines and words with confidence below 0.5 are marked “низкая уверенность”. Lyrics have their own undo/redo (100 steps; Ctrl+Z/Ctrl+Shift+Z inside the lyrics section). Every autosave sends the complete score, lyrics and visualizer; any of them failing local validation (mirroring the Go/Python contract rules, with `$...` paths) blocks the save and lists the errors, as do server 422 field errors.
- Accompaniment modes: preview and publication explicitly choose **Синтез** (`synth`, format 1, SoundFont required) or **Оригинал без вокала** (`demucs_no_vocals`, format 2, no SoundFont). A fresh browser starts in synth and remembers only its own last choice locally. Separated audio uses the current source's exact drums/bass/other Demucs stems, not the score; score-only and even empty-score revisions keep the same PCM while still exporting MIDI/MusicXML/lyrics/visualizer. **Оригинал с вокалом** is editor-only reference audio and cannot be published. The package player has no mode switch, vocal slider or fallback between modes. Missing/stale source separation returns `separation_unavailable`; retry keeps the same stems, while a new source upload is required for new stems. Demucs may leave residual vocal leakage.
- Preview: choose the accompaniment (and a SoundFont for synth) and a range (at most 30 s, start < end ≤ duration), render it (unsaved edits are saved first; the saved revision is rendered), watch the job progress (only the active preview job is polled, once a second, and polling stops on unmount), then listen. One `<audio>` element plays the selected synth/separated preview or the original-with-vocals reference (`/source-url`, owner/admin only; editor preview only — the package player never uses it). Timing rules: the synthesized preview's `currentTime` 0 is the range start; the original's `currentTime` is range start + relative position; switching, seeking and resuming keep the relative position and play state; original playback stops at the range end. The piano roll playhead and the active lyric line/word are derived only from that element's `currentTime` (read on `requestAnimationFrame` while playing, and on seek/pause/load) — there is no independent clock. Playback pauses when the tab is hidden. Failed/cancelled renders, offline polling, a missing source and expired media URLs (“Обновить ссылку” restores the position) are shown with retry actions.
- Appearance (stored in the revision's visualizer and autosaved): dark/light theme, background/foreground as exact `#RRGGBB`, wave on/off, and a cover — upload a JPEG/PNG (≤ 10 MiB) or pick an uploaded one; without a cover the renderer generates the default. A live preview card shows the colours, title and cover.
- Publication (editor, “Опубликовать…”): a dialog requires an explicit, never preselected confirmation that the preview was listened to and notes, lyrics and timing were reviewed (`reviewed: true`) and a SoundFont choice in synth mode (separated mode has no SoundFont); when no unmuted track with volume above zero has notes, a second “intentional silence” confirmation is required and sent as `allow_empty_score`. Focus moves to the dialog when it opens, Tab/Shift+Tab stay inside it, Escape or “Закрыть” returns focus to the “Опубликовать…” button, and a dialog stacked above it (the leave dialog) keeps its focus. Unsaved edits are saved first (a failed save starts nothing) and the newest stored revision is rendered with `POST /v1/revisions/{id}/render`. `review_required`, `stale_revision`, `empty_score`, `invalid_soundfont` and 401/403/404/5xx are shown in Russian; the editor's edits and the dialog's choices are kept. Progress follows only the production's `render_package` job (also one already running when the dialog opens), polled once a second and stopped when the dialog closes or the job ends; an active render can be cancelled and a failed one retried (`/v1/jobs/{id}/cancel|retry`). On success the dialog links to `/packages/{id}`, taken from the job's `output.published_package_id` or, if absent, from the production's package list; an answer with an already published `package` links at once.
- Packages (`/packages`, shell navigation): the internal library of published packages of the productions the user can see (admins: all) — production title and artist, package version, duration and publication time, newest first. Every listed production is queried whatever its current status (packages are immutable and stay listed while a production is reprocessed or after a failed run); a production removed meanwhile (404) is skipped. This staff library is separate from the participant catalog below.
- Participant catalog (`/catalog`): authenticated participant catalog; no anonymous access. Participants self-register at `/register` (email, 12–128 character password, browser proof-of-work, rate-limited) and see the latest published package of each production: search by title/artist, filters by language and accompaniment mode, sort by newest/title/artist with cursor pagination, favorites and their own history (delete one entry or clear), and a participant player (`/catalog/:productionId`) that always opens the newest package version. Admins manage participants at `/admin/participants`: list, disable/enable (disable revokes sessions; favorites/history are kept) and a temporary password that forces a change at next login. Internet deployment (HTTPS proxy, trusted proxies, rate limits, migrations 8–10): [docs/operations.md](docs/operations.md#internet-deployment).
- Package player (`/packages/{id}`): metadata (title, artist, language, version, duration, SoundFont and renderer versions), a ZIP download (`/v1/packages/{id}/download`) and one `<video controls playsInline>` playing `video/final.mp4` from the short-lived signed storage URL that the authenticated `GET /v1/packages/{id}/file-url/video/final.mp4` returns as JSON (`{url, expires_at}`, `Cache-Control: no-store`; the media element never requests the cookie-protected API path, because some engines — Playwright WebKit on Windows — send media requests without cookies); the URL is re-resolved one minute before it expires — a playing video continues at the same position, a paused one switches when it resumes — so packages longer than the ten-minute URL lifetime play through; a fatal media error on a working source (expired/revoked/403) re-resolves the URL once and resumes only if the viewer still wants playback (a pause or hidden tab during the swap wins) with HTML captions from `/v1/packages/{id}/files/lyrics/words.json` overlaid (React text nodes, never `innerHTML`, never burned in). The active line is found by binary search and the active word within that line's timings; both are derived only from `video.currentTime`, read on `requestAnimationFrame` while playing and on seek/time/pause/load events (the loop stops on pause and unmount; there is no caption clock), so seeking keeps them in sync. Between lines the next line is shown without a highlight. Controls: native play/pause, seek and volume, plus an accessible play/pause button, caption size (four steps), high contrast and fullscreen of the player (video and captions); where the Fullscreen API is unavailable the button is disabled with an explanation. Playback pauses when the tab is hidden. Invalid or unreachable `words.json` and media errors are reported with retry (“Перезагрузить видео” resolves a fresh signed URL and resumes at the same position). The layout works from 360 px phones to desktops, keeps the video's aspect ratio and scales captions with the viewport. Package files redirect to signed storage URLs, so the MinIO CORS origin above also applies to `words.json`.
- Metadata: title, artist and language are saved explicitly with `PATCH /v1/productions/{id}`; unsaved or failed metadata is covered by the leave dialog (“save and exit” saves it too). The language is snapshotted into ASR jobs when they are created: it affects recognition of a newly uploaded source and does not rewrite existing lyrics.

## Warnings

- Real models (Demucs, Whisper, Basic Pitch) are CPU-intensive and slow. Tests marked `slow` run them; the default `make test-worker` skips them.
- The default credentials in `deploy/docker-compose.yml` (`karaoke`, `karaoke-local-only`, the sample worker token) and in `.env.example` are local test values, never production secrets: pass real ones with `--env-file` from outside git.

MinIO host ports default to 9100 (API) and 9101 (console) to avoid clashing with other local MinIO instances. Override with `KARAOKE_MINIO_API_PORT` and `KARAOKE_MINIO_CONSOLE_PORT`; if you change the API port, update `S3_ENDPOINT` and `S3_PUBLIC_ENDPOINT` in `.env`.

Instead of `DATABASE_URL` the API also accepts the raw parts `DB_HOST`, `DB_PORT` (5432), `DB_USER`, `DB_PASSWORD`, `DB_NAME`, `DB_SSLMODE` (disable) and percent-encodes them itself; Compose uses these, so database passwords may contain URL-significant characters (quote them with single quotes in env files).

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

Failure-recovery and publication acceptance tests carry the build tag `integration` (`internal/jobs/recovery_integration_test.go`: lease expiry and 409 for the stale worker, restart after a checkpoint without duplicates, two retryable storage failures then success on attempt 3 with the backoff visible, deterministic invalid media not retried, cancellation keeping revisions; `internal/packages/publication_integration_test.go`: concurrent identical render requests and completions publish exactly one package, a child of the published revision leaves the old package byte-identical, cancelled/expired/stale renders never publish partial packages):

```sh
go test ./... -tags=integration -count=1   # same environment as above
```

`go test -race` needs cgo and a C compiler; it is not part of these results on the Windows development host.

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

`transcribe_score` builds the editable score draft: one initial tempo from `working.wav` (librosa, rounded to 3 decimals, clamped to 20–400 bpm), Basic Pitch run separately on the bass, other and vocals stems (vocals become a muted "Vocal melody (reference)" track that never sounds in exports), and drum onsets as channel-9 kicks (pitch 36, at most 80 ms, shortened at the next distinct onset or audio end). It uploads `score.json` (the canonical source of truth), `score.mid` (PPQ 480) and `score.musicxml` under `productions/{id}/working/transcribe_score/{input_hash}/`. Empty stems give valid empty tracks with warning `notes_empty`. When the job completes, the API reads `score.json` and the lyrics stage's `lyrics.json` (at most 16 MiB each) and makes them the production's current draft revision (revision 1, or a child "Automatic draft from new source" when a new source produces different content; identical content is not duplicated), then sets the production to `needs_editing`.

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

Pipeline model choice is an API setting: `ASR_WHISPER_MODEL` (default `small`) and `DEMUCS_MODEL` (default `htdemucs`) are validated at startup and copied into the `whisper_model`/`demucs_model` job parameters of every new pipeline (stored with each job and taking precedence in the worker; the separation and lyrics job outputs record the `model` used, visible in `GET /v1/jobs`); existing jobs keep theirs. In the container the worker reads the contracts from `KARAOKE_CONTRACTS_DIR` (`/app/contracts`), since an installed package has no repository-relative `contracts/`.

Worker settings (environment): `MAX_DURATION_MS`, `MAX_SOURCE_BYTES`, `DEMUCS_MODEL` (default `htdemucs`), `WHISPER_MODEL` (default `small`; the job parameter `whisper_model` takes precedence), `KARAOKE_WHISPER_CPU_THREADS` (default the CPU count, at most 8), `KARAOKE_FFMPEG_TIMEOUT_S` (900), `KARAOKE_DEMUCS_TIMEOUT_S` (3600), `KARAOKE_WHISPER_TIMEOUT_S` (3600), `KARAOKE_BASIC_PITCH_TIMEOUT_S` (1800, per stem), `KARAOKE_OTHER_PROGRAM` (General MIDI program 0–127 of the "Other" score track, default 0), `KARAOKE_FLUIDSYNTH_TIMEOUT_S` (1800, per render), `KARAOKE_PACKAGE_COMPLETE_TIMEOUT_S` (1800: read/write timeout of the `render_package` completion call only, during which the API verifies, copies and re-hashes the package; every other API call keeps 30 s, and a timeout is reported as a retryable connection failure), `KARAOKE_WORKSPACE_DIR` (per-job temporary workspaces; default the system temp directory). Audio is transcribed in-process; only the first load of a model reaches the network (the Hugging Face hub).

## Real CPU acceptance

Two generated, legal fixtures (`scripts/generate_fixtures.py`: Russian speech + melody WAV, English speech + melody over a colour video MP4; CC0, see `web/e2e/fixtures/README.md`) run through the real stack with tiny Whisper (`KARAOKE_ASR_WHISPER_MODEL=tiny`), Demucs htdemucs and Basic Pitch on CPU:

```sh
python scripts/generate_fixtures.py
docker compose -p karaoke-accept --env-file /secure/accept.env -f deploy/docker-compose.yml up -d --build
KARAOKE_ACCEPT_URL=http://localhost:18180 KARAOKE_ACCEPT_ADMIN_EMAIL=… KARAOKE_ACCEPT_ADMIN_PASSWORD=… KARAOKE_ACCEPT_SOUNDFONT=/path/FluidR3_GM.sf2 \
KARAOKE_ACCEPT_S3_ENDPOINT=http://127.0.0.1:9210 KARAOKE_ACCEPT_S3_ACCESS_KEY=karaoke KARAOKE_ACCEPT_S3_SECRET_KEY=… \
  uv run --locked --directory worker pytest tests/test_real_pipeline.py -m slow -q -s
KARAOKE_RECOVERY_DATABASE_URL=postgres://karaoke:…@127.0.0.1:15534/karaoke KARAOKE_RECOVERY_S3_ENDPOINT=http://127.0.0.1:9210 \
KARAOKE_RECOVERY_S3_SECRET_KEY=… uv run --locked --directory worker pytest tests/test_recovery_real.py -m slow -q -s
cd web && KARAOKE_REAL_URL=http://localhost:18180 KARAOKE_REAL_ADMIN_EMAIL=… KARAOKE_REAL_ADMIN_PASSWORD=… KARAOKE_REAL_SOUNDFONT=/path/FluidR3_GM.sf2 \
  npm run test:e2e:real
```

The API-level suite runs both fixtures in both modes. Synth keeps its note/program/word edits, audible PCM evidence, source exclusion and format-1 assertions (including archived manifest equality, per-entry ZIP hashes/sizes and a corruption control). Separated mode uses no SoundFont, privately fetches the actual three source-bound stems after exact key/shared-hash validation, independently computes the canonical mix and checks preview, exact stereo FLAC, M4A and final audio against it, verifies exact format-2 manifests/ZIPs/media, and publishes an empty-score child whose PCM is unchanged under a new package identity. `tests/test_recovery_real.py` runs the real Python worker against the real API/PostgreSQL/MinIO (API binary built by the test, storage behind a fault-injecting proxy): checkpoint reuse, retryable storage failures, invalid media and separated no-partial-package recovery. The browser suite runs four Chromium flows, four Chromium participant flows (`web/e2e/real-participant.spec.ts`, separate staff and participant contexts with in-memory credentials: real proof-of-work registration, catalog search, latest-package playback with words, favorite/history, a real staff republication from a changed child revision that the same stable `/catalog/{productionId}` URL then plays, 403 on staff package/download/revision/source routes, admin disable/enable and a forced temporary-password change keeping the library) and explicit Firefox/WebKit playback of every fixture/mode package with signed media, mode labels, durations and edited `words.json` captions. Measured historical format-1 timings are in [docs/operations.md](docs/operations.md#real-acceptance). The slow suites run in `.github/workflows/acceptance.yml` (nightly at 02:30 UTC and on manual "Run workflow"); MR-MT3 is an independent experimental score choice and does not skip the v1/v2 browser matrix. CI on every push/PR runs the fast Go/worker/web tests, integration tests against PostgreSQL/MinIO services, fake-API Playwright and `docker compose config`.

## Production covers

`POST /v1/productions/{id}/cover-upload` (`content_type` `image/jpeg` or `image/png`, `size` ≤ 10 MiB) returns a ticket for a five-minute presigned PUT (type and length signed) to the server key `cover-uploads/{production}/{ticket}`. `POST /v1/productions/{id}/cover-complete` (`{key}`) verifies size and type, reads the object conditionally on its ETag and decodes it server-side (format must match the ticket; at most 8000×8000 px and 40 megapixels), streams its SHA-256 on the same ETag, and conditionally copies those bytes to the immutable `productions/{production}/covers/{sha256}.{jpg|png}`, recorded as an `assets` row of kind `cover`; it answers `{cover: {id, mime, size_bytes, sha256, width, height, …}, created}` (201 when a new asset was created; identical bytes reuse the asset; a repeated completion is answered from the consumed ticket). `GET /v1/productions/{id}/covers` lists covers with ten-minute signed preview URLs. Access rules are those of the production (owner editor or admin). Set `visualizer.cover_asset` to the returned id; package rendering accepts only cover assets of the same production. Tickets live in `cover_uploads` (migration `000006`).

Background image search (`IMAGE_SEARCH_ENABLED`, Compose `KARAOKE_IMAGE_SEARCH_ENABLED`, default `false`): the editor's «Найти фон» finds album covers (MusicBrainz/Cover Art Archive, Deezer) and pictures by title (Openverse), and `visualizer.cover_style` (`image` | `overlay`) chooses how the picture is drawn. Title and artist are sent to those services only when the button is pressed; see [docs/operations.md](docs/operations.md#background-image-search).

## SoundFonts, previews and packages

SoundFonts are uploaded by an admin (`POST /v1/soundfonts/upload` with `filename` (`.sf2`), `size` (at most `MAX_SOUNDFONT_BYTES`, default 2 GiB), `name`, `version`, `license_text`; then PUT the bytes to the returned URL; then `POST /v1/soundfonts/complete` with the `key`). The API checks size, content type and the RIFF `sfbk` structure (INFO, sdta and pdta lists tiling the file, read with ETag-conditional ranged GETs), streams the SHA-256, rejects a hash that is already stored (409 `duplicate_soundfont` with `existing_id`) and conditionally copies the bytes to `soundfonts/{uuid}/{sha256}.sf2`; the upload object is deleted. No SoundFont is committed to git: provide a file you may redistribute (for example `FluidR3_GM.sf2` from Debian's `fluid-soundfont-gm`, MIT licence).

Editors (owner) and admins request `POST /v1/revisions/{id}/previews` (`start_ms`, `end_ms`, at most 30 s, `soundfont_id`) and poll `GET /v1/jobs/{job}/preview-url`, and `POST /v1/revisions/{id}/render` (`soundfont_id`, `reviewed: true`, and `allow_empty_score: true` for a score without audible notes) for the current revision. Published packages are listed at `GET /v1/productions/{id}/packages`, read at `GET /v1/packages/{id}` (with the verified manifest), served per file at `GET /v1/packages/{id}/files/{path}` (302 to a ten-minute signed URL; manifest-listed paths only) or as that signed URL in JSON at `GET /v1/packages/{id}/file-url/{path}` (for media elements) and as a streamed ZIP at `GET /v1/packages/{id}/download`. Set `RENDERER_VERSION` (default `karaoke-render-3`) to a new value to force new packages for unchanged revisions.

The worker renders with `fluidsynth -ni -F out.wav -r 44100 soundfont.sf2 score.mid` (no shell, bounded, cancellable) and FFmpeg; a package is `manifest.json` plus `cover.jpg`, `audio/accompaniment.flac`, `audio/accompaniment.m4a` (AAC 192k), `video/final.mp4` (H.264/AAC, faststart), `score/score.mid`, `score/score.musicxml`, `lyrics/cues.vtt`, `lyrics/words.json` and `visualizer.json`. The worker uploads them to the staging prefix `productions/{production}/working/render_package/{job_id}/` (the only prefix it can sign); on completion the API verifies every staged object, copies it server-side (`CopySourceIfMatch` on the verified ETag) to the immutable `packages/{production}/{package_id}/` and re-verifies the final bytes; all of this object-storage I/O runs with no database transaction open, and only then a short transaction re-checks the lease, job and live source and writes the package rows. No presigned PUT ever covers `packages/`, so a leaked worker URL can change staging bytes but never a published package. Neither format maps the source's own audio stream directly into published media: v1 uses FluidSynth, while v2 uses only the source-bound Demucs drums, bass and other stems (never the full source or vocals). Video sources keep only the picture stream FFprobe selected (the first video stream that is not attached cover art, mapped by its absolute index `-map 0:N`), audio sources get a 1280x720 30 fps theme visualizer.

### Real render test

`worker/tests/test_render_real.py` (marked `slow`) renders three synth cases (audio package, video package with source-tone exclusion, preview) and three separated cases (audio/video packages against an independent exact-stem control mix, preview) with real FFmpeg; synth also uses real FluidSynth. The separated audio package has an empty score and still exports all score/lyrics/visualizer files. It validates the relevant manifest schema, every size and SHA-256, H.264/AAC streams and durations. Separated FLAC must equal the control's native 44.1 kHz stereo PCM exactly; M4A, final MP4 and preview AAC are compared per channel. A separate real-mutation test rejects wrong rate, mono, swapped channels, truncation and wrong M4A content. Synth needs `fluidsynth`, `ffmpeg`, `ffprobe` and `KARAOKE_TEST_SOUNDFONT`; separated cases need only FFmpeg. Run the whole file in a throwaway Debian container (nothing is installed on the host and no SoundFont enters git; the SoundFont comes from the Debian package inside the container):

```sh
docker run --rm -v "$PWD:/src:ro" python:3.11-slim-bookworm sh -c '
  set -eu
  apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --no-install-recommends fluidsynth fluid-soundfont-gm ffmpeg
  pip install -q uv==0.8.22; mkdir /work
  tar -C /src --exclude=worker/.venv --exclude=__pycache__ -cf - worker contracts | tar -C /work -xf -
  cd /work/worker && uv sync -q --locked --extra dev
  KARAOKE_TEST_SOUNDFONT=/usr/share/sounds/sf2/FluidR3_GM.sf2 .venv/bin/python -m pytest tests/test_render_real.py -m slow -q -s'
```

Verified with Debian bookworm `fluidsynth 2.3.1-2`, `ffmpeg 7:5.1.9-0+deb12u1` and `fluid-soundfont-gm 3.1-5.3` (`FluidR3_GM.sf2`, 148,398,306 bytes, SHA-256 `74594e8f…1cb0`, MIT per `/usr/share/doc/fluid-soundfont-gm/copyright`): 7 passed in 46.53 s, covering all six render scenarios (three synth and three separated) plus the real-mutation controls. The synth video's 5 kHz source tone measures -25.0 dB in the source and -104.5 dB in `final.mp4`; separated FLAC matches the independent control's 220,500 stereo frames exactly, while M4A/final AAC retain per-channel correlation above 0.999. The preview is 2.500 s AAC at about 195 kbit/s. The apt step takes several minutes on a cold cache.

## Object storage

The API ensures `S3_BUCKET` exists at startup and exits with an error if storage is unreachable. `S3_ENDPOINT` is used for API/worker traffic and signing worker URLs; `S3_PUBLIC_ENDPOINT` signs browser URLs (source upload and preview). Source uploads go straight from the browser to S3 with a five-minute presigned PUT whose `Content-Type` and `Content-Length` are signed, to the server-generated upload key `sources/{production_id}/uploads/{ticket_id}`. The API then verifies size and type, streams the object to compute its SHA-256 (conditional on its ETag), and server-side copies those exact bytes (`CopySourceIfMatch`) to the immutable key `sources/{production_id}/{sha256}` before enqueuing ingest. No presigned URL ever covers the immutable key.
