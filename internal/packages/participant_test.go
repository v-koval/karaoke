package packages

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"karaoke/internal/auth"
	"karaoke/internal/jobs"
	"karaoke/internal/storage"
)

type participantSigningStore struct {
	ObjectStore
	getKeys      []string
	getTTLs      []time.Duration
	getAudiences []storage.Audience
	puts         int
}

func (s *participantSigningStore) PresignGet(ctx context.Context, audience storage.Audience, key string, ttl time.Duration) (storage.PresignedRequest, error) {
	s.getKeys = append(s.getKeys, key)
	s.getTTLs = append(s.getTTLs, ttl)
	s.getAudiences = append(s.getAudiences, audience)
	return s.ObjectStore.PresignGet(ctx, audience, key, ttl)
}

func (s *participantSigningStore) PresignPut(ctx context.Context, audience storage.Audience, key, contentType string, size int64, ttl time.Duration) (storage.PresignedRequest, error) {
	s.puts++
	return s.ObjectStore.PresignPut(ctx, audience, key, contentType, size, ttl)
}

func recordParticipantSigning(e *env) *participantSigningStore {
	store := &participantSigningStore{ObjectStore: e.svc.store}
	e.svc.store = store
	return store
}

func assertTwoPublicSigningCalls(t *testing.T, store *participantSigningStore) {
	t.Helper()
	if len(store.getAudiences) != 2 {
		t.Fatalf("signing audiences=%v, want exactly two calls", store.getAudiences)
	}
	for _, audience := range store.getAudiences {
		if audience != storage.Public {
			t.Fatalf("signing audiences=%v, want only storage.Public", store.getAudiences)
		}
	}
}

