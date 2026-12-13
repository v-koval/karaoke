package imagesearch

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
	"sync"
	"testing"
	"time"

	"karaoke/internal/auth"
	"karaoke/internal/productions"
)

const (
	hProdID  = "0b8f8c3e-6a7d-4f1e-9a2b-3c4d5e6f7a8b"
	hOtherID = "1b8f8c3e-6a7d-4f1e-9a2b-3c4d5e6f7a8b"
)

type finderCall struct{ production, title, artist string }

type fakeFinder struct {
	calls  []finderCall
	result Results
	err    error
	hook   func(ctx context.Context) // runs inside Search, e.g. to cancel the request
}

func (f *fakeFinder) Search(ctx context.Context, production, title, artist string) (Results, error) {
	f.calls = append(f.calls, finderCall{production, title, artist})
	if f.hook != nil {
		f.hook(ctx)
	}
	if ctx.Err() != nil {
		return Results{}, ctx.Err()
	}
	return f.result, f.err
}

type fakeProds struct {
	p   productions.Production
	err error
}

func (f *fakeProds) Get(_ context.Context, _ auth.User, id string) (productions.Production, error) {
	if f.err != nil {
		return productions.Production{}, f.err
	}
	if id != f.p.ID {
		return productions.Production{}, productions.ErrNotFound
	}
	return f.p, nil
}

type attachCall struct {
	id string
	in productions.FoundCover
}

// fakeCovers keeps one source per byte content like the repository: a later
// pick never replaces an Openverse attribution.
type fakeCovers struct {
	mu     sync.Mutex
	calls  []attachCall
	result productions.CoverResult
	err    error
	stored map[string]productions.CoverSource
}

func (f *fakeCovers) AttachFoundCover(_ context.Context, _ auth.User, id string, in productions.FoundCover) (productions.CoverResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, attachCall{id, in})
	if f.err != nil {
		return productions.CoverResult{}, f.err
	}
	if f.stored == nil {
		f.stored = map[string]productions.CoverSource{}
	}
	key := string(in.Bytes)
	if old, ok := f.stored[key]; !ok || old.Source != SourceOpenverse || in.Source == SourceOpenverse {
		f.stored[key] = productions.CoverSource{Source: in.Source, Title: in.Title, Credit: in.Credit, License: in.License, LandingURL: in.Landing}
	}
	res := f.result
	src := f.stored[key]
	res.Source = &src
	return res, nil
}

func (f *fakeCovers) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

var pngBytes = []byte("\x89PNG\r\n\x1a\nfake-png-body")

type hrig struct {
	h      *Handler
	mux    *http.ServeMux
	finder *fakeFinder
	prods  *fakeProds
	covers *fakeCovers
	signer *Signer
	img    *httptest.Server
	onImg  func(w http.ResponseWriter, r *http.Request) // overrides /img
	clock  time.Time
	user   string
}

func newHRig(t *testing.T, enabled bool) *hrig {
	t.Helper()
	r := &hrig{user: "u1", clock: time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)}
	r.img = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/img":
			if r.onImg != nil {
				r.onImg(w, req)
				return
			}
			w.Header().Set("Content-Type", "image/png")
			w.Write(pngBytes)
		case "/big":
			w.Write(make([]byte, productions.MaxCoverBytes+1))
		default:
			http.NotFound(w, req)
		}
	}))
	t.Cleanup(r.img.Close)
	r.finder = &fakeFinder{result: Results{Album: []Candidate{}, ByTitle: []Candidate{}}}
	r.prods = &fakeProds{p: productions.Production{ID: hProdID, Title: "Желтый лист", Artist: "Группа"}}
	r.covers = &fakeCovers{result: productions.CoverResult{Cover: productions.Cover{ID: "c1", ProductionID: hProdID, MIME: "image/png"}, Created: true}}
	r.signer = NewSigner(bytes.Repeat([]byte{7}, 32), nil)
	r.h = NewHandler(Options{
		Enabled: enabled, Finder: r.finder, Signer: r.signer, Fetcher: testFetcher(r.img),
		Productions: r.prods, Covers: r.covers,
		Now: func() time.Time { return r.clock },
	})
	r.h.actor = func(*http.Request) (auth.User, bool) { return auth.User{ID: r.user, Role: auth.RoleEditor}, true }
	r.mux = http.NewServeMux()
	r.mux.HandleFunc("GET /v1/image-search/status", r.h.status)
	r.mux.HandleFunc("POST /v1/productions/{id}/background-search", r.h.search)
	r.mux.HandleFunc("POST /v1/productions/{id}/background-pick", r.h.pick)
	return r
}

