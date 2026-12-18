package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"karaoke/internal/auth"
	"karaoke/internal/database"
	"karaoke/internal/jobs"
	"karaoke/internal/packages"
)

type recordingPlayerSigner struct {
	selected []packages.Package
	ttls     []time.Duration
	before   func()
	err      error
	// withOptional makes the signer return the original track and wave data.
	withOptional bool
}

func (s *recordingPlayerSigner) ParticipantMedia(_ context.Context, actor auth.User, selected packages.Package, ttl time.Duration) (packages.ParticipantMedia, error) {
	if s.before != nil {
		before := s.before
		s.before = nil
		before()
	}
	if actor.ID == "" || (actor.Role != auth.RoleAdmin && actor.Role != auth.RoleEditor && actor.Role != auth.RoleParticipant) {
		return packages.ParticipantMedia{}, packages.ErrForbidden
	}
	if s.err != nil {
		return packages.ParticipantMedia{}, s.err
	}
	s.selected = append(s.selected, selected)
	s.ttls = append(s.ttls, ttl)
	prefix := "https://media.example/" + jobs.PackagePrefix(selected.ProductionID, selected.ID)
	expiresAt := time.Now().Add(ttl).UTC()
	seconds := int64(ttl / time.Second)
	media := packages.ParticipantMedia{
		Video: packages.SignedURL{URL: fmt.Sprintf("%svideo/final.mp4?X-Amz-Expires=%d", prefix, seconds), ExpiresAt: expiresAt},
		Words: packages.SignedURL{URL: fmt.Sprintf("%slyrics/words.json?X-Amz-Expires=%d", prefix, seconds), ExpiresAt: expiresAt},
	}
	if s.withOptional {
		media.Original = &packages.SignedURL{URL: fmt.Sprintf("%s%s?X-Amz-Expires=%d", prefix, packages.OriginalAudioPath, seconds), ExpiresAt: expiresAt}
		media.Waves = &packages.SignedURL{URL: fmt.Sprintf("%s%s?X-Amz-Expires=%d", prefix, packages.WavesPath, seconds), ExpiresAt: expiresAt}
	}
	return media, nil
}

