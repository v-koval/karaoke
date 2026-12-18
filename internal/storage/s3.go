// Package storage wraps the S3-compatible object store (MinIO in development).
//
// Two presigning clients share one bucket: the internal client signs with
// S3Endpoint (API and worker traffic) and the public client signs with
// S3PublicEndpoint (browser URLs). Signed URLs are never rewritten afterwards,
// because changing the host invalidates the signature. Head, Get (hashing),
// ReadSmall and Delete always use the internal client.
package storage

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

var (
	ErrNotFound   = errors.New("storage: object not found")
	ErrInvalidKey = errors.New("storage: invalid object key")
	// ErrPreconditionFailed means the object no longer matches the expected ETag.
	ErrPreconditionFailed = errors.New("storage: object changed (precondition failed)")
	// ErrTooLarge means ReadSmall found an object larger than its cap.
	ErrTooLarge = errors.New("storage: object exceeds the read limit")
)

// Audience selects which endpoint a presigned URL is signed for.
type Audience int

const (
	// Internal URLs use S3Endpoint and are for the API and worker.
	Internal Audience = iota
	// Public URLs use S3PublicEndpoint and are handed to browsers.
	Public
)

type Config struct {
	Endpoint       string
	PublicEndpoint string // defaults to Endpoint
	Region         string
	Bucket         string
	AccessKey      string
	SecretKey      string
}

type ObjectInfo struct {
	Size        int64
	ContentType string
	// ETag identifies this version of the object's bytes; pass it as ifMatch
	// to StreamSHA256 and Copy so a concurrent overwrite is detected.
	ETag string
}

// Digest is the result of streaming an object through SHA-256.
type Digest struct {
	SHA256 string // lowercase hex
	Size   int64  // bytes actually read
}

// PresignedRequest is a signed URL plus the headers the client must send
// verbatim (they are part of the signature).
type PresignedRequest struct {
	Method    string            `json:"method"`
	URL       string            `json:"url"`
	Headers   map[string]string `json:"headers"`
	ExpiresAt time.Time         `json:"expires_at"`
}

// S3 is the object store. It is safe for concurrent use.
type S3 struct {
	bucket          string
	client          *s3.Client
	internalPresign *s3.PresignClient
	publicPresign   *s3.PresignClient
}

func validEndpoint(name, ep string) error {
	u, err := url.Parse(ep)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("storage: %s must be an absolute http(s) URL", name)
	}
	return nil
}

func newClient(cfg Config, endpoint string) *s3.Client {
	awsCfg := aws.Config{
		Region:      cfg.Region,
		Credentials: credentials.NewStaticCredentialsProvider(cfg.AccessKey, cfg.SecretKey, ""),
	}
	return s3.NewFromConfig(awsCfg, func(o *s3.Options) {
		o.BaseEndpoint = aws.String(endpoint)
		o.UsePathStyle = true
		// Only send checksums when an operation requires them: presigned PUTs
		// must be reproducible by a plain browser request.
		o.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
		o.ResponseChecksumValidation = aws.ResponseChecksumValidationWhenRequired
	})
}

// New builds the store. Errors never include credentials.
func New(cfg Config) (*S3, error) {
	if cfg.PublicEndpoint == "" {
		cfg.PublicEndpoint = cfg.Endpoint
	}
	for _, f := range []struct{ name, v string }{
		{"endpoint", cfg.Endpoint}, {"region", cfg.Region}, {"bucket", cfg.Bucket},
		{"access key", cfg.AccessKey}, {"secret key", cfg.SecretKey},
	} {
		if f.v == "" {
			return nil, fmt.Errorf("storage: %s is required", f.name)
		}
	}
	if err := validEndpoint("endpoint", cfg.Endpoint); err != nil {
		return nil, err
	}
	if err := validEndpoint("public endpoint", cfg.PublicEndpoint); err != nil {
		return nil, err
	}
	internal := newClient(cfg, cfg.Endpoint)
	return &S3{
		bucket:          cfg.Bucket,
		client:          internal,
		internalPresign: s3.NewPresignClient(internal),
		publicPresign:   s3.NewPresignClient(newClient(cfg, cfg.PublicEndpoint)),
	}, nil
}

