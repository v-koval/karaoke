package library

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"karaoke/internal/auth"
	"karaoke/internal/catalog"
	"karaoke/internal/packages"
)

type librarySession struct {
	session string
	csrf    string
}

type libraryHarness struct {
	t           *testing.T
	handler     http.Handler
	now         time.Time
	pool        *pgxpool.Pool
	sessions    map[string]librarySession
	editorID    string
	soundFontID string
	revisions   map[string]string
	versions    map[string]int64
	latest      map[string]time.Time
}

func newLibraryHarness(t *testing.T) *libraryHarness {
	t.Helper()
	pool := libraryTestPool(t)
	h := &libraryHarness{
		t: t, pool: pool, now: time.Unix(1700000000, 0).UTC(),
		sessions: map[string]librarySession{}, editorID: libraryTestUUID(), soundFontID: libraryTestUUID(),
		revisions: map[string]string{}, versions: map[string]int64{}, latest: map[string]time.Time{},
	}
	if _, err := pool.Exec(context.Background(), `TRUNCATE users, productions, soundfonts RESTART IDENTITY CASCADE`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(context.Background(), `INSERT INTO users(id,email,password_hash,role) VALUES($1::uuid,$2,'fixture','editor');
		INSERT INTO soundfonts(id,name,version,license_text,storage_key,sha256,size_bytes,created_by)
		VALUES($5::uuid,'Fixture','1','Test license',$3,$4,1024,$1::uuid)`,
		h.editorID, "library-editor-"+libraryRandHex(6)+"@example.com",
		"soundfonts/library/"+libraryRandHex(16)+".sf2", libraryRandHex(32), h.soundFontID); err != nil {
		t.Fatal(err)
	}
	authRepo := auth.NewRepository(pool)
	authSvc := auth.NewService(authRepo, auth.Options{TTL: time.Hour})
	catalogRepo := catalog.NewRepository(pool)
	clock := time.Date(2026, 12, 4, 10, 11, 12, 123456789, time.UTC)
	svc := NewService(NewRepository(pool, catalogRepo), Options{Now: func() time.Time { return clock }})
	mux := http.NewServeMux()
	NewHandler(svc).Register(mux)
	staffOK := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.Handle("GET /v1/productions", auth.RequireEditor(staffOK))
	mux.Handle("GET /v1/packages/{packageID}", auth.RequireEditor(staffOK))
	h.handler = NoStore(authSvc.Middleware(mux))
	return h
}

func (h *libraryHarness) user(email string) auth.User {
	h.t.Helper()
	ctx := context.Background()
	user := auth.User{ID: libraryTestUUID(), Email: email, Role: auth.RoleParticipant}
	if _, err := h.pool.Exec(ctx, `INSERT INTO users(id,email,password_hash,role,active,must_change_password)
		VALUES($1::uuid,$2,'fixture','participant',true,false)`, user.ID, email); err != nil {
		h.t.Fatal(err)
	}
	session, sessionHash, err := auth.NewToken()
	if err != nil {
		h.t.Fatal(err)
	}
	csrf, csrfHash, err := auth.NewToken()
	if err != nil {
		h.t.Fatal(err)
	}
	if err := auth.NewRepository(h.pool).CreateSession(ctx, user.ID, sessionHash, csrfHash, time.Now().Add(time.Hour)); err != nil {
		h.t.Fatal(err)
	}
	h.sessions[user.ID] = librarySession{session: session, csrf: csrf}
	return user
}

func (h *libraryHarness) publishedProduction(title string) string {
	h.t.Helper()
	productionID, revisionID := libraryTestUUID(), libraryTestUUID()
	if _, err := h.pool.Exec(context.Background(), `INSERT INTO productions(id,title,artist,language,status,created_by,duration_ms)
		VALUES($1::uuid,$2,'Library Artist','en','published',$3::uuid,999999);
		INSERT INTO revisions(id,production_id,number,version,score,lyrics,visualizer,created_by)
		VALUES($4::uuid,$1::uuid,1,1,'{}','{}','{}',$3::uuid);
		UPDATE productions SET current_revision_id=$4::uuid, published_revision_id=$4::uuid WHERE id=$1::uuid`,
		productionID, title, h.editorID, revisionID); err != nil {
		h.t.Fatal(err)
	}
	h.revisions[productionID] = revisionID
	h.republish(productionID)
	return productionID
}

func (h *libraryHarness) unpublishedProduction(title string) string {
	h.t.Helper()
	productionID, revisionID := libraryTestUUID(), libraryTestUUID()
	if _, err := h.pool.Exec(context.Background(), `INSERT INTO productions(id,title,artist,language,status,created_by)
		VALUES($1::uuid,$2,'Library Artist','en','uploaded',$3::uuid);
		INSERT INTO revisions(id,production_id,number,version,score,lyrics,visualizer,created_by)
		VALUES($4::uuid,$1::uuid,1,1,'{}','{}','{}',$3::uuid);
		UPDATE productions SET current_revision_id=$4::uuid WHERE id=$1::uuid`,
		productionID, title, h.editorID, revisionID); err != nil {
		h.t.Fatal(err)
	}
	return productionID
}

// republish alternates synth (v1 metadata) and demucs_no_vocals (v2 metadata)
// and advances this production's publication timestamp by exactly one second.
func (h *libraryHarness) republish(productionID string) packages.Package {
	h.t.Helper()
	version := h.versions[productionID] + 1
	publishedAt := h.now
	if previous := h.latest[productionID]; !previous.IsZero() {
		publishedAt = previous.Add(time.Second)
	} else {
		h.now = h.now.Add(time.Second)
	}
	publishedAt = publishedAt.UTC().Truncate(time.Microsecond)
	mode := packages.AccompanimentSynth
	var soundFontID *string
	if version%2 == 0 {
		mode = packages.AccompanimentDemucsNoVocals
	} else {
		soundFontID = &h.soundFontID
	}
	manifest := json.RawMessage(fmt.Sprintf(`{"files":[],"fixture_version":%d}`, version))
	pkg := packages.Package{
		ID: libraryTestUUID(), ProductionID: productionID, RevisionID: h.revisions[productionID], Version: version,
		RenderConfigHash: libraryRandHex(32), AccompanimentMode: mode, SoundFontID: soundFontID,
		DurationMS: 60000 + version*1000, CreatedBy: h.editorID, CreatedAt: publishedAt, Manifest: manifest,
	}
	assetID := libraryTestUUID()
	if _, err := h.pool.Exec(context.Background(), `INSERT INTO assets(id,production_id,revision_id,kind,storage_key,mime,size_bytes,sha256,created_at)
		VALUES($1::uuid,$2::uuid,$3::uuid,'manifest',$4,'application/json',$5,$6,$7);
		INSERT INTO packages(id,production_id,revision_id,version,render_config_hash,manifest_asset_id,created_by,created_at,
			soundfont_id,duration_ms,manifest,accompaniment_mode)
		VALUES($8::uuid,$2::uuid,$3::uuid,$9,$10,$1::uuid,$11::uuid,$7,$12::uuid,$13,$14::jsonb,$15)`,
		assetID, productionID, pkg.RevisionID, fmt.Sprintf("packages/%s/%s/manifest.json", productionID, libraryRandHex(16)),
		len(manifest), libraryRandHex(32), publishedAt, pkg.ID, version, pkg.RenderConfigHash, h.editorID,
		pkg.SoundFontID, pkg.DurationMS, string(manifest), mode); err != nil {
		h.t.Fatal(err)
	}
	h.versions[productionID] = version
	h.latest[productionID] = publishedAt
	return pkg
}

func (h *libraryHarness) request(user auth.User, method, target string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, nil)
	if user.ID != "" {
		session := h.sessions[user.ID]
		req.AddCookie(&http.Cookie{Name: auth.SessionCookie, Value: session.session})
		req.AddCookie(&http.Cookie{Name: auth.CSRFCookie, Value: session.csrf})
		if method != http.MethodGet && method != http.MethodHead {
			req.Header.Set(auth.CSRFHeader, session.csrf)
		}
	}
	rec := httptest.NewRecorder()
	h.handler.ServeHTTP(rec, req)
	return rec
}

