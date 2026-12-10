# Lyrics Reference Text Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Let an editor paste or look up (LRCLIB, explicit button only) the reference lyrics of a song, align them with the Whisper words, preview the changes and apply them as one undoable lyrics edit.

**Architecture:** A new Go package `internal/lyricsref` holds the LRCLIB client and two staff routes; the API reads title and artist from the production itself, so nothing else can leave the server. Alignment (Needleman–Wunsch over normalized words, Whisper timings kept) is a pure TypeScript module; a new `ReferencePanel` in the lyrics section shows candidates, the paste box and the preview, and applies the result through a new `lyrics/replace` reducer action, which the existing autosave stores as a new revision.

**Tech Stack:** Go 1.26 `net/http` (stdlib only), React 19 + TypeScript, Vitest + Testing Library.

**Spec:** `docs/superpowers/specs/2026-12-10-lyrics-reference-text-design.md`. Read it before Task 1.

---

## Ground rules for every task

- Work on a feature branch `feat/lyrics-reference` cut from `chore/project-baseline`. Use a worktree under `.worktrees/` (`.worktrees` is already git-ignored).
- Go tests run on the host: `go test ./internal/<pkg>/`. Use `go vet ./...` before each Go commit.
- **Frontend tests run only in Docker on Node 22; host Node 24 is forbidden.** From the worktree root, run (Git Bash):

  ```bash
  MSYS_NO_PATHCONV=1 docker run --rm -v "$(pwd -W)/web:/src" -w /src node:22-bookworm-slim@sha256:be979e5523c76fa4d5ca4ebd3099078f220aa47ec39c48ad5b5df9314debd6eb sh -c "npm test -- --pool=vmThreads --maxWorkers=2 <FILES>"
  ```

  Replace `<FILES>` with the test file paths relative to `web/`, for example `src/editor/lyricsAlign.test.ts`. Omit `<FILES>` to run everything. The full check, run in Task 11, is `sh -c "npm test -- --pool=vmThreads --maxWorkers=2 && npm run build"`. This command is referred to below as **WEBTEST**.
- Run only one Docker build or test container at a time.
- Commit message trailer on every commit:

  ```
  Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>
  ```

- Never call the real LRCLIB from tests.
- Never log the production title or artist.

## File map

| File | Responsibility |
|---|---|
| `internal/config/config.go` (modify) | `LYRICS_SEARCH_ENABLED`, `LYRICS_SEARCH_URL` |
| `internal/lyricsref/client.go` (create) | `Searcher`, `Candidate`, LRCLIB HTTP client, filtering and ranking |
| `internal/lyricsref/handler.go` (create) | `GET /v1/lyrics-search/status`, `GET /v1/productions/{id}/lyrics-search`, per-user rate limit |
| `internal/httpapi/router.go`, `cmd/api/main.go` (modify) | wiring |
| `deploy/docker-compose.yml`, `.env.example`, `docs/operations.md` (modify) | configuration docs |
| `web/src/api/lyricsSearch.ts` (create) | typed client for the two routes |
| `web/src/editor/lyricsAlign.ts` (create) | parse, normalize, align, build the new document and preview |
| `web/src/editor/lyricsReducer.ts` (modify) | `lyrics/replace` action |
| `web/src/editor/ReferencePanel.tsx` (create) | panel UI |
| `web/src/editor/EditorPage.tsx`, `web/src/editor/editor.css` (modify) | mount and style the panel |

---

### Task 1: Configuration

**Files:**
- Modify: `internal/config/config.go`
- Test: `internal/config/config_test.go`

- [ ] **Step 1: Write the failing test.** In `internal/config/config_test.go`, add these two lines to `setValidEnv` after `t.Setenv("DELETION_JANITOR_INTERVAL", "")`:

```go
	t.Setenv("LYRICS_SEARCH_ENABLED", "")
	t.Setenv("LYRICS_SEARCH_URL", "")
```

Then add after `TestLoadSecureCookies`:

```go
func TestLoadLyricsSearch(t *testing.T) {
	setValidEnv(t)
	cfg, err := Load()
	if err != nil || cfg.LyricsSearchEnabled || cfg.LyricsSearchURL != "https://lrclib.net" {
		t.Fatalf("default enabled=%v url=%q err=%v", cfg.LyricsSearchEnabled, cfg.LyricsSearchURL, err)
	}
	t.Setenv("LYRICS_SEARCH_ENABLED", "true")
	if cfg, err := Load(); err != nil || !cfg.LyricsSearchEnabled {
		t.Fatalf("true: %v %v", cfg.LyricsSearchEnabled, err)
	}
	t.Setenv("LYRICS_SEARCH_ENABLED", "yes")
	if _, err := Load(); err == nil {
		t.Fatal("invalid LYRICS_SEARCH_ENABLED accepted")
	}
	t.Setenv("LYRICS_SEARCH_ENABLED", "false")
	for _, ok := range []string{"https://lrclib.net", "https://lyrics.example/base", "http://127.0.0.1:9999", "http://localhost:8080", "http://[::1]:1"} {
		t.Setenv("LYRICS_SEARCH_URL", ok)
		if cfg, err := Load(); err != nil || cfg.LyricsSearchURL != ok {
			t.Fatalf("%q rejected: %v", ok, err)
		}
	}
	for _, bad := range []string{"http://lrclib.net", "ftp://lrclib.net", "lrclib.net", "https://user:pw@lrclib.net", "https://lrclib.net/?q=1", "https://lrclib.net/#x", "https://"} {
		t.Setenv("LYRICS_SEARCH_URL", bad)
		if _, err := Load(); err == nil {
			t.Fatalf("%q accepted", bad)
		}
	}
}
```

- [ ] **Step 2: Run it.** Run `go test ./internal/config/ -run TestLoadLyricsSearch`. Expected: FAIL to compile with `cfg.LyricsSearchEnabled undefined`.

- [ ] **Step 3: Implement.** In `internal/config/config.go`:

Add to the `Config` struct after `DeletionJanitorInterval time.Duration`:

```go
	// LyricsSearchEnabled turns on the editor's reference lyrics search
	// (LYRICS_SEARCH_ENABLED, default false). When on, the API sends the
	// production title and artist, and nothing else, to LyricsSearchURL, and
	// only when an editor presses the search button.
	LyricsSearchEnabled bool
	// LyricsSearchURL is the LRCLIB-compatible base URL (LYRICS_SEARCH_URL,
	// default https://lrclib.net; http is accepted only on loopback, for tests).
	LyricsSearchURL string
```

In `Load()`, immediately before the `switch v := os.Getenv("WEB_DIST"); v {` block, add:

```go
	switch os.Getenv("LYRICS_SEARCH_ENABLED") {
	case "", "false":
	case "true":
		c.LyricsSearchEnabled = true
	default:
		return Config{}, fmt.Errorf("LYRICS_SEARCH_ENABLED must be true or false")
	}
	c.LyricsSearchURL = withDefault("LYRICS_SEARCH_URL", "https://lrclib.net")
	if err := checkLyricsSearchURL(c.LyricsSearchURL); err != nil {
		return Config{}, err
	}
```

Add this function at the end of the file:

```go
// checkLyricsSearchURL accepts an absolute https URL, or http on a loopback
// host (local fakes), without credentials, query or fragment.
func checkLyricsSearchURL(raw string) error {
	bad := fmt.Errorf("LYRICS_SEARCH_URL must be an https URL (http only on loopback) without credentials, query or fragment")
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" {
		return bad
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		host := u.Hostname()
		if host == "localhost" {
			return nil
		}
		if ip, err := netip.ParseAddr(host); err == nil && ip.IsLoopback() {
			return nil
		}
	}
	return bad
}
```

`url` and `netip` are already imported.

- [ ] **Step 4: Run it.** Run `go test ./internal/config/` and then `go vet ./internal/config/`. Expected: PASS, no vet output.

- [ ] **Step 5: Commit.**

```bash
git add internal/config/config.go internal/config/config_test.go
git commit -m "feat(config): lyrics search switch and LRCLIB base URL

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---

### Task 2: LRCLIB client

**Files:**
- Create: `internal/lyricsref/client.go`
- Test: `internal/lyricsref/client_test.go`

- [ ] **Step 1: Write the failing tests.** Create `internal/lyricsref/client_test.go`:

```go
package lyricsref

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func fakeLRCLIB(t *testing.T, h http.HandlerFunc) (*LRCLIB, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	l, err := NewLRCLIB(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	return l, srv
}

func reply(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}
}

func TestSearchSendsOnlyTitleAndArtist(t *testing.T) {
	var got *http.Request
	l, _ := fakeLRCLIB(t, func(w http.ResponseWriter, r *http.Request) {
		got = r.Clone(context.Background())
		reply(`[]`)(w, r)
	})
	if _, err := l.Search(context.Background(), "Желтый лист", "Группа", 0); err != nil {
		t.Fatal(err)
	}
	if got.Method != http.MethodGet || got.URL.Path != "/api/search" {
		t.Fatalf("request %s %s", got.Method, got.URL.Path)
	}
	q := got.URL.Query()
	if len(q) != 2 || q.Get("track_name") != "Желтый лист" || q.Get("artist_name") != "Группа" {
		t.Fatalf("query %v", q)
	}
	allowed := map[string]bool{"User-Agent": true, "Accept": true, "Accept-Encoding": true}
	for k := range got.Header {
		if !allowed[k] {
			t.Fatalf("unexpected header %s", k)
		}
	}
	if got.Header.Get("User-Agent") != UserAgent {
		t.Fatalf("User-Agent %q", got.Header.Get("User-Agent"))
	}
}

func TestSearchWithoutArtistSendsOnlyTitle(t *testing.T) {
	var query map[string][]string
	l, _ := fakeLRCLIB(t, func(w http.ResponseWriter, r *http.Request) {
		query = r.URL.Query()
		reply(`[]`)(w, r)
	})
	if _, err := l.Search(context.Background(), "Song", "  ", 0); err != nil {
		t.Fatal(err)
	}
	if len(query) != 1 || query["track_name"][0] != "Song" {
		t.Fatalf("query %v", query)
	}
}

const sample = `[
 {"id":1,"trackName":"Song","artistName":"Band","albumName":"A","duration":200.4,"instrumental":false,"plainLyrics":"line one\r\nline\u0007 two","syncedLyrics":"[00:01.00] line one"},
 {"id":2,"trackName":"Inst","artistName":"Band","albumName":"A","duration":200,"instrumental":true,"plainLyrics":null},
 {"id":3,"trackName":"Empty","artistName":"Band","albumName":"A","duration":190,"instrumental":false,"plainLyrics":"   "},
 {"id":4,"trackName":"Close","artistName":"Band\u0000","albumName":"B","duration":181,"instrumental":false,"plainLyrics":"close text"},
 {"id":5,"trackName":"NoDuration","artistName":"Band","albumName":"","duration":null,"instrumental":false,"plainLyrics":"x"}
]`

func TestSearchFiltersCleansAndRanksByDuration(t *testing.T) {
	l, _ := fakeLRCLIB(t, reply(sample))
	got, err := l.Search(context.Background(), "Song", "Band", 180000)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[0].Track != "Close" || got[1].Track != "Song" || got[2].Track != "NoDuration" {
		t.Fatalf("order %+v", got)
	}
	if got[0].Artist != "Band" || *got[0].DurationMS != 181000 {
		t.Fatalf("close %+v", got[0])
	}
	if got[1].PlainLyrics != "line one\nline two" || *got[1].DurationMS != 200400 {
		t.Fatalf("song %+v", got[1])
	}
	if got[2].DurationMS != nil {
		t.Fatalf("no duration %+v", got[2])
	}
}