func TestParticipantMediaSignsOnlyVideoAndWords(t *testing.T) {
	e := newEnv(t)
	participant := e.user(t, auth.RoleParticipant)
	admin, owner := e.user(t, auth.RoleAdmin), e.user(t, auth.RoleEditor)
	sf := e.soundfont(t, admin, sf2("participant-"+randHex(8)))
	production := e.production(t, owner, 3)
	_, render := e.requestRender(t, owner, production.Revision, renderBody(sf))
	lease := e.lease(t, render.Job.ID)
	staged := e.renderPackage(t, render.Job.ID, nil)
	if err := e.jobs.Complete(context.Background(), render.Job.ID, jobs.CompleteInput{LeaseToken: lease, Output: staged.output}); err != nil {
		t.Fatal(err)
	}
	selected := Package{ID: render.Job.ID, ProductionID: production.ID}
	store := recordParticipantSigning(e)
	got, err := e.svc.ParticipantMedia(context.Background(), participant, selected, 25*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if got.Original != nil || got.Waves != nil {
		t.Fatalf("old package signed optional media: %+v", got)
	}
	prefix := "packages/" + selected.ProductionID + "/" + selected.ID + "/"
	for _, signed := range []struct {
		url, suffix string
	}{
		{got.Video.URL, prefix + "video/final.mp4"},
		{got.Words.URL, prefix + "lyrics/words.json"},
	} {
		if !strings.Contains(signed.url, signed.suffix) {
			t.Fatalf("signed URL %q does not contain exact %q", signed.url, signed.suffix)
		}
		if !strings.Contains(signed.url, "X-Amz-Expires=1500") {
			t.Fatalf("wrong TTL: %q", signed.url)
		}
	}
	wantKeys := []string{prefix + "video/final.mp4", prefix + "lyrics/words.json"}
	if len(store.getKeys) != 2 || store.getKeys[0] != wantKeys[0] || store.getKeys[1] != wantKeys[1] || store.puts != 0 {
		t.Fatalf("signing calls GET=%v PUT=%d", store.getKeys, store.puts)
	}
	assertTwoPublicSigningCalls(t, store)
	for _, ttl := range store.getTTLs {
		if ttl != 25*time.Minute {
			t.Fatalf("signed TTL=%s", ttl)
		}
	}
	for path, signed := range map[string]SignedURL{"video/final.mp4": got.Video, "lyrics/words.json": got.Words} {
		if status, body := httpGet(t, signed.URL); status != http.StatusOK || string(body) != string(staged.files[path]) {
			t.Fatalf("GET %s status=%d body=%q", path, status, body)
		}
	}
	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	// Optional fields are omitted entirely for a package that lacks the files.
	for _, forbidden := range []string{"manifest", "storage_key", "soundfont", "stems", "source", "download", "revision", "original", "waves"} {
		if strings.Contains(strings.ToLower(string(encoded)), forbidden) {
			t.Fatalf("participant media contains %q: %s", forbidden, encoded)
		}
	}

	// A GET capability is not a final-object PUT capability.
	if status := httpPut(t, http.MethodPut, got.Video.URL, nil, []byte("participant overwrite")); status != http.StatusForbidden {
		t.Fatalf("PUT with a participant GET URL returned %d", status)
	}
	if status, body := httpGet(t, got.Video.URL); status != http.StatusOK || string(body) != string(staged.files["video/final.mp4"]) {
		t.Fatalf("video changed after rejected PUT: status=%d body=%q", status, body)
	}

	// The new capability does not weaken any existing staff package path.
	if _, _, err := e.svc.load(context.Background(), participant, selected.ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("participant staff load error=%v", err)
	}
	if _, err := e.svc.ListPackages(context.Background(), participant, production.ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("participant ListPackages error=%v", err)
	}
	if _, err := e.svc.GetPackage(context.Background(), participant, selected.ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("participant GetPackage error=%v", err)
	}
	if _, err := e.svc.FileURL(context.Background(), participant, selected.ID, "video/final.mp4"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("participant FileURL error=%v", err)
	}
	if _, err := e.svc.Download(context.Background(), participant, selected.ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("participant Download error=%v", err)
	}
	if err := e.svc.AuthorizeRevision(context.Background(), participant, production.Revision); !errors.Is(err, ErrForbidden) {
		t.Fatalf("participant AuthorizeRevision error=%v", err)
	}
	for _, path := range []string{
		"/v1/productions/" + production.ID + "/packages",
		"/v1/packages/" + selected.ID,
		"/v1/packages/" + selected.ID + "/files/video/final.mp4",
		"/v1/packages/" + selected.ID + "/file-url/lyrics/words.json",
		"/v1/packages/" + selected.ID + "/download",
	} {
		if rec := e.do(t, &participant, http.MethodGet, path, nil); rec.Code != http.StatusForbidden {
			t.Errorf("participant GET %s status=%d body=%s", path, rec.Code, rec.Body)
		}
	}
	if len(store.getKeys) != 2 || store.puts != 0 {
		t.Fatalf("staff denial issued more capabilities: GET=%v PUT=%d", store.getKeys, store.puts)
	}
}

func TestParticipantMediaSignsOptionalFilesWhenListed(t *testing.T) {
	e := newEnv(t)
	participant := e.user(t, auth.RoleParticipant)
	admin, owner := e.user(t, auth.RoleAdmin), e.user(t, auth.RoleEditor)
	sf := e.soundfont(t, admin, sf2("participant-opt-"+randHex(8)))
	production := e.production(t, owner, 3)
	_, render := e.requestRender(t, owner, production.Revision, renderBody(sf))
	lease := e.lease(t, render.Job.ID)
	staged := e.renderPackage(t, render.Job.ID, withOptionalFiles)
	if err := e.jobs.Complete(context.Background(), render.Job.ID, jobs.CompleteInput{LeaseToken: lease, Output: staged.output}); err != nil {
		t.Fatal(err)
	}
	store := recordParticipantSigning(e)
	got, err := e.svc.ParticipantMedia(context.Background(), participant, Package{ID: render.Job.ID, ProductionID: production.ID}, 25*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if got.Original == nil || got.Waves == nil {
		t.Fatalf("optional media not signed: %+v", got)
	}
	for path, signed := range map[string]*SignedURL{OriginalAudioPath: got.Original, WavesPath: got.Waves} {
		if !strings.Contains(signed.URL, "X-Amz-Expires=1500") {
			t.Fatalf("%s wrong TTL: %q", path, signed.URL)
		}
		if status, body := httpGet(t, signed.URL); status != http.StatusOK || string(body) != string(staged.files[path]) {
			t.Fatalf("GET %s status=%d body=%q", path, status, body)
		}
	}
	prefix := jobs.PackagePrefix(production.ID, render.Job.ID)
	wantKeys := []string{prefix + "video/final.mp4", prefix + "lyrics/words.json", prefix + OriginalAudioPath, prefix + WavesPath}
	if len(store.getKeys) != len(wantKeys) || store.puts != 0 {
		t.Fatalf("signing calls GET=%v PUT=%d", store.getKeys, store.puts)
	}
	for i, key := range wantKeys {
		if store.getKeys[i] != key || store.getAudiences[i] != storage.Public {
			t.Fatalf("signing calls GET=%v audiences=%v", store.getKeys, store.getAudiences)
		}
	}
	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{`"original":{`, `"waves":{`} {
		if !strings.Contains(string(encoded), field) {
			t.Fatalf("participant media lacks %s: %s", field, encoded)
		}
	}
}

func TestParticipantMediaSignsSeparatedPackageV2(t *testing.T) {
	e := newEnv(t)
	owner, participant := e.user(t, auth.RoleEditor), e.user(t, auth.RoleParticipant)
	production := e.production(t, owner, 3)
	e.bindRevisionSource(t, production)
	e.validSeparation(t, production, strings.Repeat("c", 64), time.Now())
	rec, render := e.requestRender(t, owner, production.Revision, separatedRenderBody())
	if rec.Code != http.StatusAccepted || render.Job == nil {
		t.Fatalf("render status=%d body=%s", rec.Code, rec.Body)
	}
	lease := e.lease(t, render.Job.ID)
	staged := e.renderSeparatedPackage(t, render.Job.ID, nil)
	if err := e.jobs.Complete(context.Background(), render.Job.ID, jobs.CompleteInput{LeaseToken: lease, Output: staged.output}); err != nil {
		t.Fatal(err)
	}
	store := recordParticipantSigning(e)
	got, err := e.svc.ParticipantMedia(context.Background(), participant, Package{ID: render.Job.ID, ProductionID: production.ID}, 25*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	prefix := jobs.PackagePrefix(production.ID, render.Job.ID)
	if len(store.getKeys) != 2 || store.getKeys[0] != prefix+"video/final.mp4" || store.getKeys[1] != prefix+"lyrics/words.json" || store.puts != 0 {
		t.Fatalf("v2 signing calls GET=%v PUT=%d", store.getKeys, store.puts)
	}
	assertTwoPublicSigningCalls(t, store)
	for path, signed := range map[string]SignedURL{"video/final.mp4": got.Video, "lyrics/words.json": got.Words} {
		if !strings.Contains(signed.URL, "X-Amz-Expires=1500") {
			t.Fatalf("v2 %s wrong TTL: %q", path, signed.URL)
		}
		if status, body := httpGet(t, signed.URL); status != http.StatusOK || string(body) != string(staged.files[path]) {
			t.Fatalf("v2 GET %s status=%d body=%q", path, status, body)
		}
	}
}

func participantManifest(paths ...string) map[string]any {
	files := make([]any, 0, len(paths))
	for _, path := range paths {
		files = append(files, map[string]any{
			"path": path, "mime": packageMIMEs[path], "size_bytes": 1, "sha256": strings.Repeat("0", 64),
		})
	}
	return map[string]any{"format_version": 1, "files": files}
}

func insertParticipantManifestPackage(t *testing.T, e *env, owner auth.User, production prod, sf SoundFont, version int64, manifest map[string]any) Package {
	t.Helper()
	packageID, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	assetID, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	selected := Package{ID: packageID, ProductionID: production.ID}
	tx, err := e.pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(context.Background(), `INSERT INTO assets(id,production_id,revision_id,kind,storage_key,mime,size_bytes,sha256)
		VALUES($1::uuid,$2::uuid,$3::uuid,'package_manifest',$4,'application/json',$5,$6)`,
		assetID, production.ID, production.Revision, jobs.PackagePrefix(production.ID, packageID)+ManifestName, len(raw), randHex(32)); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(context.Background(), `INSERT INTO packages(id,production_id,revision_id,version,render_config_hash,manifest_asset_id,created_by,soundfont_id,duration_ms,manifest,accompaniment_mode)
		VALUES($1::uuid,$2::uuid,$3::uuid,$4,$5,$6::uuid,$7::uuid,$8::uuid,5000,$9::jsonb,'synth')`,
		packageID, production.ID, production.Revision, version, randHex(32), assetID, owner.ID, sf.ID, string(raw)); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}
	return selected
}

func TestParticipantMediaRejectsInvalidManifestSelectionActorAndTTL(t *testing.T) {
	e := newEnv(t)
	admin, owner, participant := e.user(t, auth.RoleAdmin), e.user(t, auth.RoleEditor), e.user(t, auth.RoleParticipant)
	sf := e.soundfont(t, admin, sf2("participant-validation-"+randHex(8)))
	production := e.production(t, owner, 3)
	valid := insertParticipantManifestPackage(t, e, owner, production, sf, 1,
		participantManifest("video/final.mp4", "lyrics/words.json"))
	missingVideo := insertParticipantManifestPackage(t, e, owner, production, sf, 2, participantManifest("lyrics/words.json"))
	missingWords := insertParticipantManifestPackage(t, e, owner, production, sf, 3, participantManifest("video/final.mp4"))
	malformed := insertParticipantManifestPackage(t, e, owner, production, sf, 4, map[string]any{"format_version": 1, "files": "not-an-array"})
	store := recordParticipantSigning(e)

	for _, actor := range []auth.User{admin, owner, participant} {
		if _, err := e.svc.ParticipantMedia(context.Background(), actor, valid, 25*time.Minute); err != nil {
			t.Errorf("%s ParticipantMedia error=%v", actor.Role, err)
		}
	}
	if len(store.getKeys) != 6 || store.puts != 0 {
		t.Fatalf("role matrix signing calls GET=%v PUT=%d", store.getKeys, store.puts)
	}

	for _, tc := range []struct {
		name     string
		selected Package
	}{
		{name: "missing video", selected: missingVideo},
		{name: "missing words", selected: missingWords},
		{name: "malformed manifest", selected: malformed},
		{name: "unknown package", selected: Package{ID: "00000000-0000-4000-8000-000000000000", ProductionID: production.ID}},
		{name: "malformed package ID", selected: Package{ID: "not-a-uuid", ProductionID: production.ID}},
		{name: "production mismatch", selected: Package{ID: valid.ID, ProductionID: "00000000-0000-4000-8000-000000000000"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := len(store.getKeys)
			if _, err := e.svc.ParticipantMedia(context.Background(), participant, tc.selected, 25*time.Minute); err == nil {
				t.Fatal("expected an error")
			}
			if len(store.getKeys) != before || store.puts != 0 {
				t.Fatalf("invalid input signed objects: GET=%v PUT=%d", store.getKeys[before:], store.puts)
			}
		})
	}
	for _, actor := range []auth.User{{}, {Role: auth.RoleParticipant}, {ID: participant.ID, Role: "viewer"}} {
		before := len(store.getKeys)
		if _, err := e.svc.ParticipantMedia(context.Background(), actor, valid, 25*time.Minute); !errors.Is(err, ErrForbidden) {
			t.Errorf("actor %+v error=%v", actor, err)
		}
		if len(store.getKeys) != before {
			t.Fatal("unauthenticated or unknown role signed media")
		}
	}
	for _, ttl := range []time.Duration{0, -time.Second} {
		before := len(store.getKeys)
		if _, err := e.svc.ParticipantMedia(context.Background(), participant, valid, ttl); err == nil {
			t.Errorf("TTL %s was accepted", ttl)
		}
		if len(store.getKeys) != before {
			t.Fatal("non-positive TTL signed media")
		}
	}
}