func (h *libraryHarness) do(user auth.User, method, target string, wantStatus int) *httptest.ResponseRecorder {
	h.t.Helper()
	rec := h.request(user, method, target)
	if rec.Code != wantStatus {
		h.t.Fatalf("%s %s status=%d want=%d body=%s", method, target, rec.Code, wantStatus, rec.Body)
	}
	if isLibraryPath(strings.SplitN(target, "?", 2)[0]) && rec.Header().Get("Cache-Control") != "no-store" {
		h.t.Fatalf("%s %s cache-control=%q", method, target, rec.Header().Get("Cache-Control"))
	}
	assertSafeLibraryResponse(h.t, rec.Body.String())
	return rec
}

func (h *libraryHarness) addFavorite(user auth.User, productionID string, wantStatus int) {
	h.t.Helper()
	h.do(user, http.MethodPut, "/v1/favorites/"+productionID, wantStatus)
}

func (h *libraryHarness) removeFavorite(user auth.User, productionID string, wantStatus int) {
	h.t.Helper()
	h.do(user, http.MethodDelete, "/v1/favorites/"+productionID, wantStatus)
}

func (h *libraryHarness) recordOpen(user auth.User, productionID string, wantStatus int) {
	h.t.Helper()
	h.open(user, productionID, wantStatus)
}