func TestSearchKeepsLRCLIBOrderWithoutDuration(t *testing.T) {
	l, _ := fakeLRCLIB(t, reply(sample))
	got, err := l.Search(context.Background(), "Song", "Band", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[0].Track != "Song" || got[1].Track != "Close" {
		t.Fatalf("order %+v", got)
	}
}

func TestSearchDropsTooLongLyricsAndCapsCandidates(t *testing.T) {
	var b strings.Builder
	b.WriteString(`[{"trackName":"Long","artistName":"B","albumName":"","duration":1,"instrumental":false,"plainLyrics":"` + strings.Repeat("a", MaxLyricsRunes+1) + `"}`)
	for i := range 7 {
		fmt.Fprintf(&b, `,{"trackName":"T%d","artistName":"B","albumName":"","duration":1,"instrumental":false,"plainLyrics":"x"}`, i)
	}
	b.WriteString(`]`)
	l, _ := fakeLRCLIB(t, reply(b.String()))
	got, err := l.Search(context.Background(), "Song", "B", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != MaxCandidates || got[0].Track != "T0" {
		t.Fatalf("got %d first %q", len(got), got[0].Track)
	}
}

func TestSearchTruncatesLongFields(t *testing.T) {
	long := strings.Repeat("я", MaxFieldRunes+10)
	l, _ := fakeLRCLIB(t, reply(`[{"trackName":"`+long+`","artistName":"B","albumName":"","duration":1,"instrumental":false,"plainLyrics":"x"}]`))
	got, err := l.Search(context.Background(), "Song", "B", 0)
	if err != nil {
		t.Fatal(err)
	}
	if n := len([]rune(got[0].Track)); n != MaxFieldRunes {
		t.Fatalf("track runes %d", n)
	}
}

func TestSearchUnavailable(t *testing.T) {
	cases := map[string]http.HandlerFunc{
		"500": func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) },
		"429": func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTooManyRequests) },
		"bad json": reply(`{"not":"a list"`),
		"too large": func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write(bytes.Repeat([]byte(" "), MaxResponseBytes+1))
		},
	}
	for name, h := range cases {
		t.Run(name, func(t *testing.T) {
			l, _ := fakeLRCLIB(t, h)
			if _, err := l.Search(context.Background(), "Song", "B", 0); !errors.Is(err, ErrUnavailable) {
				t.Fatalf("err %v", err)
			}
		})
	}
}

func TestSearchTimesOut(t *testing.T) {
	l, _ := fakeLRCLIB(t, func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(3 * time.Second):
		}
	})
	l.http.Timeout = 100 * time.Millisecond
	start := time.Now()
	if _, err := l.Search(context.Background(), "Song", "B", 0); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("err %v", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("timeout not applied")
	}
}

func TestSearchRefusesRedirectToAnotherHost(t *testing.T) {
	other := false
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		other = true
		reply(`[]`)(w, r)
	}))
	t.Cleanup(target.Close)
	l, _ := fakeLRCLIB(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/api/search", http.StatusFound)
	})
	if _, err := l.Search(context.Background(), "Song", "B", 0); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("err %v", err)
	}
	if other {
		t.Fatal("followed a redirect to another host")
	}
}

func TestSearchFollowsSameHostRedirect(t *testing.T) {
	l, _ := fakeLRCLIB(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/search" {
			http.Redirect(w, r, "/v2/search", http.StatusFound)
			return
		}
		reply(`[{"trackName":"T","artistName":"B","albumName":"","duration":1,"instrumental":false,"plainLyrics":"x"}]`)(w, r)
	})
	got, err := l.Search(context.Background(), "Song", "B", 0)
	if err != nil || len(got) != 1 {
		t.Fatalf("got %v err %v", got, err)
	}
}

func TestSearchErrorDoesNotLeakTheTitle(t *testing.T) {
	l, srv := fakeLRCLIB(t, reply(`[]`))
	srv.Close()
	_, err := l.Search(context.Background(), "Секретное название", "Группа", 0)
	if !errors.Is(err, ErrUnavailable) || strings.Contains(err.Error(), "Секретное") || strings.Contains(err.Error(), "%D0") {
		t.Fatalf("err %v", err)
	}
}

func TestNewLRCLIBRejectsBadURLs(t *testing.T) {
	for _, bad := range []string{"", "lrclib.net", "ftp://x", "https://u:p@lrclib.net", "https://lrclib.net/?a=1"} {
		if _, err := NewLRCLIB(bad); err == nil {
			t.Fatalf("%q accepted", bad)
		}
	}
}
```

- [ ] **Step 2: Run them.** Run `go test ./internal/lyricsref/`. Expected: FAIL to compile (`undefined: NewLRCLIB`).

- [ ] **Step 3: Implement.** Create `internal/lyricsref/client.go`:

```go
// Package lyricsref looks up reference lyrics (LRCLIB) for the editor. Only a
// production's title and artist ever leave the API, and only when an editor
// presses the search button.
package lyricsref

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	MaxCandidates    = 5
	MaxResponseBytes = 2 << 20
	MaxLyricsRunes   = 20000
	MaxFieldRunes    = 500
	RequestTimeout   = 8 * time.Second
	UserAgent        = "karaoke-editor/1"
	maxRedirects     = 3
	maxItemsRead     = 200
)

// ErrUnavailable covers every failure of the lookup service: network,
// timeout, non-200 status, oversized or malformed response. Its text never
// contains the request URL (which carries the title).
var ErrUnavailable = errors.New("lyrics search unavailable")

// Candidate is one plain-text lyrics match.
type Candidate struct {
	Track       string `json:"track"`
	Artist      string `json:"artist"`
	Album       string `json:"album"`
	DurationMS  *int64 `json:"duration_ms"`
	PlainLyrics string `json:"plain_lyrics"`
}

// Searcher finds candidates by title and artist. durationMS (0 = unknown)
// only orders the result.
type Searcher interface {
	Search(ctx context.Context, title, artist string, durationMS int64) ([]Candidate, error)
}

// LRCLIB queries GET {base}/api/search with a private client: no cookie jar,
// no forwarded headers, redirects only to the same scheme and host.
type LRCLIB struct {
	base *url.URL
	http *http.Client
}

func NewLRCLIB(baseURL string) (*LRCLIB, error) {
	u, err := url.Parse(baseURL)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("lyrics search URL must be an absolute http(s) URL without credentials, query or fragment")
	}
	scheme, host := u.Scheme, u.Host
	transport := http.DefaultTransport.(*http.Transport).Clone()
	return &LRCLIB{base: u, http: &http.Client{
		Timeout:   RequestTimeout,
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxRedirects {
				return errors.New("too many redirects")
			}
			if req.URL.Scheme != scheme || req.URL.Host != host {
				return errors.New("redirect to another host")
			}
			return nil
		},
	}}, nil
}

type lrclibItem struct {
	TrackName    string   `json:"trackName"`
	ArtistName   string   `json:"artistName"`
	AlbumName    string   `json:"albumName"`
	Duration     *float64 `json:"duration"`
	Instrumental bool     `json:"instrumental"`
	PlainLyrics  *string  `json:"plainLyrics"`
}

func (l *LRCLIB) Search(ctx context.Context, title, artist string, durationMS int64) ([]Candidate, error) {
	q := url.Values{}
	q.Set("track_name", title)
	if strings.TrimSpace(artist) != "" {
		q.Set("artist_name", artist)
	}
	u := l.base.JoinPath("api", "search")
	u.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, ErrUnavailable
	}
	req.Header.Set("User-Agent", UserAgent)
	req.Header.Set("Accept", "application/json")
	resp, err := l.http.Do(req)
	if err != nil {
		// The *url.Error text would contain the URL, hence the title.
		return nil, ErrUnavailable
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, ErrUnavailable
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, MaxResponseBytes+1))
	if err != nil || len(body) > MaxResponseBytes {
		return nil, ErrUnavailable
	}
	var items []lrclibItem
	if err := json.Unmarshal(body, &items); err != nil {
		return nil, ErrUnavailable
	}
	return rank(candidates(items), durationMS), nil
}

func candidates(items []lrclibItem) []Candidate {
	out := []Candidate{}
	for i, it := range items {
		if i >= maxItemsRead {
			break
		}
		if it.Instrumental || it.PlainLyrics == nil {
			continue
		}
		text := strings.TrimSpace(cleanLyrics(*it.PlainLyrics))
		if text == "" || utf8.RuneCountInString(text) > MaxLyricsRunes {
			continue
		}
		c := Candidate{Track: cleanField(it.TrackName), Artist: cleanField(it.ArtistName), Album: cleanField(it.AlbumName), PlainLyrics: text}
		if it.Duration != nil && *it.Duration > 0 && *it.Duration < 86400 {
			ms := int64(math.Round(*it.Duration * 1000))
			c.DurationMS = &ms
		}
		out = append(out, c)
	}
	return out
}

// rank orders by distance to durationMS (unknown durations last) when it is
// known, keeping LRCLIB's order otherwise, and keeps MaxCandidates.
func rank(cs []Candidate, durationMS int64) []Candidate {
	if durationMS > 0 {
		dist := func(c Candidate) int64 {
			if c.DurationMS == nil {
				return math.MaxInt64
			}
			d := *c.DurationMS - durationMS
			if d < 0 {
				return -d
			}
			return d
		}
		sort.SliceStable(cs, func(i, j int) bool { return dist(cs[i]) < dist(cs[j]) })
	}
	if len(cs) > MaxCandidates {
		cs = cs[:MaxCandidates]
	}
	return cs
}

// cleanLyrics normalizes line breaks to \n and drops control characters other
// than \n and \t.
func cleanLyrics(s string) string {
	s = strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
}

// cleanField makes a one-line field: control characters become spaces, the
// result is trimmed and cut to MaxFieldRunes.
func cleanField(s string) string {
	s = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s))
	if utf8.RuneCountInString(s) > MaxFieldRunes {
		s = string([]rune(s)[:MaxFieldRunes])
	}
	return s
}
```

- [ ] **Step 4: Run them.** Run `go test ./internal/lyricsref/` and then `go vet ./internal/lyricsref/`. Expected: PASS.

- [ ] **Step 5: Commit.**

```bash
git add internal/lyricsref/client.go internal/lyricsref/client_test.go
git commit -m "feat(lyricsref): LRCLIB client sending only title and artist

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---

### Task 3: Search routes and rate limit

**Files:**
- Create: `internal/lyricsref/handler.go`
- Test: `internal/lyricsref/handler_test.go`

- [ ] **Step 1: Write the failing tests.** Create `internal/lyricsref/handler_test.go`:

```go
package lyricsref

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"karaoke/internal/auth"
	"karaoke/internal/productions"
)

const prodID = "0b8f8c3e-6a7d-4f1e-9a2b-3c4d5e6f7a8b"

type searchCall struct {
	title, artist string
	duration      int64
}

type fakeSearcher struct {
	calls  []searchCall
	result []Candidate
	err    error
}

func (f *fakeSearcher) Search(_ context.Context, title, artist string, d int64) ([]Candidate, error) {
	f.calls = append(f.calls, searchCall{title, artist, d})
	return f.result, f.err
}

type fakeProductions struct {
	p   productions.Production
	err error
}

func (f *fakeProductions) Get(_ context.Context, _ auth.User, id string) (productions.Production, error) {
	if f.err != nil {
		return productions.Production{}, f.err
	}
	if id != f.p.ID {
		return productions.Production{}, productions.ErrNotFound
	}
	return f.p, nil
}

type rig struct {
	h     *Handler
	mux   *http.ServeMux
	s     *fakeSearcher
	clock time.Time
}

func newRig(t *testing.T, enabled bool) *rig {
	t.Helper()
	r := &rig{s: &fakeSearcher{}, clock: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)}
	r.h = NewHandler(Options{
		Enabled: enabled, Searcher: r.s,
		Productions: &fakeProductions{p: productions.Production{ID: prodID, Title: "Желтый лист", Artist: "Группа"}},
		Now:         func() time.Time { return r.clock },
	})
	r.h.actor = func(*http.Request) (auth.User, bool) { return auth.User{ID: "u1", Role: auth.RoleEditor}, true }
	r.mux = http.NewServeMux()
	r.mux.HandleFunc("GET /v1/lyrics-search/status", r.h.status)
	r.mux.HandleFunc("GET /v1/productions/{id}/lyrics-search", r.h.search)
	return r
}

func (r *rig) get(path string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	r.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec
}

func decode(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var v map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatalf("body %q: %v", rec.Body.String(), err)
	}
	return v
}

func searchPath(q string) string { return "/v1/productions/" + prodID + "/lyrics-search" + q }

func TestStatus(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		rec := newRig(t, enabled).get("/v1/lyrics-search/status")
		if rec.Code != 200 || decode(t, rec)["enabled"] != enabled {
			t.Fatalf("enabled=%v: %d %s", enabled, rec.Code, rec.Body)
		}
	}
}

func TestSearchDisabled(t *testing.T) {
	r := newRig(t, false)
	rec := r.get(searchPath(""))
	if rec.Code != 404 || decode(t, rec)["code"] != "lyrics_search_disabled" || len(r.s.calls) != 0 {
		t.Fatalf("%d %s calls=%d", rec.Code, rec.Body, len(r.s.calls))
	}
}

func TestSearchUsesTheProductionTitleAndArtist(t *testing.T) {
	r := newRig(t, true)
	ms := int64(181000)
	r.s.result = []Candidate{{Track: "T", Artist: "A", Album: "B", DurationMS: &ms, PlainLyrics: "x"}}
	rec := r.get(searchPath("?duration_ms=180000&track_name=ignored"))
	if rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if len(r.s.calls) != 1 || r.s.calls[0] != (searchCall{"Желтый лист", "Группа", 180000}) {
		t.Fatalf("calls %+v", r.s.calls)
	}
	cs := decode(t, rec)["candidates"].([]any)
	first := cs[0].(map[string]any)
	if len(cs) != 1 || first["plain_lyrics"] != "x" || first["duration_ms"] != float64(181000) {
		t.Fatalf("body %s", rec.Body)
	}
}

func TestSearchEmptyResultIsAnEmptyList(t *testing.T) {
	r := newRig(t, true)
	rec := r.get(searchPath(""))
	if rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != `{"candidates":[]}` {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestSearchForeignProductionIsNotFound(t *testing.T) {
	r := newRig(t, true)
	rec := r.get("/v1/productions/1b8f8c3e-6a7d-4f1e-9a2b-3c4d5e6f7a8b/lyrics-search")
	if rec.Code != 404 || decode(t, rec)["code"] != "not_found" || len(r.s.calls) != 0 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestSearchUnavailableIs502(t *testing.T) {
	r := newRig(t, true)
	r.s.err = ErrUnavailable
	rec := r.get(searchPath(""))
	if rec.Code != 502 || decode(t, rec)["code"] != "lyrics_search_unavailable" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestSearchRejectsBadDuration(t *testing.T) {
	r := newRig(t, true)
	for _, q := range []string{"?duration_ms=-1", "?duration_ms=abc", "?duration_ms=604800001"} {
		if rec := r.get(searchPath(q)); rec.Code != 400 {
			t.Fatalf("%s: %d", q, rec.Code)
		}
	}
	if len(r.s.calls) != 0 {
		t.Fatal("searched with a bad duration")
	}
}

func TestSearchRateLimitPerUser(t *testing.T) {
	r := newRig(t, true)
	if rec := r.get(searchPath("")); rec.Code != 200 {
		t.Fatalf("first %d", rec.Code)
	}
	rec := r.get(searchPath(""))
	if rec.Code != 429 || rec.Header().Get("Retry-After") != "2" || decode(t, rec)["code"] != "rate_limited" {
		t.Fatalf("second %d %s", rec.Code, rec.Body)
	}
	r.clock = r.clock.Add(2 * time.Second)
	if rec := r.get(searchPath("")); rec.Code != 200 {
		t.Fatalf("after interval %d", rec.Code)
	}
	if len(r.s.calls) != 2 {
		t.Fatalf("calls %d", len(r.s.calls))
	}
}

func TestSearchLogsNoTitleOrArtist(t *testing.T) {
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	r := newRig(t, true)
	r.get(searchPath(""))
	if !strings.Contains(buf.String(), prodID) || strings.Contains(buf.String(), "Желтый") || strings.Contains(buf.String(), "Группа") {
		t.Fatalf("log %q", buf.String())
	}
}

func TestRegisterRequiresAuthentication(t *testing.T) {
	h := NewHandler(Options{Enabled: true, Searcher: &fakeSearcher{}, Productions: &fakeProductions{}})
	mux := http.NewServeMux()
	h.Register(mux)
	for _, p := range []string{"/v1/lyrics-search/status", searchPath("")} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s: %d", p, rec.Code)
		}
	}
}

func TestEnabledNeedsASearcher(t *testing.T) {
	h := NewHandler(Options{Enabled: true, Productions: &fakeProductions{}})
	if h.enabled {
		t.Fatal("enabled without a searcher")
	}
}
```

- [ ] **Step 2: Run them.** Run `go test ./internal/lyricsref/`. Expected: FAIL to compile (`undefined: NewHandler`).

- [ ] **Step 3: Implement.** Create `internal/lyricsref/handler.go`:

```go
package lyricsref

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"math"
	"net/http"
	"strconv"
	"sync"
	"time"

	"karaoke/internal/auth"
	"karaoke/internal/productions"
)

// maxQueryDurationMS bounds the optional duration_ms ordering hint (7 days).
const maxQueryDurationMS = 7 * 24 * 60 * 60 * 1000

// ProductionReader loads a production the actor may edit; productions.Service
// implements it.
type ProductionReader interface {
	Get(ctx context.Context, actor auth.User, id string) (productions.Production, error)
}

type Options struct {
	// Enabled is LYRICS_SEARCH_ENABLED; without a Searcher search stays off.
	Enabled     bool
	Searcher    Searcher
	Productions ProductionReader
	// MinInterval between two searches by one user (default 2s).
	MinInterval time.Duration
	Now         func() time.Time
}

// Handler serves the editor's reference lyrics routes (admins and editors).
type Handler struct {
	enabled     bool
	searcher    Searcher
	productions ProductionReader
	limiter     *limiter
	actor       func(*http.Request) (auth.User, bool)
}

func NewHandler(o Options) *Handler {
	if o.MinInterval <= 0 {
		o.MinInterval = 2 * time.Second
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return &Handler{
		enabled:     o.Enabled && o.Searcher != nil,
		searcher:    o.Searcher,
		productions: o.Productions,
		limiter:     &limiter{interval: o.MinInterval, now: o.Now, last: map[string]time.Time{}},
		actor:       func(r *http.Request) (auth.User, bool) { return auth.UserFrom(r.Context()) },
	}
}

func (h *Handler) Register(mux *http.ServeMux) {
	mux.Handle("GET /v1/lyrics-search/status", auth.RequireEditor(http.HandlerFunc(h.status)))
	mux.Handle("GET /v1/productions/{id}/lyrics-search", auth.RequireEditor(http.HandlerFunc(h.search)))
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeProblem(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]string{"code": code, "message": message})
}

func (h *Handler) status(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]bool{"enabled": h.enabled})
}

// search answers the candidates for the production's own title and artist.
// The client chooses nothing that is sent out; duration_ms only orders the
// result. Order of checks: disabled, bad hint, authorization, rate limit.
func (h *Handler) search(w http.ResponseWriter, r *http.Request) {
	user, ok := h.actor(r)
	if !ok {
		writeProblem(w, http.StatusUnauthorized, "unauthenticated", "Authentication required")
		return
	}
	if !h.enabled {
		writeProblem(w, http.StatusNotFound, "lyrics_search_disabled", "Lyrics search is disabled")
		return
	}
	var duration int64
	if v := r.URL.Query().Get("duration_ms"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 || n > maxQueryDurationMS {
			writeProblem(w, http.StatusBadRequest, "invalid_request", "duration_ms must be an integer between 0 and 604800000")
			return
		}
		duration = n
	}
	p, err := h.productions.Get(r.Context(), user, r.PathValue("id"))
	if err != nil {
		if errors.Is(err, productions.ErrNotFound) || errors.Is(err, productions.ErrForbidden) {
			writeProblem(w, http.StatusNotFound, "not_found", "Production not found")
			return
		}
		log.Printf("lyricsref: load production %s: %v", r.PathValue("id"), err)
		writeProblem(w, http.StatusInternalServerError, "internal_error", "Internal error")
		return
	}
	if !h.limiter.allow(user.ID) {
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(h.limiter.interval.Seconds()))))
		writeProblem(w, http.StatusTooManyRequests, "rate_limited", "Too many lyrics searches, try again shortly")
		return
	}
	started := time.Now()
	found, err := h.searcher.Search(r.Context(), p.Title, p.Artist, duration)
	elapsed := time.Since(started).Round(time.Millisecond)
	if err != nil {
		// Never log the title or artist, nor err (it could carry them).
		log.Printf("lyricsref: search production=%s outcome=unavailable elapsed=%s", p.ID, elapsed)
		writeProblem(w, http.StatusBadGateway, "lyrics_search_unavailable", "Lyrics search is unavailable")
		return
	}
	if found == nil {
		found = []Candidate{}
	}
	log.Printf("lyricsref: search production=%s outcome=ok candidates=%d elapsed=%s", p.ID, len(found), elapsed)
	writeJSON(w, http.StatusOK, map[string]any{"candidates": found})
}

// limiter allows one search per key per interval. Counters live in the API
// process, like the other rate limits (one API replica).
type limiter struct {
	mu       sync.Mutex
	interval time.Duration
	now      func() time.Time
	last     map[string]time.Time
}

func (l *limiter) allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	t := l.now()
	if prev, ok := l.last[key]; ok && t.Sub(prev) < l.interval {
		return false
	}
	l.last[key] = t
	if len(l.last) > 10000 {
		for k, v := range l.last {
			if t.Sub(v) >= l.interval {
				delete(l.last, k)
			}
		}
	}
	return true
}
```

- [ ] **Step 4: Run them.** Run `go test ./internal/lyricsref/` and then `go vet ./internal/lyricsref/`. Expected: PASS.

- [ ] **Step 5: Commit.**

```bash
git add internal/lyricsref/handler.go internal/lyricsref/handler_test.go
git commit -m "feat(lyricsref): staff lyrics search routes with per-user rate limit

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---

### Task 4: Wiring, Compose and docs

**Files:**
- Modify: `internal/httpapi/router.go`
- Modify: `cmd/api/main.go`
- Modify: `deploy/docker-compose.yml`
- Modify: `.env.example`
- Modify: `docs/operations.md`

- [ ] **Step 1: Router.** In `internal/httpapi/router.go`, add the import `"karaoke/internal/lyricsref"`. Add this field to `Dependencies` after `Library library.API`:

```go
	// LyricsSearch mounts the editor's reference lyrics routes
	// (/v1/lyrics-search/status and /v1/productions/{id}/lyrics-search).
	LyricsSearch *lyricsref.Handler
```

In `NewRouter`, after the `if deps.Library != nil { ... }` block, add:

```go
	if deps.LyricsSearch != nil {
		deps.LyricsSearch.Register(mux)
	}
```

- [ ] **Step 2: main.** In `cmd/api/main.go`, add the import `"karaoke/internal/lyricsref"`. Right after `librarySvc := ...` (around line 134), add:

```go
	var lyricsSearcher lyricsref.Searcher
	if cfg.LyricsSearchEnabled {
		s, err := lyricsref.NewLRCLIB(cfg.LyricsSearchURL)
		if err != nil {
			return fmt.Errorf("lyrics search: %w", err)
		}
		lyricsSearcher = s
		log.Printf("api: reference lyrics search enabled (%s)", cfg.LyricsSearchURL)
	}
	lyricsSearch := lyricsref.NewHandler(lyricsref.Options{
		Enabled: cfg.LyricsSearchEnabled, Searcher: lyricsSearcher, Productions: productionSvc,
	})
```

Then add this line to the `httpapi.Dependencies{...}` literal after `Library: librarySvc,`:

```go
		LyricsSearch:  lyricsSearch,
