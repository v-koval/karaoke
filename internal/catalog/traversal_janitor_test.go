package catalog

import (
	"context"
	"errors"
	"io"
	"log"
	"testing"
	"time"
)

func TestCatalogTraversalJanitorDrainsAllBatches(t *testing.T) {
	t.Parallel()
	f := newCatalogFixture(t)
	repo := NewRepository(f.pool)
	ctx := context.Background()
	f.production("first", "First", "en", strptr("synth"))
	f.production("second", "Second", "en", strptr("synth"))
	// Start the live traversal first: starting one prunes this user's older
	// rows, which would otherwise remove the expired fixture rows below.
	live, err := repo.List(ctx, f.userID, ListFilter{Sort: "newest", Limit: 1})
	if err != nil || live.NextCursor == nil {
		t.Fatalf("live=%+v err=%v", live, err)
	}
	expired := traversalCleanupLimit*2 + traversalCleanupLimit/2
	if _, err := f.pool.Exec(ctx, `INSERT INTO catalog_traversals(user_id,filter_fingerprint,items,expires_at)
		SELECT $1::uuid, repeat('a',64), '[]'::jsonb, now() - interval '1 minute' FROM generate_series(1,$2::int)`,
		f.userID, expired); err != nil {
		t.Fatal(err)
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		// A tick far in the future proves the first pass drains every batch.
		runTraversalJanitor(runCtx, repo, log.New(io.Discard, "", 0), time.Hour)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		var remaining int
		if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM catalog_traversals WHERE expires_at <= now()`).Scan(&remaining); err != nil {
			t.Fatal(err)
		}
		if remaining == 0 {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatalf("janitor left %d expired traversals after its first pass", remaining)
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("janitor did not stop after context cancellation")
	}
	if _, err := repo.List(ctx, f.userID, ListFilter{Sort: "newest", Limit: 1, Cursor: *live.NextCursor}); err != nil {
		t.Fatalf("janitor removed a live traversal: %v", err)
	}
}

func TestCatalogSweepAllTraversalsStopsOnCancel(t *testing.T) {
	t.Parallel()
	f := newCatalogFixture(t)
	repo := NewRepository(f.pool)
	ctx := context.Background()
	if _, err := f.pool.Exec(ctx, `INSERT INTO catalog_traversals(user_id,filter_fingerprint,items,expires_at)
		SELECT $1::uuid, repeat('a',64), '[]'::jsonb, now() - interval '1 minute' FROM generate_series(1,$2::int)`,
		f.userID, traversalCleanupLimit*3); err != nil {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := sweepAllTraversals(cancelled, repo, time.Now()); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled sweep err=%v, want context.Canceled", err)
	}
	deleted, err := sweepAllTraversals(ctx, repo, time.Now())
	if err != nil || deleted != int64(traversalCleanupLimit*3) {
		t.Fatalf("sweep deleted=%d err=%v want %d", deleted, err, traversalCleanupLimit*3)
	}
}
