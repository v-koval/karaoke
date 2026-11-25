package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"karaoke/internal/auth"
	"karaoke/internal/jobs"
	"karaoke/internal/packages"
	"karaoke/internal/productions"
	"karaoke/internal/revisions"
)

func TestHealthz(t *testing.T) {
	rec := httptest.NewRecorder()
	NewRouter(Dependencies{}).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != 200 {
		t.Fatalf("status %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("content-type %q", ct)
	}
	if body := rec.Body.String(); body != `{"status":"ok"}` {
		t.Fatalf("body %q", body)
	}
}

func TestHealthzRejectsPost(t *testing.T) {
	rec := httptest.NewRecorder()
	NewRouter(Dependencies{}).ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/healthz", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status %d", rec.Code)
	}
}

type emptyStore struct{}

func (emptyStore) UserByEmail(context.Context, string) (auth.UserRecord, error) {
	return auth.UserRecord{}, auth.ErrNotFound
}
func (emptyStore) CreateSession(context.Context, string, []byte, []byte, time.Time) error { return nil }
func (emptyStore) SessionByTokenHash(context.Context, []byte) (auth.SessionRecord, error) {
	return auth.SessionRecord{}, auth.ErrNotFound
}
func (emptyStore) DeleteSession(context.Context, []byte) error { return nil }
func (emptyStore) CreateAdminIfNone(context.Context, string, string) (bool, error) {
	return false, nil
}

func TestRouterMountsAuthRoutes(t *testing.T) {
	r := NewRouter(Dependencies{Auth: auth.NewService(emptyStore{}, auth.Options{})})
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/auth/me", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("me status %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/auth/login", strings.NewReader(`{"email":"x@example.com","password":"p"}`)))
	if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "invalid_credentials") {
		t.Fatalf("login status %d %s", rec.Code, rec.Body)
	}
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != 200 {
		t.Fatalf("health %d", rec.Code)
	}
}

type noProductions struct{ productions.API }

func TestRouterMountsProductionRoutes(t *testing.T) {
	r := NewRouter(Dependencies{Auth: auth.NewService(emptyStore{}, auth.Options{}), Productions: noProductions{}})
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/productions", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("productions status %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != 200 {
		t.Fatalf("health %d", rec.Code)
	}
}

type noJobs struct{ jobs.API }

func TestRouterMountsJobRoutes(t *testing.T) {
	r := NewRouter(Dependencies{Auth: auth.NewService(emptyStore{}, auth.Options{}), Jobs: noJobs{}, WorkerToken: strings.Repeat("w", 32)})
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/jobs?production_id=x", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("staff jobs status %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/internal/v1/jobs/claim", strings.NewReader(`{"worker_id":"w"}`)))
	if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "unauthenticated") {
		t.Fatalf("internal claim without token %d %s", rec.Code, rec.Body)
	}
}

type noRevisions struct{ revisions.API }

func TestRouterMountsRevisionRoutes(t *testing.T) {
	r := NewRouter(Dependencies{Auth: auth.NewService(emptyStore{}, auth.Options{}), Revisions: noRevisions{}})
	for _, rt := range [][2]string{
		{"GET", "/v1/productions/11111111-2222-4333-8444-555555555555/revisions"},
		{"GET", "/v1/revisions/11111111-2222-4333-8444-555555555555"},
		{"POST", "/v1/revisions/11111111-2222-4333-8444-555555555555/children"},
		{"GET", "/v1/revisions/11111111-2222-4333-8444-555555555555/diff?against=x"},
	} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(rt[0], rt[1], strings.NewReader("{}")))
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%v: %d", rt, rec.Code)
		}
	}
	// Without the dependency the routes are not mounted.
	rec := httptest.NewRecorder()
	NewRouter(Dependencies{Auth: auth.NewService(emptyStore{}, auth.Options{})}).ServeHTTP(rec,
		httptest.NewRequest("GET", "/v1/revisions/11111111-2222-4333-8444-555555555555", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unmounted %d", rec.Code)
	}
}

type noPackages struct{ packages.API }

func TestRouterMountsPackageRoutesAlongsideJobsAndRevisions(t *testing.T) {
	const id = "11111111-2222-4333-8444-555555555555"
	r := NewRouter(Dependencies{Auth: auth.NewService(emptyStore{}, auth.Options{}), Jobs: noJobs{}, WorkerToken: strings.Repeat("w", 32),
		Revisions: noRevisions{}, Packages: noPackages{}})
	for _, rt := range [][2]string{
		{"GET", "/v1/soundfonts"}, {"POST", "/v1/soundfonts/upload"}, {"POST", "/v1/soundfonts/complete"},
		{"GET", "/v1/soundfonts/" + id + "/url"}, {"POST", "/v1/revisions/" + id + "/previews"},
		{"GET", "/v1/jobs/" + id + "/preview-url"}, {"POST", "/v1/revisions/" + id + "/render"},
		{"GET", "/v1/productions/" + id + "/packages"}, {"GET", "/v1/packages/" + id},
		{"GET", "/v1/packages/" + id + "/files/audio/accompaniment.flac"}, {"GET", "/v1/packages/" + id + "/download"},
		{"POST", "/v1/revisions/" + id + "/children"}, {"GET", "/v1/jobs?production_id=x"},
	} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(rt[0], rt[1], strings.NewReader("{}")))
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%v: %d", rt, rec.Code)
		}
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest("POST", "/internal/v1/jobs/"+id+"/revision", strings.NewReader(`{}`)))
	if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "unauthenticated") {
		t.Fatalf("internal revision without token %d", rec.Code)
	}
}