func (r *hrig) do(ctx context.Context, method, path, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, strings.NewReader(body)).WithContext(ctx)
	r.mux.ServeHTTP(rec, req)
	return rec
}

func (r *hrig) search(id string) *httptest.ResponseRecorder {
	return r.do(context.Background(), http.MethodPost, "/v1/productions/"+id+"/background-search", "{}")
}

func (r *hrig) pick(id, token string) *httptest.ResponseRecorder {
	b, _ := json.Marshal(map[string]string{"token": token})
	return r.do(context.Background(), http.MethodPost, "/v1/productions/"+id+"/background-pick", string(b))
}

func (r *hrig) token(production, path string) string {
	return r.signer.Sign(Pick{Production: production, Source: SourceOpenverse, URL: r.img.URL + path,
		Title: "Осень", Credit: "Иван · CC BY 2.0", License: "by", Landing: "https://example.org/p/1"})
}

func hdecode(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var v map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatalf("body %q: %v", rec.Body.String(), err)
	}
	return v
}

func wantProblem(t *testing.T, rec *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if rec.Code != status || hdecode(t, rec)["code"] != code {
		t.Fatalf("want %d %s, got %d %s", status, code, rec.Code, rec.Body)
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control %q", rec.Header().Get("Cache-Control"))
	}
}

func TestHandlerStatus(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		rec := newHRig(t, enabled).do(context.Background(), http.MethodGet, "/v1/image-search/status", "")
		if rec.Code != 200 || hdecode(t, rec)["enabled"] != enabled || rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("enabled=%v: %d %s", enabled, rec.Code, rec.Body)
		}
	}
}

func TestHandlerEnabledNeedsEveryCollaborator(t *testing.T) {
	r := newHRig(t, true)
	full := Options{Enabled: true, Finder: r.finder, Signer: r.signer, Fetcher: testFetcher(r.img), Productions: r.prods, Covers: r.covers}
	if !NewHandler(full).enabled {
		t.Fatal("not enabled with every collaborator")
	}
	for name, drop := range map[string]func(*Options){
		"finder":      func(o *Options) { o.Finder = nil },
		"signer":      func(o *Options) { o.Signer = nil },
		"fetcher":     func(o *Options) { o.Fetcher = nil },
		"productions": func(o *Options) { o.Productions = nil },
		"covers":      func(o *Options) { o.Covers = nil },
	} {
		o := full
		drop(&o)
		if NewHandler(o).enabled {
			t.Fatalf("enabled without %s", name)
		}
	}
}

type sessionStore struct{ rec auth.SessionRecord }

func (sessionStore) UserByEmail(context.Context, string) (auth.UserRecord, error) {
	return auth.UserRecord{}, auth.ErrNotFound
}
func (sessionStore) CreateSession(context.Context, string, []byte, []byte, time.Time) error {
	return nil
}
func (s sessionStore) SessionByTokenHash(context.Context, []byte) (auth.SessionRecord, error) {
	return s.rec, nil
}
func (sessionStore) DeleteSession(context.Context, []byte) error { return nil }
func (sessionStore) CreateAdminIfNone(context.Context, string, string) (bool, error) {
	return false, nil
}

func TestHandlerRoutesForbidParticipants(t *testing.T) {
	r := newHRig(t, true)
	svc := auth.NewService(sessionStore{rec: auth.SessionRecord{
		User:   auth.User{ID: "p1", Email: "p@example.com", Role: auth.RoleParticipant},
		Active: true, CSRFHash: auth.HashToken("csrf"), ExpiresAt: time.Now().Add(time.Hour),
	}}, auth.Options{})
	mux := http.NewServeMux()
	r.h.Register(mux)
	h := svc.Middleware(mux)
	for _, c := range []struct{ method, path string }{
		{http.MethodGet, "/v1/image-search/status"},
		{http.MethodPost, "/v1/productions/" + hProdID + "/background-search"},
		{http.MethodPost, "/v1/productions/" + hProdID + "/background-pick"},
	} {
		req := httptest.NewRequest(c.method, c.path, strings.NewReader(`{"token":"`+r.token(hProdID, "/img")+`"}`))
		req.AddCookie(&http.Cookie{Name: auth.SessionCookie, Value: "session"})
		req.AddCookie(&http.Cookie{Name: auth.CSRFCookie, Value: "csrf"})
		req.Header.Set(auth.CSRFHeader, "csrf")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden || hdecode(t, rec)["code"] != "forbidden" {
			t.Fatalf("%s %s: %d %s", c.method, c.path, rec.Code, rec.Body)
		}
	}
	if len(r.finder.calls) != 0 || r.covers.count() != 0 {
		t.Fatal("a participant reached the search or the attacher")
	}
}