```

- [ ] **Step 3: Build and test.** Run `go build ./... && go vet ./... && go test ./internal/httpapi/ ./internal/lyricsref/ ./internal/config/`. Expected: no errors; the lyricsref and config tests PASS, and the httpapi tests behave exactly as they did before this change. Do not point any database-backed test at the stand database.

- [ ] **Step 4: Compose.** In `deploy/docker-compose.yml`, in the `api` service environment, after the line `SCORE_TRANSCRIBER: ${KARAOKE_SCORE_TRANSCRIBER:-basic_pitch}`, add:

```yaml
      # Reference lyrics search in the editor. Off by default: when true, the
      # editor's LRCLIB button makes the API send the production title and
      # artist (nothing else) to LYRICS_SEARCH_URL.
      LYRICS_SEARCH_ENABLED: ${KARAOKE_LYRICS_SEARCH_ENABLED:-false}
      LYRICS_SEARCH_URL: ${KARAOKE_LYRICS_SEARCH_URL:-https://lrclib.net}
```

- [ ] **Step 5: .env.example.** Append at the end of `.env.example`:

```
# Reference lyrics search in the editor (default off). When true, pressing
# "Найти в LRCLIB" sends the production title and artist, and nothing else, to
# LYRICS_SEARCH_URL (https; http only on loopback). Nothing is sent otherwise.
LYRICS_SEARCH_ENABLED=false
LYRICS_SEARCH_URL=https://lrclib.net
```

- [ ] **Step 6: operations.md.** In `docs/operations.md`, directly below the table row that starts with `| Pipeline models |` (around line 193), add this row:

```
| Reference lyrics search | Off; LRCLIB at `https://lrclib.net` | `KARAOKE_LYRICS_SEARCH_ENABLED`, `KARAOKE_LYRICS_SEARCH_URL` (API). When on, the editor's «Найти в LRCLIB» button makes the API send the production title and artist, and nothing else, to that URL (8 s timeout, 2 MB response cap, one search per user per 2 s). Without the button nothing is sent; pasting lyrics by hand always works |
```

- [ ] **Step 7: Verify the Compose file.** Run `docker compose -f deploy/docker-compose.yml config --quiet`. Expected: no output, exit code 0.

- [ ] **Step 8: Commit.**

```bash
git add internal/httpapi/router.go cmd/api/main.go deploy/docker-compose.yml .env.example docs/operations.md
git commit -m "feat(api): mount reference lyrics search; document its switch

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---

### Task 5: Web API client

**Files:**
- Create: `web/src/api/lyricsSearch.ts`
- Test: `web/src/api/lyricsSearch.test.ts`

- [ ] **Step 1: Write the failing test.** Create `web/src/api/lyricsSearch.test.ts`:

```ts
import { afterEach, describe, expect, it, vi } from 'vitest'
import { stubFetch } from '../test/fetchRoutes'
import { ApiError } from './client'
import { lyricsSearchEnabled, searchLyrics } from './lyricsSearch'

const P = '0b8f8c3e-6a7d-4f1e-9a2b-3c4d5e6f7a8b'
afterEach(() => vi.unstubAllGlobals())

describe('lyricsSearch API', () => {
  it('reads the status', async () => {
    stubFetch({ 'GET /v1/lyrics-search/status': { status: 200, body: { enabled: true } } })
    expect(await lyricsSearchEnabled()).toBe(true)
  })

  it('passes the duration hint and returns the candidates', async () => {
    const c = { track: 'T', artist: 'A', album: '', duration_ms: 1000, plain_lyrics: 'x' }
    const fetchMock = stubFetch({ [`GET /v1/productions/${P}/lyrics-search`]: { status: 200, body: { candidates: [c] } } })
    expect(await searchLyrics(P, 180000)).toEqual([c])
    expect(String(fetchMock.mock.calls[0][0])).toBe(`/v1/productions/${P}/lyrics-search?duration_ms=180000`)
  })

  it('omits a zero duration and tolerates a missing list', async () => {
    const fetchMock = stubFetch({ [`GET /v1/productions/${P}/lyrics-search`]: { status: 200, body: {} } })
    expect(await searchLyrics(P, 0)).toEqual([])
    expect(String(fetchMock.mock.calls[0][0])).toBe(`/v1/productions/${P}/lyrics-search`)
  })

  it('surfaces API errors', async () => {
    stubFetch({ [`GET /v1/productions/${P}/lyrics-search`]: { status: 502, body: { code: 'lyrics_search_unavailable', message: 'x' } } })
    await expect(searchLyrics(P, 0)).rejects.toBeInstanceOf(ApiError)
  })
})
```

- [ ] **Step 2: Run it.** Run WEBTEST with `src/api/lyricsSearch.test.ts`. Expected: FAIL (`Failed to resolve import "./lyricsSearch"`).

- [ ] **Step 3: Implement.** Create `web/src/api/lyricsSearch.ts`:

```ts
import { apiFetch } from './client'

// Shapes mirror internal/lyricsref. The server takes the title and artist from
// the production; the client only sends a duration hint used for ordering.

export interface LyricsCandidate {
  track: string
  artist: string
  album: string
  duration_ms: number | null
  plain_lyrics: string
}

export async function lyricsSearchEnabled(signal?: AbortSignal): Promise<boolean> {
  const res = await apiFetch<{ enabled?: unknown }>('/v1/lyrics-search/status', { signal })
  return res?.enabled === true
}

export async function searchLyrics(productionId: string, durationMs: number, signal?: AbortSignal): Promise<LyricsCandidate[]> {
  const hint = Number.isInteger(durationMs) && durationMs > 0 ? `?duration_ms=${durationMs}` : ''
  const res = await apiFetch<{ candidates?: LyricsCandidate[] }>(
    `/v1/productions/${encodeURIComponent(productionId)}/lyrics-search${hint}`,
    { signal },
  )
  return Array.isArray(res?.candidates) ? res.candidates : []
}
```

- [ ] **Step 4: Run it.** Run WEBTEST with `src/api/lyricsSearch.test.ts`. Expected: PASS, 4 tests.

- [ ] **Step 5: Commit.**

```bash
git add web/src/api/lyricsSearch.ts web/src/api/lyricsSearch.test.ts
git commit -m "feat(web): client for the reference lyrics search routes

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---

### Task 6: Alignment primitives (parse, normalize, align)

**Files:**
- Create: `web/src/editor/lyricsAlign.ts`
- Test: `web/src/editor/lyricsAlign.test.ts`

- [ ] **Step 1: Write the failing tests.** Create `web/src/editor/lyricsAlign.test.ts`:

```ts
import { describe, expect, it } from 'vitest'
import { alignSequences, levenshtein, normalizeWord, parseReference } from './lyricsAlign'

describe('normalizeWord', () => {
  it('lowercases, folds ё and strips edge punctuation', () => {
    expect(normalizeWord('Ещё,')).toBe('еще')
    expect(normalizeWord('«Лист»!')).toBe('лист')
    expect(normalizeWord("don't")).toBe("don't")
    expect(normalizeWord('кто-то')).toBe('кто-то')
    expect(normalizeWord('—')).toBe('')
  })
})

describe('parseReference', () => {
  it('drops LRC tags, section labels, repeat marks and blank lines', () => {
    const text = '[Припев]\r\n[00:01.00]Раз два три\n\n(x2)\n[00:05.00][00:30.12] четыре — пять\nх3\n[Chorus: Band]\n'
    expect(parseReference(text)).toEqual([
      ['Раз', 'два', 'три'],
      ['четыре', 'пять'],
    ])
  })

  it('returns nothing for empty text', () => {
    expect(parseReference(' \n[Куплет]\n')).toEqual([])
  })
})

describe('levenshtein', () => {
  it('counts edits', () => {
    expect(levenshtein('лист', 'лист')).toBe(0)
    expect(levenshtein('лист', 'листья')).toBe(2)
    expect(levenshtein('', 'abc')).toBe(3)
  })
})

describe('alignSequences', () => {
  it('matches, substitutes, deletes and inserts', () => {
    expect(alignSequences(['a', 'b', 'c'], ['a', 'x', 'c'])).toEqual([
      { kind: 'match', a: 0, b: 0 },
      { kind: 'sub', a: 1, b: 1 },
      { kind: 'match', a: 2, b: 2 },
    ])
    expect(alignSequences(['a', 'b', 'c'], ['a', 'c'])).toEqual([
      { kind: 'match', a: 0, b: 0 },
      { kind: 'del', a: 1 },
      { kind: 'match', a: 2, b: 1 },
    ])
    expect(alignSequences(['a', 'c'], ['a', 'b', 'c'])).toEqual([
      { kind: 'match', a: 0, b: 0 },
      { kind: 'ins', b: 1 },
      { kind: 'match', a: 1, b: 2 },
    ])
    expect(alignSequences([], ['a'])).toEqual([{ kind: 'ins', b: 0 }])
    expect(alignSequences(['a'], [])).toEqual([{ kind: 'del', a: 0 }])
  })
})
```

- [ ] **Step 2: Run them.** Run WEBTEST with `src/editor/lyricsAlign.test.ts`. Expected: FAIL (`Failed to resolve import "./lyricsAlign"`).

- [ ] **Step 3: Implement.** Create `web/src/editor/lyricsAlign.ts` with the primitives. Task 7 appends `alignReference` to this file.

```ts
// Aligns a reference lyrics text with the recognized (Whisper) words: the
// reference supplies the words and the line breaks, Whisper the timings.
// Pure functions; no React, no network. See
// docs/superpowers/specs/2026-12-10-lyrics-reference-text-design.md.

const LRC_TAG = /\[\d{1,3}:\d{2}(?:[.:]\d{1,3})?\]/g
const SECTION_LINE = /^\[[^\]]*\]$/
const REPEAT_LINE = /^\(?\s*[xх×]\s*\d+\s*\)?$/i
const EDGE_PUNCTUATION = /^[^\p{L}\p{M}\p{N}]+|[^\p{L}\p{M}\p{N}]+$/gu

/** The comparison form of a word: NFC, lower case, ё→е, no punctuation at the edges. */
export function normalizeWord(word: string): string {
  return word.normalize('NFC').toLowerCase().replace(/ё/g, 'е').replace(EDGE_PUNCTUATION, '')
}

/**
 * Splits a pasted or found text into karaoke lines of words. Drops LRC time
 * tags, whole-line labels like [Припев], repeat marks like (x2), blank lines
 * and tokens with no letters or digits (a lone dash).
 */
export function parseReference(text: string): string[][] {
  const lines: string[][] = []
  for (const raw of text.replace(/\r\n?/g, '\n').split('\n')) {
    const line = raw.replace(LRC_TAG, '').trim()
    if (line === '' || SECTION_LINE.test(line) || REPEAT_LINE.test(line)) continue
    const words = line.split(/\s+/).filter((w) => normalizeWord(w) !== '')
    if (words.length > 0) lines.push(words)
  }
  return lines
}

export function levenshtein(a: string, b: string): number {
  if (a === b) return 0
  let prev = Array.from({ length: b.length + 1 }, (_, j) => j)
  for (let i = 1; i <= a.length; i++) {
    const cur = [i]
    for (let j = 1; j <= b.length; j++) {
      cur[j] = Math.min(prev[j] + 1, cur[j - 1] + 1, prev[j - 1] + (a[i - 1] === b[j - 1] ? 0 : 1))
    }
    prev = cur
  }
  return prev[b.length]
}

const substitutionCost = (a: string, b: string) => (a === b ? 0 : levenshtein(a, b) / Math.max(a.length, b.length, 1))

export type AlignOp = { kind: 'match' | 'sub'; a: number; b: number } | { kind: 'del'; a: number } | { kind: 'ins'; b: number }

/**
 * Global (Needleman–Wunsch) alignment of two normalized word sequences: a
 * match costs 0, a substitution the normalized edit distance (0..1), a gap 1.
 * Ties prefer the diagonal, then a deletion. Returns the operations in order.
 */
