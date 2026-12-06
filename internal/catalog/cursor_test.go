package catalog

import (
	"encoding/base64"
	"errors"
	"reflect"
	"testing"
	"time"
)

const (
	testCursorProductionID = "11111111-2222-4333-8444-555555555555"
	testCursorTimestamp    = "2026-12-04T10:11:12.123456789Z"
	testCursorTraversalID  = "aaaaaaaa-2222-4333-8444-555555555555"
)

func TestCursorStrictRoundTripPreservesRFC3339Nano(t *testing.T) {
	want := KeysetCursor{
		Kind: "newest", Values: []string{testCursorTimestamp},
		ProductionID: testCursorProductionID, Fingerprint: "fingerprint", TraversalID: testCursorTraversalID,
	}
	raw, err := EncodeKeyset(want)
	if err != nil {
		t.Fatal(err)
	}
	got, err := DecodeKeyset(raw, "newest", "fingerprint", 1)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("cursor=%+v want=%+v", got, want)
	}
	parsed, err := time.Parse(time.RFC3339Nano, got.Values[0])
	if err != nil || parsed.Nanosecond() != 123456789 {
		t.Fatalf("timestamp=%q nanoseconds=%d err=%v", got.Values[0], parsed.Nanosecond(), err)
	}
}

func TestCursorRejectsUnknownFieldsAndTrailingData(t *testing.T) {
	cases := []string{
		`{"sort":"newest","values":["2026-12-04T10:11:12.123456789Z"],"production_id":"11111111-2222-4333-8444-555555555555","fingerprint":"fingerprint","traversal_id":"aaaaaaaa-2222-4333-8444-555555555555","unknown":true}`,
		`{"sort":"newest","values":["2026-12-04T10:11:12.123456789Z"],"production_id":"11111111-2222-4333-8444-555555555555","fingerprint":"fingerprint","traversal_id":"aaaaaaaa-2222-4333-8444-555555555555"} {}`,
	}
	for _, payload := range cases {
		raw := base64.RawURLEncoding.EncodeToString([]byte(payload))
		if _, err := DecodeKeyset(raw, "newest", "fingerprint", 1); !errors.Is(err, ErrInvalidCursor) {
			t.Fatalf("payload=%q err=%v", payload, err)
		}
	}
}

func TestCursorRejectsInvalidBase64SortAndFingerprint(t *testing.T) {
	valid, err := EncodeKeyset(KeysetCursor{
		Kind: "newest", Values: []string{testCursorTimestamp},
		ProductionID: testCursorProductionID, Fingerprint: "fingerprint", TraversalID: testCursorTraversalID,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{"not base64!", "eyJ9="} {
		if _, err := DecodeKeyset(raw, "newest", "fingerprint", 1); !errors.Is(err, ErrInvalidCursor) {
			t.Fatalf("base64=%q err=%v", raw, err)
		}
	}
	if _, err := DecodeKeyset(valid, "title", "fingerprint", 1); !errors.Is(err, ErrInvalidCursor) {
		t.Fatalf("wrong sort err=%v", err)
	}
	if _, err := DecodeKeyset(valid, "newest", "different", 1); !errors.Is(err, ErrInvalidCursor) {
		t.Fatalf("wrong fingerprint err=%v", err)
	}
}

func TestCursorRejectsWrongValueCountUUIDAndTimestamp(t *testing.T) {
	valid, err := EncodeKeyset(KeysetCursor{
		Kind: "newest", Values: []string{testCursorTimestamp},
		ProductionID: testCursorProductionID, Fingerprint: "fingerprint", TraversalID: testCursorTraversalID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DecodeKeyset(valid, "newest", "fingerprint", 2); !errors.Is(err, ErrInvalidCursor) {
		t.Fatalf("wrong value count err=%v", err)
	}
	cases := []KeysetCursor{
		{Kind: "newest", Values: []string{testCursorTimestamp}, ProductionID: "not-a-uuid", Fingerprint: "fingerprint", TraversalID: testCursorTraversalID},
		{Kind: "newest", Values: []string{"2026-12-04 10:11:12"}, ProductionID: testCursorProductionID, Fingerprint: "fingerprint", TraversalID: testCursorTraversalID},
		{Kind: "newest", Values: nil, ProductionID: testCursorProductionID, Fingerprint: "fingerprint", TraversalID: testCursorTraversalID},
	}
	for _, cursor := range cases {
		raw, err := EncodeKeyset(cursor)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := DecodeKeyset(raw, "newest", "fingerprint", len(cursor.Values)); !errors.Is(err, ErrInvalidCursor) {
			t.Fatalf("cursor=%+v err=%v", cursor, err)
		}
	}
}

func TestCursorRequiresValidTraversalID(t *testing.T) {
	for _, traversalID := range []string{"", "not-a-uuid"} {
		raw, err := EncodeKeyset(KeysetCursor{
			Kind: "title", Values: []string{"title"}, ProductionID: testCursorProductionID,
			Fingerprint: "fingerprint", TraversalID: traversalID,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := DecodeKeyset(raw, "title", "fingerprint", 1); !errors.Is(err, ErrInvalidCursor) {
			t.Fatalf("traversal ID=%q err=%v", traversalID, err)
		}
	}
}

func TestCursorRejectsNULSortValues(t *testing.T) {
	for _, cursor := range []KeysetCursor{
		{Kind: "title", Values: []string{"bad\x00title"}, ProductionID: testCursorProductionID, Fingerprint: "fingerprint", TraversalID: testCursorTraversalID},
		{Kind: "artist", Values: []string{"artist", "bad\x00title"}, ProductionID: testCursorProductionID, Fingerprint: "fingerprint", TraversalID: testCursorTraversalID},
	} {
		raw, err := EncodeKeyset(cursor)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := DecodeKeyset(raw, cursor.Kind, "fingerprint", len(cursor.Values)); !errors.Is(err, ErrInvalidCursor) {
			t.Fatalf("cursor=%+v err=%v", cursor, err)
		}
	}
}

func TestCursorAllowsEmptyArtist(t *testing.T) {
	want := KeysetCursor{
		Kind: "artist", Values: []string{"", ""}, ProductionID: testCursorProductionID,
		Fingerprint: "fingerprint", TraversalID: testCursorTraversalID,
	}
	raw, err := EncodeKeyset(want)
	if err != nil {
		t.Fatal(err)
	}
	got, err := DecodeKeyset(raw, "artist", "fingerprint", 2)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("cursor=%+v err=%v", got, err)
	}
}