func TestHandlerRoutesRequireAuthentication(t *testing.T) {
	r := newHRig(t, true)
	mux := http.NewServeMux()
	r.h.Register(mux)
	for _, c := range []struct{ method, path string }{
		{http.MethodGet, "/v1/image-search/status"},
		{http.MethodPost, "/v1/productions/" + hProdID + "/background-search"},
		{http.MethodPost, "/v1/productions/" + hProdID + "/background-pick"},
	} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(c.method, c.path, strings.NewReader("{}")))
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s: %d", c.method, c.path, rec.Code)
		}
	}
}

func TestHandlerUnauthenticatedActor(t *testing.T) {
	r := newHRig(t, true)
	r.h.actor = func(*http.Request) (auth.User, bool) { return auth.User{}, false }
	wantProblem(t, r.search(hProdID), 401, "unauthenticated")
	wantProblem(t, r.pick(hProdID, r.token(hProdID, "/img")), 401, "unauthenticated")
}

func TestSearchDisabledIs404(t *testing.T) {
	r := newHRig(t, false)
	wantProblem(t, r.search(hProdID), 404, "image_search_disabled")
	if len(r.finder.calls) != 0 {
		t.Fatal("searched while disabled")
	}
}

func TestSearchForeignProductionIs404(t *testing.T) {
	r := newHRig(t, true)
	wantProblem(t, r.search(hOtherID), 404, "not_found")
	r.prods.err = productions.ErrForbidden
	wantProblem(t, r.search(hProdID), 404, "not_found")
	if len(r.finder.calls) != 0 {
		t.Fatal("searched a foreign production")
	}
}

func TestSearchLoadFailureIs500(t *testing.T) {
	r := newHRig(t, true)
	r.prods.err = errors.New("db down")
	wantProblem(t, r.search(hProdID), 500, "internal_error")
}

func TestSearchPassesTheProductionTitleAndArtist(t *testing.T) {
	r := newHRig(t, true)
	r.finder.result = Results{Album: []Candidate{{Token: "t", Source: SourceDeezer, Title: "A"}}, ByTitle: []Candidate{}}
	rec := r.search(hProdID)
	if rec.Code != 200 || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if len(r.finder.calls) != 1 || r.finder.calls[0] != (finderCall{hProdID, "Желтый лист", "Группа"}) {
		t.Fatalf("calls %+v", r.finder.calls)
	}
	album := hdecode(t, rec)["album"].([]any)
	if len(album) != 1 || album[0].(map[string]any)["source"] != SourceDeezer {
		t.Fatalf("body %s", rec.Body)
	}
}

