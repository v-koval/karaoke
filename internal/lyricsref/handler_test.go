package lyricsref

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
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
	user  string
	prods *fakeProductions
}

func newRig(t *testing.T, enabled bool) *rig {
	t.Helper()
	r := &rig{s: &fakeSearcher{}, user: "u1", clock: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)}
	r.prods = &fakeProductions{p: productions.Production{ID: prodID, Title: "Желтый лист", Artist: "Группа"}}
	r.h = NewHandler(Options{
		Enabled: enabled, Searcher: r.s,
		Productions: r.prods,
		Now:         func() time.Time { return r.clock },
	})
	r.h.actor = func(*http.Request) (auth.User, bool) { return auth.User{ID: r.user, Role: auth.RoleEditor}, true }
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
		if rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("status Cache-Control %q", rec.Header().Get("Cache-Control"))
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
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("error Cache-Control %q", rec.Header().Get("Cache-Control"))
	}
}

func TestSearchRejectsBadDuration(t *testing.T) {
	r := newRig(t, true)
	for _, q := range []string{"?duration_ms=-1", "?duration_ms=abc", "?duration_ms=604800001", "?duration_ms=%2B5", "?duration_ms=%205"} {
		if rec := r.get(searchPath(q)); rec.Code != 400 {
			t.Fatalf("%s: %d", q, rec.Code)
		} else if decode(t, rec)["code"] != "invalid_request" {
			t.Fatalf("%s: %s", q, rec.Body)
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

func TestSearchRateLimitIsPerUser(t *testing.T) {
	r := newRig(t, true)
	if rec := r.get(searchPath("")); rec.Code != 200 {
		t.Fatalf("u1 first %d", rec.Code)
	}
	if rec := r.get(searchPath("")); rec.Code != 429 {
		t.Fatalf("u1 second %d", rec.Code)
	}
	r.user = "u2"
	if rec := r.get(searchPath("")); rec.Code != 200 {
		t.Fatalf("u2 in the same window %d", rec.Code)
	}
}

func TestSearchRejectedRequestsDoNotConsumeTheSlot(t *testing.T) {
	r := newRig(t, true)
	if rec := r.get(searchPath("?duration_ms=abc")); rec.Code != 400 {
		t.Fatalf("%d", rec.Code)
	}
	if rec := r.get("/v1/productions/1b8f8c3e-6a7d-4f1e-9a2b-3c4d5e6f7a8b/lyrics-search"); rec.Code != 404 {
		t.Fatalf("%d", rec.Code)
	}
	if len(r.s.calls) != 0 {
		t.Fatal("searched on a rejected request")
	}
	if rec := r.get(searchPath("")); rec.Code != 200 {
		t.Fatalf("valid request after rejects %d %s", rec.Code, rec.Body)
	}
}

func TestSearchForbiddenIsNotFound(t *testing.T) {
	r := newRig(t, true)
	r.prods.err = productions.ErrForbidden
	rec := r.get(searchPath(""))
	if rec.Code != 404 || decode(t, rec)["code"] != "not_found" || len(r.s.calls) != 0 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestSearchLoadFailureIs500(t *testing.T) {
	r := newRig(t, true)
	r.prods.err = errors.New("db down")
	rec := r.get(searchPath(""))
	if rec.Code != 500 || decode(t, rec)["code"] != "internal_error" || len(r.s.calls) != 0 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestSearchBlankTitleSkipsTheSearcherAndTheSlot(t *testing.T) {
	r := newRig(t, true)
	r.prods.p.Title = "  	 "
	rec := r.get(searchPath(""))
	if rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != `{"candidates":[]}` || len(r.s.calls) != 0 {
		t.Fatalf("%d %s calls=%d", rec.Code, rec.Body, len(r.s.calls))
	}
	r.prods.p.Title = "Желтый лист"
	if rec := r.get(searchPath("")); rec.Code != 200 || len(r.s.calls) != 1 {
		t.Fatalf("after blank %d calls=%d", rec.Code, len(r.s.calls))
	}
}

func TestSearchLogsNoTitleOrArtist(t *testing.T) {
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prev) })
	r := newRig(t, true)
	r.get(searchPath(""))
	if !strings.Contains(buf.String(), prodID) || strings.Contains(buf.String(), "Желтый") || strings.Contains(buf.String(), "Группа") {
		t.Fatalf("log %q", buf.String())
	}
}

func TestSearchFailureLogsNoTitleOrArtist(t *testing.T) {
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prev) })
	r := newRig(t, true)
	r.s.err = fmt.Errorf("%w: Желтый лист Группа", ErrUnavailable)
	rec := r.get(searchPath(""))
	if rec.Code != 502 || strings.Contains(rec.Body.String(), "Желтый") || strings.Contains(rec.Body.String(), "Группа") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	l := buf.String()
	if !strings.Contains(l, "outcome=unavailable") || !strings.Contains(l, prodID) || strings.Contains(l, "Желтый") || strings.Contains(l, "Группа") {
		t.Fatalf("log %q", l)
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
