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
)

func TestCursorStrictRoundTripPreservesRFC3339Nano(t *testing.T) {
	want := KeysetCursor{
		Kind: "newest", Values: []string{testCursorTimestamp},
		ProductionID: testCursorProductionID, Fingerprint: "fingerprint",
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
		`{"sort":"newest","values":["2026-12-04T10:11:12.123456789Z"],"production_id":"11111111-2222-4333-8444-555555555555","fingerprint":"fingerprint","unknown":true}`,
		`{"sort":"newest","values":["2026-12-04T10:11:12.123456789Z"],"production_id":"11111111-2222-4333-8444-555555555555","fingerprint":"fingerprint"} {}`,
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
		ProductionID: testCursorProductionID, Fingerprint: "fingerprint",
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
		ProductionID: testCursorProductionID, Fingerprint: "fingerprint",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DecodeKeyset(valid, "newest", "fingerprint", 2); !errors.Is(err, ErrInvalidCursor) {
		t.Fatalf("wrong value count err=%v", err)
	}
	cases := []KeysetCursor{
		{Kind: "newest", Values: []string{testCursorTimestamp}, ProductionID: "not-a-uuid", Fingerprint: "fingerprint"},
		{Kind: "newest", Values: []string{"2026-12-04 10:11:12"}, ProductionID: testCursorProductionID, Fingerprint: "fingerprint"},
		{Kind: "newest", Values: nil, ProductionID: testCursorProductionID, Fingerprint: "fingerprint"},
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
