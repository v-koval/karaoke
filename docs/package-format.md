# Karaoke package format (version 1)

A package is the immutable, published result of rendering one reviewed
revision of a production with one SoundFont. It is what the internal player
plays and what `GET /v1/packages/{id}/download` streams as a ZIP. This
document is normative for `format_version` 1; the machine-readable contract is
[`contracts/manifest.schema.json`](../contracts/manifest.schema.json) (JSON
Schema 2020-12), enforced by both the Go API (`internal/contracts`) and the
Python worker (`karaoke_worker.contracts`).

## Layout

Final objects live under `packages/{production_id}/{package_id}/` in the
private bucket; the ZIP has the same relative paths with `manifest.json` first.

| Path | MIME | Content |
|---|---|---|
| `manifest.json` | `application/json` | The manifest (below). Not listed in itself. |
| `cover.jpg` | `image/jpeg` | Square cover: the revision's cover asset letterboxed onto the theme background, or a generated theme cover when the visualizer has no `cover_asset`. |
| `audio/accompaniment.flac` | `audio/flac` | Lossless synthesized accompaniment: the score rendered by FluidSynth with the package SoundFont, 44.1 kHz stereo 16-bit, exactly `round(duration_ms × 44.1)` sample frames. |
| `audio/accompaniment.m4a` | `audio/mp4` | The same accompaniment, AAC 192 kbit/s, `+faststart`. |
| `video/final.mp4` | `video/mp4` | One H.264 video stream and one AAC 192 kbit/s 44.1 kHz stereo audio stream (the accompaniment), `+faststart`. Video sources keep only their picture (`-map 0:v:0`; H.264 is copied, anything else re-encoded with libx264); audio sources get a generated 1280×720 30 fps theme visualizer. **The source's own audio is never included.** |
| `score/score.mid` | `audio/midi` | Standard MIDI file (PPQ 480) of the revision score; muted tracks (the vocal reference) are not exported as sound. |
| `score/score.musicxml` | `application/vnd.recordare.musicxml+xml` | MusicXML of the revision score. |
| `lyrics/cues.vtt` | `text/vtt` | WebVTT, one cue per lyric line (`HH:MM:SS.mmm`), cue identifier = line UUID; `&`, `<`, `>` escaped, newlines become spaces. |
| `lyrics/words.json` | `application/json` | Exactly the revision's lyrics document ([`lyrics.schema.json`](../contracts/lyrics.schema.json): `schema_version`, `duration_ms`, `language`, `lines[]` with `id`, `text`, `start_ms`, `end_ms`, `confidence`, `words[]` with `text`, `start_ms`, `end_ms`, `confidence`). The player's word highlight comes from this file. |
| `visualizer.json` | `application/json` | Exactly the revision's visualizer document ([`visualizer.schema.json`](../contracts/visualizer.schema.json): `schema_version`, `theme`, `background`, `foreground`, `show_wave`, optional `cover_asset`). |

## Manifest fields

All fields are required; no other top-level field is allowed
(`additionalProperties: false`).

| Field | Type | Meaning |
|---|---|---|
| `format_version` | integer, const `1` | Package format version (this document). |
| `package_id` | lowercase UUID | Package id; equals the `render_package` job id. |
| `revision_id` | lowercase UUID | The exact immutable revision rendered. |
| `title` | string, ≥ 1 char | Production title at render time. |
| `artist` | string | Production artist at render time (may be empty). |
| `language` | `"ru"` or `"en"` | Production language at render time. |
| `duration_ms` | integer ≥ 1 | Package duration: the ingested source duration. Every medium has exactly this length (±1 frame for video). |
| `soundfont` | object | `{id: UUID, version: string ≥ 1 char, sha256: 64 hex}` of the immutable SoundFont used; no other members. |
| `renderer_versions` | object of non-empty strings | Required `fluidsynth`, `ffmpeg`, `worker_format` (`"1"`); the worker also records `worker`, `renderer` (the API's `RENDERER_VERSION`) and `model_*` entries (Basic Pitch, librosa, Whisper model … of the draft) for provenance. Extra keys are allowed here only. |
| `files` | array of exactly 9 objects | One per file in the table above (manifest excluded), each `{path, mime, size_bytes, sha256}` with no other members. |

`files[].path` is a relative POSIX path of non-empty segments, at most 255
characters, without `.`/`..` segments, backslashes or control characters;
`mime` is `type/subtype`; `size_bytes` ≥ 0; `sha256` is 64 lowercase hex.

## Invariants (checked before publication)

The worker writes the nine files and then `manifest.json` (last) under the
job's staging prefix `productions/{production}/working/render_package/{job}/`,
the only prefix it can sign. On completion the API trusts nothing the worker
reports (`internal/packages/verify.go`):

1. Output identity: `package_id` = job id, `revision_id` and
   `render_config_hash` = the job's; the manifest artifact key = staging
   prefix + `manifest.json`, size ≤ 1 MiB.
2. The staged manifest matches its reported size and SHA-256 and the
   manifest contract; `package_id`, `revision_id`, `title`, `artist`,
   `language`, `duration_ms` and `soundfont` equal the job input.
3. `files` lists exactly the nine paths above, each once, with exactly the
   MIME types above and safe paths.
4. Every staged object exists with the listed size and content type; its
   SHA-256 is streamed conditional on the HEAD ETag.
5. Each object is copied server-side (`CopySourceIfMatch` on the verified
   ETag) to `packages/{production}/{package_id}/`, manifest last, and the final
   bytes are re-verified. Only then a short transaction re-checks the lease,
   job and live source and inserts the package row (version = previous
   maximum + 1 for the production) and its ten asset rows.

Any failure is `invalid_output` and publishes nothing. Idempotency: a package
is unique per `(revision_id, render_config_hash)`; the hash covers the
revision id and content hash, the source hash, the SoundFont (id, version,
hash), the production metadata, the cover hash and `RENDERER_VERSION`.
Repeating a render request with the same inputs returns the existing package;
concurrent identical completions publish exactly one package
(`internal/packages/publication_integration_test.go`).

## Immutability

- No presigned PUT ever covers `packages/`; a leaked staging URL can change
  staging bytes but never published bytes (re-verified at copy time).
- Package rows and their asset rows are protected by database triggers
  (`UPDATE`/`DELETE` raise `published packages and their assets are
  immutable`).
- Editing after publication creates a child revision; rendering it publishes a
  new package with the next `version`. Earlier packages, their manifests and
  every final object stay byte-identical (tested).
- A production's source cannot be deleted while packages depend on it.

## Versioning rules

- `format_version` 1 is closed: every object has `additionalProperties:
  false` except `renderer_versions`.
- **Additive, optional** information (a new optional manifest field, a new
  `renderer_versions` key) requires a schema update in `contracts/` first,
  mirrored by both validators and documented here; readers of version 1 must
  ignore unknown `renderer_versions` keys.
- **Anything breaking** — a new required field, a removed or renamed field,
  a different file set, path, MIME type or media encoding contract — requires
  a new `format_version` (2) and a new schema; version 1 packages remain
  valid and playable as published.
- The embedded documents keep their own `schema_version` (score, lyrics and
  visualizer contracts are all version 1); changing one of them follows the
  same rules in its own schema.