export function alignSequences(a: readonly string[], b: readonly string[]): AlignOp[] {
  const n = a.length
  const m = b.length
  const DIAG = 1
  const UP = 2
  const LEFT = 3
  const width = m + 1
  const dir = new Uint8Array((n + 1) * width)
  let prev = new Float64Array(width)
  for (let j = 1; j <= m; j++) {
    prev[j] = j
    dir[j] = LEFT
  }
  for (let i = 1; i <= n; i++) {
    const cur = new Float64Array(width)
    cur[0] = i
    dir[i * width] = UP
    for (let j = 1; j <= m; j++) {
      let best = prev[j - 1] + substitutionCost(a[i - 1], b[j - 1])
      let d = DIAG
      if (prev[j] + 1 < best) {
        best = prev[j] + 1
        d = UP
      }
      if (cur[j - 1] + 1 < best) {
        best = cur[j - 1] + 1
        d = LEFT
      }
      cur[j] = best
      dir[i * width + j] = d
    }
    prev = cur
  }
  const ops: AlignOp[] = []
  let i = n
  let j = m
  while (i > 0 || j > 0) {
    const d = dir[i * width + j]
    if (d === DIAG) {
      i--
      j--
      ops.push({ kind: a[i] === b[j] ? 'match' : 'sub', a: i, b: j })
    } else if (d === UP) {
      i--
      ops.push({ kind: 'del', a: i })
    } else {
      j--
      ops.push({ kind: 'ins', b: j })
    }
  }
  return ops.reverse()
}
```

- [ ] **Step 4: Run them.** Run WEBTEST with `src/editor/lyricsAlign.test.ts`. Expected: PASS.

- [ ] **Step 5: Commit.**

```bash
git add web/src/editor/lyricsAlign.ts web/src/editor/lyricsAlign.test.ts
git commit -m "feat(editor): reference lyrics parsing and word alignment

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---

### Task 7: Build the aligned document and preview

**Files:**
- Modify: `web/src/editor/lyricsAlign.ts` (append)
- Test: `web/src/editor/lyricsAlign.document.test.ts`

The fixture used below: line A `Раз два три` (1000–3900; words 1000–1800 conf 0.9, 2000–2600 conf 0.4, 3000–3900 conf 0.95; line conf 0.9) and line B `четыре пять` (5000–7000; words 5000–5900 conf 0.8, 6000–7000 conf 0.7; line conf 0.3); duration 10 000 ms. Line bounds equal word bounds, so an identical reference must reproduce the document exactly.

- [ ] **Step 1: Write the failing tests.** Create `web/src/editor/lyricsAlign.document.test.ts`:

```ts
import { describe, expect, it } from 'vitest'
import { alignReference, LOW_MATCH_RATIO, MAX_ALIGN_WORDS, type AlignmentResult } from './lyricsAlign'
import { validateLyrics } from './lyricsReducer'
import type { Lyrics } from './types'

const A = '219f3c3b-99b0-4970-a1ed-315f1630bb6b'
const B = '7c1d2e3f-4a5b-4c6d-8e7f-9a0b1c2d3e4f'
const NEW = '5e0c4b7a-1d2f-4e3a-9b8c-7d6e5f4a3b2c'

function base(): Lyrics {
  return {
    schema_version: 1, duration_ms: 10000, language: 'ru',
    lines: [
      {
        id: A, text: 'Раз два три', start_ms: 1000, end_ms: 3900, confidence: 0.9,
        words: [
          { text: 'Раз', start_ms: 1000, end_ms: 1800, confidence: 0.9 },
          { text: 'два', start_ms: 2000, end_ms: 2600, confidence: 0.4 },
          { text: 'три', start_ms: 3000, end_ms: 3900, confidence: 0.95 },
        ],
      },
      {
        id: B, text: 'четыре пять', start_ms: 5000, end_ms: 7000, confidence: 0.3,
        words: [
          { text: 'четыре', start_ms: 5000, end_ms: 5900, confidence: 0.8 },
          { text: 'пять', start_ms: 6000, end_ms: 7000, confidence: 0.7 },
        ],
      },
    ],
  }
}

function ok(r: AlignmentResult) {
  if (!r.ok) throw new Error(r.error)
  expect(validateLyrics(r.lyrics)).toEqual([])
  return r
}

const align = (ref: string, lyrics = base()) => ok(alignReference(lyrics, ref, () => NEW))
const words = (r: ReturnType<typeof ok>, li: number) => r.lyrics.lines[li].words.map((w) => [w.text, w.start_ms, w.end_ms, w.confidence])

describe('alignReference', () => {
  it('leaves the document unchanged for an identical text', () => {
    const r = align('Раз два три\nчетыре пять')
    expect(r.lyrics).toEqual(base())
    expect(r.stats).toEqual({ kept: 5, replaced: 0, inserted: 0, removed: 0, unplaced: 0 })
    expect(r.matchRatio).toBe(1)
  })

  it('replaces a misheard word and keeps its timing', () => {
    const r = align('Раз лист три\nчетыре пять')
    expect(words(r, 0)[1]).toEqual(['лист', 2000, 2600, 1])
    expect(r.lyrics.lines[0].text).toBe('Раз лист три')
    expect(r.stats.replaced).toBe(1)
    expect(r.lines[0].words[1]).toEqual({ kind: 'replaced', text: 'лист', old: 'два' })
  })

  it('places an inserted word into the gap between its neighbours', () => {
    const r = align('Раз и два три\nчетыре пять')
    expect(words(r, 0)[1]).toEqual(['и', 1800, 2000, 0.4])
    expect(r.lyrics.lines[0].confidence).toBe(0.4)
    expect(r.lines[0].words[1]).toEqual({ kind: 'inserted', text: 'и' })
  })

  it('places a word added at the end of a line right after it (at most 600 ms)', () => {
    const r = align('Раз два три эй\nчетыре пять')
    expect(words(r, 0)[3]).toEqual(['эй', 3900, 4500, 0.4])
    expect(r.lyrics.lines[0].end_ms).toBe(4500)
  })

  it('places a word added at the start of a line right before it', () => {
    const r = align('эй Раз два три\nчетыре пять')
    expect(words(r, 0)[0]).toEqual(['эй', 400, 1000, 0.4])
    expect(r.lyrics.lines[0].start_ms).toBe(400)
  })

  it('takes time from the neighbour when there is no gap', () => {
    const lyrics = base()
    lyrics.lines[0] = {
      id: A, text: 'Раз два', start_ms: 1000, end_ms: 2600, confidence: 0.9,
      words: [
        { text: 'Раз', start_ms: 1000, end_ms: 1800, confidence: 0.9 },
        { text: 'два', start_ms: 1800, end_ms: 2600, confidence: 0.9 },
      ],
    }
    const r = align('Раз и два\nчетыре пять', lyrics)
    expect(words(r, 0)).toEqual([
      ['Раз', 1000, 1400, 0.4],
      ['и', 1400, 1800, 0.4],
      ['два', 1800, 2600, 0.9],
    ])
  })

  it('removes a recognized word the reference does not have', () => {
    const r = align('Раз три\nчетыре пять')
    expect(r.lyrics.lines[0].text).toBe('Раз три')
    expect(r.stats.removed).toBe(1)
    expect(r.lines[0].words).toEqual([
      { kind: 'kept', text: 'Раз' },
      { kind: 'removed', old: 'два' },
      { kind: 'kept', text: 'три' },
    ])
  })

  it('places a missing line into the pause before the next line', () => {
    const r = align('Раз два три\nновая строка тут\nчетыре пять')
    expect(r.lyrics.lines.map((l) => l.id)).toEqual([A, NEW, B])
    expect(words(r, 1)).toEqual([
      ['новая', 3902, 4268, 0.4],
      ['строка', 4268, 4634, 0.4],
      ['тут', 4634, 5000, 0.4],
    ])
    expect(r.lines[1].placed).toBe(true)
  })

  it('lists a missing line that does not fit as unplaced', () => {
    const lyrics = base()
    lyrics.lines[1] = { ...lyrics.lines[1], start_ms: 3901, words: [{ ...lyrics.lines[1].words[0], start_ms: 3901 }, lyrics.lines[1].words[1]] }
    const r = align('Раз два три\nновая строка тут\nчетыре пять', lyrics)
    expect(r.lyrics.lines.map((l) => l.id)).toEqual([A, B])
    expect(r.unplaced).toEqual(['новая строка тут'])
    expect(r.stats.unplaced).toBe(1)
    expect(r.lines[1].placed).toBe(false)
  })

  it('follows the reference line breaks and reuses the best line IDs', () => {
    const r = align('Раз два\nтри четыре пять')
    expect(r.lyrics.lines.map((l) => [l.id, l.text, l.start_ms, l.end_ms, l.confidence])).toEqual([
      [A, 'Раз два', 1000, 2600, 0.9],
      [B, 'три четыре пять', 3000, 7000, 0.3],
    ])
  })

  it('ignores case, ё and punctuation when matching but keeps the reference spelling', () => {
    const r = align('Раз, два — три!\nЧетыре пять.')
    expect(r.stats).toEqual({ kept: 5, replaced: 0, inserted: 0, removed: 0, unplaced: 0 })
    expect(r.lyrics.lines[0].text).toBe('Раз, два три!')
    expect(r.lyrics.lines[1].words[1].text).toBe('пять.')
  })

  it('reports a low match ratio for a different song', () => {
    const r = align('совсем другие слова здесь')
    expect(r.matchRatio).toBeLessThan(LOW_MATCH_RATIO)
  })

  it('spreads the text over the song when nothing was recognized', () => {
    const r = align('раз два', { ...base(), lines: [] })
    expect(words(r, 0)).toEqual([
      ['раз', 0, 5000, 0.4],
      ['два', 5000, 10000, 0.4],
    ])
  })

  it('refuses an empty or too long text', () => {
    expect(alignReference(base(), '[Припев]\n\n')).toEqual({ ok: false, error: 'В эталонном тексте нет слов' })
    const long = alignReference(base(), 'а '.repeat(MAX_ALIGN_WORDS + 1))
    expect(long.ok).toBe(false)
    expect(!long.ok && long.error).toMatch(/слишком длинный/)
  })
})
```

- [ ] **Step 2: Run them.** Run WEBTEST with `src/editor/lyricsAlign.document.test.ts`. Expected: FAIL (`alignReference` is not exported).

- [ ] **Step 3: Implement.** In `web/src/editor/lyricsAlign.ts`, add these imports at the top of the file, above the existing first comment line:

```ts
import { validateLyrics } from './lyricsReducer'
import { newId } from './scoreReducer'
import type { Line, Lyrics, Word } from './types'
```

Then append to the end of the file:

