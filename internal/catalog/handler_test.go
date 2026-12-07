package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"karaoke/internal/auth"
)

type recordingCatalogRepository struct {
	filter         ListFilter
	actorID        string
	result         ListResult
	err            error
	calls          int
	playerSnapshot PlayerSnapshot
	playerErr      error
}

func (r *recordingCatalogRepository) List(_ context.Context, actorID string, filter ListFilter) (ListResult, error) {
	r.calls++
	r.actorID = actorID
	r.filter = filter
	return r.result, r.err
}

func (r *recordingCatalogRepository) Player(context.Context, string) (PlayerSnapshot, error) {
	return r.playerSnapshot, r.playerErr
}

type catalogSessionStore struct{ record auth.SessionRecord }

func (catalogSessionStore) UserByEmail(context.Context, string) (auth.UserRecord, error) {
	return auth.UserRecord{}, auth.ErrNotFound
}
func (catalogSessionStore) CreateSession(context.Context, string, []byte, []byte, time.Time) error {
	return nil
}
func (s catalogSessionStore) SessionByTokenHash(context.Context, []byte) (auth.SessionRecord, error) {
	return s.record, nil
}
func (catalogSessionStore) DeleteSession(context.Context, []byte) error { return nil }
func (catalogSessionStore) CreateAdminIfNone(context.Context, string, string) (bool, error) {
	return false, nil
}

func catalogTestHandler(api API, user auth.User, player ...PlayerAPI) (http.Handler, *http.Cookie) {
	store := catalogSessionStore{record: auth.SessionRecord{
		User: user, Active: true, CSRFHash: []byte("csrf"), ExpiresAt: time.Now().Add(time.Hour),
	}}
	mux := http.NewServeMux()
	NewHandler(api, player...).Register(mux)
	handler := auth.NewService(store, auth.Options{TTL: time.Hour}).Middleware(mux)
	return handler, &http.Cookie{Name: auth.SessionCookie, Value: "catalog-session"}
}

func catalogRequest(t *testing.T, handler http.Handler, cookie *http.Cookie, target string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, target, nil)
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestCatalogNoStoreMatchesOnlyExactCatalogPaths(t *testing.T) {
	for _, tc := range []struct {
		path string
		want bool
	}{
		{path: "/v1/catalog", want: true},
		{path: "/v1/catalog/11111111-2222-4333-8444-555555555555/player", want: true},
		{path: "/v1/catalog/"},
		{path: "/v1/catalog/11111111-2222-4333-8444-555555555555"},
		{path: "/v1/catalog/11111111-2222-4333-8444-555555555555/other"},
		{path: "/v1/catalog/11111111-2222-4333-8444-555555555555/player/"},
		{path: "/v1/catalogue"},
		{path: "/v1/favorites"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			handler := NoStore(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.path, nil))
			if got := rec.Header().Get("Cache-Control") == "no-store"; got != tc.want {
				t.Fatalf("path %q no-store=%v, want %v", tc.path, got, tc.want)
			}
		})
	}
}

func TestCatalogHandlerReadsFiltersAndAllowsEveryRole(t *testing.T) {
	for _, role := range []string{auth.RoleAdmin, auth.RoleEditor, auth.RoleParticipant} {
		t.Run(role, func(t *testing.T) {
			repo := &recordingCatalogRepository{result: ListResult{Items: []Item{{
				ProductionID: "11111111-2222-4333-8444-555555555555", Title: "Nебо", Artist: "Artist",
				Language: "ru", DurationMS: 61000, AccompanimentMode: "synth",
				PublishedAt: time.Unix(100, 0).UTC(), IsFavorite: true,
			}}, TraversalID: testCursorTraversalID}}
			user := auth.User{ID: "11111111-2222-4333-8444-555555555555", Email: role + "@example.com", Role: role}
			handler, cookie := catalogTestHandler(NewService(repo), user)
			query := url.Values{
				"q": {"  Nебо  "}, "language": {" RU "}, "accompaniment_mode": {" SYNTH "},
				"sort": {" TITLE "}, "limit": {"7"},
			}
			wantFilter := ListFilter{Query: "nебо", Language: "ru", AccompanimentMode: "synth", Sort: "title", Limit: 7}
			cursor, err := EncodeKeyset(KeysetCursor{
				Kind: "title", Values: []string{"nебо"}, ProductionID: testCursorProductionID, Fingerprint: filterFingerprint(wantFilter), TraversalID: testCursorTraversalID,
			})
			if err != nil {
				t.Fatal(err)
			}
			query.Set("cursor", cursor)
			wantFilter.Cursor = cursor
			rec := catalogRequest(t, handler, cookie, "/v1/catalog?"+query.Encode())
			if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("status=%d headers=%v body=%s", rec.Code, rec.Header(), rec.Body)
			}
			if repo.calls != 1 || repo.actorID != user.ID {
				t.Fatalf("calls=%d actor=%q", repo.calls, repo.actorID)
			}
			if repo.filter != wantFilter {
				t.Fatalf("filter=%+v want=%+v", repo.filter, wantFilter)
			}
			var body ListResult
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || len(body.Items) != 1 || body.Items[0].DurationMS != 61000 {
				t.Fatalf("body=%s err=%v", rec.Body, err)
			}
			for _, forbidden := range []string{"package_id", "revision", "manifest", "storage", "soundfont", "traversal_id"} {
				if strings.Contains(strings.ToLower(rec.Body.String()), forbidden) {
					t.Fatalf("response contains %q: %s", forbidden, rec.Body)
				}
			}
		})
	}
}

