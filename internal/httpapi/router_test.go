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

type participantProductionAPI struct {
	productions.API
	calls int
}

func (s *participantProductionAPI) RequestUpload(context.Context, auth.User, string, productions.UploadRequest) (productions.UploadTicket, error) {
	s.calls++
	return productions.UploadTicket{}, nil
}
func (s *participantProductionAPI) CompleteUpload(context.Context, auth.User, string, string) (productions.CompleteResult, error) {
	s.calls++
	return productions.CompleteResult{}, nil
}
func (s *participantProductionAPI) DeleteSource(context.Context, auth.User, string) (productions.DeleteResult, error) {
	s.calls++
	return productions.DeleteResult{}, nil
}
func (s *participantProductionAPI) SourceURL(context.Context, auth.User, string) (productions.SignedURL, error) {
	s.calls++
	return productions.SignedURL{}, nil
}

type participantRevisionAPI struct {
	revisions.API
	calls int
}

func (s *participantRevisionAPI) Authorize(context.Context, auth.User, string) error {
	s.calls++
	return nil
}
func (s *participantRevisionAPI) List(context.Context, auth.User, string) ([]revisions.Revision, error) {
	s.calls++
	return nil, nil
}
func (s *participantRevisionAPI) Get(context.Context, auth.User, string) (revisions.Revision, error) {
	s.calls++
	return revisions.Revision{}, nil
}
func (s *participantRevisionAPI) CreateChild(context.Context, auth.User, string, revisions.ChildInput) (revisions.Revision, error) {
	s.calls++
	return revisions.Revision{}, nil
}
func (s *participantRevisionAPI) Diff(context.Context, auth.User, string, string) (revisions.Diff, error) {
	s.calls++
	return revisions.Diff{}, nil
}

type participantPackageAPI struct {
	packages.API
	calls int
}

func (s *participantPackageAPI) AuthorizeRevision(context.Context, auth.User, string) error {
	s.calls++
	return nil
}
func (s *participantPackageAPI) RequestPreview(context.Context, auth.User, string, packages.PreviewRequest) (packages.PreviewResult, error) {
	s.calls++
	return packages.PreviewResult{}, nil
}
func (s *participantPackageAPI) RequestRender(context.Context, auth.User, string, packages.RenderRequest) (packages.RenderResult, error) {
	s.calls++
	return packages.RenderResult{}, nil
}

type participantAuthStore struct {
	emptyStore
	user auth.User
}

func (s participantAuthStore) SessionByTokenHash(context.Context, []byte) (auth.SessionRecord, error) {
	return auth.SessionRecord{User: s.user, Active: true, CSRFHash: auth.HashToken("participant-csrf"), ExpiresAt: time.Now().Add(time.Hour)}, nil
}

type routerCatalog struct{}

func (routerCatalog) List(context.Context, auth.User, catalog.ListFilter) (catalog.ListResult, error) {
	return catalog.ListResult{Items: []catalog.Item{}}, nil
}

type routerCatalogLister struct{}

func (routerCatalogLister) List(context.Context, string, catalog.ListFilter) (catalog.ListResult, error) {
	return catalog.ListResult{Items: []catalog.Item{}}, nil
}

type routerPlayer struct{ calls int }

