# Operations

Single-venue, CPU-only deployment: PostgreSQL, MinIO, the Go API (which also
serves the web UI) and exactly one media worker, all from
`deploy/docker-compose.yml`. Everything below was exercised on the
acceptance stack described in [Real acceptance](#real-acceptance).

## Deploy

```sh
# secrets live outside git, e.g. /secure/karaoke.env (chmod 600):
#   KARAOKE_DB_PASSWORD='…'  KARAOKE_S3_SECRET_KEY='…'  KARAOKE_WORKER_TOKEN='…' (>= 32 chars)
#   (single quotes: Compose then takes $ and other characters literally)
#   KARAOKE_S3_PUBLIC_ENDPOINT=http://<venue-host>:9100   KARAOKE_CORS_ORIGINS=http://<venue-host>:8080
#   KARAOKE_ADMIN_EMAIL=… KARAOKE_ADMIN_PASSWORD=…   (first start only, see below)
docker compose -f deploy/docker-compose.yml --env-file /secure/karaoke.env up -d --build
docker compose -f deploy/docker-compose.yml --env-file /secure/karaoke.env ps   # all healthy, minio-init exited 0
```

An Internet-facing stack adds `-f deploy/docker-compose.internet.yml` to
every command and needs the env of [Internet deployment](#internet-deployment).

To deploy from a developer machine (Windows included) to a server over SSH,
with pre-flight checks, a database dump before every switch and automatic
rollback, use the scripts in `deploy/` instead: see
[deploy/README.md](../deploy/README.md) (`deploy.cmd` / `deploy.sh`).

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

Database credentials: Compose hands the API the raw `DB_HOST`, `DB_PORT`,
`DB_USER`, `DB_PASSWORD` and `DB_NAME` (from `KARAOKE_DB_USER`,
`KARAOKE_DB_PASSWORD`, `KARAOKE_DB_NAME`); the API builds the connection URL
with Go's `net/url`, so passwords may contain `@ : / # ? % & =` and the like.
An explicit `DATABASE_URL` still takes precedence (existing deployments keep
working; it must then be percent-encoded by whoever writes it). Errors never
print the password.

Package media: the player gets each video URL from the authenticated
`GET /v1/packages/{id}/file-url/video/final.mp4` (a ten-minute signed URL)
and re-resolves it one minute before it expires. A playing video switches to
the new URL at the same position and keeps playing; a paused video keeps its
source and position and switches when playback resumes. A fatal media error
on a source that had loaded (an expired, revoked or refused 403 URL, or a
broken connection) re-resolves the URL once automatically; a second error
before the new source loads is shown with "Перезагрузить видео". Resuming
follows the viewer's intent, not the element's paused flag (which engines set
on fatal errors and source swaps): a pause from the player button or the
native controls, or hiding the tab, while a new source is loading cancels the
automatic resume. Packages longer than ten minutes therefore play through
without user action.

Optional package files: besides the nine required files a package may carry
`audio/original.m4a` (the source's own audio, AAC 192k, exact production
duration; present when the source has an audio stream, for packages rendered
since 2026-12-19; if that stream fails to decode or encode, the worker logs
`no original track` and publishes the package without it) and `visualizer/waves.json` (visualizer packages with
`show_wave`: the wave data the player draws over the video). Package renders
therefore always download the source. Packages rendered earlier have only the
nine files, keep their burned-in wave and show neither control; to give an old
song the wave modes and the original track, re-render and republish it. The
original track is published: every participant who can open the song can
download it through a signed URL (the participant descriptor's `original` and
`waves` fields, omitted when absent; staff `file-url` works for any listed
file), signed like the video. Before 2026-12-19 source audio was never
published.
The editor's cover preview uses the same ten-minute signed URLs: it re-lists
the covers one minute before the selected cover's URL expires, and after an
image load error re-lists once (a second error shows a message instead of
retrying again); the cover selection itself is never changed by a refresh.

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
| `debian:bookworm-slim` (nightly SoundFont fetch only) | `sha256:e67eeead736ff7bbe258ef088bff683635c561b1fcfefad0806c1df4ab49ce0e` |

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
the first login. Staff accounts are created by an admin; only participants
register themselves (see [Participant operations](#participant-operations)).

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

## Generated covers

A package whose revision has no uploaded cover gets a cover drawn by the worker
(`worker/karaoke_worker/cover.py`, Pillow): a gradient from the theme
background, a ring of rays following the loudness of the accompaniment, and the
title and artist in DejaVu Sans. Nothing is sent to external services.

- The fonts come from the Debian package `fonts-dejavu-core` in the worker
  image. `COVER_FONT_DIR` (default `/usr/share/fonts/truetype/dejavu`) points
  elsewhere; the directory must hold `DejaVuSans.ttf` and
  `DejaVuSans-Bold.ttf`.
- A missing font fails the render with `encode_failed` «Cover font not found:
  …», an unreadable one with «Cover font cannot be loaded: …»; there is no
  fallback font (the worker loads exactly that file, never a same-named font
  from system folders).
- DejaVu Sans covers Latin and Cyrillic. Characters it lacks (CJK, emoji) are
  drawn as empty boxes on the generated cover; upload a cover for such titles.
- The API's `RENDERER_VERSION` default is `karaoke-render-4` (generated and
  overlay covers, frame background, original track and browser-drawn wave).
  Rendering an unchanged revision again builds a new package; published
  packages keep their covers.
- `cover_style` of the visualizer document (`image`, the default, or `overlay`)
  decides how a chosen cover is drawn. `image` letterboxes the picture onto the
  theme background, as before. `overlay` (only with a `cover_asset`; ignored
  without one) fills the 720x720 `cover.jpg` with the picture (centre crop),
  darkens it with a theme-colour scrim, and draws the same wave and
  title/artist block as the generated cover on top, over a soft theme-colour
  shadow that keeps them legible on bright pictures. For an audio source the
  video frame background is the same picture, blurred and tinted; it is a
  working file of the render job and is not part of the package. Source
  videos keep their own picture.
- The worker decodes a cover for `overlay` only as JPEG or PNG, with a 40 MP
  pixel limit; transparency is flattened onto the theme background. An
  unreadable image fails the render with `encode_failed`.
- A found Openverse picture carries a credit line («author · CC BY 2.0») drawn
  at the bottom-right of `cover.jpg` and of the video frame. When it is too
  long only the author part is shortened; the licence is always kept. Album
  covers and uploads have no credit line.

## Background image search

An editor can look for a picture that fits the song and use it as the cover
and, for audio sources, as the video background. It is off by default.

**Setting.** `IMAGE_SEARCH_ENABLED` (API; `true` or `false`, default `false`;
Compose variable `KARAOKE_IMAGE_SEARCH_ENABLED`). Disabled: `GET
/v1/image-search/status` answers `{"enabled": false}`, search and pick answer
`404 image_search_disabled`, and the editor hides the «Найти фон» button.
Restart the API after changing it.

**Privacy.** Nothing is looked up automatically. Only when an editor presses
«Найти фон» does the API server send the production's title and artist to
MusicBrainz (and Cover Art Archive) and Deezer, and the title alone to
Openverse, with the generic `User-Agent: karaoke-editor/1.0 ( local-install )` (the form MusicBrainz requires; no contact data). Audio,
lyrics and user data never leave. The browser never contacts these hosts: the
API fetches the thumbnails and inlines them as `data:` URLs in the response,
and downloads the chosen full image itself.

**Endpoints** (editor of the production, or admin; otherwise 401
`unauthenticated` without a session, 403 `forbidden` for non-staff, and 404
`not_found` for an editor without access to the production):

- `GET /v1/image-search/status` returns `{"enabled": bool}`.
- `POST /v1/productions/{id}/background-search` (body `{}`) returns
  `{"album": [...], "by_title": [...]}`, up to four candidates per group
  (`token`, `source`, `thumbnail`, `width`, `height`, `title`, `credit`,
  `license`, `landing_url`). Sources run one after another within a 20 s
  budget: MusicBrainz with Cover Art Archive, Deezer (album covers), then
  Openverse (by title). A failing source is skipped; when all fail the answer
  is `502 image_search_unavailable`.
- `POST /v1/productions/{id}/background-pick` (`{"token": "..."}`) downloads
  the full image, checks it like an uploaded cover (JPEG/PNG, same size
  limits), stores it as a cover asset of the production and records its source
  (`GET /v1/productions/{id}/covers` then shows a `source` object). The editor
  sets `cover_asset` and `cover_style: "overlay"`. 201 for a new asset, 200
  when the same bytes were already stored; the Openverse attribution is kept
  when the same bytes are picked again from another source.

Error codes: `image_search_disabled` 404, `not_found` 404, `rate_limited` 429
(with `Retry-After`), `image_search_unavailable` 502, `invalid_token` 400, `invalid_request` 400 (malformed pick body),
`invalid_image` 422, `image_too_large` 422, `image_download_failed` 502.
Tokens last 30 minutes and are signed with a key generated at API start, so a
token is lost when the API restarts; the editor then searches again.

**Fetcher security.** Every outgoing request of this feature (search APIs,
thumbnails, full images) goes through one fetcher: `https` on port 443 only, no
credentials in the URL, no proxy from the environment, no cookies. The dialled
address must be a public unicast address (loopback, private, link-local,
multicast, CGNAT and IPv4-mapped forms of these are refused, and NAT64
addresses are refused too), which also defeats DNS rebinding. At most 5
redirects, each checked again. Response bodies are bounded; oversize is an
error, never truncated data.

Openverse thumbnails are requested with `?compressed=true` and accepted only
as JPEG/PNG/WebP up to 256 KiB. A thumbnail that takes more than 4 s is
skipped, and a source stops fetching thumbnails after its first timeout, so a
slow host cannot use up the 20 s budget. The overlay cover style and the frame
background are described in [Generated covers](#generated-covers).

Licences and terms of the services: see
[docs/model-licenses.md](model-licenses.md#background-pictures-and-covers).

## Accompaniment modes

Preview and publication each offer **Синтез** (`synth`) and **Оригинал без
вокала** (`demucs_no_vocals`). The initial choice in a fresh browser is synth;
the last explicit accompaniment choice is kept only in that browser's local
storage. It is not a server setting and is never shared with another user or
device. The preview and publication dialogs have their own visible selection;
always confirm the intended mode before rendering.

* Synth requires the selected immutable SoundFont and renders the edited score.
  It publishes format 1. Note and General MIDI program edits change its audio.
* Separated mode requires no SoundFont and does not use the score to make
  audio. It mixes only the persisted, source-bound drums/bass/other Demucs
  stems with `demucs-no-vocals-f32sum-alimiter-1db-v1` and publishes format 2.
  Score-only edits, including an empty score, leave the separated PCM unchanged
  but still produce score MIDI/MusicXML, lyrics and visualizer exports.
* **Оригинал с вокалом** is an editor-only reference for comparison. It is not
  an accompaniment mode and cannot be published. There is no package-player
  mode switch, vocal-volume slider, runtime stem mixing or fallback from a
  failed separated render to synth/original audio.
* Demucs separation can leave audible residual vocals in the non-vocal stems.
  This is expected model behavior, not a reason to substitute another audio
  path. Working stems are private and are never exposed as public package or
  browser endpoints.

A separated request whose revision has no valid separation for its current
source fails with `409 separation_unavailable`; it does not silently use stale
stems. Retry the failed job to reuse the same source-bound stems and exact
configuration. To obtain new stems, upload the source again to start a new
pipeline and create a new request/revision; changing only the score does not
rerun Demucs. Cancellation, expiry and failed verification publish no package.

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
| Stage time limits (worker) | FFmpeg 900 s, Demucs 3600 s, Whisper 3600 s, Basic Pitch 1800 s per stem, MR-MT3 7200 s, Beat This! 1800 s, FluidSynth 1800 s | `KARAOKE_*_TIMEOUT_S` worker variables; MR-MT3 uses `KARAOKE_MR_MT3_TIMEOUT_S`, Beat This! `KARAOKE_BEAT_THIS_TIMEOUT_S` |
| Whisper CPU threads | 4 in Compose | `KARAOKE_WHISPER_CPU_THREADS` |
| Pipeline models | Whisper `small`, Demucs `htdemucs`; score transcriber `basic_pitch` (default), `mr_mt3` (experimental), `stem_ensemble` (per-stem Basic Pitch on six Demucs stems, Beat This! beat grid and the in-house drum classifier; requires `KARAOKE_DEMUCS_MODEL=htdemucs_6s`, the API refuses to start otherwise) | `KARAOKE_ASR_WHISPER_MODEL`, `KARAOKE_DEMUCS_MODEL`, `KARAOKE_SCORE_TRANSCRIBER` (API: copied into each new pipeline's job parameters; the job outputs record the model used) |
| Reprocess model choices | Just the defaults above | `KARAOKE_PIPELINE_WHISPER_MODELS`, `KARAOKE_PIPELINE_DEMUCS_MODELS`, `KARAOKE_PIPELINE_SCORE_TRANSCRIBERS` (API; comma-separated lists an editor may pick from when reprocessing a song; blank keeps only the default, each list always contains its default; `stem_ensemble` in the transcriber list requires `htdemucs_6s` in the Demucs list). List only models the worker image can run |
| Beat This! checkpoint | `final0.ckpt`, pinned by SHA-256, downloaded once (300 s limit) from the official CPJKU URL into `/models/beat-this` (the `model-cache` volume) on the first `stem_ensemble` job | `KARAOKE_BEAT_THIS_CACHE_DIR` (worker, `/models/beat-this` in the image), `KARAOKE_BEAT_THIS_DOWNLOAD_TIMEOUT_S`; to run offline, place the verified file at `<cache>/<sha256>/final0.ckpt` (see docs/model-licenses.md) |
| Background image search | Off | `KARAOKE_IMAGE_SEARCH_ENABLED` (API). See [Background image search](#background-image-search) |
| Image search rate | 1 search per user per 5 s; at most 2 concurrent picks (429 `rate_limited`, `Retry-After: 2`) | fixed |
| Image search budget | 20 s per search; 4 s per thumbnail; thumbnail ≤ 256 KiB (JPEG/PNG/WebP); full image ≤ 10 MiB; JSON ≤ 2 MiB; MusicBrainz requests spaced ≥ 1.1 s, a busy (503) MusicBrainz retried up to 6 times | fixed |
| Image search tokens | Valid 30 min; lost on API restart | fixed |
| Reference lyrics search | Off; LRCLIB at `https://lrclib.net` | `KARAOKE_LYRICS_SEARCH_ENABLED`, `KARAOKE_LYRICS_SEARCH_URL` (API). When on, the editor's «Найти в LRCLIB» button makes the API send the production title and artist, and nothing else, to that URL (8 s timeout, 2 MB response cap, one search per user per 2 s). Without the button nothing is sent; pasting lyrics by hand always works |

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
`internal/packages/publication_integration_test.go`, and with the real
Python worker, MinIO and FFprobe in `worker/tests/test_recovery_real.py`). A pipeline that was
cancelled restarts by uploading the source again.

## Reprocessing a song

Staff can rerun the whole pipeline from the live source with chosen models
(**Повторная обработка** on the production page, `POST
/v1/productions/{id}/reprocess`; the choices come from `GET
/v1/pipeline/options` and the `KARAOKE_PIPELINE_*` lists). The result becomes
a new draft revision; older revisions stay. With **Сохранить текущий текст**
the draft keeps the current revision's lyrics (only when that revision was
made from the same source), and what recognition heard is offered in the
editor's reference panel as «Распознано при повторной обработке».

- A reprocess with exactly the same models as the last run reuses every stage
  and attaches no new revision.
- A production that is already being processed answers `409 job_active`;
  previews never block.
- A reprocess that fails or is cancelled on a production that already has a
  revision leaves it editable (`needs_editing`, or `published` stays
  `published`); the job keeps the error. **Повторить** is not offered for it:
  start a new reprocess instead.
- A reprocess that finishes on a published production leaves a new draft and
  moves the production to `needs_editing`; the published package is unchanged
  until the next publication.

Known limitations (follow-ups):

- Separated-accompaniment renders take the newest succeeded separation of the
  source, whatever its Demucs model (`separationQuery` in
  `internal/packages/separation.go`). After a reprocess with another model, a
  new render of an older revision uses the newer stems. Published packages are
  immutable and unaffected.
- Package `model_versions` likewise come from the newest succeeded
  `transcribe_score` of the source (`internal/packages/repository.go`), not
  from the run that produced the rendered revision.
- A reprocess of a production without any revision gets the initial-draft
  summary rather than the reprocess summary.

## Backup and restore

Back up PostgreSQL and the bucket together (packages reference objects by
key and hash):

```sh
C="docker compose -f deploy/docker-compose.yml --env-file /secure/karaoke.env"
# role and database names come from the container's own POSTGRES_USER/POSTGRES_DB
# (KARAOKE_DB_USER/KARAOKE_DB_NAME), expanded inside the container
$C exec -T postgres sh -c 'pg_dump -U "$POSTGRES_USER" -Fc "$POSTGRES_DB"' > karaoke-$(date +%F).dump
$C run --rm --no-deps --entrypoint sh -v "$PWD/backup:/backup" minio-init -c \
  'mc alias set local http://minio:9000 "$S3_ACCESS_KEY" "$S3_SECRET_KEY" >/dev/null &&
   mc mirror --overwrite "local/$S3_BUCKET" /backup/bucket'
```

Restore into an empty stack: start `postgres` and `minio` only, mirror the
bucket back (`mc mirror /backup/bucket "local/$S3_BUCKET"` in the same
`minio-init` container as above), then

```sh
$C exec -T postgres sh -c 'pg_restore -U "$POSTGRES_USER" -d "$POSTGRES_DB" --clean --if-exists' < karaoke-2026-11-26.dump
```

and start `api` and `worker`. The `model-cache` volume needs no backup (it
is re-downloaded). Do not restore a database without its objects. What is
checked when: every package object was fully verified (size, content type,
SHA-256) once, at publication, before its rows were written; individual file
requests (`/files/...`, `/file-url/...`) only sign a URL for a
manifest-listed path, so MinIO serves the object or answers 404/403 itself;
the ZIP download (`/download`) re-hashes each entry while streaming and
aborts the archive on a size or SHA-256 mismatch.

## Model cache

`/models` in the worker (`model-cache` volume): `HF_HOME=/models/hf`
(faster-whisper and Demucs 4.1 weights from the Hugging Face hub; tiny
Whisper 2.6 MB of metadata + ~75 MB blobs, htdemucs ~80 MB, small Whisper
~460 MB), `NUMBA_CACHE_DIR=/models/numba` (librosa's compiled functions; the
installed package directory is read-only for the worker user),
`TORCH_HOME=/models/torch`. The first job of each model downloads it (needs
internet once). The experimental MR-MT3 checkpoint is content-addressed at
`/models/mr-mt3/<sha256>/mt3.pth`; the pinned SHA-256 is recorded in
[Model licenses](model-licenses.md). To prefetch:

```sh
$C run --rm worker python -c "from faster_whisper import WhisperModel; WhisperModel('small', device='cpu', compute_type='int8')"
$C run --rm worker python -c "from demucs.pretrained import get_model; get_model('htdemucs')"
$C run --rm --no-deps worker python -c \
  "from pathlib import Path; from karaoke_worker.adapters.mr_mt3 import ensure_checkpoint; print(ensure_checkpoint(Path('/models/mr-mt3')))"
```

The official MR-MT3 prefetch command above requires network access on its first
download. A download failure is retryable `model_download_failed`. A SHA-256
mismatch is deterministic `model_integrity`: the adapter deletes the corrupt
cache entry, and only a later retry may download it again. MR-MT3 has no
automatic Basic Pitch fallback; any model error fails that pipeline.

Afterwards the stack runs offline (`HF_HUB_OFFLINE=1` may be added to the
worker environment). Deleting the volume only costs a re-download.

The selected score transcriber is immutable for a pipeline, including retries.
To use another model, upload the source again to create a new pipeline. To
roll back experimental rollout for new pipelines, recreate the API and worker
with `KARAOKE_SCORE_TRANSCRIBER=basic_pitch`; existing jobs keep their recorded
model and checkpoint identity.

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
detached and its object deleted. It is refused (`409 has_packages`) while
published packages depend on the production. Working assets (stems, drafts)
stay under `productions/{id}/working/` until the production is removed.

Every storage deletion (a detached source, and the consumed upload targets
of sources, covers and SoundFonts) is first recorded in `deletion_tasks`. A
failed delete keeps the task with `attempts` and `last_error`, and the API's
**deletion janitor** retries all tasks in the background: once at start and
then every `DELETION_JANITOR_INTERVAL` (Compose `KARAOKE_DELETION_JANITOR_INTERVAL`,
default `5m`, 1 s to 24 h), at most 100 tasks per sweep (least attempted and
oldest first), 30 s per object. Each task is processed under its row lock
(a task a request is processing is skipped until the next sweep) and
re-checked first: a key that is live again (a live source, any asset
including covers and package files, any stored SoundFont) only drops the
task. Only keys under `sources/`, `cover-uploads/` and `soundfonts/uploads/`
are ever deleted; any other task (e.g. a `packages/…` object) is never
executed and keeps `last_error = refused: …` for an operator. Outstanding
work: `SELECT storage_key, attempts, last_error FROM deletion_tasks;`
(`internal/productions/janitor_test.go` covers fail-then-later-success
without a request, live-source and package-object protection, and lock
skipping).

## Unpublishing and deleting productions

Only an admin can take a production out of the participant catalog or delete
it (production page → «Публикация»).

- `POST /v1/productions/{id}/unpublish` sets `productions.unpublished_at`. The
  production disappears from the catalog, the player, favorites and history
  (catalog traversals started earlier re-check it on every page); revisions,
  packages and files are kept. It is refused (`409 not_published`) without a
  package and is a no-op when repeated. A new render of an unpublished
  production builds the package but keeps it hidden.
- `POST /v1/productions/{id}/republish` clears `unpublished_at`: the latest
  package is in the catalog again.
- `DELETE /v1/productions/{id}` (204) deletes a production that is not in the
  catalog (never published, or unpublished); one in the catalog is refused
  with `409 published`. One transaction removes its packages, jobs (a worker
  holding a lease loses it), assets, revisions, source, upload tickets,
  favorites and history, and records a row in `production_purges`. Package
  rows stay immutable otherwise: the `reject_published_package_change`
  trigger lets only this transaction delete them, through the local setting
  `karaoke.deleting_production` (migration 12).

A purge deletes every object under `productions/{id}/`, `packages/{id}/`,
`sources/{id}/` and `cover-uploads/{id}/`, including worker files without an
asset row: once right after the delete and then on every deletion-janitor
sweep. The row is kept for 30 minutes (longer than any presigned upload URL)
and removed by the first sweep after that which finds nothing left, so an
object a worker was still uploading is removed too. While the row exists the
id cannot be reused (`409 production_id_in_use`). A failed pass keeps
`attempts` and `last_error`. Outstanding work:
`SELECT production_id, attempts, last_error, created_at FROM production_purges;`

## Proxies, cookies and retries

Behind a TLS-terminating reverse proxy set `KARAOKE_SECURE_COOKIES=true`
(`SECURE_COOKIES`): the session and CSRF cookies are then always `Secure`.
The API never trusts `X-Forwarded-Proto`; without the setting a cookie is
`Secure` only on a direct TLS connection. Creating a production carries a
client-generated id, so a create whose response was lost is retried with the
same id and returns the same production instead of a duplicate (another
owner or other details under that id answer `409 production_id_in_use`).
Concurrent completions of the same cover bytes share one asset.

## Internet deployment

The participant catalog is reachable from the Internet, so the stack runs
behind an HTTPS reverse proxy (Caddy) on the same Linux host, and every
production command uses the base file **plus**
`deploy/docker-compose.internet.yml`:

```sh
C="docker compose -f deploy/docker-compose.yml -f deploy/docker-compose.internet.yml --env-file /secure/karaoke.env"
$C up -d --build
```

The override changes only the Compose default network (a pinned subnet and
gateway), but Compose compares that network with the one that exists: a
command run with this `$C` against a stack whose `karaoke_default` network
was created without the override fails or recreates the network, stopping
the running services. So use exactly one set of files per stack: a stack
started without the override keeps the base-file `C` from
[Backup and restore](#backup-and-restore) until it is switched (step 0 of
[Participant upgrade](#participant-upgrade-migrations-810)); from then on
every command, the backup and restore commands included, uses this `$C`.
Fresh installs start with this `$C` and never need the switch.

`deploy/Caddyfile.example` is a complete Caddy configuration. Replace both
`karaoke.example.com` and `s3.karaoke.example.com` with DNS names the venue
controls. Use a dedicated subdomain, not an apex domain shared with other
services: the HSTS header carries `includeSubDomains`, so every name below
the one you choose must serve HTTPS for a year. Caddy obtains the
certificates, terminates TLS, redirects HTTP to HTTPS and adds HSTS. It
answers 404 for `/internal/*` (the worker reaches the API directly as
`http://api:8080` on the Compose network, never through Caddy) and for
all of MinIO's own `/minio/*` API (admin, metrics, health; signed browser
URLs are path-style `/<bucket>/<key>`, and the healthchecks call MinIO's port
directly). The API (`127.0.0.1:8080`)
and the MinIO S3 API (`127.0.0.1:9100`) stay on loopback; PostgreSQL
(loopback `15433`) and the MinIO console (loopback `9101`) are never published
or proxied. Only host ports 80 and 443 are open to the Internet.

Firewall: Docker publishes ports with its own NAT/forwarding rules, which
bypass ufw/firewalld `INPUT` rules, so a firewall does **not** protect a
port published on `0.0.0.0`. The loopback binds below are the protection.
After every `up`, check that 8080, 9100, 9101 and 15433 listen on
`127.0.0.1` only:

```sh
$C ps --format '{{.Service}}\t{{.Ports}}'        # every mapping starts with 127.0.0.1:
ss -ltnp | grep -E ':(8080|9100|9101|15433)\b'   # 127.0.0.1:<port> only, never 0.0.0.0 or [::]
```

The production env file (outside git, next to the secrets from
[Deploy](#deploy)) must contain:

<!-- production-env -->
```sh
KARAOKE_API_BIND=127.0.0.1
KARAOKE_MINIO_BIND=127.0.0.1
KARAOKE_S3_PUBLIC_ENDPOINT=https://s3.karaoke.example.com
KARAOKE_CORS_ORIGINS=https://karaoke.example.com
KARAOKE_SECURE_COOKIES=true
KARAOKE_NETWORK_SUBNET=172.30.0.0/24
KARAOKE_NETWORK_GATEWAY=172.30.0.1
KARAOKE_TRUSTED_PROXIES=172.30.0.1/32
```

`TestParticipantDeploymentEnvironment` (`internal/config`) checks that this
block, the Compose `api` environment and published ports, the override's
network, the Caddyfile's site names and upstreams, and `.env.example` agree,
and that the block loads through the Compose `api` environment with exactly
the gateway as trusted proxy. Browsers load signed media and upload URLs from
the HTTPS S3 name; SigV4 signatures cover the `Host` header, which Caddy
passes through unchanged. Recreate `minio` after changing
`KARAOKE_CORS_ORIGINS`.

Why the gateway: Caddy connects to the published `127.0.0.1:8080`, but Docker
delivers that connection to the API container from the Compose network's
bridge gateway (through docker-proxy, or through NAT when the userland proxy
is disabled), never from `127.0.0.1`. The override pins that gateway
(`KARAOKE_NETWORK_GATEWAY`, default `172.30.0.1` in `172.30.0.0/24`), and
`KARAOKE_TRUSTED_PROXIES` must be exactly `<gateway>/32`. With a loopback
value the API would ignore `X-Forwarded-For` and see every Internet client as
the gateway: one shared key for the challenge, registration and login limits,
so a single script could block registration for everyone. Pick a subnet that
no other Docker network, VPN or LAN on the host uses, and change both
variables and `KARAOKE_TRUSTED_PROXIES` together.

Trusting the gateway is safe **only** with `KARAOKE_API_BIND=127.0.0.1`:
then only processes on the host itself (Caddy) reach the API through the
gateway, while other containers on the Compose network connect from their
own addresses, which are not trusted. With the API published on `0.0.0.0`,
any LAN or Internet client would also arrive from the gateway and could forge
`X-Forwarded-For`. Caddy itself trusts no upstream proxy by default, so it
replaces a client-supplied `X-Forwarded-For` with the real client address.
Docker Desktop (macOS/Windows) routes published ports through its VM and the
peer address differs; it is not a production target, and these values are for
Docker Engine on Linux.

An existing stack whose network was created without the override keeps its
old subnet (Compose then reports a network configuration mismatch). Switch it
deliberately and on its own, before anything else touches it: step 0 of
[Participant upgrade](#participant-upgrade-migrations-810).

Proxy trust in the API: the client address is the socket peer. Only when the
peer is inside `TRUSTED_PROXIES` (Compose `KARAOKE_TRUSTED_PROXIES`) does the
API walk `X-Forwarded-For` from the right, skipping trusted hops; a malformed
header falls back to the socket address, and the header from any other peer
is ignored. The list is comma-separated IP addresses or CIDR prefixes
(`10.0.0.1` means `10.0.0.1/32`; `2001:db8::/32`); empty (the default) trusts
nobody. `Forwarded` and `X-Forwarded-Proto` are never read: cookie security
comes from `SECURE_COOKIES=true` only.

Rate-limit grouping: every per-IP limit (login, challenge, registration,
password change) keys on the resolved client after this proxy walk, with
IPv4-mapped IPv6 addresses unmapped and IPv6 clients grouped by their
**/64** prefix. One host or home network usually holds a whole /64, so a
per-address key would let it rotate source addresses past each limit;
consequently all devices in one IPv6 /64 share one budget, just as devices
behind one IPv4 NAT address do.

Checking client attribution: the API does not log or return client
addresses, so check it through the per-IP login limit. Use a made-up address
that has no account, from two devices on **different** external networks
(e.g. a laptop on another ISP and a phone on mobile data), within one minute:

```sh
for i in 1 2 3 4 5 6; do
  curl -s -o /dev/null -w '%{http_code}\n' -H 'Content-Type: application/json' \
    -d '{"email":"probe@example.invalid","password":"not-a-real-password"}' \
    https://karaoke.example.com/v1/auth/login
done   # device A: five 401, then 429 (RATE_LIMIT_LOGIN 5/1m, key client IP + email)
curl -s -o /dev/null -w '%{http_code}\n' -H 'Content-Type: application/json' \
  -d '{"email":"probe@example.invalid","password":"not-a-real-password"}' \
  https://karaoke.example.com/v1/auth/login   # device B: 401
```

Device B must get `401`. A `429` means both devices share one key: the API
attributes requests to the gateway, so `KARAOKE_TRUSTED_PROXIES` does not
match the network's gateway (`docker network inspect karaoke_default`).

### Registration proof-of-work and rate limits

`REGISTRATION_POW_DIFFICULTY` (default `20` leading zero bits, allowed
18–24) sets the work for a registration challenge; challenges live 5 minutes
and are single-use. Rate policies are `<count>/<Go duration>`, both positive
(e.g. `5/1m`, `20/1h`, `5/24h`); over the limit the API answers
`429 rate_limited` with `Retry-After`. A successful login clears its client
IP + email key but **not** the per-IP key: the success refunds only its own
attempt, and every failed attempt from that address (any email) keeps
counting until its window passes, so one valid account cannot be used to
reset a password-spraying run. Registration works the same way: a success
clears its client IP + email key and refunds only its own attempt on the
per-IP key, so earlier failed registrations from that address keep counting.
Successful password-change and admin requests clear their keys, so those
limits count failures. Every issued challenge counts until its window
expires.

| Variable (Compose: `KARAOKE_` prefix) | Default | Key |
|---|---|---|
| `RATE_LIMIT_LOGIN` | `5/1m` | client IP + normalized email |
| `RATE_LIMIT_LOGIN_IP` | `30/1m` | client IP |
| `RATE_LIMIT_CHALLENGE` | `30/1h` | client IP (every issued challenge) |
| `RATE_LIMIT_REGISTRATION_IP` | `20/1h` | client IP |
| `RATE_LIMIT_REGISTRATION_EMAIL` | `5/24h` | client IP + normalized email |
| `RATE_LIMIT_PASSWORD` | `10/1h` | account + client IP (password change) |
| `RATE_LIMIT_ADMIN` | `120/1m` | admin account (failed participant list, disable/enable and reset requests) |

Shared venue address: guests on the venue Wi-Fi usually reach the API from
one NAT address (or one IPv6 /64) and share every per-IP budget.
`RATE_LIMIT_LOGIN_IP` (`30/1m`) counts only failed and in-flight logins, so
successful sign-ins never use it up; 30 mistyped passwords per minute across
the whole room is ample for normal use, but raise it (e.g. `100/1m`) if
`429` answers appear on login while many guests sign in at once. For an
on-site registration event where guests register from the shared address,
raise `RATE_LIMIT_CHALLENGE` (every challenge counts, including successful
registrations; e.g. `300/1h`) and `RATE_LIMIT_REGISTRATION_IP` (e.g.
`200/1h`) for the event, then restore the defaults; the per-email limits
stay unchanged. Changing a limit needs an API restart, which also clears
all counters.

The limiter is process-local memory: run **exactly one API replica**. Several
replicas would each keep their own counters, which is not equivalent
protection; scaling the API requires a shared limiter first. Restarting the
API resets all counters.

Invalid values stop the API at start with an error naming the variable,
never its value or any secret.

## Participant upgrade (migrations 8–10)

Two `C` definitions appear below; each command says which one it uses:

```sh
C_BASE="docker compose -f deploy/docker-compose.yml --env-file /secure/karaoke.env"
C="docker compose -f deploy/docker-compose.yml -f deploy/docker-compose.internet.yml --env-file /secure/karaoke.env"
```

**Prerequisite, step 0: switch to the Internet network** (existing stacks
started without the override only; fresh installs skip it). Configure Caddy
(`deploy/Caddyfile.example`, see [Internet deployment](#internet-deployment))
and DNS first; from step 0 on, the venue is reached only through HTTPS. Step 0
runs the current, pre-upgrade images and changes nothing but the network, so it is a
short, separate outage before the upgrade proper. First add the
production-env block from [Internet deployment](#internet-deployment) to the
env file (the pre-upgrade API ignores the participant variables). Then:

```sh
$C_BASE down                 # WITHOUT -v: containers and the old network go, volumes stay
$C up -d --no-build          # same images, network 172.30.0.0/24 (or your KARAOKE_NETWORK_SUBNET)
$C ps                        # all healthy, minio-init exited 0
docker network inspect karaoke_default --format '{{(index .IPAM.Config 0).Gateway}}'   # = KARAOKE_NETWORK_GATEWAY
```

and run the loopback-only port check (`$C ps --format …`, `ss -ltnp …`) from
[Internet deployment](#internet-deployment). The client-attribution probe
cannot pass yet: the pre-upgrade API keys its limits on the socket address
and has no `TRUSTED_PROXIES`, so the probe belongs to step 5. From here on
every command uses `C` (the override), never `C_BASE`.

Then apply the upgrade in exactly this order, all with `C`:

1. Create and verify the PostgreSQL + bucket backup from
   [Backup and restore](#backup-and-restore), with `C` in place of that
   section's base-file `C` (dump and `mc mirror` together; check the dump
   with `pg_restore --list` and the mirrored object count). Keep the pair: it
   is the only way back to the pre-participant schema. Then keep the images
   the running containers use for rollback, because `build` reuses the image
   names:
   ```sh
   docker image tag "$(docker inspect -f '{{.Image}}' "$($C ps -q api)")" karaoke-api:pre-participants
   docker image tag "$(docker inspect -f '{{.Image}}' "$($C ps -q worker)")" karaoke-worker:pre-participants
   ```
2. Ensure the database role may create the `pg_trgm` extension (the default
   Compose role owns the database and may; with a restricted role run
   `CREATE EXTENSION IF NOT EXISTS pg_trgm;` once as a superuser).
   Migration 8 (`000008_participant_role.sql`, adds the `participant` enum
   value) is goose `NO TRANSACTION`; migrations 9
   (`000009_participant_library.sql`: `pg_trgm`, `must_change_password`,
   registration challenges, favorites, history, indexes) and 10
   (`000010_catalog_traversals.sql`: catalog pagination state) are
   transactional.
3. Migrate before starting the new API/frontend, with the new API image, and
   check that the latest version is 10:
   ```sh
   $C build api worker
   $C run --rm --no-deps api -migrate-only
   $C exec -T postgres sh -c 'psql -U "$POSTGRES_USER" -d "$POSTGRES_DB" -Atc "SELECT max(version_id) FROM goose_db_version WHERE is_applied"'
   ```
   The old API keeps working on the additive schema.
4. Recreate the API and worker without deleting volumes
   (`$C up -d --no-build api worker`; never `down -v`). Worker behaviour is
   unchanged; the network is not touched again (step 0 already switched it).
5. Verify: `GET /healthz` over HTTPS, admin login, a participant registration
   in a browser, playback of a v1 (synth) and a v2 (separated) package, signed
   media URLs that start with `https://` and the S3 name, the loopback-only
   port check and the client-attribution check from
   [Internet deployment](#internet-deployment).
6. Application rollback: run the kept images and keep the additive schema
   (old code ignores the new tables and enum value; the UI ships in the API
   image):
   ```sh
   KARAOKE_API_IMAGE=karaoke-api:pre-participants KARAOKE_WORKER_IMAGE=karaoke-worker:pre-participants \
     $C up -d --no-build api worker
   ```
   (Shell variables take precedence over `--env-file`.) Never run
   `-migrate-down` or SQL down once participant, favorite or history data
   exists (migration 8's down refuses while participants exist, and the enum
   value is never removed).

   Restoring the paired backup is a separate disaster-recovery decision that
   discards everything written since. Never `pg_restore --clean` over the
   upgraded database: it only drops objects contained in the dump, so the
   participant tables and the `participant` enum value would survive next to
   the old `goose_db_version`. Restore into empty volumes instead: either a
   new Compose project (`$C -p karaoke-dr …`, with the old stack stopped with
   `$C stop` so host ports do not clash; Docker refuses overlapping subnets
   even for a stopped stack's network, so the DR project needs a different
   `KARAOKE_NETWORK_SUBNET` and `KARAOKE_NETWORK_GATEWAY`, e.g.
   `172.31.0.0/24` and `172.31.0.1`, **and** `KARAOKE_TRUSTED_PROXIES` set to
   that gateway, `172.31.0.1/32`, or its rate limits merge all clients again),
   or, after a deliberate
   decision, the same project with its `postgres-data` and `minio-data`
   volumes removed and recreated empty. Then follow
   [Backup and restore](#backup-and-restore) with the pre-participant images.

## Participant operations

- Registration: anyone who can reach the site registers at `/register`
  (email, password of 12–128 characters, browser proof-of-work).
  `KARAOKE_REGISTRATION_ENABLED=false` (`REGISTRATION_ENABLED`, default
  `true`) closes it: the login page drops the «Регистрация» link, `/register`
  says registration is closed, and the challenge and register endpoints answer
  `403 registration_disabled`. `GET /v1/auth/register/status` (anonymous)
  reports `{"enabled": …}`.
- Adding a participant (`/admin/participants` → «Добавить участника»,
  `POST /v1/admin/participants` with `{"email": …}`): works whether or not
  self-registration is open. The server generates a 16-character temporary
  password, answers it once with the new account (`201`), stores only its
  hash and sets `must_change_password`; no session is created. An email used
  by any account answers `409 account_exists` — unlike public registration,
  the admin may learn that. Hand the password over out of band. Participants
  see only the catalog (`/catalog`: search, language and accompaniment
  filters, newest/title/artist sort), their own favorites and history, and
  the participant player; never staff pages or other users' data.
- Challenge cleanup: the API deletes unconsumed challenges one hour after
  they expire and consumed ones after 24 hours, at start and then every
  5 minutes, in batches of 100 rows until none are left; it never touches
  accounts, favorites or history.
- Catalog pagination state (`catalog_traversals`): a first catalog page
  whose results need more pages stores one snapshot (single-page results
  store nothing). Each user keeps at most the 5 newest snapshots; an older
  cursor then answers `400 invalid_cursor` and the catalog page restarts
  from page 1. Snapshots expire after one hour and are deleted in batches of
  100 rows at start and every 5 minutes.
- Disable/enable (`/admin/participants`, `PATCH
  /v1/admin/participants/{id}`): disabling deletes all of the participant's
  sessions in the same transaction and blocks login (the login answer stays
  the generic `invalid_credentials`); favorites and history are kept.
  Enabling allows login again but restores no session. An admin cannot
  disable their own account.
- Temporary password (`POST /v1/admin/participants/{id}/password-reset`):
  the admin sets a 12–128 character password without seeing the old one; the
  participant's sessions are revoked and `must_change_password` is set. After
  logging in with it the participant can only use `me`, logout and password
  change until they choose a new password, which revokes their other
  sessions. Hand the temporary password over out of band.
- Participant player: the «Волна» select (Обычная / Бледная / Выкл) and the
  «Звук» switch Минусовка / Оригинал (seamless; until the original can play
  the backing track is heard and «Загрузка оригинала…» shows; after repeated
  load failures «Оригинальный трек недоступен — играет минусовка.») appear
  only for packages with `visualizer/waves.json` / `audio/original.m4a`.
  These choices plus caption size and high contrast are kept only in the
  browser's `localStorage` (`karaoke.player.wave`, `karaoke.player.track`,
  `karaoke.player.caption-size`, `karaoke.player.contrast`), never on the
  server.
- Participant media TTL: the player descriptor signs video, lyrics and, when
  present, original-track and wave URLs
  for `MAX_DURATION_MS` + 5 minutes (default 20 + 5 = 25 minutes), so a song
  plays through on one URL; after expiry the player requests a fresh
  descriptor for the latest package. `MAX_DURATION_MS` is capped so the TTL
  stays within SigV4's seven days.
- Log content: API logs carry the method, the URL path (not the query
  string, so no signed URL parameters) and the internal error. The current
  API and worker do not log passwords, raw challenges and nonces, session
  and CSRF tokens, signed query strings or media contents (checked by code
  review and grep, not enforced by a redaction layer); a challenge is stored
  only as its SHA-256 hash.
- Production credentials: generate new secrets and a strong admin password
  for every Internet deployment. The local demo credentials in
  `deploy/docker-compose.yml`, `.env.example`, tests and acceptance scripts
  are forbidden in production.

## Real acceptance

Use a new isolated Compose project, unused ports and credentials outside git.
The generated fixtures are the only songs used by acceptance. Never point these
commands at the default stand or another user's project, and stop the isolated
project without `-v` so its volumes are not deleted.

The current matrix covers both fixtures (`ru-audio.wav` and `en-video.mp4`) in
both modes. API acceptance runs four full pipelines: format 1 synth and format
2 separated for each fixture. Separated cases fetch the exact three private
stem objects with acceptance-only MinIO credentials, independently compute the
canonical mix, compare preview/FLAC/final audio, verify v2 manifests and ZIPs,
and publish an empty-score child whose PCM is unchanged. Browser acceptance
runs four Chromium flows, four Chromium participant flows and explicit
Firefox/WebKit playback for every fixture/mode result (17 tests including
SoundFont setup).

The `real-participant` project (`web/e2e/real-participant.spec.ts`) runs after
`real-chromium`, and `real-firefox`/`real-webkit` depend on it: a local full
run (`npm run test:e2e:real`) therefore plays the packages the participant
flows republished in Firefox and WebKit, and those browsers run only after the
participant flows pass. Each flow first resolves its starting point from the
staff API, not from `packages.json`: the production's current revision (the
one a new child must extend) and its latest published package (what
participants are served, with its SoundFont for synth). A rerun after an
interrupted republication (child revision created, render or verification
failed) therefore starts from the real state. For each
published result it uses separate staff and participant browser contexts and
participant credentials generated in memory: registration through the real
proof-of-work endpoint, catalog search, playback of the latest package with
words, a favorite and history, then a real staff republication (a child
revision that only toggles the visualizer wave, rendered in the same mode;
synth reuses the recorded SoundFont, separated sends none). The same
`/catalog/{productionId}` URL must then play the new `package_id` with signed
video/words URLs under the new package prefix while favorites and history keep
the production ID. A participant session gets 403 from the staff package,
file, download, revision, source, SoundFont and admin routes. The admin then
disables the account (session revoked, generic 401 login), enables it, sets a
temporary password and the participant must change it; favorites and history
survive. The flows republish their productions, so `packages.json` records the
new package and revision for the Firefox/WebKit projects; it holds only IDs,
durations, word timing and stages (the revision and SoundFont IDs come from
the staff package), never passwords, temporary passwords, signed URLs,
challenges or nonces. Playwright's `--grep` does not filter dependency
projects, so a per-fixture run selects `real-participant` in its own
`--no-deps` command after setup and Chromium, as the workflow does. A test
gets 25 minutes: the republication render may use at most 15 of them, and
less when registration and the first playback took long, so that 5 minutes
always remain for verification, the second playback and the account flow.

Rate limits: a full run makes 4 registrations and issues 4 challenges from one
address, against the per-IP defaults of 20 registrations and 30 challenges per
hour ([rate limits](#registration-proof-of-work-and-rate-limits)), so about 5
full local runs (or 5 reruns of `real-participant`) fit in one hour. Login
limits are not a concern: each flow fails at most two participant logins
(well under the per-IP `30/1m`), and a successful login clears its IP + email
key and does not count against the per-IP login limit. Restarting the API
resets all counters.

Artifacts: the real config turns traces, screenshots and videos off, because
these runs type the admin and generated participant passwords, display a
temporary password, post proof-of-work nonces and load signed storage URLs.
Assertions never print a password or a signed URL (they compare secrets as
booleans and reduce URLs to origin and path). A failed test leaves only an
`error-context.md` (test name, error message and test source) under
`web/e2e/.output/real/test-results`; the real config sets
`PLAYWRIGHT_NO_COPY_PROMPT=1`, so Playwright adds no page snapshot to it. The
directory stays on the machine that ran the tests and the workflow never
uploads it. `packages.json` and the verified package copies in
`web/e2e/.output/real` hold no credentials.

```sh
python scripts/generate_fixtures.py
docker compose -p karaoke-accept --env-file /secure/accept.env -f deploy/docker-compose.yml up -d --build

# Canonical separated parser/mixer and real local FFmpeg coverage.
uv run --locked --directory worker pytest tests/test_separated.py -q

# Real FluidSynth synth cases, separated render/preview, and audio mutations.
KARAOKE_TEST_SOUNDFONT=/path/FluidR3_GM.sf2 \
  uv run --locked --directory worker pytest tests/test_render_real.py -m slow -q -s

# Real worker recovery, including separated failure/no-package/recovery.
KARAOKE_RECOVERY_DATABASE_URL=postgres://karaoke:…@127.0.0.1:15534/karaoke \
KARAOKE_RECOVERY_S3_ENDPOINT=http://127.0.0.1:9210 \
KARAOKE_RECOVERY_S3_ACCESS_KEY=karaoke KARAOKE_RECOVERY_S3_SECRET_KEY=… \
  uv run --locked --directory worker pytest tests/test_recovery_real.py -m slow -q -s

# Four API pipelines. The S3 values are for the isolated acceptance MinIO only.
KARAOKE_ACCEPT_URL=http://localhost:18180 \
KARAOKE_ACCEPT_ADMIN_EMAIL=… KARAOKE_ACCEPT_ADMIN_PASSWORD=… \
KARAOKE_ACCEPT_SOUNDFONT=/path/FluidR3_GM.sf2 \
KARAOKE_ACCEPT_SCORE_TRANSCRIBER=basic_pitch \
KARAOKE_ACCEPT_S3_ENDPOINT=http://127.0.0.1:9210 \
KARAOKE_ACCEPT_S3_ACCESS_KEY=karaoke KARAOKE_ACCEPT_S3_SECRET_KEY=… \
KARAOKE_ACCEPT_S3_BUCKET=karaoke \
  uv run --locked --directory worker pytest tests/test_real_pipeline.py -m slow -q -s

# Node 22: four Chromium flows, four participant flows, then both modes/both
# fixtures in Firefox/WebKit.
KARAOKE_REAL_URL=http://localhost:18180 \
KARAOKE_REAL_ADMIN_EMAIL=… KARAOKE_REAL_ADMIN_PASSWORD=… \
KARAOKE_REAL_SOUNDFONT=/path/FluidR3_GM.sf2 \
  npm --prefix web run test:e2e:real

docker compose -p karaoke-accept --env-file /secure/accept.env -f deploy/docker-compose.yml down
```

`.github/workflows/acceptance.yml` runs the same matrix nightly and on manual
dispatch as two per-fixture jobs. Each job runs both accompaniment modes with a
350-minute ceiling (below GitHub's 360-minute job cap: 2×40 API, 2×(40+25)
Chromium, 2×25 participant and 90 setup/recovery minutes) and uploads
diagnostics under a fixture-unique name. Browser acceptance is not skipped merely because
separated mode exists. The manual `score_transcriber=mr_mt3` choice remains an
experimental score-transcriber selection independent of accompaniment mode.
The failure artifact contains exactly one file, the API and worker logs
(`stack.log`): no Playwright test-results, traces, screenshots, videos or
error-context snapshots, working stems or downloaded user/package media. The
current API and worker do not log passwords, temporary passwords,
challenges, nonces, signed query strings or private MinIO credentials; this
was verified by grep of the logging code, but there is no redaction layer, so
a future log line could leak one. Review new log statements accordingly.
Fast push/PR CI does not run this slow workflow.

### Historical format-1 environment and results

Recorded on 2026-11-26 on the development host (12 logical CPUs, Docker
Desktop with 16 GB RAM, Windows 11) against the final images, isolated
Compose project `karaoke-accept` with its own volumes and ports (API 18180,
MinIO 9210, PostgreSQL 15534), `KARAOKE_ASR_WHISPER_MODEL=tiny`, Demucs
`htdemucs`, Basic Pitch 0.4.0, FluidSynth 2.3.1 with FluidR3_GM. The model
cache volume was first created for these runs (see the cold-cache row
below).

```sh
python scripts/generate_fixtures.py
docker compose -p karaoke-accept --env-file /secure/accept.env -f deploy/docker-compose.yml up -d --build
# real worker recovery (scratch database + API binary started by the test, storage behind a fault proxy)
KARAOKE_RECOVERY_DATABASE_URL=postgres://karaoke:…@127.0.0.1:15534/karaoke KARAOKE_RECOVERY_S3_ENDPOINT=http://127.0.0.1:9210 \
KARAOKE_RECOVERY_S3_SECRET_KEY=… uv run --locked --directory worker pytest tests/test_recovery_real.py -m slow -q -s
# API level: upload, real pipeline, edits with audio evidence, preview, render, package validation
KARAOKE_ACCEPT_URL=http://localhost:18180 KARAOKE_ACCEPT_ADMIN_EMAIL=… KARAOKE_ACCEPT_ADMIN_PASSWORD=… \
KARAOKE_ACCEPT_SOUNDFONT=/path/FluidR3_GM.sf2 KARAOKE_ACCEPT_SCORE_TRANSCRIBER=basic_pitch \
  uv run --locked --directory worker pytest tests/test_real_pipeline.py -m slow -q -s
# Browser: Chromium full pipeline through the UI, then Firefox and WebKit playback
cd web && KARAOKE_REAL_URL=http://localhost:18180 KARAOKE_REAL_ADMIN_EMAIL=… KARAOKE_REAL_ADMIN_PASSWORD=… \
KARAOKE_REAL_SOUNDFONT=/path/FluidR3_GM.sf2 npm run test:e2e:real
docker compose -p karaoke-accept -f deploy/docker-compose.yml down   # stop only; keep this project's volumes
```

Historically, this format-1 sequence also ran unattended in
`.github/workflows/acceptance.yml` (nightly 02:30 UTC and on manual dispatch:
Actions → real-acceptance → Run workflow). Scheduled runs and the default
manual input use `basic_pitch`. To exercise the score-model candidate without
changing the default, manually dispatch with `score_transcriber=mr_mt3`; the
workflow sets both `KARAOKE_SCORE_TRANSCRIBER=mr_mt3` for new pipeline jobs and
`KARAOKE_ACCEPT_SCORE_TRANSCRIBER=mr_mt3` for API assertions.

For a local candidate run, create another isolated Compose project (for
example `karaoke-accept-mr-mt3`) with its own env file and unused API, MinIO
and PostgreSQL ports; the distinct project also gives it distinct storage and
model-cache volumes. Set `KARAOKE_SCORE_TRANSCRIBER=mr_mt3` in that env file,
rebuild and start that project, then run at least the full
`test_real_cpu_pipeline_to_published_package[ru-audio.wav]` case with its URL,
admin and SoundFont settings and `KARAOKE_ACCEPT_SCORE_TRANSCRIBER=mr_mt3`.
The assertions require CPU MR-MT3 provenance, the pinned checkpoint hash and
the raw `transcriber_midi` working asset. `mr_mt3.mid` is a local diagnostic
under `productions/{id}/working/transcribe_score/`, not playback media: it
must not appear in the nine-file publication manifest or ZIP. Do not reuse
or mutate an existing user's Compose project. Stop only the isolated project
after collecting its local evidence, without deleting its volumes.

The workflow regenerates both fixtures, builds the images, writes masked
per-run credentials outside the workspace (no repository secret is needed) and
fetches FluidR3_GM from Debian's `fluid-soundfont-gm` inside a pinned container
at run time (never committed, cached or uploaded). It runs real worker
recovery, all four API pipeline cases and the real UI suite for both
accompaniment formats, including WebKit. It uploads traces and stack logs on
failure and always stops the isolated stack without deleting its volumes. Fast
push/PR CI does not run it. The workflow was validated with actionlint 1.7.7
but has not run on GitHub from this host.

### Previous format-1 results

Latest run (final whole-branch remediation, rebuilt images, fresh stack
volumes, same URL-significant database password): fixture smoke plus
`test_recovery_real.py` **6 passed** (53 s), `test_real_pipeline.py`
**2 passed** (280 s; pipelines 114.6 s ru with a cold model cache, 33.5 s en;
package render 7.1 / 12.2 s), `npm run test:e2e:real` **7 passed, 0 skipped**
(2.2 min, WebKit included).

Previous run (player playback-intent remediation, rebuilt images, new model
cache, same URL-significant database password): fixture smoke plus
`test_recovery_real.py` **6 passed** (37 s), `test_real_pipeline.py`
**2 passed** (232 s; pipelines 63.7 s ru with a cold cache, 39.3 s en;
package render 9.7 / 7.7 s), `npm run test:e2e:real` **7 passed, 0 skipped**
(2.3 min, WebKit included). The fake-API browser suite's 403-during-playback
test passed 45/45 (15 per engine) and, together with the expiry test, 48/48
(8 per test and engine) at two workers; with six or more parallel workers on
this host WebKit runs crashed for lack of memory ("Target crashed", Node heap
out of memory), which is host exhaustion, not a player failure. The details
below are from the previous full run.

Final images (code-review remediation, stack started with the
URL-significant database password `p@ss:w/rd#?%&=+$x "…` passed raw through
`DB_PASSWORD`; the API connected, migrated and bootstrapped the admin), in
this order: fixture container smoke plus `test_recovery_real.py` **5 passed**
(1 + 4, 39 s), `test_real_pipeline.py` **2 passed** (233 s),
`npm run test:e2e:real` **7 passed, 0 skipped** (2.3 min). Earlier runs on
the previous images gave the same counts (recovery 3 before the cleanup test
was added; 2; 7/0).

Fixture container fallback: `test_generate_fixtures.py` (slow smoke) ran espeak-ng
in the worker image from a private (0700) temp directory with no mount and
got a valid WAV; regenerating with `--container` gave a bit-identical
`ru-audio.wav`. A recovery stack whose API cannot start leaves no scratch
database or proxy behind (`test_failed_startup_cleans_up_database_and_proxy`).

Real worker recovery: worker A ran the real ingest (FFmpeg), uploaded
`working.wav` and `stage.json` to MinIO and died before completing (job
leased, attempt 1, progress 80); after the lease expired worker B claimed
attempt 2 and completed by reusing the stored stage: FFmpeg was not called,
nothing was uploaded again, `stage.json` and `working.wav` were read back and
re-hashed, exactly one `normalized_audio` and one `stage_manifest` asset and
one `separate` job exist, and worker A's late completion got `lease_lost`.
With `_Stage.reuse` deliberately broken the test fails ("the restarted
worker re-ran FFmpeg"). The fault proxy answered 503 to the worker's first
two signed source downloads; the worker reported `storage_unavailable`
(retryable) through `/fail`, the API requeued with `available_at` about 2 s
and 4 s later, and attempt 3 succeeded. Garbage bytes uploaded as WAV failed
FFprobe once with `unsupported_media` (not retryable); the production is
`failed` and nothing was claimable afterwards.

API-level pipelines. Stage times are job wall times (enqueue → completion)
in seconds:

| Fixture | Run | ingest | separate | lyrics (tiny) | score | pipeline total | preview (0–5 s) | package render + publish |
|---|---|---|---|---|---|---|---|---|
| `ru-audio.wav` (7.0 s) | final (worker fast suite running in parallel) | 3.5 | 25.3 | 13.3 | 23.2 | 66.5 | 3.6 | 8.0 |
| `en-video.mp4` (9.0 s) | final | 3.9 | 15.9 | 1.6 | 19.4 | 42.9 | 3.7 | 5.8 |
| `ru-audio.wav` (7.0 s) | previous images, warm cache | 3.9 | 11.5 | 15.9 | 25.8 | 57.5 | 4.1 | 8.6 |
| `en-video.mp4` (9.0 s) | previous images, warm cache | 1.9 | 15.1 | 2.7 | 25.1 | 45.5 | 3.7 | 8.2 |
| `ru-audio.wav` (7.0 s) | cold cache (downloads htdemucs + Whisper tiny) | 7.2 | 29.9 | 12.6 | 26.7 | 78.5 | 4.2 | 11.1 |

Earlier warm runs on the same host took 30–36 s per pipeline (ingest
1.5–3.0, separate 9.5–11.0, lyrics 0.9–2.4, score 16.9–18.8, package
6.4–10.0); the final run is slower because each fixture now also renders
four previews. Score time is dominated by TensorFlow start-up for the three
Basic Pitch calls. Model output is not bit-stable across runs (Demucs,
Whisper and Basic Pitch on CPU): note counts and the Russian text vary
slightly, so the assertions check structure, never exact transcriptions.

Per fixture in the final run (ru / en): both reached `needs_editing` and
published version 1 packages whose manifests validate, whose nine required files
(the measured run predates the optional files)
match their sizes and SHA-256 through the signed redirects, whose media last
the package duration (±100 ms) and whose `final.mp4` has exactly one H.264
and one AAC stream. The final audio correlates 0.9996 / 0.9997 with
`accompaniment.flac` and −0.078 / −0.078 with the source audio (synthesized
only). The audio source got the 1280×720 visualizer, the video source kept
its 640×360 picture. Basic Pitch found 29 / 45 notes in the audible pitched
tracks (Bass 15/27, Other 14/18; vocal reference 13/20; drum onsets 18/43).
English was recognized verbatim with no warnings; Russian robotic speech was
recognized wrongly by `tiny` with low confidences and the visible warning
`low_confidence` (allowed, shown to the operator, editable, never
fabricated).

Edit evidence from rendered audio: previews of the unedited draft, an
identical-content child (control), a child with only the added note (C5 at
0 ms on the "Other" track) and a child with the note plus GM program 41
(Violin) were rendered with the same SoundFont and 0–5 s range and decoded
to PCM. Relative difference ‖a−b‖/max(‖a‖,‖b‖), ru / en: control 0.0000 /
0.0000 (bit-identical render), note only vs draft 0.188 / 0.142, program vs
note only 1.080 / 0.970, edited vs draft 1.071 / 0.962 (asserted: control
< 0.02, note and program > 0.1, edited > 0.2; earlier runs measured note
0.149–0.174, program 0.993–1.037, edited 0.984–1.029). The published `score.mid`
has `program_change 40` and a note-on of pitch 72 at tick 0 on the "Other"
track.

Browser: Chromium signed in through the login page, uploaded each fixture
through the UI, waited for `needs_editing` (the editor link appears without
a reload), read the stage table (ru: 0:01 / 0:10 / 0:01 / 0:18 with its
low-confidence warnings; en: 0:02 / 0:11 / 0:01 / 0:23, no warnings), added a note on the
"Other" track and set its pitch to 74, changed that track to GM program 41,
moved the end of word 1 of line 1 (ru «Но,» 1290 → 940 ms; en "We"
1260 → 940 ms), rendered and played a 0–5 s synth preview of the saved
revision, switched to the original source, published with FluidR3_GM after
the explicit review checkbox, verified every manifest file (302 to a
MinIO-signed URL on another origin, size and SHA-256) and the FFprobe
streams/duration of `final.mp4`, and played the package (49 s and 60 s per test).
Firefox and WebKit then each played both packages: the `<video>` element got
only the signed MinIO URL (resolved through
`GET /v1/packages/{id}/file-url/video/final.mp4`, never the
cookie-protected API path), metadata loaded with the package duration
(±150 ms), playback advanced, and the edited word was active halfway through
its new span and not active between the new and the old end (captions from
the real `words.json`).

Why the signed-URL route: Playwright's WebKit build for Windows sends media
requests without the session cookie. Before the change its request to
`/v1/packages/{id}/files/video/final.mp4` was answered 401 (seen through a
logging proxy: `cookie=false … -> 401`, while `fetch` carried the cookie),
so `readyState` stayed 0. The player now resolves the ten-minute signed URL
with an authenticated `fetch` (staff authorization unchanged, `no-store`,
manifest-listed paths only) and re-resolves it on "Перезагрузить видео";
packages stay private.

## Troubleshooting

| Symptom | Cause / fix |
|---|---|
| Upload fails in the browser, CORS error in the console | `KARAOKE_CORS_ORIGINS` lacks the UI origin, or `KARAOKE_S3_PUBLIC_ENDPOINT` is not reachable from the device. Recreate `minio` after changing CORS. |
| `transcribe_score` fails with "The audio could not be decoded for rhythm analysis" | The worker log names the cause. `cannot cache function … no locator available` means numba cannot write its cache: keep `NUMBA_CACHE_DIR` on a writable path (the image uses `/models/numba`). |
| `internal_error` "Unexpected worker error (TypeError)" right after a stage | Started the worker some other way than the image `CMD`; `python -m karaoke_worker.main` is supported since the entry point delegates to the package module. The log shows the failing frames. |
| Jobs fail or flap although the worker looks idle | Another worker process (for example a forgotten `docker run` debug container) is claiming jobs: `docker ps --filter ancestor=karaoke-worker:local`. Exactly one worker per stack. |
| `model_download_failed` (retryable) | No internet on first use of a model; prefetch into `model-cache` (see above). |
| `model_integrity` (deterministic) | The pinned MR-MT3 checkpoint hash did not match. The adapter deleted that corrupt cache entry; retry after network access is available, or run the official prefetch command. It never switches to Basic Pitch. |
| Stage stays at the same progress | Long CPU stage; the job's heartbeat keeps it leased. Check `$C logs worker`; a dead worker's job is reclaimed after 15 min. |
| Package video shows "Не удалось загрузить видео" | Storage is unreachable from the device or the URL could not be refreshed (expired URLs are refreshed automatically); "Перезагрузить видео" resolves a fresh one from `GET /v1/packages/{id}/file-url/video/final.mp4` and resumes at the same position. Check `KARAOKE_S3_PUBLIC_ENDPOINT` and CORS. |
| `409 duplicate_soundfont` | The same SoundFont is already imported (`existing_id` in the answer). |
| API exits at start: `object storage unavailable` | MinIO not healthy or wrong credentials; `minio-init` must have exited 0. |
| Race detector | `go test -race` needs a C toolchain (cgo); it was not available on the Windows development host and has not been run there. |
