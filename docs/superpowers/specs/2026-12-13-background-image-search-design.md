# Background image search for covers and the visualizer frame

Status: approved 2026-12-13 (design and both rule changes confirmed by the user).

## Problem

A package of an audio source shows its cover centred on a flat theme colour.
Without an uploaded cover the cover is generated (gradient, song wave, title;
`docs/superpowers/specs/2026-12-09-generated-cover-design.md`). The user wants
a picture that fits the song: the album cover when one can be found, otherwise
a picture found by the song title, with the generated graphics drawn on top.

## Rule changes (approved)

- **Privacy.** Besides LRCLIB, a production's title and artist may be sent to
  MusicBrainz (and Cover Art Archive) and Deezer, and its title alone to
  Openverse — only when an editor presses «Найти фон», only from the API
  server, with a generic User-Agent. Nothing is looked up automatically. Audio,
  lyrics and user data never leave.
- **Licences.** Album covers are not filtered for copyright (local
  non-commercial use, the user's decision). Openverse results are limited to
  licences allowing adaptation: `cc0, pdm, by, by-sa, by-nc, by-nc-sa`; their
  attribution is drawn on the published picture.

## Scope

- API (Go): package `internal/imagesearch` (source clients, public-IP fetcher,
  signed candidate tokens, handler), migration `000011_cover_sources.sql`, an
  object-store `Put`, a server-side cover attach in `internal/productions`,
  config, router and `cmd/api` wiring, `cover_style` in the visualizer schema,
  `RENDERER_VERSION` default `karaoke-render-3`, cover credit in the render job.
- Worker: overlay cover in `cover.py`, a frame background image, the visualizer
  command taking it.
- Web: a search panel and a style switch in `VisualizerSettings`, the API module,
  the hand-mirrored visualizer validator, regenerated `types.ts`.
- Docs: operations (setting, limits, privacy), model/content licences, package
  format note.

## Search

`POST /v1/productions/{id}/background-search` (editor or admin; body `{}`).

Order of checks, as in the lyrics handler: 401 `unauthenticated`; 404
`image_search_disabled`; 404 `not_found` (unknown or forbidden production);
429 `rate_limited` with `Retry-After` (one search per user per 5 s); 502
`image_search_unavailable` when every source failed. `GET
/v1/image-search/status` returns `{"enabled": bool}`.

Response 200:

```json
{"album": [Candidate], "by_title": [Candidate]}
```

`Candidate`: `token`, `source` (`coverartarchive` | `deezer` | `openverse`),
`thumbnail` (a `data:image/jpeg|png|webp;base64,…` URL, at most 256 KiB decoded),
`width`, `height` (nominal requested sizes for Cover Art Archive (1200) and Deezer (1000); the reported size for Openverse, else 0), `title` (album or
picture title, cleaned, ≤ 200 runes), `credit` (Openverse only: «<creator> ·
<LICENCE> <version>», else empty), `license` (Openverse licence code or empty),
`landing_url` (https page of the picture or album, or empty).

Sources, run one after another inside one 20 s budget; a failing source is
skipped and logged without the title:

1. **MusicBrainz → Cover Art Archive** (album, up to 4). `GET
   https://musicbrainz.org/ws/2/recording/?query=recording:"<title>" AND
   artist:"<artist>"&limit=10&fmt=json` (Lucene special characters in the
   values escaped; artist clause omitted when the artist is empty). Release
   groups of the returned recordings with score ≥ 80, in order, deduplicated.
   For each, thumbnail `https://coverartarchive.org/release-group/<id>/front-250`,
   full image `.../front-1200`; a 404 thumbnail drops the group. MusicBrainz
   allows one request per second per client: the client spaces its requests by
   at least 1.1 s process-wide.
2. **Deezer** (album, filling up to 4 album slots in total). `GET
   https://api.deezer.com/search?q=artist:"<artist>" track:"<title>"&limit=10`
   (`track:"<title>"` alone without artist). Albums deduplicated by
   `md5_image` (and by title against CAA results, case-insensitive);
   thumbnail `album.cover_medium` (250 px), full `album.cover_xl` (1000 px).
3. **Openverse** (by title, up to 4). `GET
   https://api.openverse.org/v1/images/?q=<title>&license=cc0,pdm,by,by-sa,by-nc,by-nc-sa&size=medium,large&mature=false&page_size=10`.
   Thumbnail = the result's `thumbnail` URL (the API's own proxy) with
   `?compressed=true` (JPEG, typically 100-150 KB; without it the proxy often
   serves WebP), full image = `url`; results whose `filetype` is present and
   not `jpg`/`jpeg`/`png` are dropped, as are results whose thumbnail fails
   (e.g. HTTP 424).
   `credit` = `creator` (or «неизвестный автор») + licence label (`CC0`,
   `Public Domain`, `CC BY 2.0`, …).