func (h *libraryHarness) open(user auth.User, productionID string, wantStatus int) OpenResult {
	h.t.Helper()
	rec := h.do(user, http.MethodPost, "/v1/history/"+productionID, wantStatus)
	if wantStatus != http.StatusOK {
		return OpenResult{}
	}
	var result OpenResult
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		h.t.Fatalf("decode open result: %v body=%s", err, rec.Body)
	}
	return result
}

func (h *libraryHarness) favorites(user auth.User) FavoriteList {
	h.t.Helper()
	return h.favoritesPage(user, 0, "", http.StatusOK)
}

func (h *libraryHarness) favoritesPage(user auth.User, limit int, cursor string, wantStatus int) FavoriteList {
	h.t.Helper()
	target := "/v1/favorites"
	query := url.Values{}
	if limit != 0 {
		query.Set("limit", fmt.Sprint(limit))
	}
	if cursor != "" {
		query.Set("cursor", cursor)
	}
	if len(query) != 0 {
		target += "?" + query.Encode()
	}
	rec := h.do(user, http.MethodGet, target, wantStatus)
	if wantStatus != http.StatusOK {
		return FavoriteList{}
	}
	var result FavoriteList
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		h.t.Fatalf("decode favorites: %v body=%s", err, rec.Body)
	}
	return result
}

func (h *libraryHarness) history(user auth.User) HistoryList {
	h.t.Helper()
	return h.historyPage(user, 0, "", http.StatusOK)
}

func (h *libraryHarness) historyPage(user auth.User, limit int, cursor string, wantStatus int) HistoryList {
	h.t.Helper()
	target := "/v1/history"
	query := url.Values{}
	if limit != 0 {
		query.Set("limit", fmt.Sprint(limit))
	}
	if cursor != "" {
		query.Set("cursor", cursor)
	}
	if len(query) != 0 {
		target += "?" + query.Encode()
	}
	rec := h.do(user, http.MethodGet, target, wantStatus)
	if wantStatus != http.StatusOK {
		return HistoryList{}
	}
	var result HistoryList
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		h.t.Fatalf("decode history: %v body=%s", err, rec.Body)
	}
	return result
}

func (h *libraryHarness) deleteHistory(user auth.User, productionID string, wantStatus int) {
	h.t.Helper()
	h.do(user, http.MethodDelete, "/v1/history/"+productionID, wantStatus)
}

func (h *libraryHarness) clearHistory(user auth.User, wantStatus int) {
	h.t.Helper()
	h.do(user, http.MethodDelete, "/v1/history", wantStatus)
}

func assertSafeLibraryResponse(t *testing.T, body string) {
	t.Helper()
	for _, forbidden := range []string{"package_id", "revision", "manifest", "storage", "render_config", "soundfont", "traversal_id"} {
		if strings.Contains(strings.ToLower(body), forbidden) {
			t.Fatalf("response contains %q: %s", forbidden, body)
		}
	}
}