// newPlayerCatalogFixture uses an independent scratch database because the
// shared catalog TestMain prepares databases only for the original list tests.
func newPlayerCatalogFixture(t *testing.T) *catalogFixture {
	t.Helper()
	if testBaseURL == nil {
		t.Skip("KARAOKE_TEST_DATABASE_URL not set; skipping catalog player integration test")
	}
	ctx := context.Background()
	name := "karaoke_catalog_player_" + randHex(6)
	testAdminMu.Lock()
	_, err := testAdmin.Exec(ctx, "CREATE DATABASE "+name)
	testAdminMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	u := *testBaseURL
	u.Path = "/" + name
	var pool *pgxpool.Pool
	t.Cleanup(func() {
		if pool != nil {
			pool.Close()
		}
		testAdminMu.Lock()
		_, _ = testAdmin.Exec(context.Background(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
		testAdminMu.Unlock()
	})
	testMigrationMu.Lock()
	err = database.Up(ctx, u.String())
	testMigrationMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	config, err := pgxpool.ParseConfig(u.String())
	if err != nil {
		t.Fatal(err)
	}
	config.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	pool, err = pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	f := &catalogFixture{
		t: t, pool: pool, userID: testUUID(), soundFontID: testUUID(),
		revisions: map[string]string{}, versions: map[string]int64{},
	}
	if _, err := pool.Exec(ctx, `INSERT INTO users(id,email,password_hash,role) VALUES($1::uuid,$2,'fixture','editor');
		INSERT INTO soundfonts(id,name,version,license_text,storage_key,sha256,size_bytes,created_by)
		VALUES($3::uuid,'Player fixture','1','Test license',$4,$5,1024,$1::uuid)`,
		f.userID, "catalog-player-"+randHex(6)+"@example.com", f.soundFontID,
		"soundfonts/catalog-player/"+randHex(16)+".sf2", randHex(32)); err != nil {
		t.Fatal(err)
	}
	return f
}

func playerService(f *catalogFixture, signer *recordingPlayerSigner) *Service {
	return NewService(NewRepository(f.pool), Options{PlayerSigner: signer, PlayerMediaTTL: 25 * time.Minute})
}

func decodePlayerResponse(t *testing.T, recBody []byte) PlayerDescriptor {
	t.Helper()
	var descriptor PlayerDescriptor
	if err := json.Unmarshal(recBody, &descriptor); err != nil {
		t.Fatalf("decode player response: %v; body=%s", err, recBody)
	}
	return descriptor
}

func assertPlayerSnapshot(t *testing.T, descriptor PlayerDescriptor, productionID string, snapshot packages.Package) {
	t.Helper()
	prefix := jobs.PackagePrefix(productionID, snapshot.ID)
	if descriptor.ProductionID != productionID || descriptor.PackageID != snapshot.ID ||
		descriptor.DurationMS != snapshot.DurationMS || descriptor.AccompanimentMode != snapshot.AccompanimentMode {
		t.Fatalf("player snapshot=%+v want package=%+v", descriptor, snapshot)
	}
	if !strings.Contains(descriptor.Video.URL, prefix+"video/final.mp4") ||
		!strings.Contains(descriptor.Words.URL, prefix+"lyrics/words.json") {
		t.Fatalf("player URLs are not from one selected prefix %q: %+v", prefix, descriptor)
	}
	if !strings.Contains(descriptor.Video.URL, "X-Amz-Expires=1500") || !strings.Contains(descriptor.Words.URL, "X-Amz-Expires=1500") {
		t.Fatalf("player URLs do not use the configured 25-minute TTL: %+v", descriptor)
	}
}

func TestCatalogPlayerReturnsLatestSafePackageForEveryRole(t *testing.T) {
	f := newPlayerCatalogFixture(t)
	productionID := f.production("player", "Player Song", "ru", strptr(packages.AccompanimentSynth))
	var old packages.Package
	if err := f.pool.QueryRow(context.Background(), `SELECT id::text FROM packages WHERE production_id=$1::uuid AND version=1`, productionID).Scan(&old.ID); err != nil {
		t.Fatal(err)
	}
	old.ProductionID = productionID
	latest := f.republish(productionID, packages.AccompanimentDemucsNoVocals, time.Unix(200, 0).UTC())
	otherID := f.production("other", "Other Production Secret", "en", strptr(packages.AccompanimentSynth))
	unpublishedID := f.production("unpublished", "No Package", "en", nil)
	signer := &recordingPlayerSigner{}
	svc := playerService(f, signer)
	participant := auth.User{ID: testUUID(), Email: "participant@example.com", Role: auth.RoleParticipant}
	handler, cookie := catalogTestHandler(svc, participant, svc)
	target := "/v1/catalog/" + productionID + "/player"
	rec := catalogRequest(t, handler, cookie, target)
	if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("participant player status=%d headers=%v body=%s", rec.Code, rec.Header(), rec.Body)
	}
	descriptor := decodePlayerResponse(t, rec.Body.Bytes())
	assertPlayerSnapshot(t, descriptor, productionID, latest)
	if descriptor.Title != "Player Song" || descriptor.Artist != "player Artist" || descriptor.Language != "ru" {
		t.Fatalf("unsafe or inconsistent production metadata: %+v", descriptor)
	}
	if len(signer.selected) != 1 || signer.selected[0].ID != latest.ID || signer.selected[0].ProductionID != productionID ||
		len(signer.ttls) != 1 || signer.ttls[0] != 25*time.Minute {
		t.Fatalf("signer received selected=%+v TTLs=%v", signer.selected, signer.ttls)
	}
	lowerBody := strings.ToLower(rec.Body.String())
	for _, forbidden := range []string{"revision", "manifest", "render_config", "soundfont", "storage_key", "source", "stems", "download", "original", "waves", "other production secret", otherID} {
		if strings.Contains(lowerBody, strings.ToLower(forbidden)) {
			t.Fatalf("player response contains %q: %s", forbidden, rec.Body)
		}
	}

	for _, role := range []string{auth.RoleAdmin, auth.RoleEditor} {
		t.Run(role, func(t *testing.T) {
			actor := auth.User{ID: testUUID(), Email: role + "@example.com", Role: role}
			roleHandler, roleCookie := catalogTestHandler(svc, actor, svc)
			roleRec := catalogRequest(t, roleHandler, roleCookie, target)
			if roleRec.Code != http.StatusOK || roleRec.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("%s player status=%d headers=%v body=%s", role, roleRec.Code, roleRec.Header(), roleRec.Body)
			}
			assertPlayerSnapshot(t, decodePlayerResponse(t, roleRec.Body.Bytes()), productionID, latest)
		})
	}

	beforeRejected := len(signer.selected)
	for _, query := range []string{"package_id=" + old.ID, "package_id=", "unknown=value"} {
		t.Run("query "+query, func(t *testing.T) {
			rejected := catalogRequest(t, handler, cookie, target+"?"+query)
			if rejected.Code != http.StatusBadRequest || !strings.Contains(rejected.Body.String(), `"code":"invalid_request"`) ||
				rejected.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("query %q status=%d headers=%v body=%s", query, rejected.Code, rejected.Header(), rejected.Body)
			}
		})
	}
	for _, missing := range []string{testUUID(), unpublishedID, "not-a-uuid"} {
		t.Run("missing "+missing, func(t *testing.T) {
			notFound := catalogRequest(t, handler, cookie, "/v1/catalog/"+missing+"/player")
			if notFound.Code != http.StatusNotFound || !strings.Contains(notFound.Body.String(), `"code":"not_found"`) ||
				notFound.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("missing %q status=%d headers=%v body=%s", missing, notFound.Code, notFound.Header(), notFound.Body)
			}
		})
	}
	if len(signer.selected) != beforeRejected {
		t.Fatalf("rejected or missing requests reached signer: calls=%d want=%d", len(signer.selected), beforeRejected)
	}
	anonymous := catalogRequest(t, handler, nil, target)
	if anonymous.Code != http.StatusUnauthorized || anonymous.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("anonymous player status=%d headers=%v body=%s", anonymous.Code, anonymous.Header(), anonymous.Body)
	}
}