The thumbnails are fetched by the server through the public fetcher (below)
and inlined, so the browser never contacts these hosts. Each thumbnail fetch
has its own 4 s deadline and at most 8 thumbnail attempts are made per source;
a source stops fetching thumbnails after its first thumbnail timeout, so a
stalled host costs at most one 4 s timeout per source (at most 12 s of thumbnail time within the
20 s budget for three sources) and cannot starve the later sources.

## Candidate tokens

A token is `base64url(payload) "." base64url(HMAC-SHA256(key, payload))`;
payload JSON `{v:1, p: production_id, s: source, u: full_image_url, t: title,
c: credit, l: license, g: landing_url, e: expiry_unix}`, expiry 30 minutes.
The key is 32 random bytes generated at API start (tokens do not survive a
restart; the editor then searches again). Verification uses
`hmac.Equal`, checks the production id and expiry; failures give 400
`invalid_token`.

## Pick

`POST /v1/productions/{id}/background-pick {"token": "..."}` (editor or admin),
404 `image_search_disabled` when disabled.

1. Verify the token.
2. Download the full image through the public fetcher: at most 10 MiB, 20 s.
3. `checkImage` with the sniffed MIME (`image/jpeg` or `image/png`; anything
   else → 422 `invalid_image`), same size limits as uploads.
4. Store it content-addressed at `CoverFinalKey` with the new
   `ObjectStore.Put` (skipped when that key already holds the asset), then in
   one transaction: reuse or insert the `assets` row (kind `cover`), insert a
   consumed `cover_uploads` row (so `listCovers` keeps working unchanged:
   width, height, sha256, asset id, `requested_by` = the actor, `key` = the
   final key, `declared_size` = size) and upsert `cover_sources`.
5. Respond 201 (new asset) or 200 with `CoverResult` plus `source`.

Download failures → 502 `image_download_failed`; the image is never partially
stored.

`cover_sources` (migration `000011_cover_sources.sql`): `asset_id uuid PRIMARY
KEY REFERENCES assets(id) ON DELETE CASCADE`, `source text NOT NULL CHECK
(source IN ('coverartarchive','deezer','openverse'))`, `title text NOT NULL`,
`credit text NOT NULL`, `license text NOT NULL`, `landing_url text NOT NULL`,
`created_at timestamptz NOT NULL DEFAULT now()`.

`GET /v1/productions/{id}/covers` items gain an optional `source` object
`{source, title, credit, license, landing_url}` (absent for uploaded covers).

## Public fetcher

Used for every request of this package (search APIs, thumbnails, full images):

- `https` only; no userinfo; ports 443 only.
- A `net.Dialer.Control` refuses any address that is not a global unicast
  public address (loopback, private, link-local, unspecified, multicast,
  CGNAT 100.64/10, IPv4-mapped forms of these, `::ffff:0:0/96` checked on the
  embedded IPv4). This also covers DNS rebinding, since the check is on the
  dialled address.
- No proxy from the environment (a proxy would bypass the dial check), no
  cookie jar, no forwarded headers; `User-Agent: karaoke-editor/1.0 ( local-install )` (MusicBrainz refuses other forms).
  A MusicBrainz 503 (its server is often globally busy) is retried up to 3 times
  through the 1.1 s gate.
- At most 5 redirects, each re-checked (scheme https).
- Response bodies limited (JSON 2 MiB, thumbnail 256 KiB, image 10 MiB);
  oversize is an error, never truncated data.
- Base URLs of the three APIs are configurable for tests only through the
  constructor; production code uses the constants. Tests use `httptest` TLS
  servers with an injected dial check that admits loopback.

## Configuration

`IMAGE_SEARCH_ENABLED` (`""`/`false`/`true`, default false; compose
`KARAOKE_IMAGE_SEARCH_ENABLED`). Disabled: the status endpoint says
`enabled:false`, search and pick answer 404 `image_search_disabled`, the web
panel hides the button.

## Visualizer `cover_style`

`contracts/visualizer.schema.json` gains optional `cover_style` enum `["image",
"overlay"]`. Absent means `image` (today's behaviour: the cover letterboxed as
is). `overlay` is only meaningful with `cover_asset`; without one it is
ignored (generated cover). The web validator in `lyricsReducer.ts` and
`types.ts` follow. Picking a found image sets `cover_asset` and
`cover_style: "overlay"`; the editor offers «Как есть / С графикой» for any
selected cover.

## Render job

