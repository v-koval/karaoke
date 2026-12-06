package library

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"karaoke/internal/auth"
	"karaoke/internal/catalog"
)

func TestLibraryFingerprintBindsActorAndKind(t *testing.T) {
	actorID := "11111111-2222-4333-8444-555555555555"
	favorites := libraryFingerprint(actorID, "favorites")
	history := libraryFingerprint(actorID, "history")
	other := libraryFingerprint("aaaaaaaa-2222-4333-8444-555555555555", "favorites")
	hash := sha256.Sum256([]byte(actorID + "\x00favorites"))
	if favorites != hex.EncodeToString(hash[:]) || favorites == history || favorites == other {
		t.Fatalf("fingerprint favorites=%q history=%q other=%q", favorites, history, other)
	}
}

func TestLibraryCursorKindsAllowEmptyTraversalAndRequireTimestamp(t *testing.T) {
	for _, kind := range []string{"favorites", "history"} {
		t.Run(kind, func(t *testing.T) {
			want := catalog.KeysetCursor{
				Kind: kind, Values: []string{"2026-12-04T10:11:12.123456789Z"},
				ProductionID: "11111111-2222-4333-8444-555555555555", Fingerprint: "fingerprint",
			}
			raw, err := catalog.EncodeKeyset(want)
			if err != nil {
				t.Fatal(err)
			}
			got, err := catalog.DecodeKeyset(raw, kind, "fingerprint", 1)
			if err != nil || got.ProductionID != want.ProductionID || got.TraversalID != "" {
				t.Fatalf("cursor=%+v err=%v", got, err)
			}
			want.Values[0] = "not-a-timestamp"
			raw, err = catalog.EncodeKeyset(want)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := catalog.DecodeKeyset(raw, kind, "fingerprint", 1); !errors.Is(err, catalog.ErrInvalidCursor) {
				t.Fatalf("invalid timestamp err=%v", err)
			}
			want.Values[0] = "0000-12-04T10:11:12Z"
			raw, err = catalog.EncodeKeyset(want)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := catalog.DecodeKeyset(raw, kind, "fingerprint", 1); !errors.Is(err, catalog.ErrInvalidCursor) {
				t.Fatalf("year-zero timestamp err=%v", err)
			}
		})
	}
}

func TestCatalogNewestCursorRejectsYearZero(t *testing.T) {
	raw, err := catalog.EncodeKeyset(catalog.KeysetCursor{
		Kind: "newest", Values: []string{"0000-12-04T10:11:12Z"},
		ProductionID: "11111111-2222-4333-8444-555555555555", Fingerprint: "fingerprint",
		TraversalID: "aaaaaaaa-2222-4333-8444-555555555555",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := catalog.DecodeKeyset(raw, "newest", "fingerprint", 1); !errors.Is(err, catalog.ErrInvalidCursor) {
		t.Fatalf("year-zero newest err=%v", err)
	}
}

type libraryStoreSpy struct {
	Store
	calls int
}

func (s *libraryStoreSpy) ListFavorites(context.Context, string, *catalog.KeysetCursor, int) (FavoriteList, error) {
	s.calls++
	return FavoriteList{}, nil
}

func (s *libraryStoreSpy) ListHistory(context.Context, string, *catalog.KeysetCursor, int) (HistoryList, error) {
	s.calls++
	return HistoryList{}, nil
}

func TestServiceRejectsYearZeroCursorBeforeRepository(t *testing.T) {
	actor := auth.User{ID: "11111111-2222-4333-8444-555555555555", Role: auth.RoleParticipant}
	for _, kind := range []string{"favorites", "history"} {
		t.Run(kind, func(t *testing.T) {
			repo := &libraryStoreSpy{}
			svc := NewService(repo, Options{})
			raw, err := catalog.EncodeKeyset(catalog.KeysetCursor{
				Kind: kind, Values: []string{"0000-12-04T10:11:12Z"},
				ProductionID: "aaaaaaaa-2222-4333-8444-555555555555", Fingerprint: libraryFingerprint(actor.ID, kind),
			})
			if err != nil {
				t.Fatal(err)
			}
			if kind == "favorites" {
				_, err = svc.ListFavorites(context.Background(), actor, raw, 24)
			} else {
				_, err = svc.ListHistory(context.Background(), actor, raw, 24)
			}
			if !errors.Is(err, catalog.ErrInvalidCursor) || repo.calls != 0 {
				t.Fatalf("err=%v repository calls=%d", err, repo.calls)
			}
		})
	}
}

func TestNoStoreMatchesOnlyLibraryRoutes(t *testing.T) {
	handler := NoStore(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	for _, tc := range []struct {
		path string
		want bool
	}{
		{path: "/v1/favorites", want: true},
		{path: "/v1/favorites/11111111-2222-4333-8444-555555555555", want: true},
		{path: "/v1/history", want: true},
		{path: "/v1/history/11111111-2222-4333-8444-555555555555", want: true},
		{path: "/v1/favoritesx", want: false},
		{path: "/v1/favorites/id/extra", want: false},
		{path: "/v1/historyx", want: false},
		{path: "/v1/history/id/extra", want: false},
		{path: "/v1/catalog", want: false},
	} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.path, nil))
		got := rec.Header().Get("Cache-Control") == "no-store"
		if got != tc.want {
			t.Errorf("path=%s no-store=%v want=%v", tc.path, got, tc.want)
		}
	}
}

func TestNormalizeLibraryLimit(t *testing.T) {
	for _, tc := range []struct {
		input int
		want  int
		valid bool
	}{
		{input: 0, want: 24, valid: true},
		{input: 1, want: 1, valid: true},
		{input: 100, want: 100, valid: true},
		{input: -1, valid: false},
		{input: 101, valid: false},
	} {
		got, err := normalizeLibraryLimit(tc.input)
		if tc.valid && (err != nil || got != tc.want) {
			t.Errorf("limit=%d got=%d err=%v", tc.input, got, err)
		}
		if !tc.valid && !errors.Is(err, ErrInvalidLimit) {
			t.Errorf("limit=%d err=%v", tc.input, err)
		}
	}
}

func TestServiceOpenClockIsMonotonicUTCAtDatabasePrecision(t *testing.T) {
	now := time.Date(2026, 12, 4, 10, 11, 12, 123456789, time.FixedZone("offset", 3*60*60))
	svc := NewService(nil, Options{Now: func() time.Time { return now }})
	first := svc.nextOpenTimestamp()
	second := svc.nextOpenTimestamp()
	if first.Location() != time.UTC || first.Nanosecond() != 123456000 {
		t.Fatalf("first timestamp=%s", first)
	}
	if !second.Equal(first.Add(time.Microsecond)) {
		t.Fatalf("second=%s first=%s", second, first)
	}
	now = now.Add(time.Second)
	third := svc.nextOpenTimestamp()
	if !third.After(second) {
		t.Fatalf("third=%s second=%s", third, second)
	}
}
