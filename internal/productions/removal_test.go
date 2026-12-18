package productions

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"
)

// purgeCleanup removes the purge rows of e's users before env.cleanup deletes
// those users (t.Cleanup runs last-registered first).
func purgeCleanup(t *testing.T, e *env) {
	t.Cleanup(func() {
		_, _ = e.pool.Exec(context.Background(), `DELETE FROM production_purges WHERE requested_by = ANY($1::uuid[])`, e.users)
	})
}

func (e *env) put(t *testing.T, key string) {
	t.Helper()
	if err := e.store.Put(context.Background(), key, "application/octet-stream", []byte("x")); err != nil {
		t.Fatal(err)
	}
	e.keys = append(e.keys, key)
}

func (e *env) listed(t *testing.T, prefix string) []string {
	t.Helper()
	keys, err := e.store.List(context.Background(), prefix, 100)
	if err != nil {
		t.Fatal(err)
	}
	return keys
}

func TestUnpublishAndRepublish(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	admin, editor := e.user(t, "admin"), e.user(t, "editor")
	p := e.production(t, editor)
	if p.HasPackages || p.UnpublishedAt != nil {
		t.Fatalf("new production: %+v", p)
	}
	if _, err := e.svc.Unpublish(ctx, editor, p.ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("editor unpublish: %v", err)
	}
	if _, err := e.svc.Unpublish(ctx, admin, p.ID); codeOf(err) != "not_published" {
		t.Fatalf("unpublish without package: %v", err)
	}
	insertPackage(t, e, p, editor)

	got, err := e.svc.Unpublish(ctx, admin, p.ID)
	if err != nil || got.UnpublishedAt == nil || !got.HasPackages {
		t.Fatalf("unpublish: %+v %v", got, err)
	}
	again, err := e.svc.Unpublish(ctx, admin, p.ID)
	if err != nil || again.UnpublishedAt == nil || !again.UnpublishedAt.Equal(*got.UnpublishedAt) || !again.UpdatedAt.Equal(got.UpdatedAt) {
		t.Fatalf("repeated unpublish must be a no-op: %+v %v", again, err)
	}
	if listed, err := e.svc.Get(ctx, editor, p.ID); err != nil || listed.UnpublishedAt == nil {
		t.Fatalf("get after unpublish: %+v %v", listed, err)
	}
	if _, err := e.svc.Republish(ctx, editor, p.ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("editor republish: %v", err)
	}
	back, err := e.svc.Republish(ctx, admin, p.ID)
	if err != nil || back.UnpublishedAt != nil || !back.HasPackages {
		t.Fatalf("republish: %+v %v", back, err)
	}
	if _, err := e.svc.Unpublish(ctx, admin, "11111111-2222-4333-8444-555555555555"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown id: %v", err)
	}
}

func TestDeleteProductionRemovesEverything(t *testing.T) {
	e := newEnv(t)
	purgeCleanup(t, e)
	ctx := context.Background()
	admin, editor, participant := e.user(t, "admin"), e.user(t, "editor"), e.user(t, "participant")
	p := e.production(t, editor)
	other := e.production(t, editor)
	pkg, _ := insertPackage(t, e, p, editor)

	if _, err := e.svc.Delete(ctx, editor, p.ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("editor delete: %v", err)
	}
	if _, err := e.svc.Delete(ctx, admin, p.ID); codeOf(err) != "published" {
		t.Fatalf("delete while in catalog: %v", err)
	}

	// Library rows, an active job and objects under every owned prefix
	// (including ones without asset rows, like a worker's working files).
	for _, q := range []string{
		`INSERT INTO favorites (user_id, production_id) VALUES ($2::uuid, $1::uuid)`,
		`INSERT INTO history (user_id, production_id, last_opened_at) VALUES ($2::uuid, $1::uuid, now())`,
		`INSERT INTO jobs (production_id, kind, status, input_hash, lease_owner, lease_expires_at)
		 SELECT $1::uuid, 'ingest', 'leased', 'h', 'w', now() + interval '1 minute' WHERE $2::uuid IS NOT NULL`,
	} {
		if _, err := e.pool.Exec(ctx, q, p.ID, participant.ID); err != nil {
			t.Fatal(err)
		}
	}
	owned := []string{
		"productions/" + p.ID + "/working/stems/vocals.flac",
		"productions/" + p.ID + "/covers/c.jpg",
		"packages/" + p.ID + "/" + pkg + "/manifest.json",
		"sources/" + p.ID + "/abc.mp3",
		"cover-uploads/" + p.ID + "/t",
	}
	for _, k := range owned {
		e.put(t, k)
	}
	foreign := "productions/" + other.ID + "/working/keep.bin"
	e.put(t, foreign)

	if _, err := e.svc.Unpublish(ctx, admin, p.ID); err != nil {
		t.Fatal(err)
	}
	res, err := e.svc.Delete(ctx, admin, p.ID)
	if err != nil || !res.CleanupPending {
		t.Fatalf("delete: %+v %v", res, err)
	}
	for _, q := range []string{
		`SELECT count(*) FROM productions WHERE id = $1::uuid`,
		`SELECT count(*) FROM packages WHERE production_id = $1::uuid`,
		`SELECT count(*) FROM assets WHERE production_id = $1::uuid`,
		`SELECT count(*) FROM revisions WHERE production_id = $1::uuid`,
		`SELECT count(*) FROM jobs WHERE production_id = $1::uuid`,
		`SELECT count(*) FROM favorites WHERE production_id = $1::uuid`,
		`SELECT count(*) FROM history WHERE production_id = $1::uuid`,
	} {
		if n := e.count(t, q, p.ID); n != 0 {
			t.Errorf("%s: %d rows left", q, n)
		}
	}
	for _, prefix := range PurgePrefixes(p.ID) {
		if keys := e.listed(t, prefix); len(keys) != 0 {
			t.Errorf("objects left under %s: %v", prefix, keys)
		}
	}
	if keys := e.listed(t, "productions/"+other.ID+"/"); !slices.Contains(keys, foreign) {
		t.Fatalf("another production's object was deleted: %v", keys)
	}
	if _, err := e.svc.Get(ctx, admin, p.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get deleted: %v", err)
	}
	if _, err := e.svc.Delete(ctx, admin, p.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("repeated delete: %v", err)
	}

	// The purge stays for the grace period and keeps the id unusable.
	if n := e.count(t, `SELECT count(*) FROM production_purges WHERE production_id = $1::uuid`, p.ID); n != 1 {
		t.Fatalf("purge rows: %d", n)
	}
	if _, err := e.svc.Create(ctx, editor, CreateInput{ID: p.ID, Title: "Again", Language: "en"}); codeOf(err) != "production_id_in_use" {
		t.Fatalf("create with a purging id: %v", err)
	}
	// An object a worker uploads after the deletion is removed by a later sweep.
	late := "productions/" + p.ID + "/working/late.bin"
	e.put(t, late)
	if out, err := e.svc.purge(ctx, p.ID, time.Second*30, false); err != nil || out != purgeWaiting {
		t.Fatalf("pass within grace: %v %v", out, err)
	}
	if keys := e.listed(t, "productions/"+p.ID+"/"); len(keys) != 0 {
		t.Fatalf("late object left: %v", keys)
	}
	if _, err := e.pool.Exec(ctx, `UPDATE production_purges SET created_at = now() - interval '1 hour' WHERE production_id = $1::uuid`, p.ID); err != nil {
		t.Fatal(err)
	}
	if out, err := e.svc.purge(ctx, p.ID, time.Second*30, false); err != nil || out != purgeDone {
		t.Fatalf("pass after grace: %v %v", out, err)
	}
	if n := e.count(t, `SELECT count(*) FROM production_purges WHERE production_id = $1::uuid`, p.ID); n != 0 {
		t.Fatalf("finished purge kept: %d", n)
	}
}