```ts
export const MAX_ALIGN_WORDS = 3000
/** Confidence of a word whose time was computed (below LOW_CONFIDENCE, so the editor highlights it). */
export const ESTIMATED_CONFIDENCE = 0.4
/** Longest time given to one word placed into a pause between lines. */
export const MAX_ESTIMATED_WORD_MS = 600
/** Below this share of matched reference words the preview warns about another song or version. */
export const LOW_MATCH_RATIO = 0.4

export type PreviewWord =
  | { kind: 'kept'; text: string }
  | { kind: 'replaced'; text: string; old: string }
  | { kind: 'inserted'; text: string }
  | { kind: 'removed'; old: string }

export interface PreviewLine {
  words: PreviewWord[]
  /** False when none of the line's words could be placed. */
  placed: boolean
}

export interface AlignmentStats {
  kept: number
  replaced: number
  inserted: number
  removed: number
  unplaced: number
}

export type AlignmentResult =
  | { ok: false; error: string }
  | { ok: true; lyrics: Lyrics; matchRatio: number; stats: AlignmentStats; lines: PreviewLine[]; unplaced: string[] }

interface Item {
  line: number
  text: string
  kind: 'kept' | 'replaced' | 'inserted'
  srcLine?: Line
  srcWord?: Word
  start: number
  end: number
  estimated: boolean
  dropped: boolean
}

function wordConfidence(it: Item): number {
  if (it.kind === 'inserted' || it.estimated) return ESTIMATED_CONFIDENCE
  if (it.kind === 'replaced') return 1
  return it.srcWord!.confidence
}

/**
 * Gives every unpaired reference word a time. Paired words ("anchors") keep
 * Whisper's time. Words between two anchors of one line share the gap;
 * between lines, a line's tail goes right after the left anchor, and unanchored
 * lines plus the next line's head go right before the right anchor, each
 * word getting at most MAX_ESTIMATED_WORD_MS. When there is no room: first the
 * unanchored lines are given up, then half of the neighbouring anchor is
 * borrowed, then the words are given up. Given-up text goes to `unplaced`.
 */
function placeUnpaired(items: Item[], refLines: string[][], duration: number, unplaced: string[]) {
  const lineText = (li: number) => refLines[li].join(' ')
  const place = (run: Item[], start: number, slot: number) =>
    run.forEach((it, i) => {
      it.start = start + i * slot
      it.end = start + (i + 1) * slot
      it.estimated = true
    })
  const dropLines = (run: Item[]) => {
    for (const li of new Set(run.map((it) => it.line))) unplaced.push(lineText(li))
    run.forEach((it) => (it.dropped = true))
  }
  const dropWords = (run: Item[]) => {
    for (const li of new Set(run.map((it) => it.line))) {
      const lost = run.filter((it) => it.line === li).map((it) => it.text).join(' ')
      unplaced.push(`«${lost}» в строке «${lineText(li)}»`)
    }
    run.forEach((it) => (it.dropped = true))
  }
  const stealEnd = (p: Item) => {
    if (p.end - p.start < 2) return
    p.end = p.start + Math.floor((p.end - p.start) / 2)
    p.estimated = true
  }
  const stealStart = (q: Item) => {
    if (q.end - q.start < 2) return
    q.start = q.start + Math.floor((q.end - q.start) / 2)
    q.estimated = true
  }
  const fit = (tail: Item[], middle: Item[], head: Item[], p: Item | null, q: Item | null): boolean => {
    const count = tail.length + middle.length + head.length
    if (count === 0) return true
    const from = p ? p.end : 0
    const to = q ? q.start : duration
    if (to - from < count) return false
    const slot = Math.min(MAX_ESTIMATED_WORD_MS, Math.floor((to - from) / count))
    place(tail, from, slot)
    if (q) place([...middle, ...head], to - (middle.length + head.length) * slot, slot)
    else place(middle, from + tail.length * slot, slot)
    return true
  }
  const placeRun = (run: Item[], p: Item | null, q: Item | null) => {
    if (p && q && p.line === q.line) {
      if (q.start - p.end < run.length) stealEnd(p)
      if (q.start - p.end < run.length) stealStart(q)
      if (q.start - p.end < run.length) dropWords(run)
      else place(run, p.end, Math.floor((q.start - p.end) / run.length))
      return
    }
    const tail = run.filter((it) => p !== null && it.line === p.line)
    const head = run.filter((it) => q !== null && it.line === q.line)
    const middle = run.filter((it) => !tail.includes(it) && !head.includes(it))
    if (fit(tail, middle, head, p, q)) return
    dropLines(middle)
    if (fit(tail, [], head, p, q)) return
    if (tail.length > 0 && p) stealEnd(p)
    if (head.length > 0 && q) stealStart(q)
    if (fit(tail, [], head, p, q)) return
    dropWords([...tail, ...head])
  }

  if (!items.some((it) => it.srcWord)) {
    const slot = Math.floor(duration / items.length)
    if (slot >= 1) place(items, 0, slot)
    else dropLines(items)
    return
  }
  let prev: Item | null = null
  let run: Item[] = []
  for (const it of items) {
    if (!it.srcWord) {
      run.push(it)
      continue
    }
    if (run.length > 0) placeRun(run, prev, it)
    run = []
    prev = it
  }
  if (run.length > 0) placeRun(run, prev, null)
}

/**
 * Builds the lyrics the reference text describes: its words and line breaks,
 * Whisper's timings. Returns the new document (always valid), a preview with
 * kept/replaced/inserted/removed words per reference line, statistics and the
 * text that could not be placed. Line bounds are recomputed from the words.
 */
export function alignReference(lyrics: Lyrics, reference: string, makeId: () => string = newId): AlignmentResult {
  const refLines = parseReference(reference)
  const refWords = refLines.flatMap((ws, line) => ws.map((text) => ({ line, text })))
  if (refWords.length === 0) return { ok: false, error: 'В эталонном тексте нет слов' }
  const recognized = lyrics.lines.flatMap((line) => line.words.map((word) => ({ line, word })))
  if (refWords.length > MAX_ALIGN_WORDS || recognized.length > MAX_ALIGN_WORDS) {
    return { ok: false, error: `Текст слишком длинный для сверки (больше ${MAX_ALIGN_WORDS} слов)` }
  }
  const ops = alignSequences(
    recognized.map((r) => normalizeWord(r.word.text)),
    refWords.map((r) => normalizeWord(r.text)),
  )

  const items: Item[] = refWords.map((r) => ({ line: r.line, text: r.text, kind: 'inserted', start: 0, end: 0, estimated: false, dropped: false }))
  const preview: PreviewLine[] = refLines.map(() => ({ words: [], placed: true }))
  const stats: AlignmentStats = { kept: 0, replaced: 0, inserted: 0, removed: 0, unplaced: 0 }
  let lastLine = 0
  for (const op of ops) {
    if (op.kind === 'del') {
      stats.removed++
      preview[lastLine].words.push({ kind: 'removed', old: recognized[op.a].word.text })
      continue
    }
    const item = items[op.b]
    lastLine = item.line
    if (op.kind === 'ins') {
      stats.inserted++
      preview[item.line].words.push({ kind: 'inserted', text: item.text })
      continue
    }
    const src = recognized[op.a]
    item.srcLine = src.line
    item.srcWord = src.word
    item.start = src.word.start_ms
    item.end = src.word.end_ms
    if (op.kind === 'match') {
      item.kind = 'kept'
      stats.kept++
      preview[item.line].words.push({ kind: 'kept', text: item.text })
    } else {
      item.kind = 'replaced'
      stats.replaced++
      preview[item.line].words.push({ kind: 'replaced', text: item.text, old: src.word.text })
    }
  }

  const unplaced: string[] = []
  placeUnpaired(items, refLines, lyrics.duration_ms, unplaced)

  const used = new Set<string>()
  const lines: Line[] = []
  refLines.forEach((_, li) => {
    const own = items.filter((it) => it.line === li && !it.dropped)
    preview[li].placed = own.length > 0
    if (own.length === 0) return
    const counts = new Map<Line, number>()
    for (const it of own) if (it.srcLine) counts.set(it.srcLine, (counts.get(it.srcLine) ?? 0) + 1)
    let source: Line | undefined
    let best = 0
    for (const [line, count] of counts) {
      if (count > best && !used.has(line.id)) {
        source = line
        best = count
      }
    }
    const id = source ? source.id : makeId()
    used.add(id)
    const words: Word[] = own.map((it) => ({ text: it.text, start_ms: it.start, end_ms: it.end, confidence: wordConfidence(it) }))
    const changed = own.filter((it) => it.kind !== 'kept' || it.estimated).map(wordConfidence)
    lines.push({
      id,
      text: words.map((w) => w.text).join(' '),
      start_ms: words[0].start_ms,
      end_ms: words[words.length - 1].end_ms,
      confidence: Math.min(source?.confidence ?? 1, ...changed),
      words,
    })
  })
  stats.unplaced = unplaced.length

  const doc: Lyrics = { ...lyrics, lines }
  const errors = validateLyrics(doc)
  if (errors.length > 0) return { ok: false, error: `Не удалось собрать текст: ${errors[0].path} — ${errors[0].message}` }
  return { ok: true, lyrics: doc, matchRatio: stats.kept / refWords.length, stats, lines: preview, unplaced }
}
```

- [ ] **Step 4: Run them.** Run WEBTEST with `src/editor/lyricsAlign.test.ts src/editor/lyricsAlign.document.test.ts`. Expected: PASS. If an expected number differs, recheck the rules in the spec and in the doc comment of `placeUnpaired` before changing a test: the numbers above follow those rules exactly.

- [ ] **Step 5: Commit.**

```bash
git add web/src/editor/lyricsAlign.ts web/src/editor/lyricsAlign.document.test.ts
git commit -m "feat(editor): build aligned lyrics and change preview from a reference

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---

### Task 8: `lyrics/replace` reducer action

**Files:**
- Modify: `web/src/editor/lyricsReducer.ts`
- Test: `web/src/editor/lyricsReducer.replace.test.ts`

- [ ] **Step 1: Write the failing test.** Create `web/src/editor/lyricsReducer.replace.test.ts`:

```ts
import { describe, expect, it } from 'vitest'
import { applyLyricsAction, createLyricsHistory, REFERENCE_APPLIED } from './lyricsReducer'
import type { Lyrics } from './types'

const A = '219f3c3b-99b0-4970-a1ed-315f1630bb6b'
const doc = (text: string): Lyrics => ({
  schema_version: 1, duration_ms: 4000, language: 'ru',
  lines: [{ id: A, text, start_ms: 0, end_ms: 500, confidence: 0.9, words: [{ text, start_ms: 0, end_ms: 500, confidence: 0.9 }] }],
})

describe('lyrics/replace', () => {
  it('replaces the document as one undo step', () => {
    const h0 = createLyricsHistory(doc('Привет'))
    const r = applyLyricsAction(h0, { type: 'lyrics/replace', lyrics: doc('Пока') })
    expect(r.applied).toBe(true)
    expect(r.warnings).toEqual([REFERENCE_APPLIED])
    expect(r.history.present.lines[0].text).toBe('Пока')
    expect(r.history.past).toHaveLength(1)
    const undone = applyLyricsAction(r.history, { type: 'history/undo' })
    expect(undone.history.present).toEqual(doc('Привет'))
  })

  it('refuses an invalid document', () => {
    const h0 = createLyricsHistory(doc('Привет'))
    const bad = { ...doc('Пока'), lines: [{ ...doc('Пока').lines[0], end_ms: 9000 }] }
    const r = applyLyricsAction(h0, { type: 'lyrics/replace', lyrics: bad })
    expect(r.applied).toBe(false)
    expect(r.history).toBe(h0)
    expect(r.error).toMatch(/^Текст не применён/)
  })

  it('refuses another duration', () => {
    const h0 = createLyricsHistory(doc('Привет'))
    const r = applyLyricsAction(h0, { type: 'lyrics/replace', lyrics: { ...doc('Пока'), duration_ms: 5000 } })
    expect(r.applied).toBe(false)
  })
})
```

- [ ] **Step 2: Run it.** Run WEBTEST with `src/editor/lyricsReducer.replace.test.ts`. Expected: FAIL (`REFERENCE_APPLIED` is not exported, or a type error on `lyrics/replace`).

- [ ] **Step 3: Implement.** In `web/src/editor/lyricsReducer.ts`:

Add a member to the `LyricsAction` union, right after `| { type: 'lyrics/language'; language: Lyrics['language'] }`:

```ts
  /** Replaces the whole document (reference lyrics applied); one undo step. */
  | { type: 'lyrics/replace'; lyrics: Lyrics }
```

Add a constant after `LINE_DELETED_EMPTY`:

```ts
/** Notice for reference lyrics applied with lyrics/replace. */
export const REFERENCE_APPLIED = 'Текст сверен с эталоном — можно отменить'
```

In `function apply(lyrics: Lyrics, action: LyricsAction): Outcome`, insert immediately after the `if (action.type === 'lyrics/language') { ... }` block:

```ts
  if (action.type === 'lyrics/replace') {
    if (action.lyrics.duration_ms !== lyrics.duration_ms) return { error: 'Текст не применён: длительность не совпадает с песней' }
    const errors = validateLyrics(action.lyrics)
    if (errors.length > 0) return { error: `Текст не применён: ${errors[0].message}` }
    return { lyrics: action.lyrics, warnings: [REFERENCE_APPLIED] }
  }
