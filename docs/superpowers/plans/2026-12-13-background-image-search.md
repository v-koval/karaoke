# Background Image Search Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** An editor presses «Найти фон», picks an album cover (Cover Art Archive / Deezer) or a CC picture found by title (Openverse); the API stores it as a cover and the worker renders it under the generated graphics, also as a blurred frame background.

**Architecture:** A new Go package `internal/imagesearch` holds a public-IP-only HTTPS fetcher, three source clients, signed candidate tokens and the HTTP handler. Picking downloads the image server-side and attaches it as an ordinary cover asset via a new `productions` service method plus a `cover_sources` row. The visualizer document gains `cover_style`; the render job carries `style` and `credit`; the worker draws an overlay cover and a frame background with Pillow and feeds the background to FFmpeg.

**Tech Stack:** Go 1.26 (net/http, crypto/hmac, pgx), PostgreSQL migrations (goose), Python worker (Pillow, FFmpeg), React + TypeScript (vitest).

**Spec:** `docs/superpowers/specs/2026-12-13-background-image-search-design.md` (read it first; it is the source of truth for behaviour, codes and limits).

---

## Conventions for every task

- Worktree: `d:\Project\Karaoke\.worktrees\background-search`, branch `feat/background-search` from `chore/project-baseline` (1e8f1f1 or later).
- Never `git stash`, `git checkout -- <file>`, `git reset`. Commit only your task's files. Commit messages end with `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`.
- Go tests: `go test ./internal/...`. DB tests need `KARAOKE_TEST_DATABASE_URL` (test stack `postgres://...@127.0.0.1:16433/...` from `C:\Users\bob09\AppData\Local\Temp\claude\4ad9dc71544df1f0\68654c55-58fc-46bb-b70c-0e677ef33002\scratchpad\sqtest.env`). Never the stand DB (port 15434). Run migrations on the test DB with `go run ./cmd/api -migrate-only` and that env.
- Worker tests: `UV_LINK_MODE=copy uv run --locked --directory worker --extra dev --extra media pytest`.
- Web tests only in Docker Node 22: `C:\Users\bob09\AppData\Local\Temp\claude\4ad9dc71544df1f0\68654c55-58fc-46bb-b70c-0e677ef33002\scratchpad\webtest.sh 'D:/Project/Karaoke/.worktrees/background-search' 'npx vitest run <path>'`. Host Node is forbidden.
- No test may contact musicbrainz.org, coverartarchive.org, api.deezer.com or api.openverse.org. Use `httptest.NewTLSServer`.
- Logs and error texts never contain the production title, artist or request URLs.
- `web/src/editor/types.ts` must keep LF line endings (the API Docker build compares it byte-for-byte with the generated file).

## File structure

| File | Responsibility |
|---|---|
| `internal/imagesearch/fetch.go` | Public-IP-only HTTPS client, bounded reads |
| `internal/imagesearch/token.go` | Signed candidate tokens |
| `internal/imagesearch/sources.go` | Candidate type, MusicBrainz+CAA, Deezer, Openverse clients |
| `internal/imagesearch/search.go` | Orchestration (order, budget, dedupe, thumbnails) |
| `internal/imagesearch/handler.go` | `/v1/image-search/status`, `background-search`, `background-pick` |
| `migrations/000011_cover_sources.sql` | `cover_sources` table |
| `internal/storage/s3.go` | `Put` |
| `internal/productions/cover.go`, `repository.go`, `model.go`, `service.go` | `AttachFoundCover`, `CoverSource`, list with source |
| `internal/config/config.go`, `cmd/api/main.go`, `internal/httpapi/router.go`, `deploy/docker-compose.yml` | Wiring |
| `contracts/visualizer.schema.json`, `web/src/editor/types.ts`, `web/src/editor/lyricsReducer.ts` | `cover_style` |
| `internal/packages/service.go`, `repository.go` | job `cover.style`, `cover.credit`, renderer version |
| `worker/karaoke_worker/cover.py`, `adapters/video.py`, `render.py` | Overlay cover, frame background |
| `web/src/api/imageSearch.ts`, `web/src/api/productions.ts`, `web/src/editor/BackgroundSearch.tsx`, `web/src/editor/VisualizerSettings.tsx`, `web/src/editor/editor.css` | UI |
| `docs/operations.md`, `docs/model-licenses.md`, `README.md` | Docs |

---

### Task 1: Public-IP-only fetcher

**Files:**
- Create: `internal/imagesearch/fetch.go`
- Test: `internal/imagesearch/fetch_test.go`

- [ ] **Step 1: Write the failing tests**

