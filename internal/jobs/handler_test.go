package jobs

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
	"karaoke/internal/storage"
)

const (
	workerToken = "0123456789abcdef0123456789abcdef-worker"
	jid         = "11111111-2222-4333-8444-555555555555"
	leaseTok    = "lease-token-value-should-never-be-logged"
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
	err      error
	claimOK  bool
	calls    []string
	user     auth.User
	prodID   string
	workerID string
	kinds    []string
	id       string
	ckpt     CheckpointInput
	compl    CompleteInput
	fail     FailInput
	sign     SignInput
	token    string
}

func (f *fakeAPI) List(_ context.Context, u auth.User, productionID string) ([]Job, error) {
	f.calls, f.user, f.prodID = append(f.calls, "list"), u, productionID
	return nil, f.err
}
func (f *fakeAPI) Cancel(_ context.Context, u auth.User, id string) (Job, error) {
	f.calls, f.user, f.id = append(f.calls, "cancel"), u, id
	return Job{ID: id, Status: "cancelled"}, f.err
}
func (f *fakeAPI) Retry(_ context.Context, u auth.User, id string) (Job, error) {
	f.calls, f.user, f.id = append(f.calls, "retry"), u, id
	return Job{ID: id, Status: "queued"}, f.err
}
func (f *fakeAPI) Claim(_ context.Context, workerID string, kinds []string) (Claim, bool, error) {
	f.calls, f.workerID, f.kinds = append(f.calls, "claim"), workerID, kinds
	if !f.claimOK {
		return Claim{}, false, f.err
	}
	return Claim{ID: jid, Kind: "ingest", LeaseToken: leaseTok, ProductionID: pidC, InputHash: strings.Repeat("ab", 32), Input: json.RawMessage(`{"source_key":"sources/p/abc"}`), Parameters: json.RawMessage(`{"whisper_model":"small"}`), Attempt: 1}, true, f.err
}
func (f *fakeAPI) Heartbeat(_ context.Context, id, token string) (Lease, error) {
	f.calls, f.id, f.token = append(f.calls, "heartbeat"), id, token
	return Lease{LeaseExpiresAt: time.Unix(1700000000, 0).UTC()}, f.err
}
func (f *fakeAPI) Checkpoint(_ context.Context, id string, in CheckpointInput) error {
	f.calls, f.id, f.ckpt = append(f.calls, "checkpoint"), id, in
	return f.err
}
func (f *fakeAPI) Complete(_ context.Context, id string, in CompleteInput) error {
	f.calls, f.id, f.compl = append(f.calls, "complete"), id, in
	return f.err
}
func (f *fakeAPI) Fail(_ context.Context, id string, in FailInput) (Job, error) {
	f.calls, f.id, f.fail = append(f.calls, "fail"), id, in
	return Job{ID: id, Status: "queued"}, f.err
}
func (f *fakeAPI) Sign(_ context.Context, in SignInput) (storage.PresignedRequest, error) {
	f.calls, f.sign = append(f.calls, "sign"), in
	return storage.PresignedRequest{Method: in.Operation, URL: "http://minio:9000/b/k?sig", Headers: map[string]string{}, ExpiresAt: time.Unix(1700000000, 0).UTC()}, f.err
}

func (f *fakeAPI) Revision(_ context.Context, id, token string) (RevisionSnapshot, error) {
	f.calls, f.id, f.token = append(f.calls, "revision"), id, token
	return RevisionSnapshot{ID: "r1", Score: json.RawMessage(`{"s":1}`), Lyrics: json.RawMessage(`{}`), Visualizer: json.RawMessage(`{}`), Settings: json.RawMessage(`{}`)}, f.err
}

const pidC = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"

type harness struct {
	h    http.Handler
	api  *fakeAPI
	toks map[string][2]string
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
	NewHandler(api, workerToken).Register(mux)
	return &harness{h: auth.NewService(store, auth.Options{TTL: time.Hour}).Middleware(mux), api: api, toks: toks}
}

