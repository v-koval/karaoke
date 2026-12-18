# Karaoke package formats (versions 1 and 2)

A package is the immutable, verified result of rendering one reviewed revision
with one explicit accompaniment configuration. The internal player reads it and
`GET /v1/packages/{id}/download` streams it as a ZIP. The machine-readable
contracts are [`contracts/manifest.schema.json`](../contracts/manifest.schema.json)
(format 1) and [`contracts/manifest_v2.schema.json`](../contracts/manifest_v2.schema.json)
(format 2), JSON Schema 2020-12 enforced by both the Go API and Python worker.

Format 1 is the original synthesized package. Format 2 is the Demucs
no-vocals package. Both have the same nine required payload paths plus `manifest.json`, and may
carry the same two optional files (`audio/original.m4a`, `visualizer/waves.json`,
see below). Selecting format 2 does not add working stems, vocals or private
storage keys to the publication.

## Shared layout and media contract

Final objects live under `packages/{production_id}/{package_id}/` in the
private bucket. The ZIP has the same relative paths with `manifest.json` first.

| Path | MIME | Content |
| --- | --- | --- |
| `manifest.json` | `application/json` | The versioned manifest. It is not listed in its own `files` array. |
| `cover.jpg` | `image/jpeg` | Square 720×720 cover: the revision's cover asset letterboxed onto the theme background (`cover_style` `image`, the default) or, with `cover_style` `overlay`, filling the square under a theme-colour scrim with the wave, title and artist drawn on top (and an Openverse credit line at the bottom-right), or a generated cover — a gradient from the theme background, a ring of rays following the loudness of the accompaniment, and the title and artist (DejaVu Sans). |
| `audio/accompaniment.flac` | `audio/flac` | Lossless 44.1 kHz stereo 16-bit accompaniment, exactly `round(duration_ms × 44.1)` frames. Format 1 is FluidSynth score audio; format 2 is the canonical drums/bass/other mix. |
| `audio/accompaniment.m4a` | `audio/mp4` | The same accompaniment, AAC 192 kbit/s, `+faststart`. |
| `video/final.mp4` | `video/mp4` | One H.264 video stream and one AAC 192 kbit/s 44.1 kHz stereo accompaniment stream, `+faststart`. Video sources keep only their picture; audio sources get a generated 1280×720 30 fps theme visualizer. Neither format maps the source's audio stream into the final video (the source's audio is a separate optional file, `audio/original.m4a`). Audio sources get no burned-in wave in packages rendered since 2026-12-19: the player draws it from `visualizer/waves.json`; older packages keep the wave burned into the video. With `cover_style` `overlay` the visualizer background is the blurred, tinted picture, with the attribution at the bottom-right (Openverse only). |
| `score/score.mid` | `audio/midi` | Standard MIDI file (PPQ 480) of the revision score; muted tracks are not exported as sound. It is exported in both formats, including an empty separated score. |
| `score/score.musicxml` | `application/vnd.recordare.musicxml+xml` | MusicXML of the revision score, including an empty separated score. |
| `lyrics/cues.vtt` | `text/vtt` | WebVTT, one cue per lyric line (`HH:MM:SS.mmm`), cue identifier = line UUID; `&`, `<`, `>` escaped and newlines replaced by spaces. |
| `lyrics/words.json` | `application/json` | Exactly the revision's lyrics document ([`lyrics.schema.json`](../contracts/lyrics.schema.json)). The player's line/word highlighting comes from this file. |
| `visualizer.json` | `application/json` | Exactly the revision's visualizer document ([`visualizer.schema.json`](../contracts/visualizer.schema.json)). |

### Optional files

A package may carry these two files in addition to the nine required ones. Both
are listed in `files` like any payload (so `files` has 9 to 11 entries), are
verified and copied like any payload, and are absent from older packages
(rendered before 2026-12-19), which have exactly the nine required files.