```go
package imagesearch

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
)

func TestPublicAddressPolicy(t *testing.T) {
	for _, s := range []string{"127.0.0.1", "10.1.2.3", "172.16.0.1", "192.168.1.1", "169.254.1.1",
		"0.0.0.0", "100.64.0.1", "224.0.0.1", "255.255.255.255", "::1", "fe80::1", "fc00::1", "::",
		"::ffff:127.0.0.1", "::ffff:10.0.0.1", "ff02::1"} {
		if isPublic(netip.MustParseAddr(s)) {
			t.Errorf("%s must be refused", s)
		}
	}
	for _, s := range []string{"8.8.8.8", "93.184.216.34", "2606:4700::1111", "::ffff:8.8.8.8"} {
		if !isPublic(netip.MustParseAddr(s)) {
			t.Errorf("%s must be allowed", s)
		}
	}
}

// testFetcher admits the loopback test server but keeps every other rule.
func testFetcher(srv *httptest.Server) *Fetcher {
	f := NewFetcher()
	f.allowAddr = func(a netip.Addr) bool { return a.IsLoopback() }
	f.transport.TLSClientConfig = srv.Client().Transport.(*http.Transport).TLSClientConfig
	return f
}

func TestFetchRefusesLoopbackByDefault(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("x")) }))
	defer srv.Close()
	f := NewFetcher()
	f.transport.TLSClientConfig = srv.Client().Transport.(*http.Transport).TLSClientConfig
	if _, _, err := f.Get(context.Background(), srv.URL, 10); err == nil {
		t.Fatal("loopback must be refused by the default dial policy")
	}
}

func TestFetchRefusesHTTPAndUserinfo(t *testing.T) {
	f := NewFetcher()
	for _, u := range []string{"http://example.com/a", "https://u:p@example.com/a", "ftp://example.com", "https://example.com:8443/a"} {
		if _, _, err := f.Get(context.Background(), u, 10); err == nil {
			t.Errorf("%s must be refused", u)
		}
	}
}

func TestFetchBoundsBody(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		w.Write([]byte(strings.Repeat("a", 11)))
	}))
	defer srv.Close()
	f := testFetcher(srv)
	if _, _, err := f.Get(context.Background(), srv.URL, 10); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("want ErrTooLarge, got %v", err)
	}
	body, ctype, err := f.Get(context.Background(), srv.URL, 11)
	if err != nil || len(body) != 11 || ctype != "image/png" {
		t.Fatalf("got %d %q %v", len(body), ctype, err)
	}
}

func TestFetchSendsGenericHeadersOnly(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("User-Agent") != UserAgent || r.Header.Get("Cookie") != "" || r.Header.Get("Referer") != "" {
			w.WriteHeader(400)
		}
	}))
	defer srv.Close()
	if _, _, err := testFetcher(srv).Get(context.Background(), srv.URL, 10); err != nil {
		t.Fatal(err)
	}
}

func TestFetchRedirects(t *testing.T) {
	var srv *httptest.Server
	hops := 0
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/loop":
			hops++
			http.Redirect(w, r, srv.URL+"/loop", http.StatusFound)
		case "/plain":
			http.Redirect(w, r, strings.Replace(srv.URL, "https", "http", 1)+"/ok", http.StatusFound)
		case "/two":
			http.Redirect(w, r, srv.URL+"/ok", http.StatusTemporaryRedirect)
		default:
			w.Write([]byte("ok"))
		}
	}))
	defer srv.Close()
	f := testFetcher(srv)
	if _, _, err := f.Get(context.Background(), srv.URL+"/loop", 10); err == nil || hops > MaxRedirects+1 {
		t.Fatalf("redirect loop must stop after %d hops: %v (%d)", MaxRedirects, err, hops)
	}
	if _, _, err := f.Get(context.Background(), srv.URL+"/plain", 10); err == nil {
		t.Fatal("redirect to http must be refused")
	}
	if b, _, err := f.Get(context.Background(), srv.URL+"/two", 10); err != nil || string(b) != "ok" {
		t.Fatalf("one redirect must be followed: %q %v", b, err)
	}
}

func TestFetchNon200IsAnError(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(424) }))
	defer srv.Close()
	_, _, err := testFetcher(srv).Get(context.Background(), srv.URL, 10)
	var se *StatusError
	if !errors.As(err, &se) || se.Code != 424 {
		t.Fatalf("want StatusError 424, got %v", err)
	}
}
```

- [ ] **Step 2: Run to verify failure**

Run: `go test ./internal/imagesearch/ -run Fetch -v` — Expected: build failure (package/identifiers missing).

- [ ] **Step 3: Implement `fetch.go`**

```go
// Package imagesearch finds background pictures for a production (album covers
// from Cover Art Archive and Deezer, CC pictures from Openverse) on an editor's
// request. Only the production's title and artist leave the API, and every
// request goes through Fetcher: https to public addresses only.
package imagesearch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"syscall"
	"time"
)

const (
	UserAgent    = "karaoke-editor/1 (+local)"
	MaxRedirects = 5
)

var (
	ErrTooLarge = errors.New("response too large")
	errRefused  = errors.New("address refused")
	cgnat       = netip.MustParsePrefix("100.64.0.0/10")
)

// StatusError is a non-200 response; it never carries the URL.
type StatusError struct{ Code int }

func (e *StatusError) Error() string { return fmt.Sprintf("unexpected status %d", e.Code) }

// isPublic reports whether a dialled address is a global unicast public one.
func isPublic(a netip.Addr) bool {
	a = a.Unmap()
	return a.IsGlobalUnicast() && !a.IsPrivate() && !a.IsLoopback() && !a.IsLinkLocalUnicast() &&
		!(a.Is4() && cgnat.Contains(a)) && a != netip.IPv4Unspecified()
}

// Fetcher is a private HTTPS client: no proxy, no cookies, public addresses only.
type Fetcher struct {
	client    *http.Client
	transport *http.Transport
	allowAddr func(netip.Addr) bool
}

func NewFetcher() *Fetcher {
	f := &Fetcher{allowAddr: isPublic}
	dialer := &net.Dialer{Timeout: 10 * time.Second, Control: func(_, address string, _ syscall.RawConn) error {
		ap, err := netip.ParseAddrPort(address)
		if err != nil || !f.allowAddr(ap.Addr()) {
			return errRefused
		}
		return nil
	}}
	f.transport = &http.Transport{
		Proxy:                 nil, // a proxy would bypass the dial check
		DialContext:           dialer.DialContext,
		ForceAttemptHTTP2:     true,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 15 * time.Second,
		MaxIdleConns:          10,
		IdleConnTimeout:       60 * time.Second,
	}
	f.client = &http.Client{Transport: f.transport, Timeout: 20 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) > MaxRedirects {
				return errors.New("too many redirects")
			}
			return checkURL(req.URL)
		}}
	return f
}

func checkURL(u *url.URL) error {
	if u.Scheme != "https" || u.User != nil || u.Hostname() == "" || (u.Port() != "" && u.Port() != "443" && !testPort(u)) {
		return errors.New("only https URLs on port 443 are fetched")
	}
	return nil
}
```

Note on `testPort`: `httptest` servers listen on random ports. Add a package variable `var allowAnyPort = false` that tests set to `true` in an `init()` inside a `_test.go` file (`func init() { allowAnyPort = true }` in `fetch_test.go`), and `func testPort(u *url.URL) bool { return allowAnyPort }`. Production code never sets it. Then:

