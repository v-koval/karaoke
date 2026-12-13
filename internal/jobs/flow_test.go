package jobs

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"karaoke/internal/auth"
	"karaoke/internal/database"
	"karaoke/internal/productions"
	"karaoke/internal/storage"
	"karaoke/migrations"
)

func base64Decode(s string) ([]byte, error) { return base64.RawURLEncoding.DecodeString(s) }

// memStore is an in-memory productions.ObjectStore: the production service
// runs unmodified against real PostgreSQL while S3 is simulated.
type memStore struct {
	mu      sync.Mutex
	objects map[string][]byte
	types   map[string]string
}

func newMemStore() *memStore {
	return &memStore{objects: map[string][]byte{}, types: map[string]string{}}
}

func (m *memStore) put(key, ct string, b []byte) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.objects[key], m.types[key] = b, ct
}

func (m *memStore) Put(_ context.Context, key, ct string, b []byte) error {
	m.put(key, ct, append([]byte(nil), b...))
	return nil
}

func (m *memStore) PresignPut(_ context.Context, _ storage.Audience, key, ct string, size int64, ttl time.Duration) (storage.PresignedRequest, error) {
	return storage.PresignedRequest{Method: "PUT", URL: "mem://" + key, Headers: map[string]string{"Content-Type": ct}, ExpiresAt: time.Now().Add(ttl)}, nil
}

func (m *memStore) PresignGet(_ context.Context, _ storage.Audience, key string, ttl time.Duration) (storage.PresignedRequest, error) {
	return storage.PresignedRequest{Method: "GET", URL: "mem://" + key, ExpiresAt: time.Now().Add(ttl)}, nil
}

func (m *memStore) Head(_ context.Context, key string) (storage.ObjectInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.objects[key]
	if !ok {
		return storage.ObjectInfo{}, storage.ErrNotFound
	}
	return storage.ObjectInfo{Size: int64(len(b)), ContentType: m.types[key], ETag: sha(string(b))}, nil
}

func (m *memStore) StreamSHA256(_ context.Context, key, _ string) (storage.Digest, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.objects[key]
	if !ok {
		return storage.Digest{}, storage.ErrNotFound
	}
	return storage.Digest{SHA256: sha(string(b)), Size: int64(len(b))}, nil
}

func (m *memStore) Copy(_ context.Context, src, dst, _ string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.objects[dst], m.types[dst] = m.objects[src], m.types[src]
	return nil
}

func (m *memStore) Open(_ context.Context, key, _ string) (io.ReadCloser, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.objects[key]
	if !ok {
		return nil, storage.ErrNotFound
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}

func (m *memStore) Delete(_ context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.objects, key)
	return nil
}

type flow struct {
	*env
	prods *productions.Service
	store *memStore
}

func newFlow(t *testing.T) *flow {
	e := newEnv(t)
	st := newMemStore()
	return &flow{env: e, store: st, prods: productions.NewService(productions.NewRepository(e.pool), st, productions.Options{MaxSourceBytes: 1 << 20})}
}

// attach runs the real source-upload/source-complete workflow.
func (f *flow) attach(t *testing.T, u auth.User, body []byte) (productions.Production, productions.CompleteResult) {
	t.Helper()
	ctx := context.Background()
	p, err := f.prods.Create(ctx, u, productions.CreateInput{Title: "Song", Language: "ru"})
	if err != nil {
		t.Fatal(err)
	}
	tk, err := f.prods.RequestUpload(ctx, u, p.ID, productions.UploadRequest{Filename: "song.mp3", ContentType: "audio/mpeg", Size: int64(len(body))})
	if err != nil {
		t.Fatal(err)
	}
	f.store.put(tk.Key, "audio/mpeg", body)
	res, err := f.prods.CompleteUpload(ctx, u, p.ID, tk.Key)
	if err != nil || !res.Created {
		t.Fatalf("source-complete %+v %v", res, err)
	}
	return p, res
}