func TestLibraryIsolationAndLatestFollowing(t *testing.T) {
	t.Parallel()
	h := newLibraryHarness(t)
	first := h.user("first@example.com")
	second := h.user("second@example.com")
	song := h.publishedProduction("Shared song")
	h.addFavorite(first, song, http.StatusCreated)
	h.addFavorite(first, song, http.StatusOK)
	firstOpen := h.open(first, song, http.StatusOK)
	secondOpen := h.open(first, song, http.StatusOK)
	if !secondOpen.LastOpenedAt.Equal(firstOpen.LastOpenedAt.Add(time.Microsecond)) {
		t.Fatalf("repeated open first=%s second=%s want exact +1 microsecond", firstOpen.LastOpenedAt, secondOpen.LastOpenedAt)
	}
	if stored := h.history(first); len(stored.Items) != 1 || !stored.Items[0].LastOpenedAt.Equal(secondOpen.LastOpenedAt) {
		t.Fatalf("stored repeated open=%+v want=%s", stored.Items, secondOpen.LastOpenedAt)
	}

	if got := h.favorites(second); len(got.Items) != 0 {
		t.Fatalf("other favorites=%+v", got.Items)
	}
	if got := h.history(second); len(got.Items) != 0 {
		t.Fatalf("other history=%+v", got.Items)
	}
	if got := h.favorites(first); len(got.Items) != 1 || !got.Items[0].IsFavorite {
		t.Fatalf("favorites=%+v", got.Items)
	}

	latest := h.republish(song)
	got := h.favorites(first)
	if len(got.Items) != 1 || !got.Items[0].PublishedAt.Equal(latest.CreatedAt) || got.Items[0].AccompanimentMode != latest.AccompanimentMode {
		t.Fatalf("favorite did not follow latest: %+v latest=%+v", got.Items, latest)
	}
	history := h.history(first)
	if len(history.Items) != 1 || history.Items[0].LastOpenedAt.IsZero() || !history.Items[0].PublishedAt.Equal(latest.CreatedAt) {
		t.Fatalf("history did not follow latest: %+v", history.Items)
	}

	h.deleteHistory(first, song, http.StatusNoContent)
	h.deleteHistory(first, song, http.StatusNoContent)
	if len(h.history(first).Items) != 0 || len(h.favorites(first).Items) != 1 {
		t.Fatal("delete affected favorites")
	}
	h.recordOpen(first, song, http.StatusOK)
	h.clearHistory(first, http.StatusNoContent)
	h.clearHistory(first, http.StatusNoContent)
	if len(h.history(first).Items) != 0 || len(h.favorites(first).Items) != 1 {
		t.Fatal("clear affected favorites")
	}
}

