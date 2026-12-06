package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"karaoke/internal/auth"
	"karaoke/internal/catalog"
	"karaoke/internal/identity"
	"karaoke/internal/jobs"
	"karaoke/internal/library"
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

type routerIdentity struct{}

func (routerIdentity) IssueChallenge(context.Context, string) (identity.Challenge, error) {
	return identity.Challenge{ID: "challenge-id", Challenge: "challenge", Difficulty: 18}, nil
}

func (routerIdentity) Register(context.Context, string, identity.RegistrationRequest) (identity.RegistrationResult, error) {
	user := auth.User{ID: "participant-id", Email: "router@example.com", Role: auth.RoleParticipant}
	return identity.RegistrationResult{User: user, Session: auth.LoginResult{
		User: user, SessionToken: "session", CSRFToken: "csrf", ExpiresAt: time.Now().Add(time.Hour), MaxAge: 3600,
	}}, nil
}

func TestRouterMountsAnonymousIdentityRoutes(t *testing.T) {
	r := NewRouter(Dependencies{
		Auth: auth.NewService(emptyStore{}, auth.Options{}), Identity: routerIdentity{},
		ClientIP: auth.NewClientIPResolver(nil),
	})
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/auth/register/challenge", nil))
	if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("challenge status %d %s headers=%v", rec.Code, rec.Body, rec.Header())
	}
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/auth/register", strings.NewReader(`{
		"email":"router@example.com","password":"correct-horse-12",
		"challenge_id":"challenge-id","challenge":"challenge","nonce":"1"
	}`)))
	if rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), `"role":"participant"`) ||
		len(rec.Result().Cookies()) != 2 || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("register status %d %s headers=%v", rec.Code, rec.Body, rec.Header())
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

type participantAuthStore struct {
	emptyStore
	user auth.User
}

func (s participantAuthStore) SessionByTokenHash(context.Context, []byte) (auth.SessionRecord, error) {
	return auth.SessionRecord{User: s.user, Active: true, ExpiresAt: time.Now().Add(time.Hour)}, nil
}

type routerCatalog struct{}

func (routerCatalog) List(context.Context, auth.User, catalog.ListFilter) (catalog.ListResult, error) {
	return catalog.ListResult{Items: []catalog.Item{}}, nil
}

type routerLibrary struct{}

func (routerLibrary) ListFavorites(context.Context, auth.User, string, int) (library.FavoriteList, error) {
	return library.FavoriteList{Items: []catalog.Item{}}, nil
}
func (routerLibrary) AddFavorite(context.Context, auth.User, string) (bool, error) {
	return true, nil
}
func (routerLibrary) RemoveFavorite(context.Context, auth.User, string) error { return nil }
func (routerLibrary) ListHistory(context.Context, auth.User, string, int) (library.HistoryList, error) {
	return library.HistoryList{Items: []library.HistoryItem{}}, nil
}
func (routerLibrary) RecordOpen(_ context.Context, _ auth.User, productionID string) (library.OpenResult, error) {
	return library.OpenResult{ProductionID: productionID, LastOpenedAt: time.Now().UTC()}, nil
}
func (routerLibrary) DeleteHistory(context.Context, auth.User, string) error { return nil }
func (routerLibrary) ClearHistory(context.Context, auth.User) error          { return nil }

type routerLibrarySpy struct {
	routerLibrary
	calls int
}

func (s *routerLibrarySpy) ListFavorites(ctx context.Context, actor auth.User, cursor string, limit int) (library.FavoriteList, error) {
	s.calls++
	return s.routerLibrary.ListFavorites(ctx, actor, cursor, limit)
}
func (s *routerLibrarySpy) ListHistory(ctx context.Context, actor auth.User, cursor string, limit int) (library.HistoryList, error) {
	s.calls++
	return s.routerLibrary.ListHistory(ctx, actor, cursor, limit)
}
func (s *routerLibrarySpy) AddFavorite(ctx context.Context, actor auth.User, productionID string) (bool, error) {
	s.calls++
	return s.routerLibrary.AddFavorite(ctx, actor, productionID)
}

type libraryShortCircuitStore struct {
	emptyStore
	record auth.SessionRecord
	err    error
}

func (s libraryShortCircuitStore) SessionByTokenHash(context.Context, []byte) (auth.SessionRecord, error) {
	return s.record, s.err
}

func TestRouterMountsCatalogForParticipantAndDeniesStaffRoutes(t *testing.T) {
	participant := auth.User{ID: "11111111-2222-4333-8444-555555555555", Email: "participant@example.com", Role: auth.RoleParticipant}
	authSvc := auth.NewService(participantAuthStore{user: participant}, auth.Options{TTL: time.Hour})
	r := NewRouter(Dependencies{Auth: authSvc, Catalog: routerCatalog{}, Library: routerLibrary{}, Productions: noProductions{}, Packages: noPackages{}})
	request := func(path string, authenticated bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if authenticated {
			req.AddCookie(&http.Cookie{Name: auth.SessionCookie, Value: "participant-session"})
		}
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}
	if rec := request("/v1/catalog", false); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous catalog status=%d body=%s", rec.Code, rec.Body)
	}
	if rec := request("/v1/catalog", true); rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("participant catalog status=%d headers=%v body=%s", rec.Code, rec.Header(), rec.Body)
	}
	for _, path := range []string{"/v1/favorites", "/v1/history"} {
		if rec := request(path, false); rec.Code != http.StatusUnauthorized || rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("anonymous library route %s status=%d headers=%v body=%s", path, rec.Code, rec.Header(), rec.Body)
		}
		if rec := request(path, true); rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("participant library route %s status=%d headers=%v body=%s", path, rec.Code, rec.Header(), rec.Body)
		}
	}
	for _, path := range []string{"/v1/productions", "/v1/packages/11111111-2222-4333-8444-555555555555"} {
		if rec := request(path, true); rec.Code != http.StatusForbidden {
			t.Fatalf("participant staff route %s status=%d body=%s", path, rec.Code, rec.Body)
		}
	}
}

func TestRouterMountsLibraryMutationRoutes(t *testing.T) {
	r := NewRouter(Dependencies{
		Auth: auth.NewService(emptyStore{}, auth.Options{}), Library: routerLibrary{},
	})
	const id = "11111111-2222-4333-8444-555555555555"
	for _, route := range [][2]string{
		{http.MethodPut, "/v1/favorites/" + id},
		{http.MethodDelete, "/v1/favorites/" + id},
		{http.MethodPost, "/v1/history/" + id},
		{http.MethodDelete, "/v1/history/" + id},
		{http.MethodDelete, "/v1/history"},
	} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(route[0], route[1], nil))
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("anonymous %s %s status=%d body=%s", route[0], route[1], rec.Code, rec.Body)
		}
	}
}

func TestRouterLibraryNoStoreCoversAuthMiddlewareShortCircuits(t *testing.T) {
	const productionID = "11111111-2222-4333-8444-555555555555"
	user := auth.User{ID: productionID, Email: "short-circuit@example.com", Role: auth.RoleParticipant}
	active := auth.SessionRecord{User: user, Active: true, CSRFHash: auth.HashToken("csrf"), ExpiresAt: time.Now().Add(time.Hour)}
	forced := active
	forced.MustChangePassword = true
	disabled := active
	disabled.Active = false
	for _, tc := range []struct {
		name       string
		method     string
		path       string
		record     auth.SessionRecord
		err        error
		wantStatus int
		wantCode   string
	}{
		{name: "forced password", method: http.MethodGet, path: "/v1/favorites", record: forced, wantStatus: http.StatusForbidden, wantCode: "password_change_required"},
		{name: "CSRF", method: http.MethodPut, path: "/v1/favorites/" + productionID, record: active, wantStatus: http.StatusForbidden, wantCode: "csrf_failed"},
		{name: "account disabled", method: http.MethodGet, path: "/v1/history", record: disabled, wantStatus: http.StatusForbidden, wantCode: "account_disabled"},
		{name: "session store error", method: http.MethodGet, path: "/v1/favorites", err: errors.New("secret session store failure"), wantStatus: http.StatusInternalServerError, wantCode: "internal_error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			libraryAPI := &routerLibrarySpy{}
			// Identity is deliberately absent: no other outer NoStore wrapper can
			// mask the production library middleware contract.
			router := NewRouter(Dependencies{
				Auth:    auth.NewService(libraryShortCircuitStore{record: tc.record, err: tc.err}, auth.Options{}),
				Library: libraryAPI,
			})
			req := httptest.NewRequest(tc.method, tc.path, nil)
			req.AddCookie(&http.Cookie{Name: auth.SessionCookie, Value: "session"})
			req.AddCookie(&http.Cookie{Name: auth.CSRFCookie, Value: "csrf"})
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			if rec.Code != tc.wantStatus || rec.Header().Get("Cache-Control") != "no-store" ||
				!strings.Contains(rec.Body.String(), `"code":"`+tc.wantCode+`"`) {
				t.Fatalf("status=%d headers=%v body=%s", rec.Code, rec.Header(), rec.Body)
			}
			if libraryAPI.calls != 0 {
				t.Fatalf("library API calls=%d", libraryAPI.calls)
			}
			if strings.Contains(rec.Body.String(), "secret session store failure") {
				t.Fatalf("internal error leaked: %s", rec.Body)
			}
		})
	}
}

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