func isPreconditionFailed(err error) bool {
	var re *awshttp.ResponseError
	return errors.As(err, &re) && re.HTTPStatusCode() == http.StatusPreconditionFailed
}

func isNotFound(err error) bool {
	var nf *types.NotFound
	var nk *types.NoSuchKey
	var nb *types.NoSuchBucket
	if errors.As(err, &nf) || errors.As(err, &nk) || errors.As(err, &nb) {
		return true
	}
	var re *awshttp.ResponseError
	return errors.As(err, &re) && re.HTTPStatusCode() == http.StatusNotFound
}

// EnsureBucket creates the bucket if it does not exist. Call once at startup.
func (s *S3) EnsureBucket(ctx context.Context) error {
	_, err := s.client.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: aws.String(s.bucket)})
	if err == nil {
		return nil
	}
	if !isNotFound(err) {
		return fmt.Errorf("storage: check bucket %q: %w", s.bucket, err)
	}
	_, err = s.client.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String(s.bucket)})
	var owned *types.BucketAlreadyOwnedByYou
	if err != nil && !errors.As(err, &owned) {
		return fmt.Errorf("storage: create bucket %q: %w", s.bucket, err)
	}
	return nil
}

// ValidateKey rejects empty, absolute, backslashed, drive-qualified and
// dot-segment keys, and keys with empty segments or control characters.
func ValidateKey(key string) error {
	if key == "" || len(key) > 1024 || strings.HasPrefix(key, "/") || strings.ContainsAny(key, `\:`) {
		return ErrInvalidKey
	}
	for _, r := range key {
		if r < 0x20 || r == 0x7f {
			return ErrInvalidKey
		}
	}
	for _, seg := range strings.Split(key, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return ErrInvalidKey
		}
	}
	return nil
}

// SourcePrefix is the key prefix owned by one production's source objects.
func SourcePrefix(productionID string) string { return "sources/" + productionID + "/" }

// SourceUploadPrefix holds mutable browser upload targets for a production.
func SourceUploadPrefix(productionID string) string { return SourcePrefix(productionID) + "uploads/" }

// SourceUploadKey is the presigned-PUT target sources/{production}/uploads/{ticket}.
// It stays writable while its URL is valid, so it is never used as a source.
func SourceUploadKey(productionID, ticketID string) string {
	return SourceUploadPrefix(productionID) + ticketID
}

// SourceFinalKey is the immutable verified source key sources/{production}/{sha256}.
// Only a server-side conditional copy writes it; no presigned URL covers it.
func SourceFinalKey(productionID, sha256Hex string) string {
	return SourcePrefix(productionID) + sha256Hex
}

func (s *S3) presigner(aud Audience) *s3.PresignClient {
	if aud == Public {
		return s.publicPresign
	}
	return s.internalPresign
}

func clientHeaders(h http.Header) map[string]string {
	out := map[string]string{}
	for k, v := range h {
		if strings.EqualFold(k, "Host") || len(v) == 0 {
			continue
		}
		out[http.CanonicalHeaderKey(k)] = v[0]
	}
	return out
}

// PresignPut signs a PUT whose Content-Type and Content-Length are part of the
// signature, so an upload of another size or type is rejected by S3.
func (s *S3) PresignPut(ctx context.Context, aud Audience, key, contentType string, size int64, ttl time.Duration) (PresignedRequest, error) {
	if err := ValidateKey(key); err != nil {
		return PresignedRequest{}, err
	}
	if size <= 0 || contentType == "" {
		return PresignedRequest{}, errors.New("storage: presigned PUT needs a positive size and a content type")
	}
	expires := time.Now().Add(ttl)
	req, err := s.presigner(aud).PresignPutObject(ctx, &s3.PutObjectInput{
		Bucket:        aws.String(s.bucket),
		Key:           aws.String(key),
		ContentType:   aws.String(contentType),
		ContentLength: aws.Int64(size),
	}, s3.WithPresignExpires(ttl))
	if err != nil {
		return PresignedRequest{}, fmt.Errorf("storage: presign put: %w", err)
	}
	return PresignedRequest{Method: req.Method, URL: req.URL, Headers: clientHeaders(req.SignedHeader), ExpiresAt: expires}, nil
}