func TestCatalogPlayerCarriesOptionalMediaOnlyWhenSigned(t *testing.T) {
	f := newPlayerCatalogFixture(t)
	productionID := f.production("optional", "Optional Song", "en", strptr(packages.AccompanimentSynth))
	participant := auth.User{ID: testUUID(), Email: "participant@example.com", Role: auth.RoleParticipant}
	target := "/v1/catalog/" + productionID + "/player"
	for _, withOptional := range []bool{true, false} {
		t.Run(fmt.Sprintf("optional=%v", withOptional), func(t *testing.T) {
			svc := playerService(f, &recordingPlayerSigner{withOptional: withOptional})
			handler, cookie := catalogTestHandler(svc, participant, svc)
			rec := catalogRequest(t, handler, cookie, target)
			if rec.Code != http.StatusOK {
				t.Fatalf("player status=%d body=%s", rec.Code, rec.Body)
			}
			var raw map[string]json.RawMessage
			if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
				t.Fatal(err)
			}
			descriptor := decodePlayerResponse(t, rec.Body.Bytes())
			prefix := jobs.PackagePrefix(productionID, descriptor.PackageID)
			for field, path := range map[string]string{"original": packages.OriginalAudioPath, "waves": packages.WavesPath} {
				value, present := raw[field]
				if present != withOptional {
					t.Fatalf("field %q present=%v want %v: %s", field, present, withOptional, rec.Body)
				}
				if !withOptional {
					continue
				}
				var signed packages.SignedURL
				if err := json.Unmarshal(value, &signed); err != nil || !strings.Contains(signed.URL, prefix+path) ||
					!strings.Contains(signed.URL, "X-Amz-Expires=1500") || signed.ExpiresAt.IsZero() {
					t.Fatalf("field %q=%s err=%v", field, value, err)
				}
			}
			if withOptional && (descriptor.Original == nil || descriptor.Waves == nil) {
				t.Fatalf("descriptor lacks optional media: %+v", descriptor)
			}
		})
	}
}

