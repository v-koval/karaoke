package storage

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
	"time"
)

func TestReadRangeAndOpenAgainstMinIO(t *testing.T) {
	cfg := testConfig(t)
	ctx := context.Background()
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.EnsureBucket(ctx); err != nil {
		t.Fatal(err)
	}
	key := "range-test/" + randHex(8)
	t.Cleanup(func() { _ = s.Delete(context.Background(), key) })
	body := []byte("0123456789abcdefghij")
	req, err := s.PresignPut(ctx, Internal, key, "application/octet-stream", int64(len(body)), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if code := put(t, req, body); code != 200 {
		t.Fatalf("put %d", code)
	}
	info, err := s.Head(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.ReadRange(ctx, key, info.ETag, 10, 4)
	if err != nil || string(got) != "abcd" {
		t.Fatalf("range %q %v", got, err)
	}
	if got, err := s.ReadRange(ctx, key, "", 18, 10); err != nil || string(got) != "ij" {
		t.Fatalf("tail range %q %v", got, err)
	}
	if _, err := s.ReadRange(ctx, key, "", -1, 4); err == nil {
		t.Fatal("negative offset accepted")
	}
	rc, err := s.Open(ctx, key, info.ETag)
	if err != nil {
		t.Fatal(err)
	}
	all, _ := io.ReadAll(rc)
	rc.Close()
	if !bytes.Equal(all, body) {
		t.Fatalf("open %q", all)
	}
	// overwrite: the old ETag no longer matches
	req, _ = s.PresignPut(ctx, Internal, key, "application/octet-stream", 3, time.Minute)
	if code := put(t, req, []byte("new")); code != 200 {
		t.Fatalf("overwrite %d", code)
	}
	if _, err := s.ReadRange(ctx, key, info.ETag, 0, 2); !errors.Is(err, ErrPreconditionFailed) {
		t.Fatalf("stale range: %v", err)
	}
	if _, err := s.Open(ctx, key, info.ETag); !errors.Is(err, ErrPreconditionFailed) {
		t.Fatalf("stale open: %v", err)
	}
	if _, err := s.Open(ctx, key+"-missing", ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing open: %v", err)
	}
}