func (p *routerPlayer) Player(_ context.Context, _ auth.User, productionID string, _ time.Duration) (catalog.PlayerDescriptor, error) {
	p.calls++
	return catalog.PlayerDescriptor{ProductionID: productionID, PackageID: "22222222-3333-4333-8444-666666666666"}, nil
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

func TestRouterParticipantDeniedBeforeSourceRevisionAndRenderServices(t *testing.T) {
	const (
		id      = "11111111-2222-4333-8444-555555555555"
		otherID = "22222222-3333-4333-8444-666666666666"
	)
	participant := auth.User{ID: id, Email: "participant@example.com", Role: auth.RoleParticipant}
	productionAPI, revisionAPI, packageAPI := &participantProductionAPI{}, &participantRevisionAPI{}, &participantPackageAPI{}
	r := NewRouter(Dependencies{
		Auth:        auth.NewService(participantAuthStore{user: participant}, auth.Options{TTL: time.Hour}),
		Productions: productionAPI, Revisions: revisionAPI, Packages: packageAPI,
	})
	routes := []struct {
		name, method, target, body string
	}{
		{name: "source upload", method: http.MethodPost, target: "/v1/productions/" + id + "/source-upload",
			body: `{"filename":"source.mp3","content_type":"audio/mpeg","size":1024}`},
		{name: "source complete", method: http.MethodPost, target: "/v1/productions/" + id + "/source-complete",
			body: `{"key":"sources/` + id + `/` + otherID + `/source.mp3"}`},
		{name: "source delete", method: http.MethodDelete, target: "/v1/productions/" + id + "/source"},
		{name: "source URL", method: http.MethodGet, target: "/v1/productions/" + id + "/source-url"},
		{name: "revision list", method: http.MethodGet, target: "/v1/productions/" + id + "/revisions"},
		{name: "revision get", method: http.MethodGet, target: "/v1/revisions/" + id},
		{name: "revision children", method: http.MethodPost, target: "/v1/revisions/" + id + "/children",
			body: `{"base_version":1,"score":{},"lyrics":{},"visualizer":{},"change_summary":"participant edit"}`},
		{name: "revision diff", method: http.MethodGet, target: "/v1/revisions/" + id + "/diff?against=" + otherID},
		{name: "preview", method: http.MethodPost, target: "/v1/revisions/" + id + "/previews",
			body: `{"start_ms":0,"end_ms":1000,"soundfont_id":"` + id + `"}`},
		{name: "render", method: http.MethodPost, target: "/v1/revisions/" + id + "/render",
			body: `{"soundfont_id":"` + id + `","reviewed":true,"allow_empty_score":false}`},
	}
	for _, route := range routes {
		t.Run(route.name, func(t *testing.T) {
			before := productionAPI.calls + revisionAPI.calls + packageAPI.calls
			req := httptest.NewRequest(route.method, route.target, strings.NewReader(route.body))
			req.AddCookie(&http.Cookie{Name: auth.SessionCookie, Value: "participant-session"})
			req.AddCookie(&http.Cookie{Name: auth.CSRFCookie, Value: "participant-csrf"})
			req.Header.Set(auth.CSRFHeader, "participant-csrf")
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), `"code":"forbidden"`) {
				t.Fatalf("%s %s status=%d body=%s", route.method, route.target, rec.Code, rec.Body)
			}
			after := productionAPI.calls + revisionAPI.calls + packageAPI.calls
			if after != before {
				t.Fatalf("%s %s reached a service: calls %d -> %d", route.method, route.target, before, after)
			}
		})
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

func TestRouterListOnlyCatalogServiceDoesNotMountPlayer(t *testing.T) {
	participant := auth.User{ID: "11111111-2222-4333-8444-555555555555", Role: auth.RoleParticipant}
	catalogService := catalog.NewService(routerCatalogLister{})
	router := NewRouter(Dependencies{
		Auth:    auth.NewService(participantAuthStore{user: participant}, auth.Options{TTL: time.Hour}),
		Catalog: catalogService,
	})
	request := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.AddCookie(&http.Cookie{Name: auth.SessionCookie, Value: "participant-session"})
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}
	if rec := request("/v1/catalog"); rec.Code != http.StatusOK {
		t.Fatalf("list-only catalog status=%d body=%s", rec.Code, rec.Body)
	}
	if rec := request("/v1/catalog/11111111-2222-4333-8444-555555555555/player"); rec.Code != http.StatusNotFound {
		t.Fatalf("list-only player status=%d headers=%v body=%s", rec.Code, rec.Header(), rec.Body)
	}
}

func TestRouterConfiguredCatalogPlayerMounts(t *testing.T) {
	participant := auth.User{ID: "11111111-2222-4333-8444-555555555555", Role: auth.RoleParticipant}
	player := &routerPlayer{}
	router := NewRouter(Dependencies{
		Auth:    auth.NewService(participantAuthStore{user: participant}, auth.Options{TTL: time.Hour}),
		Catalog: catalog.NewService(routerCatalogLister{}), CatalogPlayer: player,
	})
	req := httptest.NewRequest(http.MethodGet, "/v1/catalog/11111111-2222-4333-8444-555555555555/player", nil)
	req.AddCookie(&http.Cookie{Name: auth.SessionCookie, Value: "participant-session"})
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" || player.calls != 1 {
		t.Fatalf("configured player status=%d headers=%v body=%s calls=%d", rec.Code, rec.Header(), rec.Body, player.calls)
	}
}

func TestRouterCatalogNoStoreCoversAuthMiddlewareShortCircuits(t *testing.T) {
	const productionID = "11111111-2222-4333-8444-555555555555"
	user := auth.User{ID: productionID, Email: "catalog-short-circuit@example.com", Role: auth.RoleParticipant}
	active := auth.SessionRecord{User: user, Active: true, CSRFHash: auth.HashToken("csrf"), ExpiresAt: time.Now().Add(time.Hour)}
	forced := active
	forced.MustChangePassword = true
	disabled := active
	disabled.Active = false
	cases := []struct {
		name       string
		record     auth.SessionRecord
		err        error
		wantStatus int
		wantCode   string
	}{
		{name: "forced password", record: forced, wantStatus: http.StatusForbidden, wantCode: "password_change_required"},
		{name: "account disabled", record: disabled, wantStatus: http.StatusForbidden, wantCode: "account_disabled"},
		{name: "session store error", err: errors.New("secret catalog session store failure"), wantStatus: http.StatusInternalServerError, wantCode: "internal_error"},
	}
	for _, tc := range cases {
		for _, path := range []string{"/v1/catalog", "/v1/catalog/" + productionID + "/player"} {
			t.Run(tc.name+" "+path, func(t *testing.T) {
				router := NewRouter(Dependencies{
					Auth:    auth.NewService(libraryShortCircuitStore{record: tc.record, err: tc.err}, auth.Options{}),
					Catalog: routerCatalog{},
					// Other outer wrappers are deliberately absent.
				})
				req := httptest.NewRequest(http.MethodGet, path, nil)
				req.AddCookie(&http.Cookie{Name: auth.SessionCookie, Value: "session"})
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, req)
				if rec.Code != tc.wantStatus || rec.Header().Get("Cache-Control") != "no-store" ||
					!strings.Contains(rec.Body.String(), `"code":"`+tc.wantCode+`"`) {
					t.Fatalf("status=%d headers=%v body=%s", rec.Code, rec.Header(), rec.Body)
				}
				if strings.Contains(rec.Body.String(), "secret catalog session store failure") {
					t.Fatalf("internal error leaked: %s", rec.Body)
				}
			})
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