// PresignGet signs a GET for the chosen audience.
func (s *S3) PresignGet(ctx context.Context, aud Audience, key string, ttl time.Duration) (PresignedRequest, error) {
	if err := ValidateKey(key); err != nil {
		return PresignedRequest{}, err
	}
	expires := time.Now().Add(ttl)
	req, err := s.presigner(aud).PresignGetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(key),
	}, s3.WithPresignExpires(ttl))
	if err != nil {
		return PresignedRequest{}, fmt.Errorf("storage: presign get: %w", err)
	}
	return PresignedRequest{Method: req.Method, URL: req.URL, Headers: clientHeaders(req.SignedHeader), ExpiresAt: expires}, nil
}

// Head returns object metadata. S3 HEAD cannot provide a content SHA-256; use
// StreamSHA256 for that.
func (s *S3) Head(ctx context.Context, key string) (ObjectInfo, error) {
	if err := ValidateKey(key); err != nil {
		return ObjectInfo{}, err
	}
	out, err := s.client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(key)})
	if err != nil {
		if isNotFound(err) {
			return ObjectInfo{}, ErrNotFound
		}
		return ObjectInfo{}, fmt.Errorf("storage: head: %w", err)
	}
	return ObjectInfo{Size: aws.ToInt64(out.ContentLength), ContentType: aws.ToString(out.ContentType), ETag: aws.ToString(out.ETag)}, nil
}

// StreamSHA256 streams the object through SHA-256 without buffering it in
// memory. A non-empty ifMatch makes the read conditional on that ETag.
func (s *S3) StreamSHA256(ctx context.Context, key, ifMatch string) (Digest, error) {
	if err := ValidateKey(key); err != nil {
		return Digest{}, err
	}
	in := &s3.GetObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(key)}
	if ifMatch != "" {
		in.IfMatch = aws.String(ifMatch)
	}
	out, err := s.client.GetObject(ctx, in)
	if err != nil {
		if isPreconditionFailed(err) {
			return Digest{}, ErrPreconditionFailed
		}
		if isNotFound(err) {
			return Digest{}, ErrNotFound
		}
		return Digest{}, fmt.Errorf("storage: get: %w", err)
	}
	defer out.Body.Close()
	h := sha256.New()
	n, err := io.Copy(h, out.Body)
	if err != nil {
		return Digest{}, fmt.Errorf("storage: read object: %w", err)
	}
	return Digest{SHA256: hex.EncodeToString(h.Sum(nil)), Size: n}, nil
}

// ReadSmall reads a whole small object (e.g. a worker JSON draft) through the
// internal client, refusing objects larger than max bytes with ErrTooLarge
// without reading more than max+1 bytes. The body is always closed, and ctx
// bounds the request. Missing objects are ErrNotFound; any other failure is a
// (transient) storage error.
func (s *S3) ReadSmall(ctx context.Context, key string, max int64) ([]byte, error) {
	if err := ValidateKey(key); err != nil {
		return nil, err
	}
	if max <= 0 {
		return nil, errors.New("storage: read limit must be positive")
	}
	out, err := s.client.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(key)})
	if err != nil {
		if isNotFound(err) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("storage: get: %w", err)
	}
	defer out.Body.Close()
	if out.ContentLength != nil && *out.ContentLength > max {
		return nil, ErrTooLarge
	}
	b, err := io.ReadAll(io.LimitReader(out.Body, max+1))
	if err != nil {
		return nil, fmt.Errorf("storage: read object: %w", err)
	}
	if int64(len(b)) > max {
		return nil, ErrTooLarge
	}
	return b, nil
}

func copySource(bucket, key string) string {
	segs := strings.Split(bucket+"/"+key, "/")
	for i, seg := range segs {
		segs[i] = url.PathEscape(seg)
	}
	return strings.Join(segs, "/")
}

// Copy performs a server-side copy (internal endpoint) of src to dst, keeping
// metadata. A non-empty ifMatch makes it conditional on the source ETag.
func (s *S3) Copy(ctx context.Context, src, dst, ifMatch string) error {
	if err := ValidateKey(src); err != nil {
		return err
	}
	if err := ValidateKey(dst); err != nil {
		return err
	}
	in := &s3.CopyObjectInput{
		Bucket:     aws.String(s.bucket),
		Key:        aws.String(dst),
		CopySource: aws.String(copySource(s.bucket, src)),
	}
	if ifMatch != "" {
		in.CopySourceIfMatch = aws.String(ifMatch)
	}
	if _, err := s.client.CopyObject(ctx, in); err != nil {
		if isPreconditionFailed(err) {
			return ErrPreconditionFailed
		}
		if isNotFound(err) {
			return ErrNotFound
		}
		return fmt.Errorf("storage: copy: %w", err)
	}
	return nil
}

