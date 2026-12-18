package productions

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"karaoke/internal/auth"
)

func newTestServer(t *testing.T, h http.Handler) string {
	t.Helper()
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	return s.URL
}

// sessionStore is an in-memory auth.Store with fixed sessions.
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
	err           error
	created       bool
	pending       bool
	lastUser      auth.User
	lastKey       string
	lastUpd       UpdateInput
	lastReq       UploadRequest
	lastCover     CoverUploadRequest
	lastReprocess ReprocessInput
	lastID        string
}

func (f *fakeAPI) PipelineOptions(_ context.Context, u auth.User) (PipelineOptions, error) {
	f.lastUser = u
	return PipelineOptions{}, f.err
}
func (f *fakeAPI) Reprocess(_ context.Context, u auth.User, id string, in ReprocessInput) (Job, error) {
	f.lastReprocess = in
	return Job{ID: "j-re", ProductionID: id, Kind: "ingest", Status: "queued"}, f.err
}
func (f *fakeAPI) RecognizedLyrics(_ context.Context, u auth.User, id string) (RecognizedLyrics, error) {
	f.lastUser, f.lastID = u, id
	return RecognizedLyrics{Text: "a\nb"}, f.err
}
func (f *fakeAPI) Create(_ context.Context, u auth.User, in CreateInput) (Production, error) {
	f.lastUser = u
	return Production{ID: "p1", Title: in.Title, Status: "uploaded"}, f.err
}
func (f *fakeAPI) List(_ context.Context, u auth.User) ([]Production, error) {
	f.lastUser = u
	return nil, f.err
}
func (f *fakeAPI) Get(_ context.Context, u auth.User, id string) (Production, error) {
	f.lastUser = u
	return Production{ID: id}, f.err
}
func (f *fakeAPI) Update(_ context.Context, u auth.User, id string, in UpdateInput) (Production, error) {
	f.lastUpd = in
	return Production{ID: id}, f.err
}
func (f *fakeAPI) RequestUpload(_ context.Context, u auth.User, id string, in UploadRequest) (UploadTicket, error) {
	f.lastReq = in
	return UploadTicket{ProductionID: id, Key: "sources/k", Method: "PUT", URL: "http://s3/x", Headers: map[string]string{"Content-Type": "audio/mpeg"}}, f.err
}
func (f *fakeAPI) CompleteUpload(_ context.Context, u auth.User, id, key string) (CompleteResult, error) {
	f.lastKey = key
	return CompleteResult{Created: f.created, Job: Job{ID: "j1"}}, f.err
}
func (f *fakeAPI) DeleteSource(_ context.Context, u auth.User, id string) (DeleteResult, error) {
	return DeleteResult{CleanupPending: f.pending}, f.err
}
func (f *fakeAPI) Unpublish(_ context.Context, u auth.User, id string) (Production, error) {
	f.lastID = id
	now := time.Unix(1700000000, 0).UTC()
	return Production{ID: id, Status: "published", HasPackages: true, UnpublishedAt: &now}, f.err
}
func (f *fakeAPI) Republish(_ context.Context, u auth.User, id string) (Production, error) {
	f.lastID = id
	return Production{ID: id, Status: "published", HasPackages: true}, f.err
}
func (f *fakeAPI) Delete(_ context.Context, u auth.User, id string) (DeleteResult, error) {
	f.lastID = id
	return DeleteResult{CleanupPending: true}, f.err
}
func (f *fakeAPI) RequestCoverUpload(_ context.Context, u auth.User, id string, in CoverUploadRequest) (UploadTicket, error) {
	f.lastCover = in
	return UploadTicket{ProductionID: id, Key: "cover-uploads/" + id + "/t", Method: "PUT", URL: "http://s3/c", Headers: map[string]string{"Content-Type": in.ContentType}}, f.err
}
func (f *fakeAPI) CompleteCoverUpload(_ context.Context, u auth.User, id, key string) (CoverResult, error) {
	f.lastKey = key
	return CoverResult{Cover: Cover{ID: "c1", ProductionID: id, MIME: "image/png", Width: 2, Height: 3}, Created: f.created}, f.err
}
func (f *fakeAPI) ListCovers(_ context.Context, u auth.User, id string) ([]ListedCover, error) {
	return nil, f.err
}
func (f *fakeAPI) AttachFoundCover(_ context.Context, u auth.User, id string, in FoundCover) (CoverResult, error) {
	return CoverResult{Cover: Cover{ID: "c1", ProductionID: id, MIME: "image/png", Width: 2, Height: 3}, Created: f.created}, f.err
}
func (f *fakeAPI) SourceURL(_ context.Context, u auth.User, id string) (SignedURL, error) {
	return SignedURL{URL: "http://s3/get"}, f.err
}