```

`validateLyrics` is a function declaration later in the same file, so it is hoisted.

- [ ] **Step 4: Run it.** Run WEBTEST with `src/editor/lyricsReducer.replace.test.ts src/editor/lyricsReducer.test.ts src/editor/lyricsAlign.document.test.ts`. Expected: PASS.

- [ ] **Step 5: Commit.**

```bash
git add web/src/editor/lyricsReducer.ts web/src/editor/lyricsReducer.replace.test.ts
git commit -m "feat(editor): lyrics/replace applies a whole document as one undo step

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---

### Task 9: Reference panel component

**Files:**
- Create: `web/src/editor/ReferencePanel.tsx`
- Modify: `web/src/editor/editor.css` (append)
- Test: `web/src/editor/ReferencePanel.test.tsx`

- [ ] **Step 1: Write the failing tests.** Create `web/src/editor/ReferencePanel.test.tsx`:

```tsx
import { fireEvent, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { useRef, useState } from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { callsTo, stubFetch, type RouteReply } from '../test/fetchRoutes'
import { applyLyricsAction, createLyricsHistory, type LyricsAction, type LyricsResult } from './lyricsReducer'
import { ReferencePanel } from './ReferencePanel'
import type { Lyrics } from './types'

const PROD = '0b8f8c3e-6a7d-4f1e-9a2b-3c4d5e6f7a8b'
const STATUS = 'GET /v1/lyrics-search/status'
const SEARCH = `GET /v1/productions/${PROD}/lyrics-search`
const A = '219f3c3b-99b0-4970-a1ed-315f1630bb6b'
const B = '7c1d2e3f-4a5b-4c6d-8e7f-9a0b1c2d3e4f'

function base(): Lyrics {
  return {
    schema_version: 1, duration_ms: 10000, language: 'ru',
    lines: [
      {
        id: A, text: 'Раз два три', start_ms: 1000, end_ms: 3900, confidence: 0.9,
        words: [
          { text: 'Раз', start_ms: 1000, end_ms: 1800, confidence: 0.9 },
          { text: 'два', start_ms: 2000, end_ms: 2600, confidence: 0.4 },
          { text: 'три', start_ms: 3000, end_ms: 3900, confidence: 0.95 },
        ],
      },
      {
        id: B, text: 'четыре пять', start_ms: 5000, end_ms: 7000, confidence: 0.3,
        words: [
          { text: 'четыре', start_ms: 5000, end_ms: 5900, confidence: 0.8 },
          { text: 'пять', start_ms: 6000, end_ms: 7000, confidence: 0.7 },
        ],
      },
    ],
  }
}

function Harness() {
  const [history, setHistory] = useState(() => createLyricsHistory(base()))
  const current = useRef(history)
  const dispatch = (action: LyricsAction): LyricsResult => {
    const r = applyLyricsAction(current.current, action)
    current.current = r.history
    setHistory(r.history)
    return r
  }
  return (
    <>
      <ReferencePanel productionId={PROD} lyrics={history.present} dispatch={dispatch} />
      <button type="button" onClick={() => dispatch({ type: 'history/undo' })}>undo</button>
      <output data-testid="doc">{history.present.lines.map((l) => l.text).join(' | ')}</output>
    </>
  )
}

async function setup(routes: Record<string, RouteReply | RouteReply[]>) {
  const fetchMock = stubFetch(routes)
  const user = userEvent.setup()
  render(<Harness />)
  await user.click(screen.getByRole('button', { name: 'Эталонный текст' }))
  return { fetchMock, user }
}

afterEach(() => vi.unstubAllGlobals())

describe('ReferencePanel', () => {
  it('hides the search when it is disabled on the server; pasting still works', async () => {
    const { fetchMock } = await setup({ [STATUS]: { status: 200, body: { enabled: false } } })
    expect(await screen.findByLabelText('Эталонный текст песни')).toBeInTheDocument()
    expect(callsTo(fetchMock, 'GET', '/v1/lyrics-search/status')).toHaveLength(1)
    expect(screen.queryByRole('button', { name: 'Найти в LRCLIB' })).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Сверить' })).toBeDisabled()
  })

  it('searches, lists candidates and loads the chosen text', async () => {
    const { fetchMock, user } = await setup({
      [STATUS]: { status: 200, body: { enabled: true } },
      [SEARCH]: { status: 200, body: { candidates: [{ track: 'Song', artist: 'Band', album: 'Alb', duration_ms: 12000, plain_lyrics: 'Раз лист три\nчетыре пять' }] } },
    })
    const find = await screen.findByRole('button', { name: 'Найти в LRCLIB' })
    expect(screen.getByText(/В lrclib\.net будут отправлены только название и исполнитель/)).toBeInTheDocument()
    await user.click(find)
    await user.click(await screen.findByRole('button', { name: 'Song — Band · Alb · 0:12 (+2 с от записи)' }))
    expect(screen.getByLabelText('Эталонный текст песни')).toHaveValue('Раз лист три\nчетыре пять')
    expect(String(callsTo(fetchMock, 'GET', `/v1/productions/${PROD}/lyrics-search`)[0][0])).toContain('duration_ms=10000')
  })

  it('previews, applies as one edit and undoes', async () => {
    const { user } = await setup({ [STATUS]: { status: 200, body: { enabled: false } } })
    fireEvent.change(await screen.findByLabelText('Эталонный текст песни'), { target: { value: 'Раз лист три\nчетыре пять' } })
    await user.click(screen.getByRole('button', { name: 'Сверить' }))
    expect(screen.getByText('Оставлено 4 · заменено 1 · добавлено 0 · удалено 0 · не размещено 0')).toBeInTheDocument()
    expect(screen.getByText('замена:', { exact: false })).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: 'Применить' }))
    expect(screen.getByTestId('doc')).toHaveTextContent('Раз лист три | четыре пять')
    expect(screen.getByText('Текст сверен с эталоном — можно отменить')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Применить' })).not.toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: 'undo' }))
    expect(screen.getByTestId('doc')).toHaveTextContent('Раз два три | четыре пять')
  })

  it('warns when few words match', async () => {
    const { user } = await setup({ [STATUS]: { status: 200, body: { enabled: false } } })
    fireEvent.change(await screen.findByLabelText('Эталонный текст песни'), { target: { value: 'совсем другие слова здесь' } })
    await user.click(screen.getByRole('button', { name: 'Сверить' }))
    expect(screen.getByText(/другой песни или версии/)).toBeInTheDocument()
  })

  it('reports search failures', async () => {
    const { user } = await setup({
      [STATUS]: { status: 200, body: { enabled: true } },
      [SEARCH]: [
        { status: 200, body: { candidates: [] } },
        { status: 502, body: { code: 'lyrics_search_unavailable', message: 'x' } },
        { status: 429, body: { code: 'rate_limited', message: 'x' } },
      ],
    })
    const find = await screen.findByRole('button', { name: 'Найти в LRCLIB' })
    await user.click(find)
    expect(await screen.findByText('Ничего не найдено')).toBeInTheDocument()
    await user.click(find)
    expect(await screen.findByText(/LRCLIB недоступен/)).toBeInTheDocument()
    await user.click(find)
    expect(await screen.findByText('Слишком часто, попробуйте через пару секунд')).toBeInTheDocument()
  })
})
```

- [ ] **Step 2: Run them.** Run WEBTEST with `src/editor/ReferencePanel.test.tsx`. Expected: FAIL (`Failed to resolve import "./ReferencePanel"`).

- [ ] **Step 3: Implement.** Create `web/src/editor/ReferencePanel.tsx`:

```tsx
import { Fragment, useEffect, useRef, useState } from 'react'
import { ApiError, isAbort } from '../api/client'
import { lyricsSearchEnabled, searchLyrics, type LyricsCandidate } from '../api/lyricsSearch'
import { alignReference, LOW_MATCH_RATIO, type AlignmentResult, type PreviewWord } from './lyricsAlign'
import { REFERENCE_APPLIED, type LyricsAction, type LyricsResult } from './lyricsReducer'
import type { Lyrics } from './types'

// Reference lyrics: find (LRCLIB, only on the button, through the API) or
// paste a text, check it against the recognized words, preview, apply as one
// undoable lyrics edit. The reference text itself is never stored.

interface ReferencePanelProps {
  productionId: string
  lyrics: Lyrics
  dispatch(action: LyricsAction): LyricsResult
}

type Ready = Extract<AlignmentResult, { ok: true }>

function clock(ms: number): string {
  const s = Math.round(ms / 1000)
  return `${Math.floor(s / 60)}:${String(s % 60).padStart(2, '0')}`
}

function candidateLabel(c: LyricsCandidate, durationMs: number): string {
  const parts = [`${c.track} — ${c.artist}`]
  if (c.album) parts.push(c.album)
  if (c.duration_ms !== null) {
    const diff = Math.round((c.duration_ms - durationMs) / 1000)
    const versus = diff === 0 ? 'как у записи' : `${diff > 0 ? '+' : '−'}${Math.abs(diff)} с от записи`
    parts.push(`${clock(c.duration_ms)} (${versus})`)
  }
  return parts.join(' · ')
}

function searchErrorText(err: unknown): string {
  if (err instanceof ApiError) {
    if (err.status === 429) return 'Слишком часто, попробуйте через пару секунд'
    if (err.code === 'lyrics_search_disabled') return 'Поиск текстов выключен на сервере'
  }
  return 'LRCLIB недоступен — попробуйте позже или вставьте текст вручную'
}

export function ReferencePanel({ productionId, lyrics, dispatch }: ReferencePanelProps) {
  const [open, setOpen] = useState(false)
  const [enabled, setEnabled] = useState<boolean | null>(null)
  const [searching, setSearching] = useState(false)
  const [message, setMessage] = useState('')
  const [candidates, setCandidates] = useState<LyricsCandidate[]>([])
  const [text, setText] = useState('')
  const [result, setResult] = useState<AlignmentResult | null>(null)
  const searchCtrl = useRef<AbortController | null>(null)

  useEffect(() => {
    if (!open || enabled !== null) return
    const ctrl = new AbortController()
    lyricsSearchEnabled(ctrl.signal).then(setEnabled, (err) => {
      if (!isAbort(err)) setEnabled(false)
    })
    return () => ctrl.abort()
  }, [open, enabled])
  useEffect(() => () => searchCtrl.current?.abort(), [])
  // A preview belongs to the lyrics it was checked against.
  useEffect(() => setResult(null), [lyrics])

  const search = async () => {
    searchCtrl.current?.abort()
    const ctrl = new AbortController()
    searchCtrl.current = ctrl
    setSearching(true)
    setMessage('Ищу…')
    setCandidates([])
    try {
      const found = await searchLyrics(productionId, lyrics.duration_ms, ctrl.signal)
      setCandidates(found)
      setMessage(found.length > 0 ? `Найдено вариантов: ${found.length}` : 'Ничего не найдено')
    } catch (err) {
      if (isAbort(err)) return
      if (err instanceof ApiError && err.code === 'lyrics_search_disabled') setEnabled(false)
      setMessage(searchErrorText(err))
    } finally {
      if (searchCtrl.current === ctrl) setSearching(false)
    }
  }

  const apply = () => {
    if (!result?.ok) return
    const out = dispatch({ type: 'lyrics/replace', lyrics: result.lyrics })
    if (out.applied) {
      setResult(null)
      setMessage(REFERENCE_APPLIED)
    } else {
      setMessage(out.error ?? 'Текст уже совпадает с эталоном')
    }
  }

  return (
    <div className="reference-panel">
      <button type="button" aria-expanded={open} aria-controls="reference-body" onClick={() => setOpen((o) => !o)}>
        Эталонный текст
      </button>
      {open && (
        <div id="reference-body" className="reference-body">
          {enabled && (
            <div className="reference-search">
              <button type="button" onClick={() => void search()} disabled={searching}>
                Найти в LRCLIB
              </button>
              <p className="hint">В lrclib.net будут отправлены только название и исполнитель</p>
            </div>
          )}
          <p role="status" aria-live="polite" className="reference-message">
            {message}
          </p>
          {candidates.length > 0 && (
            <ul className="reference-candidates" aria-label="Найденные тексты">
              {candidates.map((c, i) => (
                <li key={i}>
                  <button
                    type="button"
                    onClick={() => {
                      setText(c.plain_lyrics)
                      setResult(null)
                    }}
                  >
                    {candidateLabel(c, lyrics.duration_ms)}
                  </button>
                </li>
              ))}
            </ul>
          )}
          <label htmlFor="reference-text">Эталонный текст песни</label>
          <textarea
            id="reference-text"
            rows={10}
            value={text}
            onChange={(e) => {
              setText(e.target.value)
              setResult(null)
            }}
          />
          <div className="actions">
            <button type="button" onClick={() => setResult(alignReference(lyrics, text))} disabled={text.trim() === ''}>
              Сверить
            </button>
          </div>
          {result && !result.ok && (
            <p className="field-error" role="alert">
              {result.error}
            </p>
          )}
          {result?.ok && <ReferencePreview result={result} onApply={apply} onBack={() => setResult(null)} />}
        </div>
      )}
    </div>
  )
}

function ReferencePreview({ result, onApply, onBack }: { result: Ready; onApply(): void; onBack(): void }) {
  const s = result.stats
  return (
    <div className="reference-preview">
      <p>{`Оставлено ${s.kept} · заменено ${s.replaced} · добавлено ${s.inserted} · удалено ${s.removed} · не размещено ${s.unplaced}`}</p>
      <p className="hint">Добавленные слова получат примерное время и будут подсвечены для проверки.</p>
      {result.matchRatio < LOW_MATCH_RATIO && (
        <p className="notice" role="alert">
          Совпало мало слов — похоже, это текст другой песни или версии. Проверьте предпросмотр перед применением.
        </p>
      )}
      <ol className="reference-lines">
        {result.lines.map((line, i) => (
          <li key={i} className={line.placed ? undefined : 'reference-unplaced'}>
            {line.words.map((w, j) => (
              <Fragment key={j}>
                {j > 0 ? ' ' : null}
                <PreviewWordView word={w} />
              </Fragment>
            ))}
            {!line.placed && <span className="ref-tag"> (не размещена)</span>}
          </li>
        ))}
      </ol>
      {result.unplaced.length > 0 && (
        <div className="reference-unplaced-list">
          <p>Не удалось разместить, вставьте вручную:</p>
          <ul>
            {result.unplaced.map((u, i) => (
              <li key={i}>{u}</li>
            ))}
          </ul>
        </div>
      )}
      <div className="actions">
        <button type="button" className="primary" onClick={onApply}>
          Применить
        </button>
        <button type="button" onClick={onBack}>
          Назад к тексту
        </button>
      </div>
    </div>
  )
}

function PreviewWordView({ word }: { word: PreviewWord }) {
  switch (word.kind) {
    case 'kept':
      return <span className="ref-word">{word.text}</span>
    case 'replaced':
      return (
        <span className="ref-word ref-replaced">
          <span className="visually-hidden">замена: </span>
          <del>{word.old}</del>
          {' → '}
          <ins>{word.text}</ins>
        </span>
      )
    case 'inserted':
      return (
        <ins className="ref-word ref-inserted" title="Добавлено, время примерное">
          <span className="visually-hidden">добавлено: </span>
          {word.text}
        </ins>
      )
    case 'removed':
      return (
        <del className="ref-word ref-removed">
          <span className="visually-hidden">удалено: </span>
          {word.old}
        </del>
      )
  }
}
```