```go
// Get fetches rawURL and returns at most limit bytes; a longer body is ErrTooLarge.
func (f *Fetcher) Get(ctx context.Context, rawURL string, limit int64) ([]byte, string, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, "", errors.New("invalid URL")
	}
	if err := checkURL(u); err != nil {
		return nil, "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, "", errors.New("invalid URL")
	}
	req.Header.Set("User-Agent", UserAgent)
	resp, err := f.client.Do(req)
	if err != nil {
		return nil, "", errors.New("request failed") // never wrap: url.Error carries the URL
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, "", &StatusError{Code: resp.StatusCode}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, "", errors.New("read failed")
	}
	if int64(len(body)) > limit {
		return nil, "", ErrTooLarge
	}
	return body, resp.Header.Get("Content-Type"), nil
}
```

- [ ] **Step 4: Run tests** — `go test ./internal/imagesearch/ -v` — Expected: PASS. Also `go vet ./internal/imagesearch/`.

- [ ] **Step 5: Commit** — `git add internal/imagesearch && git commit -m "feat(imagesearch): public-address-only https fetcher"` (+ Co-Authored-By line).

---

### Task 2: Signed candidate tokens

**Files:**
- Create: `internal/imagesearch/token.go`
- Test: `internal/imagesearch/token_test.go`

- [ ] **Step 1: Write the failing tests**

```go
package imagesearch

import (
	"strings"
	"testing"
	"time"
)

func TestTokenRoundTrip(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	s := NewSigner([]byte("0123456789abcdef0123456789abcdef"), func() time.Time { return now })
	in := Pick{Production: "p1", Source: SourceOpenverse, URL: "https://x.example/a.jpg", Title: "t", Credit: "c", License: "by", Landing: "https://x.example/p"}
	tok := s.Sign(in)
	out, err := s.Verify(tok, "p1")
	if err != nil || out != in {
		t.Fatalf("got %+v %v", out, err)
	}
}

func TestTokenRejects(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	clock := func() time.Time { return now }
	s := NewSigner([]byte("0123456789abcdef0123456789abcdef"), clock)
	tok := s.Sign(Pick{Production: "p1", Source: SourceDeezer, URL: "https://x.example/a.jpg"})
	if _, err := s.Verify(tok, "p2"); err == nil {
		t.Error("another production must be refused")
	}
	parts := strings.SplitN(tok, ".", 2)
	if _, err := s.Verify(parts[0]+"x."+parts[1], "p1"); err == nil {
		t.Error("tampered payload must be refused")
	}
	other := NewSigner([]byte("ffffffffffffffffffffffffffffffff"), clock)
	if _, err := other.Verify(tok, "p1"); err == nil {
		t.Error("another key must be refused")
	}
	for _, bad := range []string{"", ".", "a", "a.b.c", "!!.!!"} {
		if _, err := s.Verify(bad, "p1"); err == nil {
			t.Errorf("%q must be refused", bad)
		}
	}
	now = now.Add(TokenTTL + time.Second)
	if _, err := s.Verify(tok, "p1"); err == nil {
		t.Error("expired token must be refused")
	}
}
```

- [ ] **Step 2: Run** — `go test ./internal/imagesearch/ -run Token -v` — Expected: FAIL (undefined).

- [ ] **Step 3: Implement `token.go`**

```go
package imagesearch

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

const TokenTTL = 30 * time.Minute

const (
	SourceCoverArtArchive = "coverartarchive"
	SourceDeezer          = "deezer"
	SourceOpenverse       = "openverse"
)

// Pick is what a candidate token carries to background-pick.
type Pick struct {
	Production string `json:"p"`
	Source     string `json:"s"`
	URL        string `json:"u"`
	Title      string `json:"t"`
	Credit     string `json:"c"`
	License    string `json:"l"`
	Landing    string `json:"g"`
}

type tokenPayload struct {
	V int `json:"v"`
	Pick
	E int64 `json:"e"`
}

var ErrInvalidToken = errors.New("invalid token")

type Signer struct {
	key []byte
	now func() time.Time
}

func NewSigner(key []byte, now func() time.Time) *Signer {
	if now == nil {
		now = time.Now
	}
	return &Signer{key: key, now: now}
}

// RandomKey is a fresh per-process signing key; tokens die with the process.
func RandomKey() []byte {
	k := make([]byte, 32)
	if _, err := rand.Read(k); err != nil {
		panic(err)
	}
	return k
}

func (s *Signer) mac(b []byte) []byte {
	m := hmac.New(sha256.New, s.key)
	m.Write(b)
	return m.Sum(nil)
}

func (s *Signer) Sign(p Pick) string {
	b, _ := json.Marshal(tokenPayload{V: 1, Pick: p, E: s.now().Add(TokenTTL).Unix()})
	enc := base64.RawURLEncoding
	return enc.EncodeToString(b) + "." + enc.EncodeToString(s.mac(b))
}

func (s *Signer) Verify(token, production string) (Pick, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 2 {
		return Pick{}, ErrInvalidToken
	}
	enc := base64.RawURLEncoding
	b, err1 := enc.DecodeString(parts[0])
	sig, err2 := enc.DecodeString(parts[1])
	if err1 != nil || err2 != nil || !hmac.Equal(sig, s.mac(b)) {
		return Pick{}, ErrInvalidToken
	}
	var p tokenPayload
	if json.Unmarshal(b, &p) != nil || p.V != 1 || p.Production != production || s.now().Unix() > p.E {
		return Pick{}, ErrInvalidToken
	}
	return p.Pick, nil
}
```

- [ ] **Step 4: Run** — `go test ./internal/imagesearch/ -v` — PASS.
- [ ] **Step 5: Commit** — `feat(imagesearch): signed candidate tokens`.

---

### Task 3: Source clients and search orchestration

**Files:**
- Create: `internal/imagesearch/sources.go`, `internal/imagesearch/search.go`
- Test: `internal/imagesearch/sources_test.go`, `internal/imagesearch/search_test.go`, fixtures under `internal/imagesearch/testdata/` (`musicbrainz.json`, `deezer.json`, `openverse.json`, `thumb.jpg` — a tiny valid JPEG generated in the test with `image/jpeg` instead of a binary fixture is fine).

**Types (exact):**

