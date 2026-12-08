package catalog

import (
	"context"
	"errors"
	"testing"
)

func traversalCount(t *testing.T, f *catalogFixture, userID string) int {
	t.Helper()
	var n int
	if err := f.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM catalog_traversals WHERE user_id=$1::uuid`, userID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestCatalogTraversalsCappedPerUser(t *testing.T) {
	t.Parallel()
	f := newCatalogFixture(t)
	repo := NewRepository(f.pool)
	ctx := context.Background()
	f.production("first", "First", "en", strptr("synth"))
	f.production("second", "Second", "en", strptr("synth"))
	var other string
	if err := f.pool.QueryRow(ctx, `INSERT INTO users(email,password_hash,role)
		VALUES($1,'fixture','participant') RETURNING id::text`, "catalog-cap-"+randHex(6)+"@example.com").Scan(&other); err != nil {
		t.Fatal(err)
	}
	otherPage, err := repo.List(ctx, other, ListFilter{Sort: "newest", Limit: 1})
	if err != nil || otherPage.NextCursor == nil {
		t.Fatalf("other user page=%+v err=%v", otherPage, err)
	}

	cursors := []string{}
	for i := 0; i < traversalsPerUser+3; i++ {
		page, err := repo.List(ctx, f.userID, ListFilter{Sort: "newest", Limit: 1})
		if err != nil || page.NextCursor == nil {
			t.Fatalf("page %d=%+v err=%v", i, page, err)
		}
		cursors = append(cursors, *page.NextCursor)
		if got := traversalCount(t, f, f.userID); got > traversalsPerUser {
			t.Fatalf("after %d first pages user has %d traversals, cap %d", i+1, got, traversalsPerUser)
		}
	}
	if got := traversalCount(t, f, f.userID); got != traversalsPerUser {
		t.Fatalf("user traversals=%d want %d", got, traversalsPerUser)
	}
	evicted := len(cursors) - traversalsPerUser
	for i, cursor := range cursors {
		_, err := repo.List(ctx, f.userID, ListFilter{Sort: "newest", Limit: 1, Cursor: cursor})
		if i < evicted {
			if !errors.Is(err, ErrInvalidCursor) {
				t.Fatalf("evicted traversal %d err=%v, want invalid cursor", i, err)
			}
			continue
		}
		if err != nil {
			t.Fatalf("recent traversal %d is no longer usable: %v", i, err)
		}
	}
	// The cap is per user: another participant's in-use cursor survives.
	if _, err := repo.List(ctx, other, ListFilter{Sort: "newest", Limit: 1, Cursor: *otherPage.NextCursor}); err != nil {
		t.Fatalf("other user's traversal was evicted: %v", err)
	}
}

func TestCatalogSinglePageResultIsNotPersisted(t *testing.T) {
	t.Parallel()
	f := newCatalogFixture(t)
	repo := NewRepository(f.pool)
	ctx := context.Background()
	f.production("first", "First", "en", strptr("synth"))
	f.production("second", "Second", "en", strptr("synth"))
	paged, err := repo.List(ctx, f.userID, ListFilter{Sort: "newest", Limit: 1})
	if err != nil || paged.NextCursor == nil {
		t.Fatalf("paged=%+v err=%v", paged, err)
	}
	for i := 0; i < traversalsPerUser+2; i++ {
		page, err := repo.List(ctx, f.userID, ListFilter{Sort: "newest", Limit: 24})
		if err != nil || len(page.Items) != 2 || page.NextCursor != nil {
			t.Fatalf("single page=%+v err=%v", page, err)
		}
	}
	if got := traversalCount(t, f, f.userID); got != 1 {
		t.Fatalf("single-page results persisted traversals: count=%d want 1", got)
	}
	if _, err := repo.List(ctx, f.userID, ListFilter{Sort: "newest", Limit: 1, Cursor: *paged.NextCursor}); err != nil {
		t.Fatalf("single-page results evicted an in-use traversal: %v", err)
	}
	empty, err := repo.List(ctx, f.userID, ListFilter{Query: "no such song"})
	if err != nil || len(empty.Items) != 0 || empty.NextCursor != nil {
		t.Fatalf("empty=%+v err=%v", empty, err)
	}
}