Append to `web/src/editor/editor.css`:

```css
/* Reference lyrics panel */
.reference-panel { margin: 0.75rem 0; }
.reference-body { display: grid; gap: 0.5rem; margin-top: 0.5rem; }
.reference-body textarea { width: 100%; box-sizing: border-box; font: inherit; }
.reference-search { display: flex; flex-wrap: wrap; align-items: center; gap: 0.5rem; }
.reference-candidates { list-style: none; margin: 0; padding: 0; display: grid; gap: 0.25rem; }
.reference-candidates button { text-align: left; width: 100%; }
.reference-lines { display: grid; gap: 0.25rem; padding-left: 1.5rem; }
.ref-replaced del, .ref-removed { text-decoration: line-through; opacity: 0.7; }
.ref-replaced ins, .ref-inserted { text-decoration: underline; font-weight: 600; }
.reference-unplaced { opacity: 0.6; font-style: italic; }
.ref-tag { font-size: 0.85em; }
```

- [ ] **Step 4: Run them.** Run WEBTEST with `src/editor/ReferencePanel.test.tsx`. Expected: PASS, 5 tests. The candidate label in the second test is `Song — Band · Alb · 0:12 (+2 с от записи)`: 12 000 ms − 10 000 ms = +2 s.

- [ ] **Step 5: Commit.**

```bash
git add web/src/editor/ReferencePanel.tsx web/src/editor/ReferencePanel.test.tsx web/src/editor/editor.css
git commit -m "feat(editor): reference lyrics panel with search, preview and apply

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---

### Task 10: Mount the panel in the editor

**Files:**
- Modify: `web/src/editor/EditorPage.tsx` (lyrics section, around line 328)
- Test: `web/src/editor/EditorPage.lyrics.test.tsx`

- [ ] **Step 1: Write the failing test.** In `web/src/editor/EditorPage.lyrics.test.tsx`:
  - Add this route to the object returned by `routes()`, before `...extra`:

    ```ts
      'GET /v1/lyrics-search/status': { status: 200, body: { enabled: false } },
    ```

  - Add a new `it` inside the file's top-level `describe`. It applies a reference text and checks that the autosave sends it. `makeLyrics()` has one line, `Привет` at 0–500 ms, and the song lasts 4000 ms, so `мир` lands at 500–1100.

    ```tsx
      it('applies reference lyrics as one edit that autosaves', async () => {
        const fetchMock = await open()
        fireEvent.click(screen.getByRole('button', { name: 'Эталонный текст' }))
        await settle()
        fireEvent.change(screen.getByLabelText('Эталонный текст песни'), { target: { value: 'Привет мир' } })
        fireEvent.click(screen.getByRole('button', { name: 'Сверить' }))
        fireEvent.click(screen.getByRole('button', { name: 'Применить' }))
        await act(async () => {
          vi.advanceTimersByTime(600)
        })
        await settle()
        const posts = callsTo(fetchMock, 'POST', POST_PATH)
        expect(posts).toHaveLength(1)
        const line = body(posts[0]).lyrics.lines[0]
        expect(line.text).toBe('Привет мир')
        expect(line.words[1]).toEqual({ text: 'мир', start_ms: 500, end_ms: 1100, confidence: 0.4 })
      })
    ```

  If other tests in this file already flush the autosave with a helper (search the file for `advanceTimersByTime`), use that helper instead of the `act` block. It does the same thing.

- [ ] **Step 2: Run it.** Run WEBTEST with `src/editor/EditorPage.lyrics.test.tsx`. Expected: the new test FAILS (no button «Эталонный текст»). The existing tests still PASS.

- [ ] **Step 3: Implement.** In `web/src/editor/EditorPage.tsx`, add the import next to the other editor imports:

```ts
import { ReferencePanel } from './ReferencePanel'
```

In the lyrics section, put the panel between the heading and the timeline:

```tsx
          <h2 id="lyrics-heading">Текст и тайминг</h2>
          <ReferencePanel productionId={productionId} lyrics={lyrics} dispatch={rev.dispatchLyrics} />
          <LyricsTimeline lyrics={lyrics} selectedLineId={lyricLine} onSelectLine={setLyricLine} dispatch={rev.dispatchLyrics} />
```

- [ ] **Step 4: Run it.** Run WEBTEST with `src/editor/EditorPage.lyrics.test.tsx src/editor/EditorPage.test.tsx`. Expected: PASS. If an `EditorPage.test.tsx` test opens the lyrics section and fails with `no route GET /v1/lyrics-search/status`, the panel was opened by that test. That cannot happen, because the panel only fetches when it is expanded. Treat it as a bug in this task.

- [ ] **Step 5: Commit.**

```bash
git add web/src/editor/EditorPage.tsx web/src/editor/EditorPage.lyrics.test.tsx
git commit -m "feat(editor): reference lyrics panel in the lyrics section

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---

### Task 11: Full verification

- [ ] **Step 1: Go.** Run `go build ./... && go vet ./... && go test ./...`. Expected: PASS. Database-backed tests skip without their scratch database, exactly as before this branch. Never point them at the stand database.
- [ ] **Step 2: Web.** Run the full WEBTEST: `sh -c "npm test -- --pool=vmThreads --maxWorkers=2 && npm run build"`. Expected: all tests pass and `vite build` succeeds with no TypeScript errors.
- [ ] **Step 3: Privacy check.** Run `git grep -n "Title\|Artist" internal/lyricsref/handler.go`. Expected: the only matches are `p.Title, p.Artist` in the `Search` call. No `log.Printf` line mentions them.
- [ ] **Step 4:** If anything failed, fix it in the task it belongs to, re-run, and commit with a `fix(...)` message. Do not weaken a test to make it pass.

---

### Task 12: Deploy to the local stand (manual, with the user)

This task changes the running stand (Compose project `karaoke`, http://localhost:18080). Before Step 3, confirm with the user. Never touch `prodflow-*`, `debion-*` or any other foreign container. Never run `down -v`.

- [ ] **Step 1: Export the sources.** From the worktree, export the committed tree with LF line endings into a fresh scratch directory:

```bash
SCRATCH="C:/Users/bob09/AppData/Local/Temp/claude/4ad9dc71544df1f0/68654c55-58fc-46bb-b70c-0e677ef33002/scratchpad"
rm -rf "$SCRATCH/build-lyricsref" && mkdir -p "$SCRATCH/build-lyricsref"
git -c core.autocrlf=false archive HEAD | tar -x -C "$SCRATCH/build-lyricsref"
```

- [ ] **Step 2: Build the API image.** This is the only Docker build at this point. Keep a rollback tag first:

```bash
docker tag karaoke-api:local karaoke-api:local-pre-lyricsref
docker build -f "$SCRATCH/build-lyricsref/deploy/api.Dockerfile" -t karaoke-api:local "$SCRATCH/build-lyricsref"
```

Expected: the build succeeds. It runs the web build inside the image.

- [ ] **Step 3: Enable search on the stand.** Append `KARAOKE_LYRICS_SEARCH_ENABLED=true` to `C:\Users\bob09\AppData\Local\Temp\claude\4ad9dc71544df1f0\68654c55-58fc-46bb-b70c-0e677ef33002\scratchpad\karaoke-local-18080.env`. Then recreate only the API:

```bash
docker compose -p karaoke -f deploy/docker-compose.yml --env-file "C:\Users\bob09\AppData\Local\Temp\claude\4ad9dc71544df1f0\68654c55-58fc-46bb-b70c-0e677ef33002\scratchpad\karaoke-local-18080.env" up -d --no-build --no-deps api
```

Check: `docker exec karaoke-api-1 printenv LYRICS_SEARCH_ENABLED` prints `true`, and the API log has `reference lyrics search enabled`.

- [ ] **Step 4: Manual check in the browser.** Use the local admin account.
  1. Open a production's editor and expand «Эталонный текст».
  2. Press «Найти в LRCLIB», pick a candidate and press «Сверить».
  3. Review the preview, then «Применить», «Отменить», «Применить» again.
  4. Wait for «Сохранено».
  5. Render a package and check that the player shows the corrected words.

  Report what was seen, including any candidate that was clearly a different song or version.

- [ ] **Step 5: Rollback (only if needed).** Run `docker tag karaoke-api:local-pre-lyricsref karaoke-api:local`. Set `KARAOKE_LYRICS_SEARCH_ENABLED=false` in the stand env and recreate `api` with the command from Step 3.