func TestSourceCompleteToSeparateJobEndToEnd(t *testing.T) {
	f := newFlow(t)
	ctx := context.Background()
	ed := f.user(t, "editor")
	body := []byte("immutable source bytes")
	p, res := f.attach(t, ed, body)
	finalKey := "sources/" + p.ID + "/" + sha(string(body))
	if res.Source.StorageKey != finalKey {
		t.Fatalf("source key %s", res.Source.StorageKey)
	}

	c := f.claim(t)
	if c.ID != res.Job.ID || c.Kind != "ingest" {
		t.Fatalf("claim %+v", c)
	}
	var in map[string]any
	if err := json.Unmarshal(c.Input, &in); err != nil || in["source_key"] != finalKey || len(in) != 1 {
		t.Fatalf("ingest input %s must reference only the immutable source key %s", c.Input, finalKey)
	}
	if strings.Contains(string(c.Input), "/uploads/") {
		t.Fatalf("input references the mutable upload key: %s", c.Input)
	}
	if _, err := f.svc.Sign(ctx, SignInput{JobID: c.ID, LeaseToken: c.LeaseToken, Key: finalKey, Operation: "GET"}); err != nil {
		t.Fatalf("worker cannot sign its input: %v", err)
	}
	wav := "productions/" + p.ID + "/working/ingest/" + sha(string(body)) + "/working.wav"
	if err := f.svc.Checkpoint(ctx, c.ID, CheckpointInput{LeaseToken: c.LeaseToken, Progress: 50,
		Assets: []AssetInput{{Kind: "normalized_audio", StorageKey: wav, MIME: "audio/wav", SizeBytes: 88200, SHA256: sha("wav")}}}); err != nil {
		t.Fatal(err)
	}
	out, _ := json.Marshal(map[string]any{"working_wav": map[string]any{"kind": "normalized_audio", "storage_key": wav, "mime": "audio/wav", "size_bytes": 88200, "sha256": sha("wav")},
		"duration_ms": 2000, "media_kind": "audio", "technical": map[string]any{"format_name": "mp3"}})
	if err := f.svc.Complete(ctx, c.ID, CompleteInput{LeaseToken: c.LeaseToken, Output: out}); err != nil {
		t.Fatal(err)
	}
	if n := f.count(t, `SELECT count(*) FROM jobs WHERE production_id=$1::uuid AND kind='separate'`, p.ID); n != 1 {
		t.Fatalf("separate jobs %d", n)
	}
	if n := f.count(t, `SELECT count(*) FROM jobs WHERE production_id=$1::uuid AND kind='separate' AND status='queued' AND input->>'source_key'=$2 AND input->'ingest'->'working_wav'->>'storage_key'=$3`, p.ID, finalKey, wav); n != 1 {
		t.Fatal("separate job input does not carry the source key and ingest output")
	}
	if n := f.count(t, `SELECT count(*) FROM assets WHERE production_id=$1::uuid AND storage_key=$2`, p.ID, wav); n != 1 {
		t.Fatal("checkpoint asset missing")
	}
	got, _ := f.prods.Get(ctx, ed, p.ID)
	if got.Status != "processing" {
		t.Fatalf("production %s", got.Status)
	}
}