func TestCatalogHandlerDefaultsAndEmptyItems(t *testing.T) {
	repo := &recordingCatalogRepository{}
	user := auth.User{ID: "11111111-2222-4333-8444-555555555555", Role: auth.RoleParticipant}
	handler, cookie := catalogTestHandler(NewService(repo), user)
	rec := catalogRequest(t, handler, cookie, "/v1/catalog")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"items":[]`) {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body)
	}
	if repo.filter.Sort != "newest" || repo.filter.Limit != 24 {
		t.Fatalf("default filter=%+v", repo.filter)
	}
}

func TestCatalogHandlerRejectsAnonymousAndForcedPassword(t *testing.T) {
	user := auth.User{ID: "11111111-2222-4333-8444-555555555555", Role: auth.RoleParticipant}
	handler, _ := catalogTestHandler(NewService(&recordingCatalogRepository{}), user)
	rec := catalogRequest(t, handler, nil, "/v1/catalog")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous status=%d body=%s", rec.Code, rec.Body)
	}

	user.MustChangePassword = true
	handler, cookie := catalogTestHandler(NewService(&recordingCatalogRepository{}), user)
	rec = catalogRequest(t, handler, cookie, "/v1/catalog")
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "password_change_required") {
		t.Fatalf("forced password status=%d body=%s", rec.Code, rec.Body)
	}
}

func TestCatalogHandlerMapsInvalidFilterAndCursor(t *testing.T) {
	cases := []struct {
		target string
		code   string
	}{
		{target: "/v1/catalog?limit=nope", code: "invalid_filter"},
		{target: "/v1/catalog?limit=-1", code: "invalid_filter"},
		{target: "/v1/catalog?limit=101", code: "invalid_filter"},
		{target: "/v1/catalog?language=de", code: "invalid_filter"},
		{target: "/v1/catalog?accompaniment_mode=other", code: "invalid_filter"},
		{target: "/v1/catalog?sort=random", code: "invalid_filter"},
		{target: "/v1/catalog?cursor=not-base64%21", code: "invalid_cursor"},
	}
	for _, tc := range cases {
		t.Run(tc.target, func(t *testing.T) {
			repo := &recordingCatalogRepository{}
			user := auth.User{ID: "11111111-2222-4333-8444-555555555555", Role: auth.RoleParticipant}
			handler, cookie := catalogTestHandler(NewService(repo), user)
			rec := catalogRequest(t, handler, cookie, tc.target)
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"code":"`+tc.code+`"`) {
				t.Fatalf("status=%d body=%s", rec.Code, rec.Body)
			}
			if rec.Header().Get("Cache-Control") != "no-store" || repo.calls != 0 {
				t.Fatalf("headers=%v calls=%d", rec.Header(), repo.calls)
			}
		})
	}
}

func TestCatalogHandlerRejectsTraversalAndNULBeforeRepository(t *testing.T) {
	cases := []struct {
		name        string
		sort        string
		values      []string
		traversalID string
	}{
		{name: "missing traversal", sort: "newest", values: []string{testCursorTimestamp}},
		{name: "invalid traversal", sort: "newest", values: []string{testCursorTimestamp}, traversalID: "invalid"},
		{name: "NUL title", sort: "title", values: []string{"bad\x00title"}, traversalID: testCursorTraversalID},
		{name: "NUL artist title", sort: "artist", values: []string{"", "bad\x00title"}, traversalID: testCursorTraversalID},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := &recordingCatalogRepository{}
			user := auth.User{ID: "11111111-2222-4333-8444-555555555555", Role: auth.RoleParticipant}
			handler, cookie := catalogTestHandler(NewService(repo), user)
			cursor, err := EncodeKeyset(KeysetCursor{
				Kind: tc.sort, Values: tc.values, ProductionID: testCursorProductionID,
				Fingerprint: filterFingerprint(ListFilter{Sort: tc.sort}), TraversalID: tc.traversalID,
			})
			if err != nil {
				t.Fatal(err)
			}
			target := "/v1/catalog?" + url.Values{"sort": {tc.sort}, "cursor": {cursor}}.Encode()
			rec := catalogRequest(t, handler, cookie, target)
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"code":"invalid_cursor"`) {
				t.Fatalf("status=%d body=%s", rec.Code, rec.Body)
			}
			if repo.calls != 0 {
				t.Fatalf("repository calls=%d", repo.calls)
			}
		})
	}
}

func TestCatalogHandlerMapsInternalError(t *testing.T) {
	repo := &recordingCatalogRepository{err: errors.New("database unavailable")}
	user := auth.User{ID: "11111111-2222-4333-8444-555555555555", Role: auth.RoleEditor}
	handler, cookie := catalogTestHandler(NewService(repo), user)
	rec := catalogRequest(t, handler, cookie, "/v1/catalog")
	if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), "internal_error") ||
		strings.Contains(rec.Body.String(), "database unavailable") {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body)
	}
}
