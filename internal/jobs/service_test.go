package jobs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"karaoke/internal/auth"
	"karaoke/internal/storage"
)

// PostgreSQL integration tests for the durable queue. They run against the
// scratch database created in TestMain.

type signCall struct {
	aud         storage.Audience
	method      string
	key         string
	contentType string
	size        int64
	ttl         time.Duration
}

type fakeSigner struct {
	mu    sync.Mutex
	calls []signCall
	// objects backs ReadSmall (worker drafts read on score completion);
	// readErr, when set, simulates a transient storage failure.
	objects map[string][]byte
	readErr error
	reads   []string
}

func (f *fakeSigner) ReadSmall(_ context.Context, key string, max int64) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads = append(f.reads, key)
	if f.readErr != nil {
		return nil, f.readErr
	}
	b, ok := f.objects[key]
	if !ok {
		return nil, storage.ErrNotFound
	}
	if int64(len(b)) > max {
		return nil, storage.ErrTooLarge
	}
	return append([]byte(nil), b...), nil
}

func (f *fakeSigner) putObject(key string, b []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.objects == nil {
		f.objects = map[string][]byte{}
	}
	f.objects[key] = b
}

func (f *fakeSigner) PresignGet(_ context.Context, aud storage.Audience, key string, ttl time.Duration) (storage.PresignedRequest, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, signCall{aud: aud, method: "GET", key: key, ttl: ttl})
	return storage.PresignedRequest{Method: "GET", URL: "http://minio:9000/bucket/" + key + "?sig", Headers: map[string]string{}, ExpiresAt: time.Now().Add(ttl)}, nil
}

func (f *fakeSigner) PresignPut(_ context.Context, aud storage.Audience, key, ct string, size int64, ttl time.Duration) (storage.PresignedRequest, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, signCall{aud: aud, method: "PUT", key: key, contentType: ct, size: size, ttl: ttl})
	return storage.PresignedRequest{Method: "PUT", URL: "http://minio:9000/bucket/" + key + "?sig", Headers: map[string]string{"Content-Type": ct}, ExpiresAt: time.Now().Add(ttl)}, nil
}

type env struct {
	pool   *pgxpool.Pool
	repo   *Repository
	svc    *Service
	signer *fakeSigner
}