func TestDeleteDraftProduction(t *testing.T) {
	e := newEnv(t)
	purgeCleanup(t, e)
	ctx := context.Background()
	admin, editor := e.user(t, "admin"), e.user(t, "editor")
	p := e.production(t, editor)
	if _, err := e.svc.Delete(ctx, admin, p.ID); err != nil {
		t.Fatalf("delete draft: %v", err)
	}
	if n := e.count(t, `SELECT count(*) FROM productions WHERE id = $1::uuid`, p.ID); n != 0 {
		t.Fatal("draft not deleted")
	}
}

func TestPackagesStayImmutableOutsideProductionDelete(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	editor := e.user(t, "editor")
	p := e.production(t, editor)
	pkg, asset := insertPackage(t, e, p, editor)
	if _, err := e.pool.Exec(ctx, `DELETE FROM packages WHERE id = $1::uuid`, pkg); err == nil {
		t.Fatal("package deleted outside a production delete")
	}
	// The setting names another production: still rejected.
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT set_config('karaoke.deleting_production', $1, true)`, "11111111-2222-4333-8444-555555555555"); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM assets WHERE id = $1::uuid`, asset); err == nil {
		t.Fatal("package asset deleted under another production's setting")
	}
}

type failingPurgeStore struct {
	ObjectStore
	ObjectLister
	err error
}

func (f failingPurgeStore) Delete(context.Context, string) error { return f.err }

func TestPurgeFailureIsRetried(t *testing.T) {
	e := newEnv(t)
	purgeCleanup(t, e)
	ctx := context.Background()
	admin, editor := e.user(t, "admin"), e.user(t, "editor")
	p := e.production(t, editor)
	key := "productions/" + p.ID + "/working/x.bin"
	e.put(t, key)

	failing := NewService(e.repo, failingPurgeStore{ObjectStore: e.store, ObjectLister: e.store, err: errors.New("s3 down")}, Options{})
	if _, err := failing.Delete(ctx, admin, p.ID); err != nil {
		t.Fatalf("delete must succeed even when storage fails: %v", err)
	}
	var attempts int
	var lastErr string
	if err := e.pool.QueryRow(ctx, `SELECT attempts, last_error FROM production_purges WHERE production_id = $1::uuid`, p.ID).Scan(&attempts, &lastErr); err != nil {
		t.Fatal(err)
	}
	if attempts != 1 || lastErr == "" {
		t.Fatalf("attempts %d, error %q", attempts, lastErr)
	}
	if keys := e.listed(t, "productions/"+p.ID+"/"); len(keys) != 1 {
		t.Fatalf("object should still exist: %v", keys)
	}
	res, err := e.svc.SweepPurges(ctx, JanitorOptions{})
	if err != nil || res.Failed != 0 {
		t.Fatalf("sweep: %+v %v", res, err)
	}
	if keys := e.listed(t, "productions/"+p.ID+"/"); len(keys) != 0 {
		t.Fatalf("sweep left objects: %v", keys)
	}
}
