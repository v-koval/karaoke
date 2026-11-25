package revisions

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
	"karaoke/internal/contracts"
)

type sessionStore struct{ sessions map[string]auth.SessionRecord }

func (s sessionStore) UserByEmail(context.Context, string) (auth.UserRecord, error) {
	return auth.UserRecord{}, auth.ErrNotFound
}
func (s sessionStore) CreateSession(context.Context, string, []byte, []byte, time.Time) error {
	return nil
}
func (s sessionStore) SessionByTokenHash(_ context.Context, h []byte) (auth.SessionRecord, error) {
	if r, ok := s.sessions[string(h)]; ok {
		return r, nil
	}
	return auth.SessionRecord{}, auth.ErrNotFound
}
func (s sessionStore) DeleteSession(context.Context, []byte) error { return nil }
func (s sessionStore) CreateAdminIfNone(context.Context, string, string) (bool, error) {
	return false, nil
}

type fakeAPI struct {
	err         error
	calls       []string
	user        auth.User
	id, against string
	in          ChildInput
	listResult  []Revision
	revision    Revision
	diff        Diff
	preErr      error
}

func (f *fakeAPI) List(_ context.Context, u auth.User, productionID string) ([]Revision, error) {
	f.calls, f.user, f.id = append(f.calls, "list"), u, productionID
	return f.listResult, f.err
}
func (f *fakeAPI) Get(_ context.Context, u auth.User, id string) (Revision, error) {
	f.calls, f.user, f.id = append(f.calls, "get"), u, id
	return f.revision, f.err
}
func (f *fakeAPI) CreateChild(_ context.Context, u auth.User, id string, in ChildInput) (Revision, error) {
	f.calls, f.user, f.id, f.in = append(f.calls, "child"), u, id, in
	return f.revision, f.err
}
func (f *fakeAPI) Diff(_ context.Context, u auth.User, id, against string) (Diff, error) {
	f.calls, f.user, f.id, f.against = append(f.calls, "diff"), u, id, against
	return f.diff, f.err
}

const rid = "11111111-2222-4333-8444-555555555555"

type harness struct {
	h    http.Handler
	api  *fakeAPI
	toks map[string][2]string
	hd   *Handler
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	store := sessionStore{sessions: map[string]auth.SessionRecord{}}
	toks := map[string][2]string{}
	for _, role := range []string{"admin", "editor"} {
		tok, th, _ := auth.NewToken()
		csrf, ch, _ := auth.NewToken()
		store.sessions[string(th)] = auth.SessionRecord{User: auth.User{ID: role + "-id", Role: role}, Active: true, CSRFHash: ch, ExpiresAt: time.Now().Add(time.Hour)}
		toks[role] = [2]string{tok, csrf}
	}
	api := &fakeAPI{}
	mux := http.NewServeMux()
	hd := NewHandler(api)
	hd.Register(mux)
	return &harness{h: auth.NewService(store, auth.Options{TTL: time.Hour}).Middleware(mux), api: api, toks: toks, hd: hd}
}

func (hs *harness) do(role, method, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if tk, ok := hs.toks[role]; ok {
		r.AddCookie(&http.Cookie{Name: auth.SessionCookie, Value: tk[0]})
		r.AddCookie(&http.Cookie{Name: auth.CSRFCookie, Value: tk[1]})
		r.Header.Set(auth.CSRFHeader, tk[1])
	}
	rec := httptest.NewRecorder()
	hs.h.ServeHTTP(rec, r)
	return rec
}

type problemBody struct {
	Code              string                 `json:"code"`
	Message           string                 `json:"message"`
	Fields            []contracts.FieldError `json:"fields"`
	CurrentVersion    *int64                 `json:"current_version"`
	CurrentRevisionID *string                `json:"current_revision_id"`
}

func problem(t *testing.T, rec *httptest.ResponseRecorder) problemBody {
	t.Helper()
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("content-type %q", ct)
	}
	var b problemBody
	if err := json.Unmarshal(rec.Body.Bytes(), &b); err != nil || b.Code == "" || b.Message == "" {
		t.Fatalf("problem body %q", rec.Body)
	}
	return b
}