func TestDetachedSourceRejectsOldLeaseEverywhere(t *testing.T) {
	f := newFlow(t)
	ctx := context.Background()
	ed := f.user(t, "editor")
	admin := f.user(t, "admin")
	p, _ := f.attach(t, ed, []byte("detach me please"))
	c := f.claim(t)
	if _, err := f.prods.DeleteSource(ctx, admin, p.ID); err != nil {
		t.Fatal(err)
	}
	r := f.job(t, c.ID)
	if r.Status != "cancelled" || r.LeaseHash != nil {
		t.Fatalf("detach did not cancel job %+v", r)
	}
	_, err := f.svc.Heartbeat(ctx, c.ID, c.LeaseToken)
	wantLeaseLost(t, "heartbeat", err)
	err = f.svc.Checkpoint(ctx, c.ID, CheckpointInput{LeaseToken: c.LeaseToken, Progress: 5})
	wantLeaseLost(t, "checkpoint", err)
	err = f.svc.Complete(ctx, c.ID, CompleteInput{LeaseToken: c.LeaseToken, Output: json.RawMessage(`{}`)})
	wantLeaseLost(t, "complete", err)
	_, err = f.svc.Fail(ctx, c.ID, FailInput{LeaseToken: c.LeaseToken, Code: "x", Message: "x"})
	wantLeaseLost(t, "fail", err)
	_, err = f.svc.Sign(ctx, SignInput{JobID: c.ID, LeaseToken: c.LeaseToken, Key: "sources/" + p.ID + "/" + sha("detach me please"), Operation: "GET"})
	wantLeaseLost(t, "sign", err)
	if n := f.count(t, `SELECT count(*) FROM jobs WHERE production_id=$1::uuid AND kind='separate'`, p.ID); n != 0 {
		t.Fatal("stale lease advanced the pipeline")
	}
	got, _ := f.prods.Get(ctx, admin, p.ID)
	if got.Status != "uploaded" {
		t.Fatalf("production %s", got.Status)
	}
}