func TestCatalogPlayerSnapshotStaysConsistentDuringPublication(t *testing.T) {
	f := newPlayerCatalogFixture(t)
	productionID := f.production("race", "Snapshot Song", "en", strptr(packages.AccompanimentSynth))
	selected := f.republish(productionID, packages.AccompanimentDemucsNoVocals, time.Unix(200, 0).UTC())
	signer := &recordingPlayerSigner{}
	var publishedDuringSigning packages.Package
	signer.before = func() {
		publishedDuringSigning = f.republish(productionID, packages.AccompanimentSynth, time.Unix(300, 0).UTC())
	}
	svc := playerService(f, signer)
	actor := auth.User{ID: testUUID(), Role: auth.RoleParticipant}
	handler, cookie := catalogTestHandler(svc, actor, svc)
	target := "/v1/catalog/" + productionID + "/player"

	first := catalogRequest(t, handler, cookie, target)
	if first.Code != http.StatusOK || publishedDuringSigning.ID == "" {
		t.Fatalf("first player status=%d body=%s publication=%+v", first.Code, first.Body, publishedDuringSigning)
	}
	firstDescriptor := decodePlayerResponse(t, first.Body.Bytes())
	assertPlayerSnapshot(t, firstDescriptor, productionID, selected)
	if firstDescriptor.PackageID == publishedDuringSigning.ID || len(signer.selected) != 1 || signer.selected[0].ID != selected.ID {
		t.Fatalf("snapshot mixed with concurrent publication: descriptor=%+v signer=%+v", firstDescriptor, signer.selected)
	}

	second := catalogRequest(t, handler, cookie, target)
	if second.Code != http.StatusOK {
		t.Fatalf("second player status=%d body=%s", second.Code, second.Body)
	}
	secondDescriptor := decodePlayerResponse(t, second.Body.Bytes())
	assertPlayerSnapshot(t, secondDescriptor, productionID, publishedDuringSigning)
	if len(signer.selected) != 2 || signer.selected[1].ID != publishedDuringSigning.ID {
		t.Fatalf("next request did not resolve the newer package: %+v", signer.selected)
	}
}

func TestCatalogPlayerMissingSelectedPackageMapsNotFound(t *testing.T) {
	productionID := testUUID()
	newService := func() *Service {
		repo := &recordingCatalogRepository{playerSnapshot: PlayerSnapshot{
			ProductionID: productionID, PackageID: testUUID(), Title: "Missing", Artist: "Package",
			Language: "en", DurationMS: 1000, AccompanimentMode: packages.AccompanimentSynth,
		}}
		return NewService(repo, Options{PlayerSigner: &recordingPlayerSigner{err: packages.ErrNotFound}, PlayerMediaTTL: 25 * time.Minute})
	}
	t.Run("service", func(t *testing.T) {
		actor := auth.User{ID: testUUID(), Role: auth.RoleParticipant}
		_, err := newService().Player(context.Background(), actor, productionID, 25*time.Minute)
		if !errors.Is(err, ErrNotFound) {
			t.Fatalf("Player error=%v, want catalog ErrNotFound", err)
		}
	})
	t.Run("HTTP", func(t *testing.T) {
		actor := auth.User{ID: testUUID(), Role: auth.RoleParticipant}
		svc := newService()
		handler, cookie := catalogTestHandler(svc, actor, svc)
		rec := catalogRequest(t, handler, cookie, "/v1/catalog/"+productionID+"/player")
		if rec.Code != http.StatusNotFound || rec.Header().Get("Cache-Control") != "no-store" ||
			!strings.Contains(rec.Body.String(), `"code":"not_found"`) || strings.Contains(rec.Body.String(), "internal_error") {
			t.Fatalf("status=%d headers=%v body=%s", rec.Code, rec.Header(), rec.Body)
		}
	})
}