func TestLibraryConcurrentUpsertsAreActorScoped(t *testing.T) {
	t.Parallel()
	h := newLibraryHarness(t)
	first := h.user("first-concurrent@example.com")
	second := h.user("second-concurrent@example.com")
	song := h.publishedProduction("Concurrent song")

	const attempts = 12
	statuses := make(chan int, attempts*4)
	var wg sync.WaitGroup
	for i := 0; i < attempts; i++ {
		for _, user := range []auth.User{first, second} {
			wg.Add(2)
			go func(user auth.User) {
				defer wg.Done()
				statuses <- h.request(user, http.MethodPut, "/v1/favorites/"+song).Code
			}(user)
			go func(user auth.User) {
				defer wg.Done()
				statuses <- h.request(user, http.MethodPost, "/v1/history/"+song).Code
			}(user)
		}
	}
	wg.Wait()
	close(statuses)
	favoriteCreated := 0
	for status := range statuses {
		switch status {
		case http.StatusCreated:
			favoriteCreated++
		case http.StatusOK:
		default:
			t.Fatalf("unexpected concurrent status=%d", status)
		}
	}
	if favoriteCreated != 2 {
		t.Fatalf("created favorites=%d want=2", favoriteCreated)
	}
	for _, user := range []auth.User{first, second} {
		if got := h.favorites(user); len(got.Items) != 1 {
			t.Fatalf("actor %s favorites=%+v", user.ID, got.Items)
		}
		if got := h.history(user); len(got.Items) != 1 {
			t.Fatalf("actor %s history=%+v", user.ID, got.Items)
		}
	}
	var favoriteRows, historyRows int
	if err := h.pool.QueryRow(context.Background(), `SELECT
		(SELECT count(*) FROM favorites WHERE production_id=$1::uuid),
		(SELECT count(*) FROM history WHERE production_id=$1::uuid)`, song).Scan(&favoriteRows, &historyRows); err != nil {
		t.Fatal(err)
	}
	if favoriteRows != 2 || historyRows != 2 {
		t.Fatalf("physical rows favorites=%d history=%d", favoriteRows, historyRows)
	}
	firstOpen := h.open(first, song, http.StatusOK)
	secondOpen := h.open(second, song, http.StatusOK)
	firstStored := h.history(first)
	secondStored := h.history(second)
	if len(firstStored.Items) != 1 || !firstStored.Items[0].LastOpenedAt.Equal(firstOpen.LastOpenedAt) ||
		len(secondStored.Items) != 1 || !secondStored.Items[0].LastOpenedAt.Equal(secondOpen.LastOpenedAt) {
		t.Fatalf("actor history mismatch firstOpen=%s secondOpen=%s first=%+v second=%+v",
			firstOpen.LastOpenedAt, secondOpen.LastOpenedAt, firstStored.Items, secondStored.Items)
	}
	// Out-of-order UPSERT retries can legitimately make equal timestamps across
	// actors. Distinct values must never appear in the other actor's response.
	if firstOpen.LastOpenedAt.Equal(secondOpen.LastOpenedAt) {
		return
	}
	firstBody := h.do(first, http.MethodGet, "/v1/history", http.StatusOK).Body.String()
	secondBody := h.do(second, http.MethodGet, "/v1/history", http.StatusOK).Body.String()
	if strings.Contains(firstBody, secondOpen.LastOpenedAt.Format(time.RFC3339Nano)) ||
		strings.Contains(secondBody, firstOpen.LastOpenedAt.Format(time.RFC3339Nano)) {
		t.Fatalf("history leaked another actor timestamp first=%s second=%s", firstBody, secondBody)
	}
}

func TestLibraryFavoriteDeleteIdempotentAndNotFoundTargets(t *testing.T) {
	t.Parallel()
	h := newLibraryHarness(t)
	first := h.user("delete-first@example.com")
	second := h.user("delete-second@example.com")
	song := h.publishedProduction("Delete song")
	unpublished := h.unpublishedProduction("Not published")
	unknown := libraryTestUUID()

	h.addFavorite(first, song, http.StatusCreated)
	h.addFavorite(second, song, http.StatusCreated)
	h.removeFavorite(first, song, http.StatusNoContent)
	h.removeFavorite(first, song, http.StatusNoContent)
	h.removeFavorite(first, unknown, http.StatusNoContent)
	h.removeFavorite(first, "not-a-uuid", http.StatusNoContent)
	if len(h.favorites(first).Items) != 0 || len(h.favorites(second).Items) != 1 {
		t.Fatal("idempotent delete affected another actor")
	}
	for _, productionID := range []string{unknown, unpublished, "not-a-uuid"} {
		h.addFavorite(first, productionID, http.StatusNotFound)
		h.recordOpen(first, productionID, http.StatusNotFound)
		h.deleteHistory(first, productionID, http.StatusNoContent)
	}
	if len(h.favorites(first).Items) != 0 || len(h.history(first).Items) != 0 {
		t.Fatal("not-found writes created library rows")
	}
}