func TestSearchEmptyResultsAreEmptyLists(t *testing.T) {
	r := newHRig(t, true)
	r.finder.result = Results{} // nil slices from a finder still serialise as []
	rec := r.search(hProdID)
	if rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != `{"album":[],"by_title":[]}` {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestSearchRateLimitPerUser(t *testing.T) {
	r := newHRig(t, true)
	if rec := r.search(hProdID); rec.Code != 200 {
		t.Fatalf("first %d", rec.Code)
	}
	rec := r.search(hProdID)
	wantProblem(t, rec, 429, "rate_limited")
	if rec.Header().Get("Retry-After") != "5" {
		t.Fatalf("Retry-After %q", rec.Header().Get("Retry-After"))
	}
	r.user = "u2"
	if rec := r.search(hProdID); rec.Code != 200 {
		t.Fatalf("other user %d", rec.Code)
	}
	r.user = "u1"
	r.clock = r.clock.Add(5 * time.Second)
	if rec := r.search(hProdID); rec.Code != 200 {
		t.Fatalf("after interval %d", rec.Code)
	}
	if len(r.finder.calls) != 3 {
		t.Fatalf("calls %d", len(r.finder.calls))
	}
}

func TestSearchRejectedRequestsDoNotConsumeTheSlot(t *testing.T) {
	r := newHRig(t, true)
	r.search(hOtherID)
	if rec := r.search(hProdID); rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestSearchBlankTitleSkipsTheFinderAndTheSlot(t *testing.T) {
	r := newHRig(t, true)
	r.prods.p.Title = "  "
	rec := r.search(hProdID)
	if rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != `{"album":[],"by_title":[]}` || len(r.finder.calls) != 0 {
		t.Fatalf("%d %s calls=%d", rec.Code, rec.Body, len(r.finder.calls))
	}
	r.prods.p.Title = "Желтый лист"
	if rec := r.search(hProdID); rec.Code != 200 || len(r.finder.calls) != 1 {
		t.Fatalf("after blank %d", rec.Code)
	}
}

func TestSearchUnavailableIs502AndLogsNoTitle(t *testing.T) {
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prev) })
	r := newHRig(t, true)
	r.finder.err = fmt.Errorf("%w: Желтый лист Группа", ErrUnavailable)
	rec := r.search(hProdID)
	wantProblem(t, rec, 502, "image_search_unavailable")
	if strings.Contains(rec.Body.String(), "Желтый") {
		t.Fatalf("body %s", rec.Body)
	}
	l := buf.String()
	if !strings.Contains(l, hProdID) || strings.Contains(l, "Желтый") || strings.Contains(l, "Группа") {
		t.Fatalf("log %q", l)
	}
}

func TestSearchClientGoneWritesNothing(t *testing.T) {
	r := newHRig(t, true)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r.finder.hook = func(context.Context) { cancel() }
	rec := r.do(ctx, http.MethodPost, "/v1/productions/"+hProdID+"/background-search", "{}")
	if rec.Body.Len() != 0 || rec.Header().Get("Content-Type") != "" {
		t.Fatalf("wrote %d %s", rec.Code, rec.Body)
	}
}

func TestPickDisabledIs404(t *testing.T) {
	r := newHRig(t, false)
	wantProblem(t, r.pick(hProdID, r.token(hProdID, "/img")), 404, "image_search_disabled")
}

func TestPickRejectsBadBodies(t *testing.T) {
	r := newHRig(t, true)
	for _, body := range []string{"", "{", `{"token":"x","extra":1}`, `{"token":"x"} {}`, `{"token":"` + strings.Repeat("a", 9000) + `"}`} {
		rec := r.do(context.Background(), http.MethodPost, "/v1/productions/"+hProdID+"/background-pick", body)
		wantProblem(t, rec, 400, "invalid_request")
	}
}

func TestPickRejectsTamperedAndForeignTokens(t *testing.T) {
	r := newHRig(t, true)
	tok := r.token(hProdID, "/img")
	tampered := tok[:len(tok)-2] + "AA"
	if tampered == tok {
		tampered = tok[:len(tok)-2] + "BB"
	}
	wantProblem(t, r.pick(hProdID, tampered), 400, "invalid_token")
	wantProblem(t, r.pick(hProdID, ""), 400, "invalid_token")
	// a token issued for another production does not work here
	wantProblem(t, r.pick(hProdID, r.token(hOtherID, "/img")), 400, "invalid_token")
	if len(r.covers.calls) != 0 {
		t.Fatal("attached with a bad token")
	}
}

func TestPickForeignProductionIs404(t *testing.T) {
	r := newHRig(t, true)
	wantProblem(t, r.pick(hOtherID, r.token(hOtherID, "/img")), 404, "not_found")
	if len(r.covers.calls) != 0 {
		t.Fatal("attached to a foreign production")
	}
}

func TestPickDownloadsAndAttaches(t *testing.T) {
	r := newHRig(t, true)
	rec := r.pick(hProdID, r.token(hProdID, "/img"))
	if rec.Code != 201 || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if len(r.covers.calls) != 1 {
		t.Fatalf("calls %d", len(r.covers.calls))
	}
	c := r.covers.calls[0]
	want := productions.FoundCover{Bytes: pngBytes, Source: SourceOpenverse, Title: "Осень", Credit: "Иван · CC BY 2.0", License: "by", Landing: "https://example.org/p/1"}
	if c.id != hProdID || !bytes.Equal(c.in.Bytes, want.Bytes) || c.in.Source != want.Source || c.in.Title != want.Title ||
		c.in.Credit != want.Credit || c.in.License != want.License || c.in.Landing != want.Landing {
		t.Fatalf("attach %+v", c)
	}
	body := hdecode(t, rec)
	src, _ := body["source"].(map[string]any)
	if body["created"] != true || body["cover"].(map[string]any)["id"] != "c1" || src["source"] != SourceOpenverse ||
		src["title"] != "Осень" || src["credit"] != "Иван · CC BY 2.0" || src["license"] != "by" || src["landing_url"] != "https://example.org/p/1" {
		t.Fatalf("body %s", rec.Body)
	}
}