type harness struct {
	h    http.Handler
	api  *fakeAPI
	toks map[string][2]string // role -> session, csrf
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	store := sessionStore{sessions: map[string]auth.SessionRecord{}}
	toks := map[string][2]string{}
	for _, role := range []string{"admin", "editor", "participant"} {
		tok, th, _ := auth.NewToken()
		csrf, ch, _ := auth.NewToken()
		store.sessions[string(th)] = auth.SessionRecord{User: auth.User{ID: role + "-id", Email: role + "@x", Role: role}, Active: true, CSRFHash: ch, ExpiresAt: time.Now().Add(time.Hour)}
		toks[role] = [2]string{tok, csrf}
	}
	api := &fakeAPI{}
	mux := http.NewServeMux()
	NewHandler(api).Register(mux)
	return &harness{h: auth.NewService(store, auth.Options{TTL: time.Hour}).Middleware(mux), api: api, toks: toks}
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

func errCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("content-type %q", ct)
	}
	var b struct{ Code, Message string }
	if err := json.Unmarshal(rec.Body.Bytes(), &b); err != nil || b.Code == "" || b.Message == "" {
		t.Fatalf("problem body %q", rec.Body)
	}
	return b.Code
}

const pid = "11111111-2222-4333-8444-555555555555"

func TestHandlerRequiresAuthentication(t *testing.T) {
	hs := newHarness(t)
	for _, rt := range [][2]string{
		{"POST", "/v1/productions"}, {"GET", "/v1/productions"}, {"GET", "/v1/productions/" + pid},
		{"PATCH", "/v1/productions/" + pid}, {"POST", "/v1/productions/" + pid + "/source-upload"},
		{"POST", "/v1/productions/" + pid + "/source-complete"}, {"DELETE", "/v1/productions/" + pid + "/source"},
		{"GET", "/v1/productions/" + pid + "/source-url"},
		{"POST", "/v1/productions/" + pid + "/unpublish"}, {"POST", "/v1/productions/" + pid + "/republish"},
		{"DELETE", "/v1/productions/" + pid},
	} {
		rec := hs.do("", rt[0], rt[1], "{}")
		if rec.Code != 401 || errCode(t, rec) != "unauthenticated" {
			t.Errorf("%v: %d", rt, rec.Code)
		}
	}
}

func TestHandlerStatusMapping(t *testing.T) {
	cases := []struct {
		err  error
		code int
		name string
	}{
		{ErrNotFound, 404, "not_found"},
		{&Error{Kind: KindInvalid, Code: "size_mismatch", Message: "Uploaded object size does not match"}, 422, "size_mismatch"},
		{ErrTooLarge, 413, "too_large"},
		{&Error{Kind: KindConflict, Code: "source_exists", Message: "x"}, 409, "source_exists"},
		{ErrForbidden, 403, "forbidden"},
		{errors.New("pq: secret connection detail"), 500, "internal_error"},
	}
	for _, c := range cases {
		hs := newHarness(t)
		hs.api.err = c.err
		rec := hs.do("editor", "GET", "/v1/productions/"+pid, "")
		if rec.Code != c.code || errCode(t, rec) != c.name {
			t.Errorf("%v: %d %s", c.err, rec.Code, rec.Body)
		}
		if strings.Contains(rec.Body.String(), "secret") {
			t.Error("internal error leaked")
		}
	}
}

func TestHandlerCreateAndList(t *testing.T) {
	hs := newHarness(t)
	rec := hs.do("editor", "POST", "/v1/productions", `{"title":"T","artist":"A","language":"en"}`)
	if rec.Code != 201 || hs.api.lastUser.ID != "editor-id" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	for _, body := range []string{`{`, `[]`, `{"title":"T","language":"en","status":"published"}`, `{"title":"T"} {"x":1}`} {
		rec = hs.do("editor", "POST", "/v1/productions", body)
		if rec.Code != 400 || errCode(t, rec) != "invalid_request" {
			t.Errorf("%q: %d", body, rec.Code)
		}
	}
	rec = hs.do("editor", "GET", "/v1/productions", "")
	if rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != `{"items":[]}` {
		t.Fatalf("list %d %s", rec.Code, rec.Body)
	}
}