var routes = [][2]string{
	{"GET", "/v1/productions/" + rid + "/revisions"},
	{"GET", "/v1/revisions/" + rid},
	{"POST", "/v1/revisions/" + rid + "/children"},
	{"GET", "/v1/revisions/" + rid + "/diff?against=" + rid},
}

func TestRoutesRequireStaffSession(t *testing.T) {
	hs := newHarness(t)
	for _, rt := range routes {
		if rec := hs.do("", rt[0], rt[1], `{}`); rec.Code != http.StatusUnauthorized {
			t.Errorf("%v: %d", rt, rec.Code)
		}
	}
	if len(hs.api.calls) != 0 {
		t.Fatalf("api called: %v", hs.api.calls)
	}
}

func TestNoUpdateInPlaceRoutes(t *testing.T) {
	hs := newHarness(t)
	for _, m := range []string{"PUT", "PATCH", "DELETE"} {
		if rec := hs.do("admin", m, "/v1/revisions/"+rid, `{}`); rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s: %d", m, rec.Code)
		}
	}
}

func TestReadRoutesPassActorAndIDs(t *testing.T) {
	hs := newHarness(t)
	hs.api.listResult = []Revision{{ID: rid, Number: 1, Version: 1}}
	rec := hs.do("editor", "GET", "/v1/productions/"+rid+"/revisions", "")
	if rec.Code != 200 || hs.api.user.ID != "editor-id" || hs.api.id != rid || !strings.Contains(rec.Body.String(), `"items":[{`) {
		t.Fatalf("list %d %s", rec.Code, rec.Body)
	}
	hs.api.listResult = nil
	if rec := hs.do("editor", "GET", "/v1/productions/"+rid+"/revisions", ""); !strings.Contains(rec.Body.String(), `"items":[]`) {
		t.Fatalf("empty list %s", rec.Body)
	}
	hs.api.revision = Revision{ID: rid, Version: 3, Score: json.RawMessage(`{"a":1}`)}
	rec = hs.do("admin", "GET", "/v1/revisions/"+rid, "")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"version":3`) || !strings.Contains(rec.Body.String(), `"score":{"a":1}`) {
		t.Fatalf("get %d %s", rec.Code, rec.Body)
	}
	rec = hs.do("admin", "GET", "/v1/revisions/"+rid+"/diff?against=abc", "")
	if rec.Code != 200 || hs.api.against != "abc" || hs.api.id != rid {
		t.Fatalf("diff %d %+v", rec.Code, hs.api)
	}
}

func TestCreateChildDecodesStrictBody(t *testing.T) {
	hs := newHarness(t)
	hs.api.revision = Revision{ID: rid, Version: 2}
	body := `{"base_version":1,"score":{"s":1},"lyrics":{"l":1},"visualizer":{"v":1},"change_summary":"x"}`
	rec := hs.do("editor", "POST", "/v1/revisions/"+rid+"/children", body)
	if rec.Code != http.StatusCreated || hs.api.in.BaseVersion == nil || *hs.api.in.BaseVersion != 1 ||
		string(hs.api.in.Score) != `{"s":1}` || string(hs.api.in.Visualizer) != `{"v":1}` || hs.api.in.ChangeSummary != "x" {
		t.Fatalf("child %d %+v", rec.Code, hs.api.in)
	}
	countChild := func() int {
		n := 0
		for _, c := range hs.api.calls {
			if c == "child" {
				n++
			}
		}
		return n
	}
	calls := countChild()
	for name, b := range map[string]string{
		"settings not editable": `{"base_version":1,"score":{},"lyrics":{},"visualizer":{},"change_summary":"","settings":{}}`,
		"client revision id":    `{"id":"x","base_version":1,"score":{},"lyrics":{},"visualizer":{}}`,
		"two values":            body + body,
		"not json":              `{`,
		"array":                 `[]`,
	} {
		if rec := hs.do("editor", "POST", "/v1/revisions/"+rid+"/children", b); rec.Code != http.StatusBadRequest || problem(t, rec).Code != "invalid_request" {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
	hs.hd.maxBody = 64
	rec = hs.do("editor", "POST", "/v1/revisions/"+rid+"/children", body+strings.Repeat(" ", 100))
	if rec.Code != http.StatusRequestEntityTooLarge || problem(t, rec).Code != "too_large" {
		t.Fatalf("too large %d %s", rec.Code, rec.Body)
	}
	if countChild() != calls {
		t.Fatal("service called with a rejected body")
	}
}

func TestErrorShapes(t *testing.T) {
	hs := newHarness(t)
	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	cases := []struct {
		err    error
		status int
		check  func(problemBody) bool
	}{
		{ErrNotFound, 404, func(b problemBody) bool { return b.Code == "not_found" && b.Fields == nil && b.CurrentVersion == nil }},
		{&Error{Kind: KindInvalid, Code: "validation_failed", Message: "Invalid revision",
			Fields: []contracts.FieldError{{Document: "score", Path: "$.tracks[0].notes[0].start_ms", Message: "note outside duration"}}}, 422,
			func(b problemBody) bool {
				return b.Code == "validation_failed" && len(b.Fields) == 1 && b.Fields[0].Path == "$.tracks[0].notes[0].start_ms" && b.Fields[0].Document == "score"
			}},
		{&Error{Kind: KindConflict, Code: "version_conflict", Message: "stale", CurrentRevisionID: rid, CurrentVersion: 4}, 409,
			func(b problemBody) bool {
				return b.Code == "version_conflict" && b.CurrentVersion != nil && *b.CurrentVersion == 4 && b.CurrentRevisionID != nil && *b.CurrentRevisionID == rid
			}},
		{ErrForbidden, 403, func(b problemBody) bool { return b.Code == "forbidden" }},
		{context.DeadlineExceeded, 500, func(b problemBody) bool {
			return b.Code == "internal_error" && !strings.Contains(b.Message, "deadline")
		}},
	}
	for _, tc := range cases {
		hs.api.err = tc.err
		rec := hs.do("editor", "POST", "/v1/revisions/"+rid+"/children", `{"base_version":1,"score":{},"lyrics":{},"visualizer":{},"change_summary":""}`)
		if rec.Code != tc.status || !tc.check(problem(t, rec)) {
			t.Errorf("%v: %d %s", tc.err, rec.Code, rec.Body)
		}
	}
	if !strings.Contains(logs.String(), "deadline") {
		t.Fatal("internal error not logged")
	}
}

func (f *fakeAPI) Authorize(_ context.Context, u auth.User, id string) error {
	f.calls, f.user, f.id = append(f.calls, "authorize"), u, id
	return f.preErr
}

// A revision the actor may not see is 404 before the body is read: malformed,
// unknown-field and oversize bodies never turn a hidden ID into 400/413.
func TestCreateChildAuthorizesBeforeReadingBody(t *testing.T) {
	hs := newHarness(t)
	hs.hd.maxBody = 64
	hs.api.preErr = ErrNotFound
	for name, b := range map[string]string{
		"malformed":     `{`,
		"unknown field": `{"settings":{}}`,
		"too large":     `{"change_summary":"` + strings.Repeat("x", 200) + `"}`,
		"valid":         `{"base_version":1,"score":{},"lyrics":{},"visualizer":{},"change_summary":""}`,
	} {
		rec := hs.do("editor", "POST", "/v1/revisions/"+rid+"/children", b)
		if rec.Code != http.StatusNotFound || problem(t, rec).Code != "not_found" {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
	for _, c := range hs.api.calls {
		if c != "authorize" {
			t.Fatalf("calls %v", hs.api.calls)
		}
	}
	// Authorized requests keep 400/413 for bad bodies.
	hs.api.preErr = nil
	if rec := hs.do("editor", "POST", "/v1/revisions/"+rid+"/children", `{`); rec.Code != http.StatusBadRequest {
		t.Fatalf("authorized malformed %d", rec.Code)
	}
	if rec := hs.do("editor", "POST", "/v1/revisions/"+rid+"/children", `{"change_summary":"`+strings.Repeat("x", 200)+`"}`); rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("authorized oversize %d", rec.Code)
	}
	if hs.api.user.ID != "editor-id" || hs.api.id != rid {
		t.Fatalf("authorize args %+v", hs.api)
	}
}