```go
// Candidate is one picture offered to the editor (JSON as in the spec).
type Candidate struct {
	Token      string `json:"token"`
	Source     string `json:"source"`
	Thumbnail  string `json:"thumbnail"` // data: URL
	Width      int    `json:"width"`
	Height     int    `json:"height"`
	Title      string `json:"title"`
	Credit     string `json:"credit"`
	License    string `json:"license"`
	LandingURL string `json:"landing_url"`
}

// found is a source result before its thumbnail is fetched and it is signed.
type found struct {
	source, thumbURL, fullURL, title, credit, license, landing string
	width, height                                              int
	dedupeKey                                                  string
}

type Results struct {
	Album   []Candidate `json:"album"`
	ByTitle []Candidate `json:"by_title"`
}

// Endpoints are the API base URLs; production uses DefaultEndpoints.
type Endpoints struct{ MusicBrainz, CoverArt, Deezer, Openverse string }

var DefaultEndpoints = Endpoints{
	MusicBrainz: "https://musicbrainz.org",
	CoverArt:    "https://coverartarchive.org",
	Deezer:      "https://api.deezer.com",
	Openverse:   "https://api.openverse.org",
}

type Searcher struct {
	fetch  *Fetcher
	signer *Signer
	ep     Endpoints
	mbGate *gate // spaces MusicBrainz requests by MBInterval process-wide
}

func NewSearcher(f *Fetcher, s *Signer, ep Endpoints) *Searcher

// Search runs the sources in order within SearchBudget. It returns
// ErrUnavailable only when every source failed.
func (s *Searcher) Search(ctx context.Context, production, title, artist string) (Results, error)

const (
	MaxAlbum, MaxByTitle = 4, 4
	SearchBudget         = 20 * time.Second
	MBInterval           = 1100 * time.Millisecond
	MaxJSONBytes         = 2 << 20
	MaxThumbBytes        = 64 << 10
	MaxTitleRunes        = 200
)

var ErrUnavailable = errors.New("image search unavailable")
```

`gate` is a mutex + last-time with an injectable `now`/`sleep` (`func(ctx context.Context, d time.Duration) error`) so tests assert spacing without sleeping.

**Behaviour to implement (exactly as the spec "Search" section):**

1. `luceneQuote(s string) string` wraps in double quotes after backslash-escaping `\ + - ! ( ) { } [ ] ^ " ~ * ? : / & |`. MusicBrainz URL: `{MB}/ws/2/recording/?query=<url-escaped: recording:"t" AND artist:"a">&limit=10&fmt=json` (artist clause omitted when blank). Parse `recordings[].score` and `recordings[].releases[].release-group.id` / `.title`; keep score ≥ 80; dedupe group ids in order; thumbnail `{CoverArt}/release-group/<id>/front-250`, full `/front-1200`, landing `https://musicbrainz.org/release-group/<id>`, width/height 1200 (CAA does not report size; 0 is also acceptable but use 1200 as the requested size). A group whose thumbnail fetch returns 404 is skipped and does not count.
2. Deezer URL: `{Deezer}/search?q=<url-escaped: artist:"a" track:"t">&limit=10`. Parse `data[].album.{title,cover_medium,cover_xl,md5_image,id}`; dedupe by `md5_image` and by lower-cased title against already chosen album candidates; landing `https://www.deezer.com/album/<id>`; width/height 1000. Fill until `MaxAlbum` album candidates in total.
3. Openverse URL: `{Openverse}/v1/images/?q=<title>&license=cc0,pdm,by,by-sa,by-nc,by-nc-sa&size=medium,large&mature=false&page_size=10`. Parse `results[].{title,url,thumbnail,width,height,creator,license,license_version,foreign_landing_url}`; drop results whose license is not in the allowed set (defence in depth), whose `url` is not https, or whose thumbnail fetch fails. `credit = creatorOr("неизвестный автор") + " · " + licenseLabel(license, version)` where `licenseLabel`: `cc0`→`CC0`, `pdm`→`Public Domain`, others → `"CC " + strings.ToUpper(license) + " " + version` (trim trailing space when version empty).
4. Every text field goes through `clean(s, MaxTitleRunes)`: drop control and format (Cf) characters, collapse whitespace, trim, truncate by runes. Landing URLs that are not https become "".
5. Thumbnails: `fetch.Get(thumbURL, MaxThumbBytes)`; MIME by `http.DetectContentType` must be `image/jpeg` or `image/png` else drop; `data:<mime>;base64,<...>`.
6. A source's network/parse error is logged as `imagesearch: <source> failed: <err>` (no title) and the source is skipped. `ErrUnavailable` only if all three sources errored (empty results without errors are a normal empty answer).
7. The whole search runs under `context.WithTimeout(ctx, SearchBudget)`.

- [ ] **Step 1: Write failing tests** in `sources_test.go` / `search_test.go` using one `httptest.NewTLSServer` with a mux serving `/ws/2/recording/`, `/release-group/{id}/front-250`, `/search`, `/v1/images/`, `/thumb/{n}` and real tiny JPEG bytes (encode a 2×2 `image.NewRGBA` with `image/jpeg` in a helper). Build the searcher with `NewSearcher(testFetcher(srv), NewSigner(key, clock), Endpoints{srv.URL, srv.URL, srv.URL, srv.URL})`. Required cases:
   - `TestLuceneQuote`: `luceneQuote(`AC/DC: "Back"`)` == `"AC\/DC\: \"Back\""`.
   - MusicBrainz query string received by the server equals `recording:"Город" AND artist:"Аквариум"` (decode `r.URL.Query().Get("query")`) and without artist equals `recording:"Город"`.
   - Score filter: a recording with score 79 contributes nothing; duplicates of a release group appear once; a 404 thumbnail group is skipped.
   - Deezer fills remaining album slots, dedupes by `md5_image` and by album title already returned by CAA; total album ≤ 4.
   - Openverse: `by-nd` result dropped; result with failing thumbnail (handler returns 424) dropped; credit labels `CC BY-SA 3.0`, `CC0`, `Public Domain`, creator missing → `неизвестный автор · CC BY 2.0`.
   - Candidate tokens verify with `signer.Verify(tok, production)` and carry the full URL, source, credit, licence, landing.
   - Thumbnail that is HTML (not an image) is dropped; thumbnail larger than 64 KiB dropped.
   - One source returning 500 still yields the others; all three failing → `ErrUnavailable`; all three empty → empty `Results` with non-nil empty slices (JSON `[]`, not `null`), nil error.
   - `gate`: two MusicBrainz calls are spaced by `MBInterval` (assert via injected sleep recording the requested duration).
   - Control characters in titles are removed and titles are truncated to 200 runes.