| Path | MIME | Content |
| --- | --- | --- |
| `audio/original.m4a` | `audio/mp4` | The source's own audio, AAC 192 kbit/s, trimmed/padded to exactly the production duration. Present when the source has an audio stream that decodes to exactly the production duration; a failure to decode or encode it is logged as a worker warning and the package is published without it (cancellation and timeouts still fail the render). The player offers it as the «Оригинал» sound next to the backing track. It is published: every participant who can open the song can fetch it through a signed URL, like the video. |
| `visualizer/waves.json` | `application/json` | Wave data for the browser-drawn visualizer; present for visualizer packages (audio sources) whose visualizer document has `show_wave`. `{"version":1,"fps":30,"points":64,"frames":N,"color":"#RRGGBB","tracks":{"accompaniment":"<base64 int8>","original":"<base64 int8>"}}`: each track holds `frames × points` signed bytes, every value the signed peak sample of its segment of that frame; `original` is present only with `audio/original.m4a`. |

For video sources, H.264 is copied when possible and other video is re-encoded
with libx264. Source-picture packages are 640×360 for the acceptance fixture;
generated visualizers are 1280×720. Every medium has the manifest duration
(±1 video frame; acceptance allows codec rounding of at most 100 ms).

## Format 1 — synthesized accompaniment

The format-1 manifest is closed. Existing format-1 packages and their bytes are
unchanged by the introduction of format 2.

| Field | Type | Meaning |
| --- | --- | --- |
| `format_version` | integer, const `1` | Synthesized package format. |
| `package_id` | lowercase UUID | Package id; equals the `render_package` job id. |
| `revision_id` | lowercase UUID | Exact immutable revision rendered. |
| `title` | string, ≥ 1 char | Production title at render time. |
| `artist` | string | Production artist at render time (may be empty). |
| `language` | `"ru"` or `"en"` | Production language at render time. |
| `duration_ms` | integer ≥ 1 | Ingested source duration. |
| `soundfont` | object | Required `{id: UUID, version: non-empty string, sha256: 64 lowercase hex}` of the immutable SoundFont used; no other members. |
| `renderer_versions` | object of non-empty strings | Required `fluidsynth`, `ffmpeg`, `worker_format` (`"1"`); may also record `worker`, `renderer` and `model_*` draft provenance. Extra keys are allowed here only. |
| `files` | array of 9 to 11 objects | One entry per payload path above (manifest excluded), the two optional files included when present, each exactly `{path, mime, size_bytes, sha256}`. |

No top-level `accompaniment` member is allowed. FluidSynth renders the score
with the manifest SoundFont; source audio is not its accompaniment input.

## Format 2 — Demucs no-vocals accompaniment

| Field | Type | Meaning |
| --- | --- | --- |
| `format_version` | integer, const `2` | Separated no-vocals package format. |
| `package_id` | lowercase UUID | Package id; equals the `render_package` job id. |
| `revision_id` | lowercase UUID | Exact immutable revision rendered. |
| `title` | string, ≥ 1 char | Production title at render time. |
| `artist` | string | Production artist at render time (may be empty). |
| `language` | `"ru"` or `"en"` | Production language at render time. |
| `duration_ms` | integer ≥ 1 | Ingested source duration. |
| `accompaniment` | object | Exactly `mode`, `demucs_model`, `mix_version`, `stems`; see below. |
| `renderer_versions` | object of non-empty strings | Required `ffmpeg`, `worker_format` (`"2"`), `mix`; may also record `worker` and `renderer`. No `fluidsynth` entry is required. |
| `files` | array of 9 to 11 objects | The same paths and entry shape as format 1. |

`accompaniment.mode` is exactly `demucs_no_vocals`; `demucs_model` is non-empty
(`htdemucs` in acceptance); `mix_version` is exactly
`demucs-no-vocals-f32sum-alimiter-1db-v1`. `stems` contains exactly `drums`,
`bass` and `other`, each exactly `{sha256, size_bytes}` with a lowercase SHA-256
and positive size. These identify the actual persisted source-bound separation
objects used by the worker.

The canonical mix decodes each stem to 44.1 kHz stereo float, applies equal
unnormalized weights (`1 1 1`), sums in canonical drums/bass/other order, limits
at −1 dBFS without makeup gain, then trims/pads to the exact requested frame
count. Neither vocals nor the full source is a mix input. Demucs can leave
residual vocal leakage in the separated stems; this is source-separation
behavior, not a player vocal control.