func (hs *harness) staff(role, method, path, body string) *httptest.ResponseRecorder {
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

func (hs *harness) worker(authz, method, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if authz != "" {
		r.Header.Set("Authorization", authz)
	}
	rec := httptest.NewRecorder()
	hs.h.ServeHTTP(rec, r)
	return rec
}

func problem(t *testing.T, rec *httptest.ResponseRecorder) string {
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

var internalRoutes = [][2]string{
	{"POST", "/internal/v1/jobs/claim"},
	{"POST", "/internal/v1/jobs/" + jid + "/heartbeat"},
	{"POST", "/internal/v1/jobs/" + jid + "/checkpoint"},
	{"POST", "/internal/v1/jobs/" + jid + "/complete"},
	{"POST", "/internal/v1/jobs/" + jid + "/fail"},
	{"POST", "/internal/v1/jobs/" + jid + "/revision"},
	{"POST", "/internal/v1/assets/sign"},
}

func TestInternalRoutesRequireWorkerToken(t *testing.T) {
	hs := newHarness(t)
	for _, authz := range []string{"", "Bearer", "Bearer ", "Bearer wrong", "Basic " + workerToken, "bearer" + workerToken, "Bearer " + workerToken + "x", "Bearer " + workerToken[:len(workerToken)-1]} {
		for _, rt := range internalRoutes {
			rec := hs.worker(authz, rt[0], rt[1], `{"worker_id":"w"}`)
			if rec.Code != http.StatusUnauthorized || problem(t, rec) != "unauthenticated" {
				t.Errorf("%q %v: %d", authz, rt, rec.Code)
			}
		}
	}
	// A staff session is not a worker credential.
	for _, rt := range internalRoutes {
		if rec := hs.staff("admin", rt[0], rt[1], `{"worker_id":"w"}`); rec.Code != http.StatusUnauthorized {
			t.Errorf("staff session on %v: %d", rt, rec.Code)
		}
	}
	if len(hs.api.calls) != 0 {
		t.Fatalf("unauthenticated requests reached the service: %v", hs.api.calls)
	}
}

func TestClaimRoute(t *testing.T) {
	hs := newHarness(t)
	rec := hs.worker("Bearer "+workerToken, "POST", "/internal/v1/jobs/claim", `{"worker_id":"cpu-1","kinds":["ingest","separate"]}`)
	if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 || hs.api.workerID != "cpu-1" || strings.Join(hs.api.kinds, ",") != "ingest,separate" {
		t.Fatalf("empty claim %d %q kinds %v", rec.Code, rec.Body, hs.api.kinds)
	}
	hs.api.claimOK = true
	rec = hs.worker("Bearer "+workerToken, "POST", "/internal/v1/jobs/claim", `{"worker_id":"cpu-1","kinds":["ingest"]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("claim %d %s", rec.Code, rec.Body)
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"id", "kind", "lease_token", "production_id", "revision_id", "input_hash", "input", "parameters", "attempt"} {
		if _, ok := got[k]; !ok {
			t.Errorf("claim response lacks %q: %s", k, rec.Body)
		}
	}
	if len(got) != 9 || string(got["input_hash"]) != `"`+strings.Repeat("ab", 32)+`"` || string(got["revision_id"]) != "null" || string(got["lease_token"]) != `"`+leaseTok+`"` || string(got["input"]) != `{"source_key":"sources/p/abc"}` {
		t.Fatalf("claim body %s", rec.Body)
	}
	if rec := hs.worker("Bearer "+workerToken, "POST", "/internal/v1/jobs/claim", `{"worker_id":"w","extra":1}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown field %d", rec.Code)
	}
}

func TestWorkerMutationRoutesDecodeBodies(t *testing.T) {
	hs := newHarness(t)
	bearer := "Bearer " + workerToken
	rec := hs.worker(bearer, "POST", "/internal/v1/jobs/"+jid+"/heartbeat", `{"lease_token":"`+leaseTok+`"}`)
	if rec.Code != 200 || hs.api.id != jid || hs.api.token != leaseTok || !strings.Contains(rec.Body.String(), "lease_expires_at") {
		t.Fatalf("heartbeat %d %s", rec.Code, rec.Body)
	}
	rec = hs.worker(bearer, "POST", "/internal/v1/jobs/"+jid+"/checkpoint",
		`{"lease_token":"t","progress":40,"warnings":[{"code":"w","message":"m"}],"assets":[{"kind":"stem","storage_key":"k","mime":"audio/wav","size_bytes":3,"sha256":"s"}]}`)
	if rec.Code != 200 || hs.api.ckpt.Progress != 40 || len(hs.api.ckpt.Warnings) != 1 || hs.api.ckpt.Assets[0].SizeBytes != 3 || hs.api.ckpt.LeaseToken != "t" {
		t.Fatalf("checkpoint %d %+v", rec.Code, hs.api.ckpt)
	}
	rec = hs.worker(bearer, "POST", "/internal/v1/jobs/"+jid+"/complete", `{"lease_token":"t","output":{"a":1}}`)
	if rec.Code != 200 || string(hs.api.compl.Output) != `{"a":1}` {
		t.Fatalf("complete %d %+v", rec.Code, hs.api.compl)
	}
	rec = hs.worker(bearer, "POST", "/internal/v1/jobs/"+jid+"/fail", `{"lease_token":"t","code":"unsupported_media","message":"no audio","retryable":true}`)
	if rec.Code != 200 || hs.api.fail.Code != "unsupported_media" || !hs.api.fail.Retryable || !strings.Contains(rec.Body.String(), `"status":"queued"`) {
		t.Fatalf("fail %d %+v %s", rec.Code, hs.api.fail, rec.Body)
	}
	rec = hs.worker(bearer, "POST", "/internal/v1/jobs/"+jid+"/revision", `{"lease_token":"rt"}`)
	if rec.Code != 200 || hs.api.id != jid || hs.api.token != "rt" || !strings.Contains(rec.Body.String(), `"score":{"s":1}`) {
		t.Fatalf("revision %d %s", rec.Code, rec.Body)
	}
	rec = hs.worker(bearer, "POST", "/internal/v1/assets/sign", `{"job_id":"`+jid+`","lease_token":"t","key":"k","operation":"PUT","content_type":"audio/wav","size":9}`)
	if rec.Code != 200 || hs.api.sign.JobID != jid || hs.api.sign.Size != 9 || hs.api.sign.ContentType != "audio/wav" || !strings.Contains(rec.Body.String(), `"url"`) {
		t.Fatalf("sign %d %+v %s", rec.Code, hs.api.sign, rec.Body)
	}
	if strings.Contains(rec.Body.String(), "secret") || strings.Contains(rec.Body.String(), "access") {
		t.Fatalf("sign leaks credentials: %s", rec.Body)
	}
	for _, body := range []string{``, `{`, `[]`, `{"lease_token":"t","nope":1}`, `{"lease_token":"t"}{}`} {
		if rec := hs.worker(bearer, "POST", "/internal/v1/jobs/"+jid+"/heartbeat", body); rec.Code != http.StatusBadRequest || problem(t, rec) != "invalid_request" {
			t.Errorf("body %q: %d", body, rec.Code)
		}
	}
	big := `{"lease_token":"t","output":{"x":"` + strings.Repeat("a", 2<<20) + `"}}`
	if rec := hs.worker(bearer, "POST", "/internal/v1/jobs/"+jid+"/complete", big); rec.Code != http.StatusBadRequest {
		t.Errorf("oversized body: %d", rec.Code)
	}
}

func TestErrorMappingAndNoTokenLogging(t *testing.T) {
	var logs bytes.Buffer
	log.SetOutput(&logs)
	defer log.SetOutput(os.Stderr)
	cases := []struct {
		err    error
		status int
		code   string
	}{
		{ErrLeaseLost, 409, "lease_lost"},
		{ErrInvalid, 422, "validation_failed"},
		{ErrNotFound, 404, "not_found"},
		{ErrForbidden, 403, "forbidden"},
		{&Error{Kind: KindConflict, Code: "already_active", Message: "x"}, 409, "already_active"},
		{context.DeadlineExceeded, 500, "internal_error"},
	}
	for _, c := range cases {
		hs := newHarness(t)
		hs.api.err = c.err
		rec := hs.worker("Bearer "+workerToken, "POST", "/internal/v1/jobs/"+jid+"/heartbeat", `{"lease_token":"`+leaseTok+`"}`)
		if rec.Code != c.status || problem(t, rec) != c.code {
			t.Errorf("%v: %d %s", c.err, rec.Code, rec.Body)
		}
	}
	if strings.Contains(logs.String(), leaseTok) || strings.Contains(logs.String(), workerToken) {
		t.Fatalf("secrets logged: %s", logs.String())
	}
}

func TestStaffRoutes(t *testing.T) {
	hs := newHarness(t)
	for _, rt := range [][2]string{{"GET", "/v1/jobs?production_id=" + pidC}, {"POST", "/v1/jobs/" + jid + "/cancel"}, {"POST", "/v1/jobs/" + jid + "/retry"}} {
		if rec := hs.staff("", rt[0], rt[1], ""); rec.Code != http.StatusUnauthorized {
			t.Errorf("anonymous %v: %d", rt, rec.Code)
		}
		// The worker credential is not a staff session.
		if rec := hs.worker("Bearer "+workerToken, rt[0], rt[1], ""); rec.Code != http.StatusUnauthorized {
			t.Errorf("worker token %v: %d", rt, rec.Code)
		}
	}
	rec := hs.staff("editor", "GET", "/v1/jobs?production_id="+pidC, "")
	if rec.Code != 200 || hs.api.prodID != pidC || hs.api.user.Role != "editor" || strings.TrimSpace(rec.Body.String()) != `{"items":[]}` {
		t.Fatalf("list %d %s", rec.Code, rec.Body)
	}
	rec = hs.staff("editor", "POST", "/v1/jobs/"+jid+"/cancel", "")
	if rec.Code != 200 || hs.api.id != jid || !strings.Contains(rec.Body.String(), `"cancelled"`) {
		t.Fatalf("cancel %d %s", rec.Code, rec.Body)
	}
	rec = hs.staff("admin", "POST", "/v1/jobs/"+jid+"/retry", "")
	if rec.Code != 200 || hs.api.user.Role != "admin" || !strings.Contains(rec.Body.String(), `"queued"`) {
		t.Fatalf("retry %d %s", rec.Code, rec.Body)
	}
	// Mutations still need the CSRF header.
	r := httptest.NewRequest("POST", "/v1/jobs/"+jid+"/cancel", nil)
	r.AddCookie(&http.Cookie{Name: auth.SessionCookie, Value: hs.toks["editor"][0]})
	w := httptest.NewRecorder()
	hs.h.ServeHTTP(w, r)
	if w.Code != http.StatusForbidden {
		t.Fatalf("cancel without csrf: %d", w.Code)
	}
}

func TestCompleteContractViolationReturnsFields(t *testing.T) {
	hs := newHarness(t)
	hs.api.err = &Error{Kind: KindInvalid, Code: "invalid_output", Message: "The score or lyrics draft violates its contract",
		Fields: []contracts.FieldError{{Document: "score", Path: "$.tracks[0].notes[0].start_ms", Message: "note outside duration"}}}
	rec := hs.worker("Bearer "+workerToken, "POST", "/internal/v1/jobs/"+jid+"/complete", `{"lease_token":"t","output":{"a":1}}`)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status %d", rec.Code)
	}
	var body struct {
		Code   string                 `json:"code"`
		Fields []contracts.FieldError `json:"fields"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.Code != "invalid_output" || len(body.Fields) != 1 ||
		body.Fields[0].Path != "$.tracks[0].notes[0].start_ms" || body.Fields[0].Document != "score" {
		t.Fatalf("body %s", rec.Body)
	}
	// Errors without fields keep the plain {code, message} shape.
	hs.api.err = ErrLeaseLost
	rec = hs.worker("Bearer "+workerToken, "POST", "/internal/v1/jobs/"+jid+"/complete", `{"lease_token":"t","output":{"a":1}}`)
	if rec.Code != http.StatusConflict || strings.Contains(rec.Body.String(), "fields") {
		t.Fatalf("lease lost %d %s", rec.Code, rec.Body)
	}
}
