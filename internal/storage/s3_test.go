package storage

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

func TestValidateKey(t *testing.T) {
	for _, k := range []string{"sources/a/b", "sources/0b9a/x.bin", "a"} {
		if err := ValidateKey(k); err != nil {
			t.Errorf("%q: %v", k, err)
		}
	}
	for _, k := range []string{"", "/abs/key", `sources\a\b`, "sources/../x", "..", "sources/./x", "sources//x", "sources/a/", "a\x00b", "c:/x"} {
		if err := ValidateKey(k); !errors.Is(err, ErrInvalidKey) {
			t.Errorf("%q: want ErrInvalidKey, got %v", k, err)
		}
	}
}

func TestSourceKeyPattern(t *testing.T) {
	const prod = "11111111-2222-4333-8444-555555555555"
	const obj = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	const sha = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	if got := SourcePrefix(prod); got != "sources/"+prod+"/" {
		t.Fatalf("prefix %q", got)
	}
	if got := SourceUploadPrefix(prod); got != "sources/"+prod+"/uploads/" {
		t.Fatalf("upload prefix %q", got)
	}
	if got := SourceUploadKey(prod, obj); got != "sources/"+prod+"/uploads/"+obj {
		t.Fatalf("upload key %q", got)
	}
	if got := SourceFinalKey(prod, sha); got != "sources/"+prod+"/"+sha {
		t.Fatalf("final key %q", got)
	}
	for _, k := range []string{SourceUploadKey(prod, obj), SourceFinalKey(prod, sha)} {
		if err := ValidateKey(k); err != nil {
			t.Fatal(err)
		}
	}
}

func TestNewRejectsIncompleteConfig(t *testing.T) {
	if _, err := New(Config{Endpoint: "http://localhost:1", Region: "us-east-1", Bucket: "b", AccessKey: "k"}); err == nil {
		t.Fatal("missing secret must fail")
	}
	_, err := New(Config{Endpoint: "::bad", Region: "us-east-1", Bucket: "b", AccessKey: "k", SecretKey: "super-secret-value"})
	if err == nil {
		t.Fatal("invalid endpoint must fail")
	}
	if strings.Contains(err.Error(), "super-secret-value") {
		t.Fatal("error leaks secret")
	}
}