func TestLibraryFavoriteCursorStableUnderConcurrentInserts(t *testing.T) {
	t.Parallel()
	h := newLibraryHarness(t)
	user := h.user("favorite-cursor@example.com")
	original := make([]string, 6)
	for i := range original {
		original[i] = h.publishedProduction(fmt.Sprintf("Favorite original %02d", i))
		h.addFavorite(user, original[i], http.StatusCreated)
	}
	first := h.favoritesPage(user, 2, "", http.StatusOK)
	if first.NextCursor == nil || len(first.Items) != 2 {
		t.Fatalf("first page=%+v", first)
	}

	added := make([]string, 6)
	for i := range added {
		added[i] = h.publishedProduction(fmt.Sprintf("Favorite inserted %02d", i))
	}
	start := make(chan struct{})
	statuses := make(chan int, len(added))
	var wg sync.WaitGroup
	for _, productionID := range added {
		wg.Add(1)
		go func(productionID string) {
			defer wg.Done()
			<-start
			statuses <- h.request(user, http.MethodPut, "/v1/favorites/"+productionID).Code
		}(productionID)
	}
	pageCh := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		<-start
		pageCh <- h.request(user, http.MethodGet, "/v1/favorites?limit=2&cursor="+url.QueryEscape(*first.NextCursor))
	}()
	close(start)
	wg.Wait()
	close(statuses)
	for status := range statuses {
		if status != http.StatusCreated {
			t.Fatalf("concurrent insert status=%d", status)
		}
	}
	secondRec := <-pageCh
	if secondRec.Code != http.StatusOK {
		t.Fatalf("second page status=%d body=%s", secondRec.Code, secondRec.Body)
	}
	var second FavoriteList
	if err := json.Unmarshal(secondRec.Body.Bytes(), &second); err != nil {
		t.Fatal(err)
	}

	seen := map[string]int{}
	for _, item := range first.Items {
		seen[item.ProductionID]++
	}
	page := second
	for {
		for _, item := range page.Items {
			seen[item.ProductionID]++
		}
		if page.NextCursor == nil {
			break
		}
		page = h.favoritesPage(user, 2, *page.NextCursor, http.StatusOK)
	}
	if len(seen) != len(original) {
		t.Fatalf("cursor traversal IDs=%v want only originals=%v", seen, original)
	}
	for _, productionID := range original {
		if seen[productionID] != 1 {
			t.Fatalf("original %s count=%d traversal=%v", productionID, seen[productionID], seen)
		}
	}
	if got := h.favoritesPage(user, 100, "", http.StatusOK); len(got.Items) != len(original)+len(added) {
		t.Fatalf("favorites after inserts=%d", len(got.Items))
	}
}

func TestLibraryHistoryCursorStableUnderConcurrentInserts(t *testing.T) {
	t.Parallel()
	h := newLibraryHarness(t)
	user := h.user("history-cursor@example.com")
	original := make([]string, 6)
	for i := range original {
		original[i] = h.publishedProduction(fmt.Sprintf("History original %02d", i))
		h.recordOpen(user, original[i], http.StatusOK)
	}
	first := h.historyPage(user, 2, "", http.StatusOK)
	if first.NextCursor == nil || len(first.Items) != 2 {
		t.Fatalf("first page=%+v", first)
	}

	added := make([]string, 6)
	for i := range added {
		added[i] = h.publishedProduction(fmt.Sprintf("History inserted %02d", i))
	}
	start := make(chan struct{})
	statuses := make(chan int, len(added))
	var wg sync.WaitGroup
	for _, productionID := range added {
		wg.Add(1)
		go func(productionID string) {
			defer wg.Done()
			<-start
			statuses <- h.request(user, http.MethodPost, "/v1/history/"+productionID).Code
		}(productionID)
	}
	pageCh := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		<-start
		pageCh <- h.request(user, http.MethodGet, "/v1/history?limit=2&cursor="+url.QueryEscape(*first.NextCursor))
	}()
	close(start)
	wg.Wait()
	close(statuses)
	for status := range statuses {
		if status != http.StatusOK {
			t.Fatalf("concurrent open status=%d", status)
		}
	}
	secondRec := <-pageCh
	if secondRec.Code != http.StatusOK {
		t.Fatalf("second page status=%d body=%s", secondRec.Code, secondRec.Body)
	}
	var second HistoryList
	if err := json.Unmarshal(secondRec.Body.Bytes(), &second); err != nil {
		t.Fatal(err)
	}

	seen := map[string]int{}
	for _, item := range first.Items {
		seen[item.ProductionID]++
		if item.LastOpenedAt.IsZero() {
			t.Fatal("missing history timestamp")
		}
	}
	page := second
	for {
		for _, item := range page.Items {
			seen[item.ProductionID]++
		}
		if page.NextCursor == nil {
			break
		}
		page = h.historyPage(user, 2, *page.NextCursor, http.StatusOK)
	}
	if len(seen) != len(original) {
		t.Fatalf("cursor traversal IDs=%v want only originals=%v", seen, original)
	}
	for _, productionID := range original {
		if seen[productionID] != 1 {
			t.Fatalf("original %s count=%d traversal=%v", productionID, seen[productionID], seen)
		}
	}
	if got := h.historyPage(user, 100, "", http.StatusOK); len(got.Items) != len(original)+len(added) {
		t.Fatalf("history after inserts=%d", len(got.Items))
	}
}