Format 2 has no `soundfont`, `soundfont_id`, vocals descriptor, source/storage
key or working-stem path. Score and SoundFont edits cannot change its PCM. A
score-only child revision therefore has the same accompaniment bytes when the
source, stems and mix are unchanged, while its new revision/configuration gets
a new package identity. An empty score is allowed and still exports MIDI,
MusicXML, lyrics and visualizer files.

## File-entry rules

`files[].path` is a relative POSIX path of non-empty segments, at most 255
characters, without `.`/`..`, backslashes or control characters; `mime` is
`type/subtype`; `size_bytes` ≥ 0; `sha256` is 64 lowercase hex. The nine required paths
occur exactly once with the MIME types in the shared table.

## Verified publication and ZIP

The worker writes the nine required files, the optional files that apply and then `manifest.json` last under
`productions/{production}/working/render_package/{job}/`, the only prefix it
can sign for a package render. On completion the API trusts nothing the worker
reports (`internal/packages/verify.go`):

1. Output identity: `package_id` = job id, `revision_id` and
   `render_config_hash` = the job's; the manifest artifact key = staging prefix
   + `manifest.json`, size ≤ 1 MiB.
2. The staged manifest matches its reported size and SHA-256 and the exact
   versioned contract. Common metadata and the mode-specific SoundFont or
   accompaniment provenance equal the job input.
3. `files` lists the nine required paths above plus at most the two known
   optional files, each once, with exactly the
   expected MIME types and safe paths.
4. Every staged object exists with the listed size and content type; its
   SHA-256 is streamed conditional on the HEAD ETag.
5. Each object is copied server-side (`CopySourceIfMatch` on the verified ETag)
   to `packages/{production}/{package_id}/`, manifest last, and final bytes are
   re-verified. Only then a short transaction re-checks the lease, job and live
   source and inserts the package row (next production version) and one asset
   row per listed file plus the manifest (ten to twelve rows).

Failures before finalization (staged manifest/schema, provenance, file-list,
size, type or SHA-256 verification) are `invalid_output`: no final copy, package
row or final package asset is created. Finalization is not an atomic object-set
operation. A retryable storage/copy/final-verification failure can leave
unreferenced partial objects under `packages/{production}/{package_id}/`, but
still no package row or package assets; those objects are not publicly
published. A retry reuses a verified partial copy or replaces a mismatched
object under that same unpublished prefix. A cancelled, expired or stale render
likewise publishes no package row or assets. Repeating an identical completed
render returns the existing package; concurrent identical completions publish
exactly one. A different revision or accompaniment configuration has a
different render configuration hash.

The ZIP contains exactly `manifest.json` and the listed paths (nine, or up to eleven with the optional files). While
streaming, the API re-hashes every entry and checks its size; a mismatch aborts
the archive. The acceptance suites independently verify manifest and ZIP entry
paths, sizes and SHA-256 values.

## Immutability

+ No presigned PUT covers `packages/`; a staging URL cannot modify published
  bytes. Final objects are verified again at copy time.
+ Package rows and their assets are protected by database triggers against
  update/delete.
+ Editing after publication creates a child revision and a new package version.
  Earlier packages, manifests and final objects remain byte-identical.
+ A production's source cannot be deleted while packages depend on it.
+ Package file routes sign only manifest-listed payload paths (the original
  track included). Working stems
  remain private and are never public package/browser endpoints.

## Versioning rules

+ Format 1 remains closed: all objects have `additionalProperties: false`
  except `renderer_versions`. Old format-1 bytes and playback behavior remain
  valid; no format-2 field is retrofitted into it.
+ Additive optional information requires the relevant schema update first,
  mirrored by both validators and documented here. Readers ignore unknown
  `renderer_versions` keys.
+ Breaking required fields, removed/renamed fields, file-set/path/MIME changes
  or media-contract changes require a new format version and schema.
+ Embedded score, lyrics and visualizer documents keep their own
  `schema_version` 1 contracts in both package formats.
