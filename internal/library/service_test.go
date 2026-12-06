package library

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"testing"
	"time"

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
		})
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