func mutateLibraryCursor(t *testing.T, raw string, mutate func(map[string]any)) string {
	t.Helper()
	payload, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		t.Fatal(err)
	}
	var value map[string]any
	if err := json.Unmarshal(payload, &value); err != nil {
		t.Fatal(err)
	}
	mutate(value)
	payload, err = json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return base64.RawURLEncoding.EncodeToString(payload)
}

func TestLibraryCursorRejectsInvalidFingerprintAndKind(t *testing.T) {
	t.Parallel()
	h := newLibraryHarness(t)
	first := h.user("cursor-owner@example.com")
	second := h.user("cursor-other@example.com")
	for i := 0; i < 2; i++ {
		song := h.publishedProduction(fmt.Sprintf("Cursor validation %d", i))
		h.addFavorite(first, song, http.StatusCreated)
		h.addFavorite(second, song, http.StatusCreated)
		h.recordOpen(first, song, http.StatusOK)
	}
	firstPage := h.favoritesPage(first, 1, "", http.StatusOK)
	if firstPage.NextCursor == nil {
		t.Fatal("missing cursor")
	}
	valid := *firstPage.NextCursor
	h.favoritesPage(second, 1, valid, http.StatusBadRequest)
	h.historyPage(first, 1, valid, http.StatusBadRequest)
	h.favoritesPage(first, 1, "not-base64!", http.StatusBadRequest)
	badFingerprint := mutateLibraryCursor(t, valid, func(value map[string]any) {
		value["fingerprint"] = strings.Repeat("0", 64)
	})
	h.favoritesPage(first, 1, badFingerprint, http.StatusBadRequest)
	badTimestamp := mutateLibraryCursor(t, valid, func(value map[string]any) {
		value["values"] = []any{"not-a-timestamp"}
	})
	h.favoritesPage(first, 1, badTimestamp, http.StatusBadRequest)
	yearZeroFavorites := mutateLibraryCursor(t, valid, func(value map[string]any) {
		value["values"] = []any{"0000-12-04T10:11:12Z"}
	})
	rec := h.do(first, http.MethodGet, "/v1/favorites?limit=1&cursor="+url.QueryEscape(yearZeroFavorites), http.StatusBadRequest)
	if !strings.Contains(rec.Body.String(), `"code":"invalid_cursor"`) {
		t.Fatalf("year-zero favorites body=%s", rec.Body)
	}
	historyFirst := h.historyPage(first, 1, "", http.StatusOK)
	if historyFirst.NextCursor == nil {
		t.Fatal("missing history cursor")
	}
	yearZeroHistory := mutateLibraryCursor(t, *historyFirst.NextCursor, func(value map[string]any) {
		value["values"] = []any{"0000-12-04T10:11:12Z"}
	})
	rec = h.do(first, http.MethodGet, "/v1/history?limit=1&cursor="+url.QueryEscape(yearZeroHistory), http.StatusBadRequest)
	if !strings.Contains(rec.Body.String(), `"code":"invalid_cursor"`) {
		t.Fatalf("year-zero history body=%s", rec.Body)
	}
	badProductionID := mutateLibraryCursor(t, valid, func(value map[string]any) {
		value["production_id"] = "not-a-uuid"
	})
	h.favoritesPage(first, 1, badProductionID, http.StatusBadRequest)
}

func TestLibraryRepositoryRejectsYearZeroCursor(t *testing.T) {
	t.Parallel()
	pool := libraryTestPool(t)
	repo := NewRepository(pool, catalog.NewRepository(pool))
	cursor := &catalog.KeysetCursor{
		Kind: "favorites", Values: []string{"0000-12-04T10:11:12Z"},
		ProductionID: libraryTestUUID(), Fingerprint: "bound-by-service",
	}
	if _, err := repo.ListFavorites(context.Background(), libraryTestUUID(), cursor, 24); !errors.Is(err, catalog.ErrInvalidCursor) {
		t.Fatalf("favorites year-zero err=%v", err)
	}
	cursor.Kind = "history"
	if _, err := repo.ListHistory(context.Background(), libraryTestUUID(), cursor, 24); !errors.Is(err, catalog.ErrInvalidCursor) {
		t.Fatalf("history year-zero err=%v", err)
	}
}