func TestPickExistingCoverIs200(t *testing.T) {
	r := newHRig(t, true)
	r.covers.result.Created = false
	rec := r.pick(hProdID, r.token(hProdID, "/img"))
	if rec.Code != 200 || hdecode(t, rec)["created"] != false {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestPickDownloadFailures(t *testing.T) {
	r := newHRig(t, true)
	wantProblem(t, r.pick(hProdID, r.token(hProdID, "/missing")), 502, "image_download_failed")
	wantProblem(t, r.pick(hProdID, r.token(hProdID, "/big")), 422, "image_too_large")
	if len(r.covers.calls) != 0 {
		t.Fatal("attached after a failed download")
	}
}

func TestPickClientGoneDuringDownloadWritesNothing(t *testing.T) {
	r := newHRig(t, true)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r.onImg = func(w http.ResponseWriter, req *http.Request) {
		cancel()
		select {
		case <-req.Context().Done():
		case <-time.After(5 * time.Second):
		}
	}
	b, _ := json.Marshal(map[string]string{"token": r.token(hProdID, "/img")})
	rec := r.do(ctx, http.MethodPost, "/v1/productions/"+hProdID+"/background-pick", string(b))
	if rec.Body.Len() != 0 || rec.Header().Get("Content-Type") != "" || len(r.covers.calls) != 0 {
		t.Fatalf("wrote %d %s", rec.Code, rec.Body)
	}
}

func TestPickAttachErrors(t *testing.T) {
	cases := []struct {
		err    error
		status int
		code   string
	}{
		{&productions.Error{Kind: productions.KindInvalid, Code: "invalid_image", Message: "bad"}, 422, "invalid_image"},
		{&productions.Error{Kind: productions.KindInvalid, Code: "image_too_large", Message: "big"}, 422, "image_too_large"},
		{&productions.Error{Kind: productions.KindTooLarge, Code: "too_large", Message: "10 MiB"}, 422, "image_too_large"},
		{&productions.Error{Kind: productions.KindInvalid, Code: "invalid_source", Message: "src"}, 400, "invalid_token"},
		{productions.ErrNotFound, 404, "not_found"},
		{productions.ErrForbidden, 404, "not_found"},
		{errors.New("storage down https://s3.local/x"), 500, "internal_error"},
	}
	for _, c := range cases {
		r := newHRig(t, true)
		r.covers.err = c.err
		wantProblem(t, r.pick(hProdID, r.token(hProdID, "/img")), c.status, c.code)
	}
}

func TestPickLogsNoTokenOrURL(t *testing.T) {
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prev) })
	r := newHRig(t, true)
	tok := r.token(hProdID, "/img")
	r.pick(hProdID, tok)
	r.pick(hProdID, r.token(hProdID, "/missing"))
	r.covers.err = errors.New("storage down https://s3.local/x Осень")
	r.pick(hProdID, tok)
	l := buf.String()
	if !strings.Contains(l, hProdID) || strings.Contains(l, tok[:20]) || strings.Contains(l, "https://") ||
		strings.Contains(l, "Осень") || strings.Contains(l, "Иван") {
		t.Fatalf("log %q", l)
	}
}

func TestPickResponseCarriesTheStoredSource(t *testing.T) {
	r := newHRig(t, true)
	if rec := r.pick(hProdID, r.token(hProdID, "/img")); rec.Code != 201 {
		t.Fatalf("openverse pick %d %s", rec.Code, rec.Body)
	}
	r.covers.result.Created = false
	deezer := r.signer.Sign(Pick{Production: hProdID, Source: SourceDeezer, URL: r.img.URL + "/img",
		Title: "Альбом", Landing: "https://example.org/album/2"})
	rec := r.pick(hProdID, deezer)
	if rec.Code != 200 {
		t.Fatalf("deezer pick %d %s", rec.Code, rec.Body)
	}
	src, _ := hdecode(t, rec)["source"].(map[string]any)
	if src["source"] != SourceOpenverse || src["credit"] != "Иван · CC BY 2.0" || src["title"] != "Осень" ||
		src["license"] != "by" || src["landing_url"] != "https://example.org/p/1" {
		t.Fatalf("second pick source %s", rec.Body)
	}
}