// Regression: an old failed ingest must not be revivable after the source was
// deleted and identical bytes re-attached (same immutable key) and the new
// chain finished.
func TestStaleRetryAfterIdenticalReattachIsRejected(t *testing.T) {
	f := newFlow(t)
	ctx := context.Background()
	ed := f.user(t, "editor")
	admin := f.user(t, "admin")
	body := []byte("same bytes twice")
	p, first := f.attach(t, ed, body)
	c := f.claim(t)
	if c.ID != first.Job.ID {
		t.Fatalf("claim %+v", c)
	}
	if _, err := f.svc.Fail(ctx, c.ID, FailInput{LeaseToken: c.LeaseToken, Code: "unsupported_media", Message: "bad"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.prods.DeleteSource(ctx, admin, p.ID); err != nil {
		t.Fatal(err)
	}
	tk, err := f.prods.RequestUpload(ctx, ed, p.ID, productions.UploadRequest{Filename: "song.mp3", ContentType: "audio/mpeg", Size: int64(len(body))})
	if err != nil {
		t.Fatal(err)
	}
	f.store.put(tk.Key, "audio/mpeg", body)
	second, err := f.prods.CompleteUpload(ctx, ed, p.ID, tk.Key)
	if err != nil || !second.Created || second.Job.ID == first.Job.ID || second.Source.StorageKey != first.Source.StorageKey {
		t.Fatalf("reattach %+v %v", second, err)
	}
	for _, kind := range []string{"ingest", "separate", "transcribe_lyrics", "transcribe_score"} {
		j := f.claim(t)
		if j.Kind != kind {
			t.Fatalf("claimed %s, want %s", j.Kind, kind)
		}
		if err := f.svc.Complete(ctx, j.ID, CompleteInput{LeaseToken: j.LeaseToken, Output: f.stageOutput(t, prod{ID: p.ID, SHA: sha(string(body))}, j)}); err != nil {
			t.Fatal(err)
		}
	}
	if got, _ := f.prods.Get(ctx, ed, p.ID); got.Status != "needs_editing" {
		t.Fatalf("production %s", got.Status)
	}
	pipeline := `SELECT count(*) FROM jobs WHERE production_id=$1::uuid AND kind IN ('ingest','separate','transcribe_lyrics','transcribe_score')`
	before := f.count(t, pipeline, p.ID)

	_, err = f.svc.Retry(ctx, ed, first.Job.ID)
	if !errors.Is(err, ErrConflict) || (codeOf(err) != "stale_job" && codeOf(err) != "invalid_production_state") {
		t.Fatalf("stale retry: want 409 stale_job/invalid_production_state, got %v", err)
	}
	if got, _ := f.prods.Get(ctx, ed, p.ID); got.Status != "needs_editing" {
		t.Fatalf("stale retry changed production to %s", got.Status)
	}
	if r := f.job(t, first.Job.ID); r.Status != "failed" {
		t.Fatalf("stale row revived: %+v", r)
	}
	if n := f.count(t, `SELECT count(*) FROM jobs WHERE production_id=$1::uuid AND status IN ('queued','leased')`, p.ID); n != 0 {
		t.Fatalf("%d active jobs after stale retry", n)
	}
	if after := f.count(t, pipeline, p.ID); after != before {
		t.Fatalf("pipeline jobs %d -> %d", before, after)
	}
	// Even if the production status were failed, the newer chain makes the old row stale.
	f.exec(t, `UPDATE productions SET status='failed' WHERE id=$1::uuid`, p.ID)
	if _, err := f.svc.Retry(ctx, ed, first.Job.ID); !errors.Is(err, ErrConflict) || codeOf(err) != "stale_job" {
		t.Fatalf("want stale_job, got %v", err)
	}
	if got, _ := f.prods.Get(ctx, ed, p.ID); got.Status != "failed" {
		t.Fatalf("production %s", got.Status)
	}
}

// TestInputMigrationDownUp checks 000004 on its own scratch database:
// existing jobs survive the upgrade, ingest jobs get their immutable source
// key back-filled, other jobs default to {}, and Down removes the column.
func TestInputMigrationDownUp(t *testing.T) {
	base := os.Getenv("KARAOKE_TEST_DATABASE_URL")
	if base == "" {
		t.Skip("KARAOKE_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	dbURL, drop, err := scratchDatabase(ctx, base, "karaoke_jobs_mig_")
	if err != nil {
		t.Fatal(err)
	}
	defer drop()
	db, err := sql.Open("pgx", dbURL)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	goose.SetBaseFS(migrations.FS)
	if err := goose.SetDialect("postgres"); err != nil {
		t.Fatal(err)
	}
	if err := goose.UpToContext(ctx, db, ".", 3); err != nil {
		t.Fatal(err)
	}
	var uid, pidv string
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(db.QueryRowContext(ctx, `INSERT INTO users (email, password_hash, role) VALUES ('m@x.example', 'x', 'admin') RETURNING id::text`).Scan(&uid))
	must(db.QueryRowContext(ctx, `INSERT INTO productions (title, language, created_by) VALUES ('t','en',$1::uuid) RETURNING id::text`, uid).Scan(&pidv))
	h := strings.Repeat("ef", 32)
	_, err = db.ExecContext(ctx, `INSERT INTO jobs (production_id, kind, input_hash, status) VALUES ($1::uuid,'ingest',$2,'succeeded'), ($1::uuid,'render_preview',$2,'queued')`, pidv, h)
	must(err)

	must(database.Up(ctx, dbURL))
	var ingestKey, previewInput string
	must(db.QueryRowContext(ctx, `SELECT input->>'source_key' FROM jobs WHERE kind='ingest'`).Scan(&ingestKey))
	must(db.QueryRowContext(ctx, `SELECT input::text FROM jobs WHERE kind='render_preview'`).Scan(&previewInput))
	if ingestKey != "sources/"+pidv+"/"+h || previewInput != "{}" {
		t.Fatalf("backfill: ingest %q preview %q", ingestKey, previewInput)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO jobs (production_id, kind, input_hash, input) VALUES ($1::uuid,'separate','x','[]')`, pidv); err == nil {
		t.Fatal("non-object input accepted")
	}

	must(goose.DownToContext(ctx, db, ".", 3))
	var has bool
	must(db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_name='jobs' AND column_name='input')`).Scan(&has))
	if has {
		t.Fatal("down did not drop jobs.input")
	}
	var n int
	must(db.QueryRowContext(ctx, `SELECT count(*) FROM jobs`).Scan(&n))
	if n != 2 {
		t.Fatalf("down lost jobs: %d", n)
	}
	must(database.Up(ctx, dbURL))
}

// TestSignedWorkerURLsAgainstMinIO round-trips a working object through real
// presigned internal URLs. It needs KARAOKE_TEST_S3_ENDPOINT as well.
func TestSignedWorkerURLsAgainstMinIO(t *testing.T) {
	s3URL := os.Getenv("KARAOKE_TEST_S3_ENDPOINT")
	if s3URL == "" {
		t.Skip("KARAOKE_TEST_S3_ENDPOINT not set")
	}
	get := func(k, def string) string {
		if v := os.Getenv(k); v != "" {
			return v
		}
		return def
	}
	st, err := storage.New(storage.Config{Endpoint: s3URL, PublicEndpoint: "http://public.invalid:1", Region: "us-east-1",
		Bucket: get("KARAOKE_TEST_S3_BUCKET", "karaoke-test"), AccessKey: get("KARAOKE_TEST_S3_ACCESS_KEY", "karaoke"),
		SecretKey: get("KARAOKE_TEST_S3_SECRET_KEY", "karaoke-local-only")})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := st.EnsureBucket(ctx); err != nil {
		t.Fatal(err)
	}
	e := newEnv(t)
	svc := NewService(e.repo, st, Options{})
	p := e.production(t, e.user(t, "editor"))
	id := e.enqueue(t, p, "ingest")
	c, ok, err := svc.Claim(ctx, "w", allKinds)
	if err != nil || !ok || c.ID != id {
		t.Fatalf("claim %+v %v %v", c, ok, err)
	}
	key := WorkingPrefix(p.ID) + "ingest/" + p.SHA + "/working.wav"
	t.Cleanup(func() { _ = st.Delete(context.Background(), key) })
	body := []byte("worker-written-bytes")
	put, err := svc.Sign(ctx, SignInput{JobID: id, LeaseToken: c.LeaseToken, Key: key, Operation: "PUT", ContentType: "audio/wav", Size: int64(len(body))})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(put.URL, "public.invalid") || strings.Contains(put.URL, "karaoke-local-only") {
		t.Fatalf("worker URL must use the internal endpoint and never embed the secret: %s", put.URL)
	}
	req, _ := http.NewRequest(put.Method, put.URL, bytes.NewReader(body))
	for k, v := range put.Headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("PUT %v %v", resp, err)
	}
	resp.Body.Close()
	g, err := svc.Sign(ctx, SignInput{JobID: id, LeaseToken: c.LeaseToken, Key: key, Operation: "GET"})
	if err != nil {
		t.Fatal(err)
	}
	resp, err = http.Get(g.URL)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !bytes.Equal(got, body) {
		t.Fatalf("GET %d %q", resp.StatusCode, got)
	}
	if until := time.Until(g.ExpiresAt); until <= 0 || until > SignTTL+time.Minute {
		t.Fatalf("expiry not bounded: %v", until)
	}
}

// TestScoreDraftsFromMinIOAreContractValidated completes a transcribe_score
// job whose drafts live in real MinIO, read back through the internal S3
// client and validated by the default (full Go contract) validator. A draft
// with NUL text is a 422 with its field path and writes nothing; the corrected
// draft becomes revision 1.
func TestScoreDraftsFromMinIOAreContractValidated(t *testing.T) {
	s3URL := os.Getenv("KARAOKE_TEST_S3_ENDPOINT")
	if s3URL == "" {
		t.Skip("KARAOKE_TEST_S3_ENDPOINT not set")
	}
	get := func(k, def string) string {
		if v := os.Getenv(k); v != "" {
			return v
		}
		return def
	}
	st, err := storage.New(storage.Config{Endpoint: s3URL, PublicEndpoint: s3URL, Region: "us-east-1",
		Bucket: get("KARAOKE_TEST_S3_BUCKET", "karaoke-test"), AccessKey: get("KARAOKE_TEST_S3_ACCESS_KEY", "karaoke"),
		SecretKey: get("KARAOKE_TEST_S3_SECRET_KEY", "karaoke-local-only")})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := st.EnsureBucket(ctx); err != nil {
		t.Fatal(err)
	}
	e := newEnv(t)
	svc := NewService(e.repo, st, Options{})
	p := e.production(t, e.user(t, "editor"))
	put := func(rel, kind string, body []byte) AssetInput {
		t.Helper()
		key := WorkingPrefix(p.ID) + rel
		t.Cleanup(func() { _ = st.Delete(context.Background(), key) })
		req, err := st.PresignPut(ctx, storage.Internal, key, "application/json", int64(len(body)), time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		hr, _ := http.NewRequest(req.Method, req.URL, bytes.NewReader(body))
		for k, v := range req.Headers {
			hr.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(hr)
		if err != nil || resp.StatusCode != 200 {
			t.Fatalf("PUT %s: %v %v", key, resp, err)
		}
		resp.Body.Close()
		return AssetInput{Kind: kind, StorageKey: key, MIME: "application/json", SizeBytes: int64(len(body)), SHA256: sha(string(body))}
	}
	lyricsArt := put("transcribe_lyrics/"+randHex(32)+"/lyrics.json", "lyrics", testLyrics("Hello"))
	input, _ := json.Marshal(map[string]any{"source_key": p.SourceKey, "transcribe_lyrics": map[string]any{"lyrics": lyricsArt, "language": "en"}})
	var id string
	if err := e.pool.QueryRow(ctx, `INSERT INTO jobs (production_id, kind, input_hash, input) VALUES ($1::uuid, 'transcribe_score', $2, $3) RETURNING id::text`,
		p.ID, randHex(32), input).Scan(&id); err != nil {
		t.Fatal(err)
	}
	c, ok, err := svc.Claim(ctx, "w", allKinds)
	if err != nil || !ok || c.ID != id {
		t.Fatalf("claim %+v %v %v", c, ok, err)
	}
	output := func(name string, score []byte) json.RawMessage {
		dir := "transcribe_score/" + c.InputHash + "/"
		s := put(dir+name, "score", score)
		m := put(dir+name+".mid", "midi", []byte("MThd"))
		x := put(dir+name+".musicxml", "musicxml", []byte("<?xml?>"))
		b, _ := json.Marshal(map[string]any{"score": s, "midi": m, "musicxml": x})
		return b
	}
	nul := []byte(strings.Replace(string(testScore(60)), `"name":"Bass"`, `"name":"Ba\u0000ss"`, 1))
	err = svc.Complete(ctx, id, CompleteInput{LeaseToken: c.LeaseToken, Output: output("bad.json", nul)})
	var je *Error
	if !errors.As(err, &je) || je.Code != "invalid_output" || len(je.Fields) == 0 || je.Fields[0].Path != "$.tracks[0].name" {
		t.Fatalf("NUL draft: %#v", err)
	}
	if n := e.count(t, `SELECT count(*) FROM revisions WHERE production_id=$1::uuid`, p.ID); n != 0 {
		t.Fatalf("%d revisions", n)
	}
	if err := svc.Complete(ctx, id, CompleteInput{LeaseToken: c.LeaseToken, Output: output("score.json", testScore(60))}); err != nil {
		t.Fatal(err)
	}
	revs := e.revisions(t, p.ID)
	if len(revs) != 1 || !jsonEqual(t, revs[0].Score, testScore(60)) || e.currentRevision(t, p.ID) != revs[0].ID {
		t.Fatalf("revisions %+v", revs)
	}
}