- [ ] **Step 2: Run** — `go test ./internal/imagesearch/ -v` — FAIL.
- [ ] **Step 3: Implement** `sources.go` (one function per source returning `[]found, error`) and `search.go` (`Search`, thumbnails, signing). Keep each source function under ~60 lines.
- [ ] **Step 4: Run** — PASS; `go vet ./internal/imagesearch/`.
- [ ] **Step 5: Commit** — `feat(imagesearch): album cover and openverse sources`.

---

### Task 4: Store found covers (storage Put, migration, productions)

**Files:**
- Create: `migrations/000011_cover_sources.sql`
- Modify: `internal/storage/s3.go` (add `Put`), `internal/productions/service.go` (`ObjectStore` gains `Put`), every fake implementing `ObjectStore` in `internal/productions/*_test.go` (add a `Put` method), `internal/productions/cover.go`, `internal/productions/repository.go`, `internal/productions/model.go` (API interface)
- Test: `internal/productions/cover_test.go` (unit with fakes), `internal/productions/repository_integration_test.go` or the existing integration file for covers (DB)

- [ ] **Step 1: Migration** (write it first; integration tests depend on it)

```sql
-- +goose Up
-- Where a cover found by background search came from: shown in the editor and,
-- for Openverse pictures, drawn as attribution on the published picture.
CREATE TABLE cover_sources (
    asset_id    uuid PRIMARY KEY REFERENCES assets(id) ON DELETE CASCADE,
    source      text NOT NULL CHECK (source IN ('coverartarchive', 'deezer', 'openverse')),
    title       text NOT NULL,
    credit      text NOT NULL,
    license     text NOT NULL,
    landing_url text NOT NULL,
    created_at  timestamptz NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE IF EXISTS cover_sources;
```

Apply to the test DB: `go run ./cmd/api -migrate-only` with the sqtest env.

- [ ] **Step 2: `S3.Put`** in `internal/storage/s3.go`:

```go
// Put writes a small object (the API's own server-side downloads only).
func (s *S3) Put(ctx context.Context, key, contentType string, body []byte) error {
	_, err := s.client.PutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String(s.bucket), Key: aws.String(key), ContentType: aws.String(contentType),
		Body: bytes.NewReader(body), ContentLength: aws.Int64(int64(len(body))),
	})
	return err
}
```

Match the field names used by the other methods in that file (`s.client`, `s.bucket` — check and adapt). Add `Put(ctx context.Context, key, contentType string, body []byte) error` to `productions.ObjectStore`; add `Put` to the test fakes (store bytes in their map).

- [ ] **Step 3: Write failing unit tests** in `cover_test.go`:
   - `TestAttachFoundCoverStoresAssetAndSource`: valid 4×3 PNG bytes → `CoverResult.Created == true`, object put at `CoverFinalKey(pid, sha, "image/png")`, repo received `coverSource{Source:"openverse", Title, Credit, License, Landing}`.
   - Same bytes again → `Created == false`, no second `Put` (the repository reports an existing asset), source upserted.
   - JPEG detected even when caller passes no MIME (service sniffs with `http.DetectContentType`); GIF/HTML bytes → `errInvalidImage`; > `MaxCoverBytes` → `errImageTooLarge`.
   - Forbidden/unknown production → the same errors as `CompleteCoverUpload` (`s.load`).

New service method (in `cover.go`):

```go
// FoundCover is a picture downloaded by background search (imagesearch).
type FoundCover struct {
	Bytes                                  []byte
	Source, Title, Credit, License, Landing string
}

// CoverSource describes where a found cover came from.
type CoverSource struct {
	Source     string `json:"source"`
	Title      string `json:"title"`
	Credit     string `json:"credit"`
	License    string `json:"license"`
	LandingURL string `json:"landing_url"`
}

// AttachFoundCover verifies a downloaded picture and attaches it like an
// uploaded cover (assets row of kind 'cover', content-addressed key, a consumed
// cover_uploads row so the cover list keeps working) plus its cover_sources row.
func (s *Service) AttachFoundCover(ctx context.Context, actor auth.User, id string, in FoundCover) (CoverResult, error)
```

Steps inside: `s.load` (same authorization as uploads) → size check → `mime := http.DetectContentType(in.Bytes)` must be a key of `coverExts` → `checkImage` → sha256 → `finalKey := CoverFinalKey(...)` → `repo.attachFoundCover(ctx, foundAttachment{ProductionID, FinalKey, MIME, SHA256, Size, Width, Height, RequestedBy: actor.ID, Source: CoverSource{...}, Put: func(ctx) error { return s.store.Put(ctx, finalKey, mime, in.Bytes) }})`.

Repository `attachFoundCover`, one transaction (mirror `completeCover`):
1. `pg_advisory_xact_lock(hashtextextended($finalKey, 0))`.
2. Select an existing asset by `storage_key`, production, kind `cover`. If none: call `Put`, then `INSERT INTO assets (production_id, kind, storage_key, mime, size_bytes, sha256) VALUES (..., 'cover', ...) RETURNING id, created_at`.
3. Insert a consumed `cover_uploads` row for this asset unless one with `asset_id` and non-null width already exists. Read `migrations/000006_cover_uploads.sql` for the exact column list and CHECK constraints and satisfy them (ticket id `gen_random_uuid()`, `key` = final key, `mime`, `declared_size` = size, `requested_by` = actor, `consumed_at = now()`, `sha256`, `asset_id`, `width`, `height`). If a CHECK makes this impossible, instead change `listCovers` to take width/height from a new nullable `width`/`height` pair in `cover_sources`… — prefer the first option; report which you used.
4. `INSERT INTO cover_sources (...) VALUES (...) ON CONFLICT (asset_id) DO UPDATE SET source=EXCLUDED.source, title=EXCLUDED.title, credit=EXCLUDED.credit, license=EXCLUDED.license, landing_url=EXCLUDED.landing_url`.