func newEnv(t *testing.T) *env {
	t.Helper()
	if testDatabaseURL == "" {
		t.Skip("KARAOKE_TEST_DATABASE_URL not set; skipping PostgreSQL job queue test")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, testDatabaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	e := &env{pool: pool, repo: NewRepository(pool), signer: &fakeSigner{}}
	e.svc = NewService(e.repo, e.signer, Options{})
	t.Cleanup(func() {
		// Every test leaves an empty queue for the next one. Published
		// packages are immutable (triggers), so this scratch database's
		// package rows are purged with triggers disabled for one transaction.
		if tx, err := pool.Begin(context.Background()); err == nil {
			for _, q := range []string{`SET LOCAL session_replication_role = replica`, `DELETE FROM packages`,
				`DELETE FROM assets WHERE storage_key LIKE 'packages/%'`} {
				if _, err := tx.Exec(context.Background(), q); err != nil {
					t.Errorf("cleanup %q: %v", q, err)
				}
			}
			if err := tx.Commit(context.Background()); err != nil {
				t.Errorf("cleanup packages: %v", err)
			}
		}
		for _, q := range []string{
			`DELETE FROM assets`, `DELETE FROM jobs`, `UPDATE productions SET current_revision_id = NULL, published_revision_id = NULL`, `DELETE FROM revisions`,
			`UPDATE productions SET source_id = NULL`, `DELETE FROM sources`, `DELETE FROM source_uploads`,
			`DELETE FROM deletion_tasks`, `DELETE FROM productions`, `DELETE FROM soundfonts`, `DELETE FROM users`,
		} {
			if _, err := pool.Exec(context.Background(), q); err != nil {
				t.Errorf("cleanup %q: %v", q, err)
			}
		}
	})
	return e
}

func (e *env) user(t *testing.T, role string) auth.User {
	t.Helper()
	email := "jobs-" + role + "-" + randHex(6) + "@jobstest.example.com"
	var id string
	if err := e.pool.QueryRow(context.Background(),
		`INSERT INTO users (email, password_hash, role) VALUES ($1, 'x', $2::user_role) RETURNING id::text`, email, role).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return auth.User{ID: id, Email: email, Role: role}
}

type prod struct {
	ID        string
	SourceKey string
	SHA       string
}

// production creates a processing production with a live immutable source.
func (e *env) production(t *testing.T, owner auth.User) prod {
	t.Helper()
	ctx := context.Background()
	var p prod
	if err := e.pool.QueryRow(ctx, `INSERT INTO productions (title, language, created_by, status) VALUES ('Song', 'en', $1::uuid, 'processing') RETURNING id::text`, owner.ID).Scan(&p.ID); err != nil {
		t.Fatal(err)
	}
	p.SHA = strings.Repeat("ab", 32)
	p.SourceKey = "sources/" + p.ID + "/" + p.SHA
	var sid string
	if err := e.pool.QueryRow(ctx, `INSERT INTO sources (production_id, storage_key, sha256, size_bytes, mime) VALUES ($1::uuid, $2, $3, 10, 'audio/mpeg') RETURNING id::text`, p.ID, p.SourceKey, p.SHA).Scan(&sid); err != nil {
		t.Fatal(err)
	}
	if _, err := e.pool.Exec(ctx, `UPDATE productions SET source_id = $2::uuid WHERE id = $1::uuid`, p.ID, sid); err != nil {
		t.Fatal(err)
	}
	return p
}

// enqueue inserts a queued job the way the pipeline does.
func (e *env) enqueue(t *testing.T, p prod, kind string) string {
	t.Helper()
	var id string
	input, _ := json.Marshal(map[string]string{"source_key": p.SourceKey})
	if err := e.pool.QueryRow(context.Background(), `
INSERT INTO jobs (production_id, kind, input_hash, input, parameters)
VALUES ($1::uuid, $2::job_kind, $3, $4, '{"whisper_model":"small","demucs_model":"htdemucs"}')
RETURNING id::text`, p.ID, kind, randHex(32), input).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func (e *env) exec(t *testing.T, q string, args ...any) {
	t.Helper()
	if _, err := e.pool.Exec(context.Background(), q, args...); err != nil {
		t.Fatal(err)
	}
}

func (e *env) count(t *testing.T, q string, args ...any) int {
	t.Helper()
	var n int
	if err := e.pool.QueryRow(context.Background(), q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

type jobRow struct {
	Status      string
	Attempts    int
	Progress    int
	LeaseOwner  *string
	LeaseHash   []byte
	LeaseExpiry *time.Time
	Error       map[string]any
	Output      map[string]any
	Warnings    []map[string]any
	Input       map[string]any
	Completed   *time.Time
	AvailableIn float64 // seconds from now() until available_at
}

func (e *env) job(t *testing.T, id string) jobRow {
	t.Helper()
	var r jobRow
	var errB, outB, warnB, inB []byte
	if err := e.pool.QueryRow(context.Background(), `
SELECT status::text, attempts, progress, lease_owner, lease_token_hash, lease_expires_at, error, output, warnings, input, completed_at,
       EXTRACT(EPOCH FROM available_at - now())::float8
FROM jobs WHERE id = $1::uuid`, id).Scan(&r.Status, &r.Attempts, &r.Progress, &r.LeaseOwner, &r.LeaseHash, &r.LeaseExpiry, &errB, &outB, &warnB, &inB, &r.Completed, &r.AvailableIn); err != nil {
		t.Fatal(err)
	}
	_ = json.Unmarshal(errB, &r.Error)
	_ = json.Unmarshal(outB, &r.Output)
	_ = json.Unmarshal(warnB, &r.Warnings)
	_ = json.Unmarshal(inB, &r.Input)
	return r
}

func (e *env) productionStatus(t *testing.T, id string) (string, map[string]any) {
	t.Helper()
	var st string
	var le []byte
	if err := e.pool.QueryRow(context.Background(), `SELECT status::text, last_error FROM productions WHERE id = $1::uuid`, id).Scan(&st, &le); err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	_ = json.Unmarshal(le, &m)
	return st, m
}

// allKinds is every job kind; tests that are not about kind filtering claim
// as a worker supporting all of them.
var allKinds = []string{"ingest", "separate", "transcribe_lyrics", "transcribe_score", "render_preview", "render_package"}

// ingestOutput is a valid ingest completion body for a production whose
// ingest input hash is hash.
func ingestOutput(productionID, hash string, durationMS int) json.RawMessage {
	b, _ := json.Marshal(map[string]any{
		"working_wav": map[string]any{"kind": "normalized_audio", "storage_key": WorkingPrefix(productionID) + "ingest/" + hash + "/working.wav",
			"mime": "audio/wav", "size_bytes": 352844, "sha256": strings.Repeat("0f", 32)},
		"duration_ms": durationMS,
		"media_kind":  "audio",
		"technical":   map[string]any{"format_name": "mp3", "audio": map[string]any{"codec_name": "mp3", "channels": 2}},
	})
	return b
}

// stageOutput is a valid completion body for the claimed job c. Lyrics and
// score stages store their JSON drafts in the fake object store, so the
// transcribe_score completion can read them into the initial revision.
func (e *env) stageOutput(t *testing.T, p prod, c Claim) json.RawMessage {
	t.Helper()
	switch c.Kind {
	case "ingest":
		return ingestOutput(p.ID, p.SHA, 2000)
	case "transcribe_lyrics":
		b, _ := json.Marshal(map[string]any{"lyrics": e.storeDraft(p.ID, "lyrics", "transcribe_lyrics/"+c.InputHash+"/lyrics.json", testLyrics("Hello")),
			"language": "en", "line_count": 1})
		return b
	case "transcribe_score":
		return e.scoreOutput(p.ID, c.InputHash, testScore(60))
	}
	return json.RawMessage(`{"stage":"` + c.Kind + `"}`)
}

func (e *env) claim(t *testing.T) Claim {
	t.Helper()
	c, ok, err := e.svc.Claim(context.Background(), "worker-1", allKinds)
	if err != nil || !ok {
		t.Fatalf("claim: ok=%v err=%v", ok, err)
	}
	return c
}

// expire moves a lease into the past so RequeueExpired sees it.
func (e *env) expire(t *testing.T, id string) {
	t.Helper()
	e.exec(t, `UPDATE jobs SET lease_expires_at = now() - interval '1 second' WHERE id = $1::uuid`, id)
}

func (e *env) makeAvailable(t *testing.T, id string) {
	t.Helper()
	e.exec(t, `UPDATE jobs SET available_at = now() WHERE id = $1::uuid`, id)
}

func codeOf(err error) string {
	var je *Error
	if errors.As(err, &je) {
		return je.Code
	}
	return ""
}

func wantLeaseLost(t *testing.T, what string, err error) {
	t.Helper()
	if !errors.Is(err, ErrLeaseLost) || codeOf(err) != "lease_lost" {
		t.Fatalf("%s: want lease_lost conflict, got %v", what, err)
	}
}

func sha(b string) string {
	s := sha256.Sum256([]byte(b))
	return hex.EncodeToString(s[:])
}

func TestBackoffIsExponentialAndCapped(t *testing.T) {
	for attempts, want := range map[int]time.Duration{0: time.Second, 1: 2 * time.Second, 2: 4 * time.Second, 3: 8 * time.Second, 4: 16 * time.Second, 5: 30 * time.Second, 40: 30 * time.Second} {
		if got := Backoff(attempts); got != want {
			t.Errorf("Backoff(%d) = %v, want %v", attempts, got, want)
		}
	}
}

func TestClaimLeasesOldestJobWithHashedToken(t *testing.T) {
	e := newEnv(t)
	ed := e.user(t, "editor")
	p := e.production(t, ed)
	first := e.enqueue(t, p, "ingest")
	e.enqueue(t, p, "render_preview")

	c := e.claim(t)
	if c.ID != first || c.Kind != "ingest" || c.ProductionID != p.ID || c.RevisionID != nil || c.Attempt != 1 {
		t.Fatalf("claim %+v", c)
	}
	var in map[string]string
	if err := json.Unmarshal(c.Input, &in); err != nil || in["source_key"] != p.SourceKey {
		t.Fatalf("input %s", c.Input)
	}
	var params map[string]string
	if err := json.Unmarshal(c.Parameters, &params); err != nil || params["whisper_model"] != "small" || params["demucs_model"] != "htdemucs" {
		t.Fatalf("parameters %s", c.Parameters)
	}
	raw, err := base64Decode(c.LeaseToken)
	if err != nil || len(raw) != 32 {
		t.Fatalf("lease token must be 256 random bits, got %d bytes (%v)", len(raw), err)
	}
	r := e.job(t, first)
	if r.Status != "leased" || r.Attempts != 1 || r.LeaseOwner == nil || *r.LeaseOwner != "worker-1" {
		t.Fatalf("row %+v", r)
	}
	if !bytes.Equal(r.LeaseHash, auth.HashToken(c.LeaseToken)) {
		t.Fatal("stored lease hash is not SHA-256 of the token")
	}
	if n := e.count(t, `SELECT count(*) FROM jobs WHERE strpos(jobs::text, $1) > 0`, c.LeaseToken); n != 0 {
		t.Fatal("raw lease token persisted")
	}
	var lease float64
	if err := e.pool.QueryRow(context.Background(), `SELECT EXTRACT(EPOCH FROM lease_expires_at - heartbeat_at)::float8 FROM jobs WHERE id=$1::uuid`, first).Scan(&lease); err != nil || lease != 900 {
		t.Fatalf("lease duration %v s (%v), want 900", lease, err)
	}
}

func TestClaimReturnsNothingWhenQueueEmptyOrNotYetAvailable(t *testing.T) {
	e := newEnv(t)
	p := e.production(t, e.user(t, "editor"))
	id := e.enqueue(t, p, "ingest")
	e.exec(t, `UPDATE jobs SET available_at = now() + interval '1 hour' WHERE id=$1::uuid`, id)
	if _, ok, err := e.svc.Claim(context.Background(), "w", allKinds); ok || err != nil {
		t.Fatalf("claim on delayed queue: ok=%v err=%v", ok, err)
	}
}

func TestClaimValidatesWorkerID(t *testing.T) {
	e := newEnv(t)
	for _, w := range []string{"", "   ", strings.Repeat("w", 129), "bad\nid"} {
		if _, _, err := e.svc.Claim(context.Background(), w, allKinds); !errors.Is(err, ErrInvalid) {
			t.Errorf("worker_id %q: want invalid, got %v", w, err)
		}
	}
}

func TestConcurrentClaimsNeverLeaseTheSameJob(t *testing.T) {
	e := newEnv(t)
	p := e.production(t, e.user(t, "editor"))
	const jobs, workers = 6, 12
	want := map[string]bool{}
	for i := 0; i < jobs; i++ {
		// distinct kinds/hashes so the active index allows all of them
		want[e.enqueue(t, p, "render_preview")] = true
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	results := make(chan Claim, workers)
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			c, ok, err := e.svc.Claim(context.Background(), "worker-"+string(rune('a'+i)), allKinds)
			if err != nil {
				errs <- err
				return
			}
			if ok {
				results <- c
			}
		}(i)
	}
	close(start)
	wg.Wait()
	close(results)
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for c := range results {
		if seen[c.ID] {
			t.Fatalf("job %s leased twice", c.ID)
		}
		seen[c.ID] = true
	}
	if len(seen) != jobs {
		t.Fatalf("claimed %d distinct jobs, want %d", len(seen), jobs)
	}
	if n := e.count(t, `SELECT count(*) FROM jobs WHERE status='leased' AND attempts=1`); n != jobs {
		t.Fatalf("leased with attempts=1: %d", n)
	}
}

// A row locked by an in-flight claim is skipped, not waited on.
func TestClaimSkipsLockedRows(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	p := e.production(t, e.user(t, "editor"))
	first := e.enqueue(t, p, "ingest")
	second := e.enqueue(t, p, "render_preview")
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT id FROM jobs WHERE id = $1::uuid FOR UPDATE`, first); err != nil {
		t.Fatal(err)
	}
	short, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	c, ok, err := e.svc.Claim(short, "w", allKinds)
	if err != nil || !ok || c.ID != second {
		t.Fatalf("claim blocked on or returned the locked row: %+v ok=%v err=%v", c, ok, err)
	}
}

func TestHeartbeatExtendsOnlyWithCurrentToken(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	p := e.production(t, e.user(t, "editor"))
	id := e.enqueue(t, p, "ingest")
	c := e.claim(t)
	e.exec(t, `UPDATE jobs SET lease_expires_at = now() + interval '1 minute' WHERE id=$1::uuid`, id)
	lease, err := e.svc.Heartbeat(ctx, id, c.LeaseToken)
	if err != nil {
		t.Fatal(err)
	}
	var left float64
	if err := e.pool.QueryRow(ctx, `SELECT EXTRACT(EPOCH FROM lease_expires_at - now())::float8 FROM jobs WHERE id=$1::uuid`, id).Scan(&left); err != nil || left < 14*60 {
		t.Fatalf("heartbeat did not extend lease: %vs %v", left, err)
	}
	if lease.LeaseExpiresAt.IsZero() {
		t.Fatal("heartbeat must return the new expiry")
	}
	_, err = e.svc.Heartbeat(ctx, id, "not-the-token")
	wantLeaseLost(t, "wrong token", err)
	_, err = e.svc.Heartbeat(ctx, id, "")
	wantLeaseLost(t, "empty token", err)
	e.expire(t, id)
	_, err = e.svc.Heartbeat(ctx, id, c.LeaseToken)
	wantLeaseLost(t, "expired lease", err)
	_, err = e.svc.Heartbeat(ctx, "00000000-0000-4000-8000-000000000000", c.LeaseToken)
	wantLeaseLost(t, "unknown job", err)
	_, err = e.svc.Heartbeat(ctx, "not-a-uuid", c.LeaseToken)
	wantLeaseLost(t, "malformed id", err)
}

func TestRequeueExpiredKeepsAttemptsUntilNextClaim(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	p := e.production(t, e.user(t, "editor"))
	id := e.enqueue(t, p, "ingest")
	old := e.claim(t)
	e.expire(t, id)
	n, err := e.svc.RequeueExpired(ctx)
	if err != nil || n != 1 {
		t.Fatalf("requeue n=%d err=%v", n, err)
	}
	r := e.job(t, id)
	if r.Status != "queued" || r.Attempts != 1 || r.LeaseHash != nil || r.LeaseOwner != nil || r.LeaseExpiry != nil {
		t.Fatalf("requeued row %+v", r)
	}
	again := e.claim(t)
	if again.ID != id || again.Attempt != 2 || e.job(t, id).Attempts != 2 {
		t.Fatalf("reclaim %+v", again)
	}
	_, err = e.svc.Heartbeat(ctx, id, old.LeaseToken)
	wantLeaseLost(t, "pre-expiry token", err)
	if st, _ := e.productionStatus(t, p.ID); st != "processing" {
		t.Fatalf("production %s", st)
	}
}

func TestClaimReapsExpiredLeases(t *testing.T) {
	e := newEnv(t)
	p := e.production(t, e.user(t, "editor"))
	id := e.enqueue(t, p, "ingest")
	e.claim(t)
	e.expire(t, id)
	c := e.claim(t)
	if c.ID != id || c.Attempt != 2 {
		t.Fatalf("claim must requeue expired leases first: %+v", c)
	}
}

func TestExpiredLeaseOnLastAttemptFailsJobAndProduction(t *testing.T) {
	e := newEnv(t)
	p := e.production(t, e.user(t, "editor"))
	id := e.enqueue(t, p, "separate")
	e.claim(t)
	e.exec(t, `UPDATE jobs SET attempts = 3 WHERE id=$1::uuid`, id)
	e.expire(t, id)
	if _, err := e.svc.RequeueExpired(context.Background()); err != nil {
		t.Fatal(err)
	}
	r := e.job(t, id)
	if r.Status != "failed" || r.Attempts != 3 || r.LeaseHash != nil || r.Completed == nil || r.Error["code"] != "lease_expired" || r.Error["retryable"] != false {
		t.Fatalf("row %+v", r)
	}
	st, le := e.productionStatus(t, p.ID)
	if st != "failed" || le["code"] != "lease_expired" {
		t.Fatalf("production %s %v", st, le)
	}
}

func TestRetryableFailureBacksOffThenFailsAfterThreeAttempts(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	p := e.production(t, e.user(t, "editor"))
	id := e.enqueue(t, p, "transcribe_lyrics")
	for attempt := 1; attempt <= 3; attempt++ {
		c := e.claim(t)
		if c.ID != id || c.Attempt != attempt {
			t.Fatalf("attempt %d claim %+v", attempt, c)
		}
		j, err := e.svc.Fail(ctx, id, FailInput{LeaseToken: c.LeaseToken, Code: "model_timeout", Message: "Whisper timed out", Retryable: true})
		if err != nil {
			t.Fatal(err)
		}
		r := e.job(t, id)
		if r.LeaseHash != nil || r.LeaseOwner != nil || r.LeaseExpiry != nil {
			t.Fatalf("lease not cleared: %+v", r)
		}
		if r.Error["code"] != "model_timeout" || r.Error["message"] != "Whisper timed out" || r.Error["retryable"] != true {
			t.Fatalf("structured error %v", r.Error)
		}
		if attempt < 3 {
			want := Backoff(attempt).Seconds()
			if j.Status != "queued" || r.Status != "queued" || r.AvailableIn < want-1.5 || r.AvailableIn > want+0.5 {
				t.Fatalf("attempt %d: status %s available in %.2fs, want ~%vs", attempt, r.Status, r.AvailableIn, want)
			}
			if _, ok, err := e.svc.Claim(ctx, "w", allKinds); ok || err != nil {
				t.Fatalf("job claimable before backoff elapsed: %v %v", ok, err)
			}
			if st, _ := e.productionStatus(t, p.ID); st != "processing" {
				t.Fatalf("production %s during retries", st)
			}
			e.makeAvailable(t, id)
			continue
		}
		if j.Status != "failed" || r.Status != "failed" || r.Attempts != 3 || r.Completed == nil {
			t.Fatalf("exhausted: %+v", r)
		}
	}
	st, le := e.productionStatus(t, p.ID)
	if st != "failed" || le["code"] != "model_timeout" || le["message"] != "Whisper timed out" {
		t.Fatalf("production %s %v", st, le)
	}
}

func TestNonRetryableFailureFailsImmediately(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	p := e.production(t, e.user(t, "editor"))
	id := e.enqueue(t, p, "ingest")
	c := e.claim(t)
	j, err := e.svc.Fail(ctx, id, FailInput{LeaseToken: c.LeaseToken, Code: "unsupported_media", Message: "FFprobe could not decode an audio stream"})
	if err != nil || j.Status != "failed" {
		t.Fatalf("fail %+v %v", j, err)
	}
	r := e.job(t, id)
	if r.Status != "failed" || r.Attempts != 1 || r.Error["code"] != "unsupported_media" || r.Error["retryable"] != false {
		t.Fatalf("row %+v", r)
	}
	if st, le := e.productionStatus(t, p.ID); st != "failed" || le["code"] != "unsupported_media" {
		t.Fatalf("production %s %v", st, le)
	}
	_, err = e.svc.Fail(ctx, id, FailInput{LeaseToken: c.LeaseToken, Code: "x", Message: "y"})
	wantLeaseLost(t, "fail after terminal", err)
}

func TestFailValidatesStructuredError(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	p := e.production(t, e.user(t, "editor"))
	id := e.enqueue(t, p, "ingest")
	c := e.claim(t)
	for _, in := range []FailInput{
		{LeaseToken: c.LeaseToken, Code: "", Message: "m"},
		{LeaseToken: c.LeaseToken, Code: "Bad Code!", Message: "m"},
		{LeaseToken: c.LeaseToken, Code: "ok", Message: ""},
		{LeaseToken: c.LeaseToken, Code: "ok", Message: strings.Repeat("m", 2001)},
	} {
		if _, err := e.svc.Fail(ctx, id, in); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v: want invalid, got %v", in, err)
		}
	}
	if e.job(t, id).Status != "leased" {
		t.Fatal("invalid fail mutated the job")
	}
}

func asset(p prod, name string) AssetInput {
	return AssetInput{Kind: "stem", StorageKey: "productions/" + p.ID + "/working/separate/" + strings.Repeat("c", 64) + "/" + name, MIME: "audio/wav", SizeBytes: 4, SHA256: sha(name)}
}

func TestCheckpointStoresProgressWarningsAndAssets(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	p := e.production(t, e.user(t, "editor"))
	id := e.enqueue(t, p, "separate")
	c := e.claim(t)
	a := asset(p, "vocals.wav")
	in := CheckpointInput{LeaseToken: c.LeaseToken, Progress: 40,
		Warnings: []Warning{{Code: "clipping", Message: "Input clips at 0:31"}}, Assets: []AssetInput{a}}
	if err := e.svc.Checkpoint(ctx, id, in); err != nil {
		t.Fatal(err)
	}
	in.Progress = 60
	in.Warnings = []Warning{{Code: "low_volume", Message: "Quiet"}}
	if err := e.svc.Checkpoint(ctx, id, in); err != nil {
		t.Fatal(err)
	}
	r := e.job(t, id)
	if r.Progress != 60 || len(r.Warnings) != 2 || r.Warnings[0]["code"] != "clipping" || r.Warnings[1]["code"] != "low_volume" {
		t.Fatalf("row %+v", r)
	}
	if n := e.count(t, `SELECT count(*) FROM assets WHERE production_id=$1::uuid AND storage_key=$2 AND sha256=$3 AND size_bytes=4 AND mime='audio/wav' AND kind='stem'`, p.ID, a.StorageKey, a.SHA256); n != 1 {
		t.Fatalf("asset rows %d (idempotent by storage_key)", n)
	}
}

func TestCheckpointRejectsInvalidInputAtomically(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	ed := e.user(t, "editor")
	p := e.production(t, ed)
	other := e.production(t, ed)
	id := e.enqueue(t, p, "separate")
	c := e.claim(t)
	good := asset(p, "drums.wav")
	bad := []func(*CheckpointInput){
		func(in *CheckpointInput) { in.Progress = 101 },
		func(in *CheckpointInput) { in.Progress = -1 },
		func(in *CheckpointInput) { in.Assets[1].StorageKey = "productions/" + p.ID + "/working/../../x" },
		func(in *CheckpointInput) { in.Assets[1].StorageKey = "productions/" + p.ID + "/working//x" },
		func(in *CheckpointInput) { in.Assets[1].StorageKey = "/productions/" + p.ID + "/working/x" },
		func(in *CheckpointInput) { in.Assets[1].StorageKey = "productions/" + other.ID + "/working/x.wav" },
		func(in *CheckpointInput) { in.Assets[1].StorageKey = p.SourceKey },
		func(in *CheckpointInput) { in.Assets[1].StorageKey = "productions/" + p.ID + "/working" },
		func(in *CheckpointInput) { in.Assets[1].SHA256 = strings.ToUpper(sha("x")) },
		func(in *CheckpointInput) { in.Assets[1].SHA256 = "abc" },
		func(in *CheckpointInput) { in.Assets[1].SizeBytes = -1 },
		func(in *CheckpointInput) { in.Assets[1].MIME = "not a mime" },
		func(in *CheckpointInput) { in.Assets[1].Kind = "" },
		func(in *CheckpointInput) { in.Warnings = []Warning{{Code: "", Message: "m"}} },
	}
	for i, mutate := range bad {
		in := CheckpointInput{LeaseToken: c.LeaseToken, Progress: 50, Assets: []AssetInput{good, asset(p, "bass.wav")}}
		mutate(&in)
		if err := e.svc.Checkpoint(ctx, id, in); !errors.Is(err, ErrInvalid) {
			t.Errorf("case %d: want invalid, got %v", i, err)
		}
	}
	if n := e.count(t, `SELECT count(*) FROM assets`); n != 0 {
		t.Fatalf("invalid checkpoints stored %d assets", n)
	}
	if r := e.job(t, id); r.Progress != 0 || len(r.Warnings) != 0 {
		t.Fatalf("invalid checkpoints mutated job %+v", r)
	}
}

func TestAssetKeyOfAnotherProductionCannotBeHijacked(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	ed := e.user(t, "editor")
	p := e.production(t, ed)
	id := e.enqueue(t, p, "separate")
	c := e.claim(t)
	a := asset(p, "vocals.wav")
	if err := e.svc.Checkpoint(ctx, id, CheckpointInput{LeaseToken: c.LeaseToken, Progress: 1, Assets: []AssetInput{a}}); err != nil {
		t.Fatal(err)
	}
	// Re-registering the same key with new metadata updates it in place.
	a.SHA256 = sha("re-run")
	if err := e.svc.Checkpoint(ctx, id, CheckpointInput{LeaseToken: c.LeaseToken, Progress: 2, Assets: []AssetInput{a}}); err != nil {
		t.Fatal(err)
	}
	if n := e.count(t, `SELECT count(*) FROM assets WHERE storage_key=$1 AND sha256=$2`, a.StorageKey, a.SHA256); n != 1 {
		t.Fatalf("asset not updated in place: %d", n)
	}
}

func TestStaleTokenCannotMutateJob(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	p := e.production(t, e.user(t, "editor"))
	id := e.enqueue(t, p, "separate")
	stale := e.claim(t)
	e.expire(t, id)
	current := e.claim(t)
	if current.LeaseToken == stale.LeaseToken {
		t.Fatal("new lease must have a new token")
	}
	err := e.svc.Checkpoint(ctx, id, CheckpointInput{LeaseToken: stale.LeaseToken, Progress: 90, Assets: []AssetInput{asset(p, "x.wav")}})
	wantLeaseLost(t, "stale checkpoint", err)
	err = e.svc.Complete(ctx, id, CompleteInput{LeaseToken: stale.LeaseToken, Output: json.RawMessage(`{"stems":{}}`), Assets: []AssetInput{asset(p, "y.wav")}})
	wantLeaseLost(t, "stale complete", err)
	_, err = e.svc.Fail(ctx, id, FailInput{LeaseToken: stale.LeaseToken, Code: "boom", Message: "boom"})
	wantLeaseLost(t, "stale fail", err)
	r := e.job(t, id)
	if r.Status != "leased" || r.Progress != 0 || r.Output != nil || r.Error != nil {
		t.Fatalf("stale token mutated job %+v", r)
	}
	if n := e.count(t, `SELECT count(*) FROM assets`); n != 0 {
		t.Fatalf("stale token added %d assets", n)
	}
	if n := e.count(t, `SELECT count(*) FROM jobs WHERE kind='transcribe_lyrics'`); n != 0 {
		t.Fatal("stale completion enqueued the next stage")
	}
	if err := e.svc.Checkpoint(ctx, id, CheckpointInput{LeaseToken: current.LeaseToken, Progress: 10}); err != nil {
		t.Fatalf("current token rejected: %v", err)
	}
}

func TestCompletionAdvancesPipelineExactlyOnce(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	p := e.production(t, e.user(t, "editor"))
	id := e.enqueue(t, p, "ingest")
	c := e.claim(t)
	out := ingestOutput(p.ID, p.SHA, 2000)
	if err := e.svc.Complete(ctx, id, CompleteInput{LeaseToken: c.LeaseToken, Output: out}); err != nil {
		t.Fatal(err)
	}
	r := e.job(t, id)
	if r.Status != "succeeded" || r.Progress != 100 || r.LeaseHash != nil || r.LeaseOwner != nil || r.LeaseExpiry != nil || r.Completed == nil || r.Output["duration_ms"] != float64(2000) {
		t.Fatalf("completed row %+v", r)
	}
	err := e.svc.Complete(ctx, id, CompleteInput{LeaseToken: c.LeaseToken, Output: out})
	wantLeaseLost(t, "duplicate completion", err)
	if n := e.count(t, `SELECT count(*) FROM jobs WHERE production_id=$1::uuid AND kind='separate'`, p.ID); n != 1 {
		t.Fatalf("separate jobs %d, want exactly 1", n)
	}
	next := e.claim(t)
	if next.Kind != "separate" || next.ProductionID != p.ID {
		t.Fatalf("next %+v", next)
	}
	var in map[string]any
	if err := json.Unmarshal(next.Input, &in); err != nil {
		t.Fatal(err)
	}
	ingest, _ := in["ingest"].(map[string]any)
	if in["source_key"] != p.SourceKey || ingest["duration_ms"] != float64(2000) {
		t.Fatalf("separate input %s", next.Input)
	}
	var params map[string]string
	_ = json.Unmarshal(next.Parameters, &params)
	if params["demucs_model"] != "htdemucs" || params["whisper_model"] != "small" {
		t.Fatalf("parameters not carried: %s", next.Parameters)
	}
	if st, _ := e.productionStatus(t, p.ID); st != "processing" {
		t.Fatalf("production %s", st)
	}
}

func TestPipelineStagesChainToNeedsEditing(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	p := e.production(t, e.user(t, "editor"))
	e.enqueue(t, p, "ingest")
	kinds := []string{"ingest", "separate", "transcribe_lyrics", "transcribe_score"}
	var hashes []string
	for i, kind := range kinds {
		c := e.claim(t)
		if c.Kind != kind {
			t.Fatalf("stage %d: claimed %s, want %s", i, c.Kind, kind)
		}
		var h string
		if err := e.pool.QueryRow(ctx, `SELECT input_hash FROM jobs WHERE id=$1::uuid`, c.ID).Scan(&h); err != nil {
			t.Fatal(err)
		}
		hashes = append(hashes, h)
		if err := e.svc.Complete(ctx, c.ID, CompleteInput{LeaseToken: c.LeaseToken, Output: e.stageOutput(t, p, c)}); err != nil {
			t.Fatal(err)
		}
		st, _ := e.productionStatus(t, p.ID)
		if i < 3 && st != "processing" {
			t.Fatalf("after %s production %s", kind, st)
		}
	}
	if st, _ := e.productionStatus(t, p.ID); st != "needs_editing" {
		t.Fatalf("production %s", st)
	}
	if n := e.count(t, `SELECT count(*) FROM jobs WHERE status IN ('queued','leased')`); n != 0 {
		t.Fatalf("%d active jobs after transcribe_score", n)
	}
	var in map[string]any
	var b []byte
	if err := e.pool.QueryRow(ctx, `SELECT input FROM jobs WHERE kind='transcribe_score'`).Scan(&b); err != nil {
		t.Fatal(err)
	}
	_ = json.Unmarshal(b, &in)
	for _, k := range []string{"source_key", "ingest", "separate", "transcribe_lyrics"} {
		if _, ok := in[k]; !ok {
			t.Fatalf("transcribe_score input lacks %s: %s", k, b)
		}
	}
	for i := range hashes {
		if len(hashes[i]) != 64 || (i > 0 && hashes[i] == hashes[i-1]) {
			t.Fatalf("input hashes %v", hashes)
		}
	}
}

func TestCompleteRejectsNonObjectOutput(t *testing.T) {
	e := newEnv(t)
	p := e.production(t, e.user(t, "editor"))
	id := e.enqueue(t, p, "ingest")
	c := e.claim(t)
	for _, out := range []string{``, `null`, `[]`, `"x"`, `{bad`} {
		if err := e.svc.Complete(context.Background(), id, CompleteInput{LeaseToken: c.LeaseToken, Output: json.RawMessage(out)}); !errors.Is(err, ErrInvalid) {
			t.Errorf("output %q: want invalid, got %v", out, err)
		}
	}
}

func TestRenderCompletionDoesNotTouchProduction(t *testing.T) {
	e := newEnv(t)
	p := e.production(t, e.user(t, "editor"))
	e.exec(t, `UPDATE productions SET status='needs_editing' WHERE id=$1::uuid`, p.ID)
	id := e.enqueue(t, p, "render_preview")
	c := e.claim(t)
	if err := e.svc.Complete(context.Background(), id, CompleteInput{LeaseToken: c.LeaseToken, Output: previewOutput(p, c.InputHash)}); err != nil {
		t.Fatal(err)
	}
	if st, _ := e.productionStatus(t, p.ID); st != "needs_editing" {
		t.Fatalf("production %s", st)
	}
	if n := e.count(t, `SELECT count(*) FROM jobs`); n != 1 {
		t.Fatalf("render completion enqueued jobs: %d", n)
	}
}

func TestCancelActivePipelineJobCancelsProduction(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	ed := e.user(t, "editor")
	p := e.production(t, ed)
	id := e.enqueue(t, p, "ingest")
	c := e.claim(t)
	j, err := e.svc.Cancel(ctx, ed, id)
	if err != nil || j.Status != "cancelled" {
		t.Fatalf("cancel %+v %v", j, err)
	}
	r := e.job(t, id)
	if r.Status != "cancelled" || r.LeaseHash != nil || r.LeaseOwner != nil || r.LeaseExpiry != nil || r.Completed == nil {
		t.Fatalf("row %+v", r)
	}
	if st, _ := e.productionStatus(t, p.ID); st != "cancelled" {
		t.Fatalf("production %s", st)
	}
	_, err = e.svc.Heartbeat(ctx, id, c.LeaseToken)
	wantLeaseLost(t, "heartbeat after cancel", err)
	err = e.svc.Complete(ctx, id, CompleteInput{LeaseToken: c.LeaseToken, Output: json.RawMessage(`{}`)})
	wantLeaseLost(t, "complete after cancel", err)
	if _, err := e.svc.Cancel(ctx, ed, id); !errors.Is(err, ErrConflict) {
		t.Fatalf("second cancel: %v", err)
	}
}

func TestCancelPreviewKeepsProductionStatus(t *testing.T) {
	e := newEnv(t)
	ed := e.user(t, "editor")
	p := e.production(t, ed)
	e.exec(t, `UPDATE productions SET status='needs_editing' WHERE id=$1::uuid`, p.ID)
	id := e.enqueue(t, p, "render_preview")
	if _, err := e.svc.Cancel(context.Background(), ed, id); err != nil {
		t.Fatal(err)
	}
	if e.job(t, id).Status != "cancelled" {
		t.Fatal("preview not cancelled")
	}
	if st, _ := e.productionStatus(t, p.ID); st != "needs_editing" {
		t.Fatalf("production %s", st)
	}
}

func TestManualRetryRequeuesSameFailedRow(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	ed := e.user(t, "editor")
	p := e.production(t, ed)
	id := e.enqueue(t, p, "ingest")
	c := e.claim(t)
	if _, err := e.svc.Fail(ctx, id, FailInput{LeaseToken: c.LeaseToken, Code: "unsupported_media", Message: "bad"}); err != nil {
		t.Fatal(err)
	}
	j, err := e.svc.Retry(ctx, ed, id)
	if err != nil || j.ID != id || j.Status != "queued" {
		t.Fatalf("retry %+v %v", j, err)
	}
	r := e.job(t, id)
	if r.Status != "queued" || r.Attempts != 0 || r.Error != nil || r.Output != nil || r.LeaseHash != nil || r.Completed != nil || r.Progress != 0 || r.AvailableIn > 0.5 {
		t.Fatalf("retried row %+v", r)
	}
	if st, le := e.productionStatus(t, p.ID); st != "processing" || le != nil {
		t.Fatalf("production %s %v", st, le)
	}
	if n := e.count(t, `SELECT count(*) FROM jobs`); n != 1 {
		t.Fatalf("retry inserted a job: %d", n)
	}
	again := e.claim(t)
	if again.ID != id || again.Attempt != 1 {
		t.Fatalf("claim after retry %+v", again)
	}
	_, err = e.svc.Heartbeat(ctx, id, c.LeaseToken)
	wantLeaseLost(t, "token from before retry", err)
}

func TestRetryOnlyFailedJobs(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	ed := e.user(t, "editor")
	p := e.production(t, ed)
	queued := e.enqueue(t, p, "render_preview")
	if _, err := e.svc.Retry(ctx, ed, queued); !errors.Is(err, ErrConflict) {
		t.Fatalf("retry queued: %v", err)
	}
	if _, err := e.svc.Cancel(ctx, ed, queued); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Retry(ctx, ed, queued); !errors.Is(err, ErrConflict) {
		t.Fatalf("retry cancelled: %v", err)
	}
	id := e.enqueue(t, p, "ingest")
	c := e.claim(t)
	if err := e.svc.Complete(ctx, id, CompleteInput{LeaseToken: c.LeaseToken, Output: ingestOutput(p.ID, p.SHA, 2000)}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Retry(ctx, ed, id); !errors.Is(err, ErrConflict) {
		t.Fatalf("retry succeeded: %v", err)
	}
}

func TestRetryRefusesWhenSameInputIsAlreadyActive(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	ed := e.user(t, "editor")
	p := e.production(t, ed)
	e.exec(t, `UPDATE productions SET status='needs_editing' WHERE id=$1::uuid`, p.ID)
	id := e.enqueue(t, p, "render_preview")
	c := e.claim(t)
	if _, err := e.svc.Fail(ctx, id, FailInput{LeaseToken: c.LeaseToken, Code: "x", Message: "x"}); err != nil {
		t.Fatal(err)
	}
	// a new active job for the same idempotency key
	e.exec(t, `INSERT INTO jobs (production_id, kind, input_hash, input) SELECT production_id, kind, input_hash, input FROM jobs WHERE id=$1::uuid`, id)
	if _, err := e.svc.Retry(ctx, ed, id); !errors.Is(err, ErrConflict) || codeOf(err) != "already_active" {
		t.Fatalf("want already_active, got %v", err)
	}
	if e.job(t, id).Status != "failed" {
		t.Fatal("failed history row was modified")
	}
}

// A newer pipeline job (even an identical active one) makes an older failed
// pipeline row stale.
func TestRetryRefusesPipelineJobSupersededByNewerJob(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	ed := e.user(t, "editor")
	p := e.production(t, ed)
	id := e.enqueue(t, p, "ingest")
	c := e.claim(t)
	if _, err := e.svc.Fail(ctx, id, FailInput{LeaseToken: c.LeaseToken, Code: "x", Message: "x"}); err != nil {
		t.Fatal(err)
	}
	e.exec(t, `INSERT INTO jobs (production_id, kind, input_hash, input) SELECT production_id, kind, input_hash, input FROM jobs WHERE id=$1::uuid`, id)
	if _, err := e.svc.Retry(ctx, ed, id); !errors.Is(err, ErrConflict) || codeOf(err) != "stale_job" {
		t.Fatalf("want stale_job, got %v", err)
	}
	if e.job(t, id).Status != "failed" {
		t.Fatal("failed history row was modified")
	}
	if st, _ := e.productionStatus(t, p.ID); st != "failed" {
		t.Fatalf("production %s", st)
	}
}

func TestRetryRefusesWhenSourceWasDetached(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	ed := e.user(t, "editor")
	p := e.production(t, ed)
	id := e.enqueue(t, p, "ingest")
	c := e.claim(t)
	if _, err := e.svc.Fail(ctx, id, FailInput{LeaseToken: c.LeaseToken, Code: "x", Message: "x"}); err != nil {
		t.Fatal(err)
	}
	e.exec(t, `UPDATE sources SET deleted_at = now() WHERE production_id=$1::uuid`, p.ID)
	e.exec(t, `UPDATE productions SET source_id = NULL WHERE id=$1::uuid`, p.ID)
	if _, err := e.svc.Retry(ctx, ed, id); !errors.Is(err, ErrConflict) || codeOf(err) != "source_changed" {
		t.Fatalf("want source_changed, got %v", err)
	}
	// After a real detach the production is back to uploaded.
	e.exec(t, `UPDATE productions SET status='uploaded' WHERE id=$1::uuid`, p.ID)
	if _, err := e.svc.Retry(ctx, ed, id); !errors.Is(err, ErrConflict) || codeOf(err) != "invalid_production_state" {
		t.Fatalf("want invalid_production_state, got %v", err)
	}
	if e.job(t, id).Status != "failed" {
		t.Fatal("failed row was modified")
	}
}

// A failed pipeline job is retryable only while its production is failed.
func TestRetryRequiresFailedProduction(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	ed := e.user(t, "editor")
	for _, st := range []string{"published", "needs_editing", "processing", "cancelled", "rendering", "uploaded"} {
		p := e.production(t, ed)
		id := e.enqueue(t, p, "transcribe_score")
		c := e.claim(t)
		if _, err := e.svc.Fail(ctx, id, FailInput{LeaseToken: c.LeaseToken, Code: "x", Message: "x"}); err != nil {
			t.Fatal(err)
		}
		e.exec(t, `UPDATE productions SET status=$2::production_status WHERE id=$1::uuid`, p.ID, st)
		if _, err := e.svc.Retry(ctx, ed, id); !errors.Is(err, ErrConflict) || codeOf(err) != "invalid_production_state" {
			t.Fatalf("%s: want invalid_production_state, got %v", st, err)
		}
		if got, _ := e.productionStatus(t, p.ID); got != st {
			t.Fatalf("%s: production changed to %s", st, got)
		}
		if e.job(t, id).Status != "failed" {
			t.Fatalf("%s: failed row was modified", st)
		}
	}
}

// The latest failed stage of the current chain still retries normally.
func TestRetryLatestFailedStageOfCurrentChain(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	ed := e.user(t, "editor")
	p := e.production(t, ed)
	e.enqueue(t, p, "ingest")
	c := e.claim(t)
	if err := e.svc.Complete(ctx, c.ID, CompleteInput{LeaseToken: c.LeaseToken, Output: ingestOutput(p.ID, p.SHA, 1000)}); err != nil {
		t.Fatal(err)
	}
	sep := e.claim(t)
	if sep.Kind != "separate" {
		t.Fatalf("claimed %s", sep.Kind)
	}
	if _, err := e.svc.Fail(ctx, sep.ID, FailInput{LeaseToken: sep.LeaseToken, Code: "oom", Message: "out of memory"}); err != nil {
		t.Fatal(err)
	}
	j, err := e.svc.Retry(ctx, ed, sep.ID)
	if err != nil || j.ID != sep.ID || j.Status != "queued" {
		t.Fatalf("retry %+v %v", j, err)
	}
	if st, _ := e.productionStatus(t, p.ID); st != "processing" {
		t.Fatalf("production %s", st)
	}
	if n := e.count(t, `SELECT count(*) FROM jobs WHERE production_id=$1::uuid AND kind IN ('ingest','separate','transcribe_lyrics','transcribe_score')`, p.ID); n != 2 {
		t.Fatalf("pipeline jobs %d", n)
	}
}

func TestStaffAuthorizationFollowsProductionOwnership(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	owner := e.user(t, "editor")
	stranger := e.user(t, "editor")
	admin := e.user(t, "admin")
	p := e.production(t, owner)
	id := e.enqueue(t, p, "render_preview")

	for _, u := range []auth.User{owner, admin} {
		list, err := e.svc.List(ctx, u, p.ID)
		if err != nil || len(list) != 1 || list[0].ID != id || list[0].Kind != "render_preview" || list[0].Status != "queued" {
			t.Fatalf("%s list %+v %v", u.Role, list, err)
		}
	}
	if _, err := e.svc.List(ctx, stranger, p.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("stranger list: %v", err)
	}
	if _, err := e.svc.Cancel(ctx, stranger, id); !errors.Is(err, ErrNotFound) {
		t.Fatalf("stranger cancel: %v", err)
	}
	if _, err := e.svc.Retry(ctx, stranger, id); !errors.Is(err, ErrNotFound) {
		t.Fatalf("stranger retry: %v", err)
	}
	if e.job(t, id).Status != "queued" {
		t.Fatal("stranger changed job")
	}
	if _, err := e.svc.List(ctx, owner, "not-a-uuid"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("malformed production: %v", err)
	}
	if _, err := e.svc.List(ctx, owner, ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("missing production: %v", err)
	}
	if _, err := e.svc.List(ctx, auth.User{ID: owner.ID, Role: "viewer"}, p.ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("non-staff: %v", err)
	}
	if _, err := e.svc.Cancel(ctx, admin, id); err != nil {
		t.Fatalf("admin cancel: %v", err)
	}
}

func TestListedJobsNeverExposeLeaseSecrets(t *testing.T) {
	e := newEnv(t)
	ed := e.user(t, "editor")
	p := e.production(t, ed)
	e.enqueue(t, p, "ingest")
	c := e.claim(t)
	list, err := e.svc.List(context.Background(), ed, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(list)
	if strings.Contains(string(b), c.LeaseToken) || strings.Contains(string(b), "lease_token") {
		t.Fatalf("listing leaks lease secrets: %s", b)
	}
	if !strings.Contains(string(b), `"attempts":1`) || !strings.Contains(string(b), `"status":"leased"`) {
		t.Fatalf("listing %s", b)
	}
}

func TestSignAllowsOnlyLeasedProductionKeys(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	ed := e.user(t, "editor")
	p := e.production(t, ed)
	other := e.production(t, ed)
	id := e.enqueue(t, p, "ingest")
	c := e.claim(t)
	working := "productions/" + p.ID + "/working/ingest/" + p.SHA + "/working.wav"

	req, err := e.svc.Sign(ctx, SignInput{JobID: id, LeaseToken: c.LeaseToken, Key: p.SourceKey, Operation: "GET"})
	if err != nil || req.Method != "GET" || req.URL == "" {
		t.Fatalf("sign source GET %+v %v", req, err)
	}
	if _, err := e.svc.Sign(ctx, SignInput{JobID: id, LeaseToken: c.LeaseToken, Key: working, Operation: "GET"}); err != nil {
		t.Fatalf("sign working GET: %v", err)
	}
	if _, err := e.svc.Sign(ctx, SignInput{JobID: id, LeaseToken: c.LeaseToken, Key: working, Operation: "PUT", ContentType: "audio/wav", Size: 1024}); err != nil {
		t.Fatalf("sign working PUT: %v", err)
	}
	for _, call := range e.signer.calls {
		if call.aud != storage.Internal || call.ttl <= 0 || call.ttl > 15*time.Minute {
			t.Fatalf("sign call %+v must use the internal endpoint with a bounded ttl", call)
		}
	}
	if last := e.signer.calls[len(e.signer.calls)-1]; last.contentType != "audio/wav" || last.size != 1024 {
		t.Fatalf("put metadata %+v", last)
	}
	before := len(e.signer.calls)
	denied := []SignInput{
		{Key: other.SourceKey, Operation: "GET"},
		{Key: "productions/" + other.ID + "/working/ingest/x.wav", Operation: "GET"},
		{Key: "sources/" + p.ID + "/uploads/" + "11111111-1111-4111-8111-111111111111", Operation: "GET"},
		{Key: "sources/" + p.ID + "/" + strings.Repeat("cd", 32), Operation: "GET"},
		{Key: "productions/" + p.ID + "/working/../../sources/" + other.ID + "/x", Operation: "GET"},
		{Key: "productions/" + p.ID + "/working/a/../../b", Operation: "PUT", ContentType: "audio/wav", Size: 1},
		{Key: "productions/" + p.ID + "/packages/1/manifest.json", Operation: "PUT", ContentType: "application/json", Size: 1},
		{Key: p.SourceKey, Operation: "PUT", ContentType: "audio/mpeg", Size: 10},
		{Key: "deletion/anything", Operation: "GET"},
		{Key: "", Operation: "GET"},
	}
	for _, in := range denied {
		in.JobID, in.LeaseToken = id, c.LeaseToken
		if _, err := e.svc.Sign(ctx, in); !errors.Is(err, ErrForbidden) && !errors.Is(err, ErrInvalid) {
			t.Errorf("%s %s: want rejection, got %v", in.Operation, in.Key, err)
		}
	}
	for _, in := range []SignInput{
		{Key: working, Operation: "DELETE"},
		{Key: working, Operation: "PUT", ContentType: "", Size: 1},
		{Key: working, Operation: "PUT", ContentType: "audio/wav", Size: 0},
	} {
		in.JobID, in.LeaseToken = id, c.LeaseToken
		if _, err := e.svc.Sign(ctx, in); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v: want invalid, got %v", in, err)
		}
	}
	_, err = e.svc.Sign(ctx, SignInput{JobID: id, LeaseToken: "stale", Key: working, Operation: "GET"})
	wantLeaseLost(t, "sign with wrong token", err)
	if len(e.signer.calls) != before {
		t.Fatalf("rejected requests reached the signer: %+v", e.signer.calls[before:])
	}
}

func TestReaperStopsWithContext(t *testing.T) {
	e := newEnv(t)
	p := e.production(t, e.user(t, "editor"))
	id := e.enqueue(t, p, "ingest")
	e.claim(t)
	e.expire(t, id)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		e.svc.RunReaper(ctx, 20*time.Millisecond)
		close(done)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for e.job(t, id).Status != "queued" {
		if time.Now().After(deadline) {
			t.Fatal("reaper did not requeue the expired lease")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("reaper did not stop after context cancellation")
	}
}