func TestLibraryDefaultAndMaximumLimits(t *testing.T) {
	t.Parallel()
	h := newLibraryHarness(t)
	user := h.user("limits@example.com")
	for i := 0; i < 25; i++ {
		song := h.publishedProduction(fmt.Sprintf("Limit song %02d", i))
		h.addFavorite(user, song, http.StatusCreated)
		h.recordOpen(user, song, http.StatusOK)
	}
	if got := h.favorites(user); len(got.Items) != 24 || got.NextCursor == nil {
		t.Fatalf("default favorites len=%d next=%v", len(got.Items), got.NextCursor)
	}
	if got := h.history(user); len(got.Items) != 24 || got.NextCursor == nil {
		t.Fatalf("default history len=%d next=%v", len(got.Items), got.NextCursor)
	}
	if got := h.favoritesPage(user, 100, "", http.StatusOK); len(got.Items) != 25 || got.NextCursor != nil {
		t.Fatalf("maximum favorites len=%d next=%v", len(got.Items), got.NextCursor)
	}
	if got := h.historyPage(user, 100, "", http.StatusOK); len(got.Items) != 25 || got.NextCursor != nil {
		t.Fatalf("maximum history len=%d next=%v", len(got.Items), got.NextCursor)
	}
	h.favoritesPage(user, 101, "", http.StatusBadRequest)
	h.historyPage(user, 101, "", http.StatusBadRequest)
	h.do(user, http.MethodGet, "/v1/favorites?limit=0", http.StatusBadRequest)
	h.do(user, http.MethodGet, "/v1/history?limit=0", http.StatusBadRequest)
	h.do(user, http.MethodGet, "/v1/favorites?limit=nope", http.StatusBadRequest)
	h.do(user, http.MethodGet, "/v1/history?limit=nope", http.StatusBadRequest)
}

func TestLibraryAuthenticationAndStaffAuthorization(t *testing.T) {
	t.Parallel()
	h := newLibraryHarness(t)
	user := h.user("authentication@example.com")
	song := h.publishedProduction("Authentication song")
	for _, route := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/v1/favorites"},
		{http.MethodPut, "/v1/favorites/" + song},
		{http.MethodDelete, "/v1/favorites/" + song},
		{http.MethodGet, "/v1/history"},
		{http.MethodPost, "/v1/history/" + song},
		{http.MethodDelete, "/v1/history/" + song},
		{http.MethodDelete, "/v1/history"},
	} {
		if rec := h.request(auth.User{}, route.method, route.path); rec.Code != http.StatusUnauthorized {
			t.Fatalf("anonymous %s %s status=%d body=%s", route.method, route.path, rec.Code, rec.Body)
		}
	}
	if _, err := h.pool.Exec(context.Background(), `UPDATE users SET must_change_password=true WHERE id=$1::uuid`, user.ID); err != nil {
		t.Fatal(err)
	}
	h.favoritesPage(user, 0, "", http.StatusForbidden)
	h.recordOpen(user, song, http.StatusForbidden)
	if _, err := h.pool.Exec(context.Background(), `UPDATE users SET must_change_password=false WHERE id=$1::uuid`, user.ID); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/v1/productions", "/v1/packages/" + libraryTestUUID()} {
		h.do(user, http.MethodGet, path, http.StatusForbidden)
	}

	req := httptest.NewRequest(http.MethodPut, "/v1/favorites/"+song, nil)
	session := h.sessions[user.ID]
	req.AddCookie(&http.Cookie{Name: auth.SessionCookie, Value: session.session})
	rec := httptest.NewRecorder()
	h.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "csrf_failed") {
		t.Fatalf("missing CSRF status=%d body=%s", rec.Code, rec.Body)
	}
}

func TestLibraryInternalErrorIsSanitized(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/v1/favorites", nil)
	writeLibraryError(rec, req, errors.New("database unavailable: secret driver detail"))
	if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), `"code":"internal_error"`) ||
		strings.Contains(rec.Body.String(), "secret driver detail") || strings.Contains(rec.Body.String(), "database unavailable") {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body)
	}
}