- [ ] **Step 4: List with source.** `ListedCover` gains `Source *CoverSource \`json:"source,omitempty"\``; `listCovers` adds `LEFT JOIN cover_sources cs ON cs.asset_id = a.id` and fills it when present.
- [ ] **Step 5: Integration test** (skips without `KARAOKE_TEST_DATABASE_URL`): attach the same found cover twice → one `assets` row, one `cover_sources` row, `listCovers` returns it once with width/height and `source`; an uploaded cover lists with `source` absent.
- [ ] **Step 6: Run** — `go test ./internal/productions/ ./internal/storage/ -v` with the test env — PASS.
- [ ] **Step 7: Commit** — `feat(productions): attach covers found by background search`.

---

### Task 5: Handler, config and wiring

**Files:**
- Create: `internal/imagesearch/handler.go`, `internal/imagesearch/handler_test.go`
- Modify: `internal/config/config.go` (+ its test), `internal/httpapi/router.go`, `cmd/api/main.go`, `deploy/docker-compose.yml`

Copy the structure of `internal/lyricsref/handler.go` (read it fully first): problem body `{"code","message"}` with `Cache-Control: no-store`, `auth.RequireEditor`, per-user limiter.

```go
type ProductionReader interface {
	Get(ctx context.Context, actor auth.User, id string) (productions.Production, error)
}
type CoverAttacher interface {
	AttachFoundCover(ctx context.Context, actor auth.User, id string, in productions.FoundCover) (productions.CoverResult, error)
}
type Finder interface { // *Searcher
	Search(ctx context.Context, production, title, artist string) (Results, error)
}
type Options struct {
	Enabled     bool
	Finder      Finder
	Signer      *Signer
	Fetcher     *Fetcher
	Productions ProductionReader
	Covers      CoverAttacher
	MinInterval time.Duration // default 5s
	Now         func() time.Time
}
func NewHandler(o Options) *Handler
func (h *Handler) Register(mux *http.ServeMux)
```

Routes:
- `GET /v1/image-search/status` → `{"enabled": bool}`.
- `POST /v1/productions/{id}/background-search` → checks in the spec's order; success `200 Results`. The rate limit applies to search only.
- `POST /v1/productions/{id}/background-pick` body `{"token": string}` (max 8 KiB body, unknown fields rejected → 400 `invalid_request`) → disabled 404 → `Signer.Verify` (400 `invalid_token`) → production visible (404 `not_found`) → `Fetcher.Get(pick.URL, productions.MaxCoverBytes)` (`ErrTooLarge` → 422 `image_too_large`; any other error → 502 `image_download_failed`) → `Covers.AttachFoundCover` (map `invalid_image`/`image_too_large` problems through unchanged; reuse the productions error-to-status mapping if exported, otherwise map those two codes to 422) → 201 when created else 200, body `{"cover": Cover, "created": bool, "source": CoverSource}`.

- [ ] **Step 1: Failing handler tests** with fakes for Finder/ProductionReader/CoverAttacher and an `httptest` TLS image server + `testFetcher` (Task 1 helper, same package): status enabled/disabled; search disabled 404 `image_search_disabled`; unauthenticated 401; foreign production 404; second search within 5 s → 429 with `Retry-After`; finder `ErrUnavailable` → 502 `image_search_unavailable`; finder receives production title/artist; pick with tampered token 400; pick of another production's token 400; pick downloads, calls attacher with bytes and the token's source/title/credit/license/landing, returns 201; download 404 → 502 `image_download_failed`; oversize → 422 `image_too_large`; empty results serialise as `{"album":[],"by_title":[]}`.
- [ ] **Step 2: Run** — FAIL. **Step 3: Implement.** **Step 4: Run** — PASS.
- [ ] **Step 5: Config.** `ImageSearchEnabled bool` from `IMAGE_SEARCH_ENABLED` parsed exactly like `LYRICS_SEARCH_ENABLED` (""/false/true, else error). Add a config test case for `true`, `""` and an invalid value.
- [ ] **Step 6: Wiring.** `router.go`: `ImageSearch *imagesearch.Handler` in `Dependencies`, registered like `LyricsSearch`. `main.go`:

```go
fetcher := imagesearch.NewFetcher()
signer := imagesearch.NewSigner(imagesearch.RandomKey(), nil)
var finder imagesearch.Finder
if cfg.ImageSearchEnabled {
	finder = imagesearch.NewSearcher(fetcher, signer, imagesearch.DefaultEndpoints)
	log.Printf("api: background image search enabled")
}
imageSearch := imagesearch.NewHandler(imagesearch.Options{Enabled: cfg.ImageSearchEnabled, Finder: finder,
	Signer: signer, Fetcher: fetcher, Productions: productionSvc, Covers: productionSvc})
```

`docker-compose.yml` api env: `IMAGE_SEARCH_ENABLED: ${KARAOKE_IMAGE_SEARCH_ENABLED:-false}` next to the lyrics settings.
- [ ] **Step 7:** `go vet ./... && go test ./internal/... ./cmd/...` (test env) — PASS. `docker compose -f deploy/docker-compose.yml config -q` with a dummy env file — valid.
- [ ] **Step 8: Commit** — `feat(api): background image search endpoints`.

---

### Task 6: `cover_style` contract, render job style/credit, renderer version

**Files:**
- Modify: `contracts/visualizer.schema.json`, `web/src/editor/types.ts` (regenerated), `web/src/editor/lyricsReducer.ts` (`validateVisualizer`), `internal/packages/service.go`, `internal/packages/repository.go`, `internal/config/config.go`, `deploy/docker-compose.yml`, `README.md`, plus tests: contracts testdata/tests in Go (`internal/contracts`), `internal/packages/*_test.go`, `web/src/editor/lyricsReducer.test.ts` (or wherever `validateVisualizer` is tested), worker `worker/tests` that validate visualizers if any reject unknown keys.

- [ ] **Step 1: Schema.** Add to `properties`: `"cover_style": {"type": "string", "enum": ["image", "overlay"]}`. Add Go contract test cases: `cover_style: "overlay"` valid, `"blur"` invalid. Worker: `domain.validate_visualizer` uses the same schema via `contracts.py` — add a worker test that `overlay` validates and `"blur"` fails.
- [ ] **Step 2: Web types.** Regenerate inside Docker (the worktree is mounted read-only there) and write the output on the host with LF endings, from Git Bash in the worktree root:

```bash
S=/c/Users/bob09/AppData/Local/Temp/claude/4ad9dc71544df1f0/68654c55-58fc-46bb-b70c-0e677ef33002/scratchpad
$S/webtest.sh 'D:/Project/Karaoke/.worktrees/background-search' 'npm run generate:contracts >/dev/null 2>&1 && cat src/editor/types.ts' > web/src/editor/types.ts
git ls-files --eol web/src/editor/types.ts   # must show w/lf
git diff web/src/editor/types.ts             # only the cover_style line added
```

The Visualizer interface must gain exactly `cover_style?: 'image' | 'overlay'`. The API Docker build verifies the file byte-for-byte.
- [ ] **Step 3: `validateVisualizer`** accepts absent/`image`/`overlay`, rejects other values; tests for each.
- [ ] **Step 4: Render job.** In `packages.plan`, parse `cover_style` alongside `cover_asset`. `coverAsset` gains `Style string \`json:"style"\`` and `Credit string \`json:"credit"\``. `Style` = `"overlay"` only if the document says overlay and a cover asset is set, else `"image"`. `Credit` = `cover_sources.credit` for that asset when `source = 'openverse'`, else `""` — extend the `coverOf` query with `LEFT JOIN cover_sources`. Add `cover_style` and `cover_credit` to `configInput` so the render config hash changes. Tests: overlay with an Openverse cover → job input cover `{..., "style":"overlay","credit":"A · CC BY 2.0"}`; overlay without cover_asset → `cover: null`; image style → `"style":"image","credit":""` for an uploaded cover; config hash differs between image and overlay.
- [ ] **Step 5: Renderer version** default `karaoke-render-3` in `internal/config/config.go`, `internal/packages/service.go` (`DefaultRendererVersion`), `deploy/docker-compose.yml`, `README.md`; update tests that assert `karaoke-render-2`.
- [ ] **Step 6: Run** Go tests (test env), worker tests, web tests for the changed files — PASS.
- [ ] **Step 7: Commit** — `feat(contracts): visualizer cover_style; render job carries cover style and credit`.

---

### Task 7: Worker overlay cover and frame background

**Files:**
- Modify: `worker/karaoke_worker/cover.py`, `worker/karaoke_worker/adapters/video.py`, `worker/karaoke_worker/render.py`
- Test: `worker/tests/test_cover.py` (existing cover tests file — find it with `rg -l render_cover worker/tests`), `worker/tests/test_video.py` (or the existing video adapter test file), `worker/tests/test_render*.py`

Read `cover.py` fully first and reuse its helpers (`ray_lengths`, `_draw_wave`, `title_layout`, `_load`, `_font_path`, `_ellipsize`, `rotate_hue`, constants).

**API (exact):**

```python
CREDIT_SIZE = 14          # cover, px at 1x
FRAME_CREDIT_SIZE = 16    # frame, px
SCRIM_TOP_RIGHT, SCRIM_BOTTOM_LEFT = 0.25, 0.80
FRAME_BLUR_RADIUS, FRAME_DIM = 24, 0.55

def render_overlay_cover(image: Path, wav: Path, out: Path, *, visualizer: Mapping[str, Any], title: str,
                         artist: str | None, credit: str, font_dir: Path) -> Path: ...

def frame_background(image: Path, out: Path, *, visualizer: Mapping[str, Any], credit: str,
                     font_dir: Path) -> Path: ...
```

Behaviour exactly as the spec ("Worker rendering"). Refactor `render_cover` so the wave and the title/artist block are drawn by one shared private function used by both renderers (no copy-paste of layout). The image is opened with Pillow (`Image.open` + `.convert("RGB")`, `ImageOps.exif_transpose`), cover-cropped with `ImageOps.fit(img, size, Image.LANCZOS, centering=(0.5, 0.5))`. Any Pillow error opening the image → `StageError("encode_failed", "Cover image cannot be read", False)`. The frame background is saved as PNG 1280×720 RGB.

`video.visualizer_command(audio, cover, out, visualizer, *, duration_ms, background: Path | None = None)`: with `background`, input 0 becomes `["-loop", "1", "-framerate", str(FPS), "-t", seconds, "-i", str(background)]` instead of the `lavfi color` input; the filter graph string is otherwise identical.

`render._cover` returns `tuple[Path, Path | None]` (cover, frame background). For `cover is None` → generated cover, `None`. For `style == "image"` (or missing, for old jobs) → today's FFmpeg letterbox, `None`. For `style == "overlay"` → download as today, `render_overlay_cover(...)` to `dest`, `frame_background(...)` to `dest.with_name("frame.png")`. Any other `style` value → `StageError("invalid_input", "Unknown cover style", False)`. `_final_video` takes `background` and passes it to `visualizer_command`; source videos ignore it. Keep the `encode_failed` "No cover image was produced" check.