`packages.plan` adds to the cover object: `style` (`image`|`overlay`) and
`credit` (string, empty for uploads and album covers). Both enter the config
hash. `RENDERER_VERSION` default becomes `karaoke-render-3` (config, packages
`DefaultRendererVersion`, compose, README).

## Worker rendering

**Overlay cover** (`cover.py`, `render_overlay_cover(image, wav, out, *,
visualizer, title, artist, credit, font_dir)`), 720×720 drawn at 2×:

- the image scaled to cover the square (centre crop, LANCZOS);
- a scrim: the theme `background` colour as a linear alpha gradient from 25 %
  at the top-right corner to 80 % at the bottom-left corner;
- a soft disc behind the wave: the theme `background` colour as a radial
  alpha gradient centred on the wave centre, 65 % alpha up to the longest
  possible ray (radius 176) and fading linearly to 0 % at radius 216, so the
  wave reads over any picture;
- a soft shadow under the wave and the text: the same shapes drawn in the
  theme `background` colour at 85 % alpha, Gaussian blur radius 4 px (at 1×),
  so the foreground edges stay legible over bright parts of the picture;
- the same wave (rays from the final mix) and title/artist block as the
  generated cover, same layout constants;
- when `credit` is non-empty: DejaVu Sans 14 px, theme foreground at 70 %
  alpha, right-aligned at (SIZE − 12, SIZE − 10) baseline, at most half the
  width. When too long, only the author part (before the last « · ») is
  ellipsized; « · <licence>» is always kept whole.

The source image is decoded only as JPEG or PNG (the formats the API
stores), with Pillow's pixel limit set to 40 000 000 like the API; 16-bit
greyscale is scaled to 8 bit and transparency is flattened onto the theme
`background` before use. Deterministic for the same inputs. Unreadable image
→ `encode_failed`.

**Frame background** (`frame_background(image, out, *, visualizer, credit,
font_dir)`): 1280×720 PNG — the image scaled to cover and centre-cropped,
Gaussian blur radius 24, the theme `background` at 55 % alpha over it, and the
credit (same style and truncation rule, 16 px) at the bottom-right corner
(12 px margins). The frame is written in the job workspace, outside the
package folder.

`visualizer_command` gains `background: Path | None`. With it, input 0 is
`-loop 1 -framerate 30 -t <s> -i background.png` instead of the `lavfi color`
source; the rest of the graph is unchanged. `render._cover` returns the cover
and, for `overlay`, the frame background; `_final_video` passes it. Source
videos are unaffected (their own picture is used).

`image` style and uploads behave exactly as before.

## Web

`VisualizerSettings`:

- A «Найти фон» button (hidden when `GET /v1/image-search/status` says
  disabled) under the cover choice, with the note «Название и исполнитель
  будут отправлены в MusicBrainz, Deezer и Openverse».
- Results in two groups «Обложка альбома» and «По названию» as a grid of
  thumbnail buttons (alt text: title and source); empty groups say «Ничего не
  найдено». Busy and error states as in the reference panel (rate limit,
  disabled, unavailable, network).
- Clicking a thumbnail calls pick, reloads the cover list, and sets
  `cover_asset` and `cover_style: "overlay"`.
- With a cover selected: a radio pair «Как есть» / «С графикой»
  (`cover_style`). The preview approximates overlay (the image with a CSS
  scrim and the generated title/wave elements over it).
- The cover list shows the source line for found covers (title, credit,
  source link (the picture's page)).

## Errors (codes)

`image_search_disabled` 404, `rate_limited` 429, `image_search_unavailable`
502, `invalid_token` 400, `invalid_image` 422, `image_too_large` 422,
`image_download_failed` 502, `not_found` 404.

## Testing

- Go: source clients against `httptest` TLS servers (parsing, Lucene escaping,
  score filter, dedupe, licence filter, credit labels, dropped thumbnails,
  MusicBrainz spacing with an injected clock); public fetcher (refuses
  private/loopback/CGNAT/mapped addresses, http, userinfo, redirect to a
  private address, too many redirects, oversize bodies); tokens (round trip,
  tamper, other production, expiry); handler status codes and order; pick
  stores asset + cover_uploads + cover_sources, reuses identical bytes,
  rejects non-images; repository against the test DB; packages plan adds style
  and credit.
- Worker: overlay cover determinism and pixel checks (scrim darkens, credit
  present), frame background size and blur, visualizer command with and
  without background, render choosing the paths.
- Web: panel states, pick flow updating the visualizer, style switch,
  validator accepts/rejects `cover_style`.
- No test contacts the real services. One manual smoke on the stand after
  merge, on the user's request.