// Put writes a small object through the internal client. It is only for the
// API's own server-side downloads (background search covers), which are
// verified and bounded before they reach it.
func (s *S3) Put(ctx context.Context, key, contentType string, body []byte) error {
	if err := ValidateKey(key); err != nil {
		return err
	}
	if contentType == "" {
		return errors.New("storage: put needs a content type")
	}
	_, err := s.client.PutObject(ctx, &s3.PutObjectInput{
		Bucket:        aws.String(s.bucket),
		Key:           aws.String(key),
		ContentType:   aws.String(contentType),
		ContentLength: aws.Int64(int64(len(body))),
		Body:          bytes.NewReader(body),
	})
	if err != nil {
		return fmt.Errorf("storage: put: %w", err)
	}
	return nil
}

// Delete removes the object. Deleting a missing object succeeds.
func (s *S3) Delete(ctx context.Context, key string) error {
	if err := ValidateKey(key); err != nil {
		return err
	}
	if _, err := s.client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(key)}); err != nil {
		return fmt.Errorf("storage: delete: %w", err)
	}
	return nil
}

// List returns up to limit object keys under prefix in key order. The prefix
// must be a valid key ending in "/", so a listing never spans unrelated keys.
func (s *S3) List(ctx context.Context, prefix string, limit int) ([]string, error) {
	if !strings.HasSuffix(prefix, "/") {
		return nil, fmt.Errorf("storage: list prefix %q must end with /", prefix)
	}
	if err := ValidateKey(strings.TrimSuffix(prefix, "/")); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 1000
	}
	keys := []string{}
	p := s3.NewListObjectsV2Paginator(s.client, &s3.ListObjectsV2Input{Bucket: aws.String(s.bucket), Prefix: aws.String(prefix)})
	for p.HasMorePages() && len(keys) < limit {
		page, err := p.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("storage: list: %w", err)
		}
		for _, o := range page.Contents {
			if len(keys) == limit {
				break
			}
			keys = append(keys, aws.ToString(o.Key))
		}
	}
	return keys, nil
}

func (s *S3) get(ctx context.Context, key, ifMatch, rng string) (*s3.GetObjectOutput, error) {
	if err := ValidateKey(key); err != nil {
		return nil, err
	}
	in := &s3.GetObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(key)}
	if ifMatch != "" {
		in.IfMatch = aws.String(ifMatch)
	}
	if rng != "" {
		in.Range = aws.String(rng)
	}
	out, err := s.client.GetObject(ctx, in)
	if err != nil {
		if isPreconditionFailed(err) {
			return nil, ErrPreconditionFailed
		}
		if isNotFound(err) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("storage: get: %w", err)
	}
	return out, nil
}

// ReadRange reads at most length bytes starting at offset (fewer at the end
// of the object) through the internal client. A non-empty ifMatch makes the
// read conditional on that ETag. length is capped at 1 MiB.
func (s *S3) ReadRange(ctx context.Context, key, ifMatch string, offset, length int64) ([]byte, error) {
	if offset < 0 || length <= 0 || length > 1<<20 {
		return nil, errors.New("storage: invalid range")
	}
	out, err := s.get(ctx, key, ifMatch, fmt.Sprintf("bytes=%d-%d", offset, offset+length-1))
	if err != nil {
		return nil, err
	}
	defer out.Body.Close()
	b, err := io.ReadAll(io.LimitReader(out.Body, length))
	if err != nil {
		return nil, fmt.Errorf("storage: read range: %w", err)
	}
	return b, nil
}

// Open streams a whole object through the internal client; the caller closes
// the body. A non-empty ifMatch makes the read conditional on that ETag.
func (s *S3) Open(ctx context.Context, key, ifMatch string) (io.ReadCloser, error) {
	out, err := s.get(ctx, key, ifMatch, "")
	if err != nil {
		return nil, err
	}
	return out.Body, nil
}