- [ ] **Step 1: Failing tests:**
  - overlay cover: output 720×720 JPEG; deterministic (two renders byte-identical); the bottom-left region is darker than the same region of the source image (scrim); with a red source image the top-right corner pixel stays reddish (`r > g` and `r > b`); with `credit="A · CC BY 2.0"` the bottom-right 200×24 region differs from a render with `credit=""`; unreadable image file → `encode_failed`.
  - frame background: 1280×720 PNG; a 1-px checkerboard source becomes smooth (stddev of a central crop much lower than the source's); credit region differs as above.
  - `visualizer_command(..., background=p)` contains `-loop 1` with `-i p` as input 0 and no `color=c=`; without background unchanged (existing test still passes).
  - `_cover`/render: job cover `style: "overlay"` calls the overlay renderer and passes the frame to `visualizer_command`; `style: "image"` and a job without `style` use `cover_from_image_command` and no background; `style: "zzz"` → `invalid_input`.
- [ ] **Step 2: Run** worker tests — FAIL. **Step 3: Implement.** **Step 4: Run full worker suite** — PASS (count must be previous count + new tests; nothing newly skipped).
- [ ] **Step 5: Commit** — `feat(worker): overlay cover and blurred frame background`.

---

### Task 8: Web search panel and style switch

**Files:**
- Create: `web/src/api/imageSearch.ts`, `web/src/api/imageSearch.test.ts`, `web/src/editor/BackgroundSearch.tsx`, `web/src/editor/BackgroundSearch.test.tsx`
- Modify: `web/src/api/productions.ts` (`ListedCover.source?: CoverSource`), `web/src/editor/VisualizerSettings.tsx`, `web/src/editor/VisualizerSettings.test.tsx`, `web/src/editor/editor.css`

Read `web/src/editor/ReferencePanel.tsx`, `web/src/api/lyricsSearch.ts` and `VisualizerSettings.tsx` fully first and follow their patterns (apiFetch, AbortController, error mapping, generation counters).

`imageSearch.ts`:

```ts
export interface BackgroundCandidate { token: string; source: 'coverartarchive' | 'deezer' | 'openverse'; thumbnail: string; width: number; height: number; title: string; credit: string; license: string; landing_url: string }
export interface BackgroundResults { album: BackgroundCandidate[]; by_title: BackgroundCandidate[] }
export interface CoverSource { source: string; title: string; credit: string; license: string; landing_url: string }
export function imageSearchEnabled(signal?: AbortSignal): Promise<boolean>        // GET /v1/image-search/status
export function searchBackgrounds(productionId: string, signal?: AbortSignal): Promise<BackgroundResults> // POST .../background-search, body {}
export function pickBackground(productionId: string, token: string, signal?: AbortSignal): Promise<{ cover: Cover; created: boolean; source: CoverSource }>
```

`BackgroundSearch` props: `{ productionId: string; onPicked: (coverId: string) => void }`. Renders nothing when disabled. Shows the button «Найти фон» and the privacy note «Название и исполнитель будут отправлены в MusicBrainz, Deezer и Openverse.» Busy: button disabled with «Поиск…». Results: headings «Обложка альбома» and «По названию»; each candidate is a `<button>` containing `<img src={thumbnail} alt={`${title} — ${sourceLabel}`}>` and, for Openverse, the credit under it; an empty group shows «Ничего не найдено». Clicking calls `pickBackground`, shows «Сохранение…», then `onPicked(cover.id)`. Errors (role="alert"): 429 «Слишком часто. Подождите несколько секунд.»; `image_search_disabled` → hide panel; `image_search_unavailable`/≥500 «Сервисы поиска недоступны. Попробуйте позже.»; `invalid_token` «Результаты устарели. Найдите снова.»; `image_download_failed` «Не удалось скачать изображение. Выберите другое.»; `invalid_image`/`image_too_large` «Изображение не подходит. Выберите другое.»; network «Нет связи с сервером.».

`VisualizerSettings` changes:
- Mount `<BackgroundSearch productionId onPicked={id => { void loadCovers(); onChange({ ...latest.current, cover_asset: id, cover_style: 'overlay' }) }} />` under the cover choice.
- When a cover is selected: fieldset «Изображение» with radios «Как есть» (`cover_style` removed or `'image'`) and «С графикой» (`'overlay'`).
- Cover list entries with `source` show a line: source label (Cover Art Archive / Deezer / Openverse), title, credit, and a link «Источник» to `landing_url` (`rel="noreferrer noopener" target="_blank"`) when non-empty.
- Preview with overlay: the selected image as background plus a CSS scrim (`linear-gradient(to top right, color-mix(in srgb, var(--cover-bg) 80%, transparent), color-mix(in srgb, var(--cover-bg) 25%, transparent))` where `--cover-bg` = visualizer background) and the existing generated title/wave elements on top.

- [ ] **Step 1: Failing tests:** api module (paths, methods, `{}` body, error propagation); BackgroundSearch (hidden when disabled; renders groups and «Ничего не найдено»; pick calls API with token and `onPicked`; each error message; button disabled while busy); VisualizerSettings (picking sets `cover_asset` + `cover_style: 'overlay'` via `onChange`; style radios toggle `cover_style`; source line and link render for a sourced cover).
- [ ] **Step 2: Run** (Docker Node 22) — FAIL. **Step 3: Implement.** **Step 4: Run full web suite + `npm run build` + `npx tsc -b --noEmit`** — PASS.
- [ ] **Step 5: Commit** — `feat(editor): find a background picture and choose cover style`.

---

### Task 9: Documentation

**Files:** `docs/operations.md`, `docs/model-licenses.md`, `README.md`, `docs/package-format.md` (if it documents `cover.jpg` or the visualizer; find with `rg -l "cover.jpg" docs`).

- [ ] **Step 1:** `operations.md`: a section «Background image search» — setting `IMAGE_SEARCH_ENABLED`, what is sent where (title+artist to MusicBrainz/Deezer, title to Openverse, only on button press), rate limit (1 search / 5 s per user; MusicBrainz 1 req/s), limits table rows (thumbnail 64 KiB, image 10 MiB, 20 s budget, tokens 30 min and lost on API restart), error codes, renderer version `karaoke-render-3`. Update the `## Generated covers` section to mention the overlay style.
- [ ] **Step 2:** `model-licenses.md` (or the licences doc): album covers are copyrighted and used for local non-commercial karaoke at the operator's discretion; Openverse licences allowed and attribution placement; Cover Art Archive/Deezer/Openverse API terms note.
- [ ] **Step 3:** README: env var and renderer version.
- [ ] **Step 4: Commit** — `docs: background image search`.

---

### Task 10: Full verification (stop for the user)

- [ ] **Step 1:** `go vet ./...` and `go test ./...` against the test stack (16433/9200) — all ok.
- [ ] **Step 2:** worker full suite — all pass; report counts.
- [ ] **Step 3:** web full suite + build in Docker Node 22 — all pass; report counts.
- [ ] **Step 4:** API Docker build (`docker compose -p karaoke-sqtest ... build api` or `docker build -f deploy/api.Dockerfile`) passes the generated-types check.
- [ ] **Step 5:** Stop. Report to the user and ask whether to merge and update the stand (enable `KARAOKE_IMAGE_SEARCH_ENABLED=true`, rebuild api and worker). No live search against the real services happens before the user's explicit go-ahead.