func TestHandlerPatchAcceptsOnlyMetadata(t *testing.T) {
	hs := newHarness(t)
	rec := hs.do("editor", "PATCH", "/v1/productions/"+pid, `{"title":"New","language":"ru"}`)
	if rec.Code != 200 || hs.api.lastUpd.Title == nil || *hs.api.lastUpd.Title != "New" || hs.api.lastUpd.Artist != nil {
		t.Fatalf("%d %+v", rec.Code, hs.api.lastUpd)
	}
	for _, body := range []string{`{"status":"published"}`, `{"title":"x","created_by":"y"}`, `{"source_id":null}`, `nope`} {
		rec = hs.do("editor", "PATCH", "/v1/productions/"+pid, body)
		if rec.Code != 400 {
			t.Errorf("%q: %d", body, rec.Code)
		}
	}
}

func TestHandlerSourceUpload(t *testing.T) {
	hs := newHarness(t)
	rec := hs.do("editor", "POST", "/v1/productions/"+pid+"/source-upload", `{"filename":"a.mp3","content_type":"audio/mpeg","size":12}`)
	if rec.Code != 200 || hs.api.lastReq != (UploadRequest{Filename: "a.mp3", ContentType: "audio/mpeg", Size: 12}) {
		t.Fatalf("%d %s %+v", rec.Code, rec.Body, hs.api.lastReq)
	}
	var tk map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &tk)
	for _, k := range []string{"production_id", "key", "method", "url", "headers", "expires_at"} {
		if _, ok := tk[k]; !ok {
			t.Errorf("missing %s in %s", k, rec.Body)
		}
	}
	for _, body := range []string{`{"filename":"a.mp3","content_type":"audio/mpeg","size":"12"}`, `{"filename":"a.mp3","size":1.5}`, `{"key":"x"}`} {
		rec = hs.do("editor", "POST", "/v1/productions/"+pid+"/source-upload", body)
		if rec.Code != 400 {
			t.Errorf("%q: %d", body, rec.Code)
		}
	}
	hs.api.err = ErrTooLarge
	rec = hs.do("editor", "POST", "/v1/productions/"+pid+"/source-upload", `{"filename":"a.mp3","content_type":"audio/mpeg","size":99999999999}`)
	if rec.Code != 413 {
		t.Fatalf("too large %d", rec.Code)
	}
}

func TestHandlerSourceComplete(t *testing.T) {
	hs := newHarness(t)
	hs.api.created = true
	rec := hs.do("editor", "POST", "/v1/productions/"+pid+"/source-complete", `{"key":"sources/`+pid+`/x"}`)
	if rec.Code != 201 || hs.api.lastKey != "sources/"+pid+"/x" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	hs.api.created = false
	if rec = hs.do("editor", "POST", "/v1/productions/"+pid+"/source-complete", `{"key":"k"}`); rec.Code != 200 {
		t.Fatalf("existing job %d", rec.Code)
	}
	// only the key is accepted: hashes and sizes are never client-supplied
	for _, body := range []string{`{"key":"k","sha256":"00"}`, `{"key":"k","size":1}`, `{}`, `{"key":""}`} {
		rec = hs.do("editor", "POST", "/v1/productions/"+pid+"/source-complete", body)
		if rec.Code != 400 && rec.Code != 422 {
			t.Errorf("%q: %d", body, rec.Code)
		}
	}
}

func TestHandlerDeleteSourceAdminOnly(t *testing.T) {
	hs := newHarness(t)
	rec := hs.do("editor", "DELETE", "/v1/productions/"+pid+"/source", "")
	if rec.Code != 403 || errCode(t, rec) != "forbidden" {
		t.Fatalf("editor %d", rec.Code)
	}
	if rec = hs.do("admin", "DELETE", "/v1/productions/"+pid+"/source", ""); rec.Code != 204 {
		t.Fatalf("admin %d %s", rec.Code, rec.Body)
	}
	hs.api.pending = true
	rec = hs.do("admin", "DELETE", "/v1/productions/"+pid+"/source", "")
	if rec.Code != 202 || !strings.Contains(rec.Body.String(), `"cleanup_pending":true`) {
		t.Fatalf("pending %d %s", rec.Code, rec.Body)
	}
	hs.api.err = &Error{Kind: KindConflict, Code: "has_packages", Message: "x"}
	if rec = hs.do("admin", "DELETE", "/v1/productions/"+pid+"/source", ""); rec.Code != 409 {
		t.Fatalf("conflict %d", rec.Code)
	}
}