// Integration tests run against a real S3-compatible server (MinIO). They are
// skipped unless KARAOKE_TEST_S3_ENDPOINT is set. Optional:
// KARAOKE_TEST_S3_PUBLIC_ENDPOINT (defaults to the internal endpoint),
// KARAOKE_TEST_S3_BUCKET (default karaoke-test), KARAOKE_TEST_S3_ACCESS_KEY,
// KARAOKE_TEST_S3_SECRET_KEY (defaults match deploy/docker-compose.yml).
func testConfig(t *testing.T) Config {
	t.Helper()
	ep := os.Getenv("KARAOKE_TEST_S3_ENDPOINT")
	if ep == "" {
		t.Skip("KARAOKE_TEST_S3_ENDPOINT not set; skipping S3 integration test")
	}
	env := func(k, def string) string {
		if v := os.Getenv(k); v != "" {
			return v
		}
		return def
	}
	return Config{
		Endpoint:       ep,
		PublicEndpoint: env("KARAOKE_TEST_S3_PUBLIC_ENDPOINT", ep),
		Region:         "us-east-1",
		Bucket:         env("KARAOKE_TEST_S3_BUCKET", "karaoke-test"),
		AccessKey:      env("KARAOKE_TEST_S3_ACCESS_KEY", "karaoke"),
		SecretKey:      env("KARAOKE_TEST_S3_SECRET_KEY", "karaoke-local-only"),
	}
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func put(t *testing.T, req PresignedRequest, body []byte) int {
	t.Helper()
	r, err := http.NewRequest(req.Method, req.URL, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range req.Headers {
		r.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	return resp.StatusCode
}

func TestS3Integration(t *testing.T) {
	cfg := testConfig(t)
	ctx := context.Background()
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.EnsureBucket(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.EnsureBucket(ctx); err != nil {
		t.Fatalf("EnsureBucket must be idempotent: %v", err)
	}

	key := "test/storage/" + randHex(8)
	t.Cleanup(func() { _ = s.Delete(context.Background(), key) })
	body := bytes.Repeat([]byte("karaoke!"), 300_000) // 2.4 MB, larger than one copy buffer
	sum := sha256.Sum256(body)

	if _, err := s.Head(ctx, key); !errors.Is(err, ErrNotFound) {
		t.Fatalf("head missing: %v", err)
	}

	req, err := s.PresignPut(ctx, Public, key, "audio/mpeg", int64(len(body)), 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	pu, _ := url.Parse(req.URL)
	wantHost, _ := url.Parse(cfg.PublicEndpoint)
	if req.Method != http.MethodPut || pu.Host != wantHost.Host {
		t.Fatalf("public presign: %s %s", req.Method, req.URL)
	}
	if req.Headers["Content-Type"] != "audio/mpeg" || req.Headers["Content-Length"] != strconv.Itoa(len(body)) {
		t.Fatalf("signed headers %v", req.Headers)
	}
	if _, ok := req.Headers["Host"]; ok {
		t.Fatal("host must not be returned as a client header")
	}
	if d := time.Until(req.ExpiresAt); d < 4*time.Minute || d > 5*time.Minute+5*time.Second {
		t.Fatalf("expiry %v", req.ExpiresAt)
	}
	if exp := pu.Query().Get("X-Amz-Expires"); exp != "300" {
		t.Fatalf("X-Amz-Expires %q", exp)
	}

	// A body of a different size than declared must be rejected by the signature.
	if code := put(t, req, append(body, 'x')); code < 400 {
		t.Fatalf("oversized upload accepted: %d", code)
	}
	if _, err := s.Head(ctx, key); !errors.Is(err, ErrNotFound) {
		t.Fatalf("rejected upload left object: %v", err)
	}
	// A different content type must be rejected too.
	bad := req
	bad.Headers = map[string]string{"Content-Type": "video/mp4", "Content-Length": req.Headers["Content-Length"]}
	if code := put(t, bad, body); code < 400 {
		t.Fatalf("wrong content type accepted: %d", code)
	}

	if code := put(t, req, body); code != http.StatusOK {
		t.Fatalf("upload status %d", code)
	}
	info, err := s.Head(ctx, key)
	if err != nil || info.Size != int64(len(body)) || info.ContentType != "audio/mpeg" || info.ETag == "" {
		t.Fatalf("head %+v %v", info, err)
	}
	d, err := s.StreamSHA256(ctx, key, info.ETag)
	if err != nil || d.SHA256 != hex.EncodeToString(sum[:]) || d.Size != int64(len(body)) {
		t.Fatalf("digest %+v %v", d, err)
	}

	// Internal presigned URLs use the internal endpoint and are fetchable.
	g, err := s.PresignGet(ctx, Internal, key, 10*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	gu, _ := url.Parse(g.URL)
	ih, _ := url.Parse(cfg.Endpoint)
	if gu.Host != ih.Host || gu.Query().Get("X-Amz-Expires") != "600" {
		t.Fatalf("internal get %s", g.URL)
	}
	resp, err := http.Get(g.URL)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !bytes.Equal(got, body) {
		t.Fatalf("get status %d len %d", resp.StatusCode, len(got))
	}
	pg, err := s.PresignGet(ctx, Public, key, 10*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if pgu, _ := url.Parse(pg.URL); pgu.Host != wantHost.Host {
		t.Fatalf("public get %s", pg.URL)
	}

	if err := s.Delete(ctx, key); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Head(ctx, key); !errors.Is(err, ErrNotFound) {
		t.Fatalf("after delete: %v", err)
	}
	if _, err := s.StreamSHA256(ctx, key, ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("hash after delete: %v", err)
	}
	if err := s.Delete(ctx, key); err != nil {
		t.Fatalf("delete must be idempotent: %v", err)
	}
	if _, err := s.Head(ctx, "../escape"); !errors.Is(err, ErrInvalidKey) {
		t.Fatalf("invalid key: %v", err)
	}
}

func TestS3EnsureBucketCreatesMissingBucket(t *testing.T) {
	cfg := testConfig(t)
	cfg.Bucket = "karaoke-test-ensure-" + randHex(4)
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	t.Cleanup(func() {
		_, _ = s.client.DeleteBucket(context.Background(), &s3.DeleteBucketInput{Bucket: aws.String(cfg.Bucket)})
	})
	if err := s.EnsureBucket(ctx); err != nil {
		t.Fatal(err)
	}
	req, err := s.PresignPut(ctx, Internal, "probe", "application/octet-stream", 1, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if code := put(t, req, []byte{1}); code != 200 {
		t.Fatalf("upload into created bucket: %d", code)
	}
	if err := s.Delete(ctx, "probe"); err != nil {
		t.Fatal(err)
	}
}

func TestS3UnavailableReturnsError(t *testing.T) {
	s, err := New(Config{Endpoint: "http://127.0.0.1:1", Region: "us-east-1", Bucket: "b", AccessKey: "k", SecretKey: "super-secret-value"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err = s.EnsureBucket(ctx)
	if err == nil {
		t.Fatal("unreachable storage must fail")
	}
	if strings.Contains(err.Error(), "super-secret-value") {
		t.Fatal("error leaks secret")
	}
}

// Conditional reads and copies detect an object replaced after verification.
func TestS3ConditionalGetAndCopy(t *testing.T) {
	cfg := testConfig(t)
	ctx := context.Background()
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.EnsureBucket(ctx); err != nil {
		t.Fatal(err)
	}
	base := "test/storage/" + randHex(6)
	src := base + "/up load+src (1)"
	dst := base + "/final dst+1"
	t.Cleanup(func() {
		_ = s.Delete(context.Background(), src)
		_ = s.Delete(context.Background(), dst)
	})
	upload := func(body []byte) {
		t.Helper()
		req, err := s.PresignPut(ctx, Internal, src, "audio/wav", int64(len(body)), time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		if code := put(t, req, body); code != 200 {
			t.Fatalf("put %d", code)
		}
	}
	first := []byte("first-version-bytes")
	upload(first)
	info, err := s.Head(ctx, src)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Copy(ctx, src, dst, info.ETag); err != nil {
		t.Fatalf("copy with matching etag: %v", err)
	}
	sum := sha256.Sum256(first)
	if d, err := s.StreamSHA256(ctx, dst, ""); err != nil || d.SHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("copied digest %+v %v", d, err)
	}
	if di, err := s.Head(ctx, dst); err != nil || di.ContentType != "audio/wav" || di.Size != int64(len(first)) {
		t.Fatalf("copied head %+v %v", di, err)
	}

	// Replace the source with same-size different bytes: the old ETag no longer matches.
	upload([]byte("other-version-bytes"))
	if _, err := s.StreamSHA256(ctx, src, info.ETag); !errors.Is(err, ErrPreconditionFailed) {
		t.Fatalf("stale get: %v", err)
	}
	if err := s.Copy(ctx, src, dst, info.ETag); !errors.Is(err, ErrPreconditionFailed) {
		t.Fatalf("stale copy: %v", err)
	}
	if d, _ := s.StreamSHA256(ctx, dst, ""); d.SHA256 != hex.EncodeToString(sum[:]) {
		t.Fatal("failed copy must not alter destination")
	}
	if err := s.Copy(ctx, base+"/missing", dst, ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing source: %v", err)
	}
	if err := s.Copy(ctx, "../x", dst, ""); !errors.Is(err, ErrInvalidKey) {
		t.Fatalf("invalid key: %v", err)
	}
}

// ReadSmall reads whole small objects (worker JSON drafts) with a hard cap.
func TestS3ReadSmall(t *testing.T) {
	cfg := testConfig(t)
	ctx := context.Background()
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.EnsureBucket(ctx); err != nil {
		t.Fatal(err)
	}
	key := "test/storage/" + randHex(6) + "/score.json"
	t.Cleanup(func() { _ = s.Delete(context.Background(), key) })
	body := []byte(`{"schema_version":1,"name":"Привет"}`)
	req, err := s.PresignPut(ctx, Internal, key, "application/json", int64(len(body)), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if code := put(t, req, body); code != 200 {
		t.Fatalf("put %d", code)
	}
	got, err := s.ReadSmall(ctx, key, int64(len(body)))
	if err != nil || !bytes.Equal(got, body) {
		t.Fatalf("read %q %v", got, err)
	}
	if _, err := s.ReadSmall(ctx, key, int64(len(body))-1); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("over cap: want ErrTooLarge, got %v", err)
	}
	if _, err := s.ReadSmall(ctx, key+".missing", 1024); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing: want ErrNotFound, got %v", err)
	}
	if _, err := s.ReadSmall(ctx, "../x", 1024); !errors.Is(err, ErrInvalidKey) {
		t.Fatalf("invalid key: %v", err)
	}
	if _, err := s.ReadSmall(ctx, key, 0); err == nil {
		t.Fatal("non-positive cap must fail")
	}
}

func TestReadSmallUnavailableIsTransient(t *testing.T) {
	s, err := New(Config{Endpoint: "http://127.0.0.1:1", Region: "us-east-1", Bucket: "b", AccessKey: "k", SecretKey: "super-secret-value"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err = s.ReadSmall(ctx, "a/b.json", 10)
	if err == nil || errors.Is(err, ErrNotFound) || errors.Is(err, ErrTooLarge) || strings.Contains(err.Error(), "super-secret-value") {
		t.Fatalf("unreachable storage: %v", err)
	}
}

func TestS3Put(t *testing.T) {
	cfg := testConfig(t)
	ctx := context.Background()
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.EnsureBucket(ctx); err != nil {
		t.Fatal(err)
	}
	key := "test/storage/" + randHex(6) + "/cover.png"
	t.Cleanup(func() { _ = s.Delete(context.Background(), key) })
	body := []byte("\x89PNG\r\n\x1a\nnot really a picture")
	if err := s.Put(ctx, key, "image/png", body); err != nil {
		t.Fatal(err)
	}
	info, err := s.Head(ctx, key)
	if err != nil || info.Size != int64(len(body)) || info.ContentType != "image/png" {
		t.Fatalf("head %+v %v", info, err)
	}
	got, err := s.ReadSmall(ctx, key, 1024)
	if err != nil || !bytes.Equal(got, body) {
		t.Fatalf("read %q %v", got, err)
	}
	if err := s.Put(ctx, "../x", "image/png", body); !errors.Is(err, ErrInvalidKey) {
		t.Fatalf("invalid key: %v", err)
	}
}