func TestPickRefusesUnsafeURLs(t *testing.T) {
	r := newHRig(t, true)
	for _, u := range []string{"http://" + strings.TrimPrefix(r.img.URL, "https://") + "/img", "https://10.0.0.1/img", "https://192.168.1.10/img"} {
		tok := r.signer.Sign(Pick{Production: hProdID, Source: SourceOpenverse, URL: u})
		wantProblem(t, r.pick(hProdID, tok), 502, "image_download_failed")
	}
	if r.covers.count() != 0 {
		t.Fatal("attached an unsafe download")
	}
}

func TestPicksAreNotCountedBySearchLimiter(t *testing.T) {
	r := newHRig(t, true)
	if rec := r.search(hProdID); rec.Code != 200 {
		t.Fatalf("search %d", rec.Code)
	}
	if rec := r.pick(hProdID, r.token(hProdID, "/img")); rec.Code != 201 {
		t.Fatalf("pick after search %d %s", rec.Code, rec.Body)
	}
	r.clock = r.clock.Add(4 * time.Second)
	wantProblem(t, r.search(hProdID), 429, "rate_limited")
	r.clock = r.clock.Add(time.Second) // 5 s after the first search, whatever the pick did
	if rec := r.search(hProdID); rec.Code != 200 {
		t.Fatalf("search after the interval %d %s", rec.Code, rec.Body)
	}
}

func TestPickConcurrencyIsBounded(t *testing.T) {
	r := newHRig(t, true)
	arrived := make(chan struct{}, 8)
	release := make(chan struct{})
	r.onImg = func(w http.ResponseWriter, req *http.Request) {
		arrived <- struct{}{}
		select {
		case <-release:
		case <-req.Context().Done():
			return
		}
		w.Write(pngBytes)
	}
	tok := r.token(hProdID, "/img")
	codes := make(chan int, 2)
	for i := 0; i < 2; i++ {
		go func() { codes <- r.pick(hProdID, tok).Code }()
	}
	for i := 0; i < 2; i++ {
		select {
		case <-arrived:
		case <-time.After(5 * time.Second):
			t.Fatal("downloads did not start")
		}
	}
	rec := r.pick(hProdID, tok)
	wantProblem(t, rec, 429, "rate_limited")
	if rec.Header().Get("Retry-After") != "2" {
		t.Fatalf("Retry-After %q", rec.Header().Get("Retry-After"))
	}
	close(release)
	for i := 0; i < 2; i++ {
		if c := <-codes; c != 201 {
			t.Fatalf("held pick %d", c)
		}
	}
	if rec := r.pick(hProdID, tok); rec.Code != 201 {
		t.Fatalf("after release %d %s", rec.Code, rec.Body)
	}
}

func TestPickSlotsAreReleasedOnFailureAndCancel(t *testing.T) {
	r := newHRig(t, true)
	for i := 0; i < 3; i++ {
		// download failures
		wantProblem(t, r.pick(hProdID, r.token(hProdID, "/missing")), 502, "image_download_failed")
		wantProblem(t, r.pick(hProdID, r.token(hProdID, "/big")), 422, "image_too_large")
		// attach failure
		r.covers.err = errors.New("db down")
		wantProblem(t, r.pick(hProdID, r.token(hProdID, "/img")), 500, "internal_error")
		r.covers.err = nil
		// client gone during the download
		ctx, cancel := context.WithCancel(context.Background())
		r.onImg = func(w http.ResponseWriter, req *http.Request) {
			cancel()
			<-req.Context().Done()
		}
		b, _ := json.Marshal(map[string]string{"token": r.token(hProdID, "/img")})
		r.do(ctx, http.MethodPost, "/v1/productions/"+hProdID+"/background-pick", string(b))
		cancel()
		r.onImg = nil
	}
	if rec := r.pick(hProdID, r.token(hProdID, "/img")); rec.Code != 201 {
		t.Fatalf("slots leaked: %d %s", rec.Code, rec.Body)
	}
}