func TestHandlerCatalogRemovalAdminOnly(t *testing.T) {
	hs := newHarness(t)
	for _, rt := range [][2]string{
		{"POST", "/v1/productions/" + pid + "/unpublish"}, {"POST", "/v1/productions/" + pid + "/republish"},
		{"DELETE", "/v1/productions/" + pid},
	} {
		if rec := hs.do("editor", rt[0], rt[1], ""); rec.Code != 403 || errCode(t, rec) != "forbidden" {
			t.Errorf("editor %v: %d", rt, rec.Code)
		}
	}
	rec := hs.do("admin", "POST", "/v1/productions/"+pid+"/unpublish", "")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"unpublished_at":"2023-11-14T22:13:20Z"`) ||
		!strings.Contains(rec.Body.String(), `"has_packages":true`) || hs.api.lastID != pid {
		t.Fatalf("unpublish %d %s", rec.Code, rec.Body)
	}
	rec = hs.do("admin", "POST", "/v1/productions/"+pid+"/republish", "")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"unpublished_at":null`) {
		t.Fatalf("republish %d %s", rec.Code, rec.Body)
	}
	if rec = hs.do("admin", "DELETE", "/v1/productions/"+pid, ""); rec.Code != 204 || rec.Body.Len() != 0 {
		t.Fatalf("delete %d %s", rec.Code, rec.Body)
	}
	hs.api.err = &Error{Kind: KindConflict, Code: "published", Message: "x"}
	if rec = hs.do("admin", "DELETE", "/v1/productions/"+pid, ""); rec.Code != 409 || errCode(t, rec) != "published" {
		t.Fatalf("published %d", rec.Code)
	}
	hs.api.err = &Error{Kind: KindConflict, Code: "not_published", Message: "x"}
	if rec = hs.do("admin", "POST", "/v1/productions/"+pid+"/unpublish", ""); rec.Code != 409 || errCode(t, rec) != "not_published" {
		t.Fatalf("not published %d", rec.Code)
	}
}

func TestHandlerSourceURL(t *testing.T) {
	hs := newHarness(t)
	rec := hs.do("editor", "GET", "/v1/productions/"+pid+"/source-url", "")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"url":"http://s3/get"`) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestHandlerCoverRoutes(t *testing.T) {
	hs := newHarness(t)
	rec := hs.do("editor", "POST", "/v1/productions/"+pid+"/cover-upload", `{"content_type":"image/png","size":12}`)
	if rec.Code != 200 || hs.api.lastCover != (CoverUploadRequest{ContentType: "image/png", Size: 12}) || !strings.Contains(rec.Body.String(), `"key":"cover-uploads/`) {
		t.Fatalf("upload %d %s", rec.Code, rec.Body)
	}
	for _, body := range []string{`{"content_type":"image/png","size":"12"}`, `{"filename":"a.png","content_type":"image/png","size":1}`, `{"content_type":"image/png","size":1,"key":"x"}`} {
		if rec = hs.do("editor", "POST", "/v1/productions/"+pid+"/cover-upload", body); rec.Code != 400 {
			t.Errorf("%q: %d", body, rec.Code)
		}
	}
	hs.api.created = true
	rec = hs.do("editor", "POST", "/v1/productions/"+pid+"/cover-complete", `{"key":"cover-uploads/`+pid+`/t"}`)
	if rec.Code != 201 || hs.api.lastKey != "cover-uploads/"+pid+"/t" || !strings.Contains(rec.Body.String(), `"cover":{"id":"c1"`) || !strings.Contains(rec.Body.String(), `"width":2`) {
		t.Fatalf("complete %d %s", rec.Code, rec.Body)
	}
	hs.api.created = false
	if rec = hs.do("editor", "POST", "/v1/productions/"+pid+"/cover-complete", `{"key":"k"}`); rec.Code != 200 {
		t.Fatalf("existing %d", rec.Code)
	}
	for _, body := range []string{`{"key":"k","sha256":"00"}`, `{}`, `{"key":""}`} {
		if rec = hs.do("editor", "POST", "/v1/productions/"+pid+"/cover-complete", body); rec.Code != 400 && rec.Code != 422 {
			t.Errorf("%q: %d", body, rec.Code)
		}
	}
	rec = hs.do("editor", "GET", "/v1/productions/"+pid+"/covers", "")
	if rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != `{"items":[]}` {
		t.Fatalf("list %d %s", rec.Code, rec.Body)
	}
	if rec = hs.do("", "GET", "/v1/productions/"+pid+"/covers", ""); rec.Code != 401 {
		t.Fatalf("anonymous %d", rec.Code)
	}
	hs.api.err = &Error{Kind: KindInvalid, Code: "invalid_image", Message: "x"}
	if rec = hs.do("editor", "POST", "/v1/productions/"+pid+"/cover-complete", `{"key":"k"}`); rec.Code != 422 || errCode(t, rec) != "invalid_image" {
		t.Fatalf("invalid image %d", rec.Code)
	}
}
