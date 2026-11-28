package productions

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"karaoke/internal/auth"
	"karaoke/internal/storage"
)

// Integration tests exercise real PostgreSQL and a real S3-compatible server.
// They are skipped unless both KARAOKE_TEST_DATABASE_URL (a migrated database)
// and KARAOKE_TEST_S3_ENDPOINT are set. See README "Integration tests".
type env struct {
	pool  *pgxpool.Pool
	store *storage.S3
	cfg   storage.Config
	repo  *Repository
	svc   *Service
	users []string
	keys  []string
}

func newEnv(t *testing.T) *env {
	t.Helper()
	dbURL := os.Getenv("KARAOKE_TEST_DATABASE_URL")
	s3URL := os.Getenv("KARAOKE_TEST_S3_ENDPOINT")
	if dbURL == "" || s3URL == "" {
		t.Skip("KARAOKE_TEST_DATABASE_URL and KARAOKE_TEST_S3_ENDPOINT required; skipping integration test")
	}
	get := func(k, def string) string {
		if v := os.Getenv(k); v != "" {
			return v
		}
		return def
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := pool.Ping(ctx); err != nil {
		t.Fatal(err)
	}
	cfg := storage.Config{
		Endpoint:       s3URL,
		PublicEndpoint: get("KARAOKE_TEST_S3_PUBLIC_ENDPOINT", s3URL),
		Region:         "us-east-1",
		Bucket:         get("KARAOKE_TEST_S3_BUCKET", "karaoke-test"),
		AccessKey:      get("KARAOKE_TEST_S3_ACCESS_KEY", "karaoke"),
		SecretKey:      get("KARAOKE_TEST_S3_SECRET_KEY", "karaoke-local-only"),
	}
	st, err := storage.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.EnsureBucket(ctx); err != nil {
		t.Fatal(err)
	}
	e := &env{pool: pool, store: st, cfg: cfg, repo: NewRepository(pool)}
	e.svc = NewService(e.repo, st, Options{MaxSourceBytes: 10 << 20})
	t.Cleanup(e.cleanup)
	return e
}

func (e *env) cleanup() {
	ctx := context.Background()
	for _, k := range e.keys {
		_ = e.store.Delete(ctx, k)
	}
	if len(e.users) == 0 {
		return
	}
	var keys []string
	rows, err := e.pool.Query(ctx, `SELECT storage_key FROM sources s JOIN productions p ON p.id = s.production_id WHERE p.created_by = ANY($1::uuid[])
UNION SELECT final_key FROM source_uploads u JOIN productions p ON p.id = u.production_id WHERE p.created_by = ANY($1::uuid[]) AND final_key IS NOT NULL
UNION SELECT storage_key FROM source_uploads u JOIN productions p ON p.id = u.production_id WHERE p.created_by = ANY($1::uuid[])
UNION SELECT storage_key FROM deletion_tasks WHERE requested_by = ANY($1::uuid[])`, e.users)
	if err == nil {
		for rows.Next() {
			var k string
			if rows.Scan(&k) == nil {
				keys = append(keys, k)
			}
		}
		rows.Close()
	}
	for _, k := range keys {
		_ = e.store.Delete(ctx, k)
	}
	// Published packages and their assets are immutable (triggers): only those
	// rows are removed with triggers disabled (which also disables FK
	// cascades), in their own transaction; everything else cascades normally.
	if tx, err := e.pool.Begin(ctx); err == nil {
		ok := true
		for _, q := range []string{
			`SET LOCAL session_replication_role = replica`,
			`DELETE FROM packages WHERE production_id IN (SELECT id FROM productions WHERE created_by = ANY($1::uuid[]))`,
			`DELETE FROM assets WHERE storage_key LIKE 'packages/%' AND production_id IN (SELECT id FROM productions WHERE created_by = ANY($1::uuid[]))`,
		} {
			var args []any
			if strings.Contains(q, "$1") {
				args = []any{e.users}
			}
			if _, err := tx.Exec(ctx, q, args...); err != nil {
				ok = false
				break
			}
		}
		if ok {
			_ = tx.Commit(ctx)
		} else {
			_ = tx.Rollback(ctx)
		}
	}
	for _, q := range []string{
		`DELETE FROM deletion_tasks WHERE requested_by = ANY($1::uuid[])`,
		`UPDATE productions SET source_id = NULL, current_revision_id = NULL, published_revision_id = NULL WHERE created_by = ANY($1::uuid[])`,
		`DELETE FROM productions WHERE created_by = ANY($1::uuid[])`,
		`DELETE FROM soundfonts WHERE created_by = ANY($1::uuid[])`,
		`DELETE FROM users WHERE id = ANY($1::uuid[])`,
	} {
		_, _ = e.pool.Exec(ctx, q, e.users)
	}
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (e *env) user(t *testing.T, role string) auth.User {
	t.Helper()
	email := "prod-" + role + "-" + randHex(6) + "@prodtest.example.com"
	var id string
	err := e.pool.QueryRow(context.Background(),
		`INSERT INTO users (email, password_hash, role) VALUES ($1, 'x', $2::user_role) RETURNING id::text`, email, role).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	e.users = append(e.users, id)
	return auth.User{ID: id, Email: email, Role: role}
}

func (e *env) production(t *testing.T, u auth.User) Production {
	t.Helper()
	p, err := e.svc.Create(context.Background(), u, CreateInput{Title: "Song " + randHex(3), Artist: "Band", Language: "en"})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func doPut(t *testing.T, tk UploadTicket, body []byte) int {
	t.Helper()
	r, err := http.NewRequest(tk.Method, tk.URL, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range tk.Headers {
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

// upload requests a ticket and PUTs body straight to the presigned URL, as a browser would.
func (e *env) upload(t *testing.T, u auth.User, p Production, body []byte) UploadTicket {
	t.Helper()
	tk, err := e.svc.RequestUpload(context.Background(), u, p.ID, UploadRequest{Filename: "Track.MP3", ContentType: "audio/mpeg", Size: int64(len(body))})
	if err != nil {
		t.Fatal(err)
	}
	e.keys = append(e.keys, tk.Key)
	if code := doPut(t, tk, body); code != http.StatusOK {
		t.Fatalf("presigned PUT status %d", code)
	}
	return tk
}

func (e *env) count(t *testing.T, q string, args ...any) int {
	t.Helper()
	var n int
	if err := e.pool.QueryRow(context.Background(), q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func codeOf(err error) string {
	var pe *Error
	if errors.As(err, &pe) {
		return pe.Code
	}
	return ""
}

var uuidRE = func(s string) bool {
	return len(s) == 36 && strings.Count(s, "-") == 4
}

// 1. create
func TestCreateProduction(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	ed := e.user(t, "editor")
	before := time.Now().Add(-time.Minute)
	p, err := e.svc.Create(ctx, ed, CreateInput{Title: "  Kalinka  ", Artist: " Folk ", Language: "ru"})
	if err != nil {
		t.Fatal(err)
	}
	if !uuidRE(p.ID) || p.Title != "Kalinka" || p.Artist != "Folk" || p.Language != "ru" || p.Status != "uploaded" ||
		p.CreatedBy != ed.ID || p.SourceID != nil || p.CreatedAt.Before(before) || p.UpdatedAt.IsZero() {
		t.Fatalf("%+v", p)
	}
	got, err := e.svc.Get(ctx, ed, p.ID)
	if err != nil || got.ID != p.ID || got.Title != "Kalinka" {
		t.Fatalf("%+v %v", got, err)
	}
	for _, in := range []CreateInput{
		{Title: "   ", Language: "en"},
		{Title: "x", Language: "de"},
		{Title: "x", Language: ""},
		{Title: strings.Repeat("x", 501), Language: "en"},
	} {
		if _, err := e.svc.Create(ctx, ed, in); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v: want invalid, got %v", in, err)
		}
	}
}

// 2, 3, 8. upload ticket and validation
func TestRequestUpload(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	ed := e.user(t, "editor")
	p := e.production(t, ed)

	tk, err := e.svc.RequestUpload(ctx, ed, p.ID, UploadRequest{Filename: "My Song.FLAC", ContentType: "audio/flac", Size: 1234})
	if err != nil {
		t.Fatal(err)
	}
	e.keys = append(e.keys, tk.Key)
	prefix := "sources/" + p.ID + "/uploads/"
	if tk.ProductionID != p.ID || !strings.HasPrefix(tk.Key, prefix) || !uuidRE(strings.TrimPrefix(tk.Key, prefix)) {
		t.Fatalf("ticket %+v", tk)
	}
	u, _ := url.Parse(tk.URL)
	pub, _ := url.Parse(e.cfg.PublicEndpoint)
	if tk.Method != "PUT" || u.Host != pub.Host || u.Query().Get("X-Amz-Expires") != "300" {
		t.Fatalf("url %s %s", tk.Method, tk.URL)
	}
	if d := time.Until(tk.ExpiresAt); d < 4*time.Minute || d > 5*time.Minute+5*time.Second {
		t.Fatalf("expires %v", tk.ExpiresAt)
	}
	if tk.Headers["Content-Type"] != "audio/flac" || tk.Headers["Content-Length"] != "1234" {
		t.Fatalf("headers %v", tk.Headers)
	}
	tk2, err := e.svc.RequestUpload(ctx, ed, p.ID, UploadRequest{Filename: "a.mp3", ContentType: "audio/mpeg", Size: 1})
	if err != nil || tk2.Key == tk.Key {
		t.Fatalf("each ticket must get a fresh server key: %v", err)
	}
	e.keys = append(e.keys, tk2.Key)

	// size limits
	if _, err := e.svc.RequestUpload(ctx, ed, p.ID, UploadRequest{Filename: "a.mp3", ContentType: "audio/mpeg", Size: 10<<20 + 1}); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("oversize: %v", err)
	}
	if _, err := e.svc.RequestUpload(ctx, ed, p.ID, UploadRequest{Filename: "a.mp3", ContentType: "audio/mpeg", Size: 10 << 20}); err != nil {
		t.Fatalf("exact max must be accepted: %v", err)
	}
	for _, sz := range []int64{0, -1} {
		if _, err := e.svc.RequestUpload(ctx, ed, p.ID, UploadRequest{Filename: "a.mp3", ContentType: "audio/mpeg", Size: sz}); !errors.Is(err, ErrInvalid) {
			t.Fatalf("size %d: %v", sz, err)
		}
	}

	// filenames
	for _, fn := range []string{"a.mp3", "B.WAV", "c.flac", "d.Ogg", "e.m4a", "f.mp4", "g.MKV", "h.webm", "x.y.mp3"} {
		if _, err := e.svc.RequestUpload(ctx, ed, p.ID, UploadRequest{Filename: fn, ContentType: "audio/mpeg", Size: 1}); err != nil {
			t.Errorf("%q rejected: %v", fn, err)
		}
	}
	for _, fn := range []string{"", "noext", "a.exe", "a.mp3.exe", "dir/a.mp3", `dir\a.mp3`, "../a.mp3", ".mp3", "a.mp3\x00.wav", "a\n.mp3"} {
		if _, err := e.svc.RequestUpload(ctx, ed, p.ID, UploadRequest{Filename: fn, ContentType: "audio/mpeg", Size: 1}); !errors.Is(err, ErrInvalid) {
			t.Errorf("%q: want invalid, got %v", fn, err)
		}
	}
	// MIME is a preliminary check only
	for _, ct := range []string{"", "text/html", "not a mime", "application/x-msdownload"} {
		if _, err := e.svc.RequestUpload(ctx, ed, p.ID, UploadRequest{Filename: "a.mp3", ContentType: ct, Size: 1}); !errors.Is(err, ErrInvalid) {
			t.Errorf("mime %q: want invalid, got %v", ct, err)
		}
	}
	for _, ct := range []string{"audio/mpeg", "video/webm", "application/octet-stream"} {
		if _, err := e.svc.RequestUpload(ctx, ed, p.ID, UploadRequest{Filename: "a.mp3", ContentType: ct, Size: 1}); err != nil {
			t.Errorf("mime %q rejected: %v", ct, err)
		}
	}
}

// The production's language (operator metadata) becomes the ASR hint of the
// pipeline; it is read when the source completes, after any earlier edit.
func TestCompleteUploadUsesProductionLanguageAsJobParameter(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	ed := e.user(t, "editor")
	p := e.production(t, ed)
	ru := "ru"
	if _, err := e.svc.Update(ctx, ed, p.ID, UpdateInput{Language: &ru}); err != nil {
		t.Fatal(err)
	}
	tk := e.upload(t, ed, p, bytes.Repeat([]byte{0x49, 0x44, 0x33, 0x05}, 300_000))
	res, err := e.svc.CompleteUpload(ctx, ed, p.ID, tk.Key)
	if err != nil {
		t.Fatal(err)
	}
	if res.Job.Parameters["language"] != "ru" || res.Job.Parameters["whisper_model"] != "small" ||
		res.Job.Parameters["demucs_model"] != "htdemucs" || res.Job.Parameters["score_transcriber"] != "basic_pitch" {
		t.Fatalf("params %v", res.Job.Parameters)
	}
	var stored map[string]string
	if err := e.pool.QueryRow(ctx, `SELECT parameters FROM jobs WHERE id = $1::uuid`, res.Job.ID).Scan(&stored); err != nil || stored["language"] != "ru" {
		t.Fatalf("stored parameters %v %v", stored, err)
	}
}

func TestNewServiceDefaultsScoreTranscriber(t *testing.T) {
	svc := NewService(nil, nil, Options{})
	if svc.opts.ScoreTranscriber != "basic_pitch" {
		t.Fatalf("score transcriber default %q", svc.opts.ScoreTranscriber)
	}
}

// The API's configured model defaults (ASR_WHISPER_MODEL/DEMUCS_MODEL) are
// the visible job parameters of new pipelines; acceptance uses tiny Whisper
// this way instead of editing job JSON.
func TestCompleteUploadUsesConfiguredModelDefaults(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	svc := NewService(e.repo, e.store, Options{MaxSourceBytes: 10 << 20, WhisperModel: "tiny", DemucsModel: "htdemucs_ft", ScoreTranscriber: "mr_mt3"})
	ed := e.user(t, "editor")
	p := e.production(t, ed)
	tk := e.upload(t, ed, p, bytes.Repeat([]byte{0x49, 0x44, 0x33, 0x06}, 300_000))
	res, err := svc.CompleteUpload(ctx, ed, p.ID, tk.Key)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"whisper_model": "tiny", "demucs_model": "htdemucs_ft",
		"score_transcriber": "mr_mt3", "language": "en",
	}
	if res.Job.Parameters["whisper_model"] != "tiny" || res.Job.Parameters["demucs_model"] != "htdemucs_ft" ||
		res.Job.Parameters["score_transcriber"] != "mr_mt3" || res.Job.Parameters["language"] != "en" || len(res.Job.Parameters) != 4 {
		t.Fatalf("params %v", res.Job.Parameters)
	}
	var stored map[string]string
	if err := e.pool.QueryRow(ctx, `SELECT parameters FROM jobs WHERE id = $1::uuid`, res.Job.ID).Scan(&stored); err != nil || !reflect.DeepEqual(stored, want) {
		t.Fatalf("stored parameters %v %v", stored, err)
	}
}

// 4, 5. complete + idempotency
func TestCompleteUploadCreatesIngestJobOnce(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	ed := e.user(t, "editor")
	p := e.production(t, ed)
	body := bytes.Repeat([]byte{0x49, 0x44, 0x33, 0x04}, 400_000) // 1.6 MB
	sum := sha256.Sum256(body)
	hash := hex.EncodeToString(sum[:])
	tk := e.upload(t, ed, p, body)

	res, err := e.svc.CompleteUpload(ctx, ed, p.ID, tk.Key)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Created || res.Job.Kind != "ingest" || res.Job.Status != "queued" || res.Job.InputHash != hash || res.Job.ProductionID != p.ID {
		t.Fatalf("job %+v", res)
	}
	if res.Job.Parameters["whisper_model"] != "small" || res.Job.Parameters["demucs_model"] != "htdemucs" ||
		res.Job.Parameters["score_transcriber"] != "basic_pitch" || res.Job.Parameters["language"] != "en" || len(res.Job.Parameters) != 4 {
		t.Fatalf("params %v", res.Job.Parameters)
	}
	finalKey := "sources/" + p.ID + "/" + hash
	if res.Source.SHA256 != hash || res.Source.SizeBytes != int64(len(body)) || res.Source.StorageKey != finalKey || res.Source.MIME != "audio/mpeg" {
		t.Fatalf("source %+v", res.Source)
	}
	// the verified bytes live at the immutable final key; the upload object is cleaned up
	if d, err := e.store.StreamSHA256(ctx, finalKey, ""); err != nil || d.SHA256 != hash {
		t.Fatalf("final object %+v %v", d, err)
	}
	if _, err := e.store.Head(ctx, tk.Key); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("upload object not cleaned: %v", err)
	}
	if n := e.count(t, `SELECT count(*) FROM deletion_tasks WHERE starts_with(storage_key, $1)`, "sources/"+p.ID+"/"); n != 0 {
		t.Fatalf("cleanup tasks left %d", n)
	}
	var consumed bool
	var tFinal, tSHA string
	if err := e.pool.QueryRow(ctx, `SELECT consumed_at IS NOT NULL, final_key, sha256 FROM source_uploads WHERE storage_key=$1`, tk.Key).Scan(&consumed, &tFinal, &tSHA); err != nil || !consumed || tFinal != finalKey || tSHA != hash {
		t.Fatalf("ticket %v %q %q %v", consumed, tFinal, tSHA, err)
	}
	got, _ := e.svc.Get(ctx, ed, p.ID)
	if got.Status != "processing" || got.SourceID == nil || *got.SourceID != res.Source.ID {
		t.Fatalf("production %+v", got)
	}
	var dbHash string
	var dbSize int64
	if err := e.pool.QueryRow(ctx, `SELECT sha256, size_bytes FROM sources WHERE production_id=$1::uuid AND deleted_at IS NULL`, p.ID).Scan(&dbHash, &dbSize); err != nil || dbHash != hash || dbSize != int64(len(body)) {
		t.Fatalf("db source %s %d %v", dbHash, dbSize, err)
	}

	again, err := e.svc.CompleteUpload(ctx, ed, p.ID, tk.Key)
	if err != nil || again.Created || again.Job.ID != res.Job.ID {
		t.Fatalf("repeat: %+v %v", again, err)
	}
	// even after the job has failed, completion returns the same job (retry is explicit, Task 6)
	if _, err := e.pool.Exec(ctx, `UPDATE jobs SET status='failed' WHERE id=$1::uuid`, res.Job.ID); err != nil {
		t.Fatal(err)
	}
	again, err = e.svc.CompleteUpload(ctx, ed, p.ID, tk.Key)
	if err != nil || again.Job.ID != res.Job.ID || again.Job.Status != "failed" {
		t.Fatalf("repeat after failure: %+v %v", again, err)
	}
	if n := e.count(t, `SELECT count(*) FROM jobs WHERE production_id=$1::uuid`, p.ID); n != 1 {
		t.Fatalf("jobs %d", n)
	}

	// a different upload cannot silently replace the live source
	tk2, err := e.svc.RequestUpload(ctx, ed, p.ID, UploadRequest{Filename: "b.wav", ContentType: "audio/wav", Size: 3})
	if !errors.Is(err, ErrConflict) || codeOf(err) != "source_exists" {
		t.Fatalf("second ticket with live source: %+v %v", tk2, err)
	}
}

func TestCompleteUploadConcurrentCallsShareOneJob(t *testing.T) {
	e := newEnv(t)
	ed := e.user(t, "editor")
	p := e.production(t, ed)
	tk := e.upload(t, ed, p, []byte("concurrent-bytes"))
	var wg sync.WaitGroup
	ids := make([]string, 4)
	errs := make([]error, 4)
	for i := range ids {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			r, err := e.svc.CompleteUpload(context.Background(), ed, p.ID, tk.Key)
			ids[i], errs[i] = r.Job.ID, err
		}(i)
	}
	wg.Wait()
	for i := range ids {
		if errs[i] != nil || ids[i] != ids[0] {
			t.Fatalf("%v %v", ids, errs)
		}
	}
	if n := e.count(t, `SELECT count(*) FROM jobs WHERE production_id=$1::uuid`, p.ID); n != 1 {
		t.Fatalf("jobs %d", n)
	}
}

// 9. rejected completions leave no source/job
func TestCompleteUploadRejections(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	ed := e.user(t, "editor")
	p := e.production(t, ed)
	other := e.production(t, ed)

	// missing object: ticket issued but nothing uploaded
	tk, err := e.svc.RequestUpload(ctx, ed, p.ID, UploadRequest{Filename: "a.mp3", ContentType: "audio/mpeg", Size: 10})
	if err != nil {
		t.Fatal(err)
	}
	e.keys = append(e.keys, tk.Key)
	if _, err := e.svc.CompleteUpload(ctx, ed, p.ID, tk.Key); !errors.Is(err, ErrInvalid) || codeOf(err) != "object_missing" {
		t.Fatalf("missing: %v", err)
	}

	// size mismatch: an object of another size sits at the declared key
	alt, err := e.store.PresignPut(ctx, storage.Internal, tk.Key, "audio/mpeg", 11, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if code := doPut(t, UploadTicket{Method: alt.Method, URL: alt.URL, Headers: alt.Headers}, []byte("eleven-byte")); code != 200 {
		t.Fatalf("put %d", code)
	}
	if _, err := e.svc.CompleteUpload(ctx, ed, p.ID, tk.Key); !errors.Is(err, ErrInvalid) || codeOf(err) != "size_mismatch" {
		t.Fatalf("size mismatch: %v", err)
	}

	// another production's server key, never-issued keys under this prefix, malformed keys
	otk := e.upload(t, ed, other, []byte("other"))
	bad := []string{
		otk.Key,
		"sources/" + p.ID + "/aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee",
		"sources/" + p.ID + "/uploads/aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee",
		"sources/" + p.ID + "/uploads/",
		"sources/" + p.ID + "/../" + other.ID + "/x",
		"/sources/" + p.ID + "/x",
		`sources\` + p.ID + `\x`,
		"",
		"packages/" + p.ID + "/x",
		"sources/" + p.ID + "/",
	}
	for _, k := range bad {
		if _, err := e.svc.CompleteUpload(ctx, ed, p.ID, k); !errors.Is(err, ErrInvalid) {
			t.Errorf("key %q: want invalid, got %v", k, err)
		}
	}
	if n := e.count(t, `SELECT count(*) FROM sources WHERE production_id=$1::uuid`, p.ID); n != 0 {
		t.Fatalf("sources %d", n)
	}
	if n := e.count(t, `SELECT count(*) FROM jobs WHERE production_id=$1::uuid`, p.ID); n != 0 {
		t.Fatalf("jobs %d", n)
	}
	got, _ := e.svc.Get(ctx, ed, p.ID)
	if got.Status != "uploaded" || got.SourceID != nil {
		t.Fatalf("production mutated %+v", got)
	}
}

// 6. ownership
func TestOwnership(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a := e.user(t, "editor")
	b := e.user(t, "editor")
	admin := e.user(t, "admin")
	pa := e.production(t, a)
	pb := e.production(t, b)
	title := "hijack"

	if _, err := e.svc.Get(ctx, b, pa.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get: %v", err)
	}
	if _, err := e.svc.Update(ctx, b, pa.ID, UpdateInput{Title: &title}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("update: %v", err)
	}
	if _, err := e.svc.RequestUpload(ctx, b, pa.ID, UploadRequest{Filename: "a.mp3", ContentType: "audio/mpeg", Size: 1}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("upload: %v", err)
	}
	tk := e.upload(t, a, pa, []byte("owned"))
	if _, err := e.svc.CompleteUpload(ctx, b, pa.ID, tk.Key); !errors.Is(err, ErrNotFound) {
		t.Fatalf("complete: %v", err)
	}
	if _, err := e.svc.SourceURL(ctx, b, pa.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("source url: %v", err)
	}
	if _, err := e.svc.DeleteSource(ctx, b, pa.ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("delete: %v", err)
	}
	// unknown and malformed ids look identical to foreign ones
	for _, id := range []string{"aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee", "not-a-uuid", "", "'; DROP TABLE x"} {
		if _, err := e.svc.Get(ctx, a, id); !errors.Is(err, ErrNotFound) {
			t.Fatalf("id %q: %v", id, err)
		}
	}

	list, err := e.svc.List(ctx, b)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range list {
		if p.CreatedBy != b.ID {
			t.Fatalf("editor list leaked %+v", p)
		}
	}
	if len(list) != 1 || list[0].ID != pb.ID {
		t.Fatalf("editor list %+v", list)
	}

	if _, err := e.svc.Get(ctx, admin, pa.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Update(ctx, admin, pb.ID, UpdateInput{Title: &title}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.CompleteUpload(ctx, admin, pa.ID, tk.Key); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.SourceURL(ctx, admin, pa.ID); err != nil {
		t.Fatal(err)
	}
	all, err := e.svc.List(ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, p := range all {
		seen[p.ID] = true
	}
	if !seen[pa.ID] || !seen[pb.ID] {
		t.Fatal("admin list must include every production")
	}
}

func insertPackage(t *testing.T, e *env, p Production, u auth.User) (pkgID, assetID string) {
	t.Helper()
	ctx := context.Background()
	var rev string
	if err := e.pool.QueryRow(ctx, `INSERT INTO revisions (production_id, number, version, score, lyrics, visualizer, created_by)
VALUES ($1::uuid, 1, 1, '{}', '{}', '{}', $2::uuid) RETURNING id::text`, p.ID, u.ID).Scan(&rev); err != nil {
		t.Fatal(err)
	}
	if err := e.pool.QueryRow(ctx, `INSERT INTO assets (production_id, revision_id, kind, storage_key, mime, size_bytes, sha256)
VALUES ($1::uuid, $2::uuid, 'manifest', 'packages/' || $1 || '/manifest.json', 'application/json', 2, repeat('a', 64)) RETURNING id::text`, p.ID, rev).Scan(&assetID); err != nil {
		t.Fatal(err)
	}
	var sf string
	if err := e.pool.QueryRow(ctx, `INSERT INTO soundfonts (name, version, license_text, storage_key, sha256, created_by, size_bytes)
VALUES ('SF', '1', 'free', 'soundfonts/' || gen_random_uuid() || '/x.sf2', encode(sha256(gen_random_uuid()::text::bytea), 'hex'), $1::uuid, 1)
RETURNING id::text`, u.ID).Scan(&sf); err != nil {
		t.Fatal(err)
	}
	if err := e.pool.QueryRow(ctx, `INSERT INTO packages (production_id, revision_id, version, render_config_hash, manifest_asset_id, created_by,
  soundfont_id, duration_ms, manifest)
VALUES ($1::uuid, $2::uuid, 1, repeat('b', 64), $3::uuid, $4::uuid, $5::uuid, 1000, '{}') RETURNING id::text`, p.ID, rev, assetID, u.ID, sf).Scan(&pkgID); err != nil {
		t.Fatal(err)
	}
	return pkgID, assetID
}

// 7. patch
func TestUpdateMetadataOnly(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	ed := e.user(t, "editor")
	p := e.production(t, ed)
	_, assetID := insertPackage(t, e, p, ed)
	snapshot := func() string {
		var s string
		if err := e.pool.QueryRow(ctx, `SELECT row_to_json(a)::text || (SELECT row_to_json(k)::text FROM packages k WHERE k.manifest_asset_id = a.id) FROM assets a WHERE a.id=$1::uuid`, assetID).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	before := snapshot()

	title, artist, lang := " New Title ", "", "ru"
	got, err := e.svc.Update(ctx, ed, p.ID, UpdateInput{Title: &title, Artist: &artist, Language: &lang})
	if err != nil {
		t.Fatal(err)
	}
	if got.Title != "New Title" || got.Artist != "" || got.Language != "ru" || got.Status != p.Status || !got.UpdatedAt.After(p.UpdatedAt) && !got.UpdatedAt.Equal(p.UpdatedAt) {
		t.Fatalf("%+v", got)
	}
	only := "Only Title"
	got, err = e.svc.Update(ctx, ed, p.ID, UpdateInput{Title: &only})
	if err != nil || got.Title != "Only Title" || got.Language != "ru" {
		t.Fatalf("partial %+v %v", got, err)
	}
	empty, bad := "  ", "fr"
	if _, err := e.svc.Update(ctx, ed, p.ID, UpdateInput{Title: &empty}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty title: %v", err)
	}
	if _, err := e.svc.Update(ctx, ed, p.ID, UpdateInput{Language: &bad}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad language: %v", err)
	}
	if _, err := e.svc.Update(ctx, ed, p.ID, UpdateInput{}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty patch: %v", err)
	}
	if after := snapshot(); after != before {
		t.Fatalf("package/manifest mutated:\n%s\n%s", before, after)
	}
}

type failingDelete struct {
	*storage.S3
	err error
}

func (f failingDelete) Delete(context.Context, string) error { return f.err }

// 10. source deletion
func TestDeleteSource(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	ed := e.user(t, "editor")
	admin := e.user(t, "admin")

	// editors (even the owner) cannot delete
	p := e.production(t, ed)
	tk := e.upload(t, ed, p, []byte("to be deleted"))
	done, err := e.svc.CompleteUpload(ctx, ed, p.ID, tk.Key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.DeleteSource(ctx, ed, p.ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("owner editor: %v", err)
	}

	// success: DB marked, task removed, object gone
	res, err := e.svc.DeleteSource(ctx, admin, p.ID)
	if err != nil || res.CleanupPending {
		t.Fatalf("%+v %v", res, err)
	}
	if _, err := e.store.Head(ctx, done.Source.StorageKey); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("object remains: %v", err)
	}
	got, _ := e.svc.Get(ctx, admin, p.ID)
	if got.SourceID != nil {
		t.Fatalf("source id kept %+v", got)
	}
	if n := e.count(t, `SELECT count(*) FROM sources WHERE production_id=$1::uuid AND deleted_at IS NOT NULL`, p.ID); n != 1 {
		t.Fatalf("deleted marker %d", n)
	}
	if n := e.count(t, `SELECT count(*) FROM deletion_tasks WHERE storage_key=$1`, done.Source.StorageKey); n != 0 {
		t.Fatalf("task left %d", n)
	}
	if _, err := e.svc.DeleteSource(ctx, admin, p.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("nothing to delete: %v", err)
	}
	if _, err := e.svc.SourceURL(ctx, admin, p.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("url after delete: %v", err)
	}
	// a new source can be uploaded after deletion
	tk2 := e.upload(t, ed, p, []byte("replacement source"))
	if r, err := e.svc.CompleteUpload(ctx, ed, p.ID, tk2.Key); err != nil || !r.Created {
		t.Fatalf("re-upload: %+v %v", r, err)
	}

	// blocked by a package
	pp := e.production(t, ed)
	ptk := e.upload(t, ed, pp, []byte("published source"))
	pdone, err := e.svc.CompleteUpload(ctx, ed, pp.ID, ptk.Key)
	if err != nil {
		t.Fatal(err)
	}
	insertPackage(t, e, pp, admin)
	if _, err := e.svc.DeleteSource(ctx, admin, pp.ID); !errors.Is(err, ErrConflict) || codeOf(err) != "has_packages" {
		t.Fatalf("with package: %v", err)
	}
	if _, err := e.store.Head(ctx, pdone.Source.StorageKey); err != nil {
		t.Fatalf("object must survive: %v", err)
	}
	if n := e.count(t, `SELECT count(*) FROM deletion_tasks WHERE storage_key=$1`, pdone.Source.StorageKey); n != 0 {
		t.Fatal("no task when blocked")
	}

	// S3 failure keeps a durable task; a retry finishes it
	fp := e.production(t, ed)
	ftk := e.upload(t, ed, fp, []byte("flaky storage"))
	fdone, err := e.svc.CompleteUpload(ctx, ed, fp.ID, ftk.Key)
	if err != nil {
		t.Fatal(err)
	}
	fkey := fdone.Source.StorageKey
	flaky := NewService(e.repo, failingDelete{e.store, errors.New("s3 down")}, Options{MaxSourceBytes: 10 << 20})
	res, err = flaky.DeleteSource(ctx, admin, fp.ID)
	if err != nil || !res.CleanupPending {
		t.Fatalf("flaky: %+v %v", res, err)
	}
	var attempts int
	var lastErr string
	if err := e.pool.QueryRow(ctx, `SELECT attempts, last_error FROM deletion_tasks WHERE storage_key=$1`, fkey).Scan(&attempts, &lastErr); err != nil || attempts != 1 || !strings.Contains(lastErr, "s3 down") {
		t.Fatalf("task %d %q %v", attempts, lastErr, err)
	}
	if _, err := e.store.Head(ctx, fkey); err != nil {
		t.Fatalf("object should still exist: %v", err)
	}
	if got, _ := e.svc.Get(ctx, admin, fp.ID); got.SourceID != nil {
		t.Fatal("source must be detached even when S3 fails")
	}
	res, err = flaky.DeleteSource(ctx, admin, fp.ID)
	if err != nil || !res.CleanupPending {
		t.Fatalf("flaky retry: %+v %v", res, err)
	}
	if err := e.pool.QueryRow(ctx, `SELECT attempts FROM deletion_tasks WHERE storage_key=$1`, fkey).Scan(&attempts); err != nil || attempts != 2 {
		t.Fatalf("attempts %d %v", attempts, err)
	}
	res, err = e.svc.DeleteSource(ctx, admin, fp.ID)
	if err != nil || res.CleanupPending {
		t.Fatalf("retry: %+v %v", res, err)
	}
	if n := e.count(t, `SELECT count(*) FROM deletion_tasks WHERE storage_key=$1`, fkey); n != 0 {
		t.Fatal("task not removed after retry")
	}
	if _, err := e.store.Head(ctx, fkey); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("object remains after retry: %v", err)
	}
}

// 10. source preview URL
func TestSourceURL(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	ed := e.user(t, "editor")
	p := e.production(t, ed)
	if _, err := e.svc.SourceURL(ctx, ed, p.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("no source: %v", err)
	}
	body := []byte("preview me")
	tk := e.upload(t, ed, p, body)
	if _, err := e.svc.SourceURL(ctx, ed, p.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("uncompleted upload must not be previewable: %v", err)
	}
	if _, err := e.svc.CompleteUpload(ctx, ed, p.ID, tk.Key); err != nil {
		t.Fatal(err)
	}
	su, err := e.svc.SourceURL(ctx, ed, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(su.URL)
	pub, _ := url.Parse(e.cfg.PublicEndpoint)
	if u.Host != pub.Host || u.Query().Get("X-Amz-Expires") != "600" {
		t.Fatalf("url %s", su.URL)
	}
	if d := time.Until(su.ExpiresAt); d < 9*time.Minute || d > 10*time.Minute+5*time.Second {
		t.Fatalf("expires %v", su.ExpiresAt)
	}
	resp, err := http.Get(su.URL)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !bytes.Equal(got, body) {
		t.Fatalf("%d %q", resp.StatusCode, got)
	}
}

// End-to-end through the real auth middleware, handler and router-style mux.
func TestHTTPWorkflow(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	ed := e.user(t, "editor")
	authSvc := auth.NewService(auth.NewRepository(e.pool), auth.Options{TTL: time.Hour})
	tok, th, _ := auth.NewToken()
	csrf, ch, _ := auth.NewToken()
	if err := auth.NewRepository(e.pool).CreateSession(ctx, ed.ID, th, ch, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	NewHandler(e.svc).Register(mux)
	srv := newTestServer(t, authSvc.Middleware(mux))

	call := func(method, path string, body any) (int, map[string]any) {
		t.Helper()
		var rd io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rd = bytes.NewReader(b)
		}
		r, _ := http.NewRequest(method, srv+path, rd)
		r.AddCookie(&http.Cookie{Name: auth.SessionCookie, Value: tok})
		r.AddCookie(&http.Cookie{Name: auth.CSRFCookie, Value: csrf})
		r.Header.Set(auth.CSRFHeader, csrf)
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}

	code, p := call("POST", "/v1/productions", map[string]string{"title": "Song", "artist": "A", "language": "en"})
	if code != 201 || p["status"] != "uploaded" {
		t.Fatalf("create %d %v", code, p)
	}
	id := p["id"].(string)
	body := []byte("http workflow body")
	code, tk := call("POST", "/v1/productions/"+id+"/source-upload", map[string]any{"filename": "a.ogg", "content_type": "audio/ogg", "size": len(body)})
	if code != 200 {
		t.Fatalf("ticket %d %v", code, tk)
	}
	key := tk["key"].(string)
	e.keys = append(e.keys, key)
	hdrs := map[string]string{}
	for k, v := range tk["headers"].(map[string]any) {
		hdrs[k] = v.(string)
	}
	if code := doPut(t, UploadTicket{Method: tk["method"].(string), URL: tk["url"].(string), Headers: hdrs}, body); code != 200 {
		t.Fatalf("put %d", code)
	}
	code, c1 := call("POST", "/v1/productions/"+id+"/source-complete", map[string]string{"key": key})
	if code != 201 {
		t.Fatalf("complete %d %v", code, c1)
	}
	code, c2 := call("POST", "/v1/productions/"+id+"/source-complete", map[string]string{"key": key})
	if code != 200 || c2["job"].(map[string]any)["id"] != c1["job"].(map[string]any)["id"] {
		t.Fatalf("repeat %d %v", code, c2)
	}
	code, su := call("GET", "/v1/productions/"+id+"/source-url", nil)
	if code != 200 || su["url"] == "" {
		t.Fatalf("source-url %d %v", code, su)
	}
	code, _ = call("DELETE", "/v1/productions/"+id+"/source", nil)
	if code != http.StatusForbidden {
		t.Fatalf("editor delete %d", code)
	}
	code, list := call("GET", "/v1/productions", nil)
	if code != 200 || len(list["items"].([]any)) != 1 {
		t.Fatalf("list %d %v", code, list)
	}
}

// A client-chosen production id makes creation idempotent: a retried request
// (e.g. after a lost response) returns the same production instead of a
// duplicate, concurrent identical requests create one row, and an id cannot
// be reused with other metadata or by another user (nothing is leaked).
func TestCreateWithClientIDIsIdempotent(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	ed, other := e.user(t, "editor"), e.user(t, "editor")
	id := newUUIDForTest(t)
	in := CreateInput{ID: id, Title: "Калинка", Artist: "Народная", Language: "ru"}
	first, err := e.svc.Create(ctx, ed, in)
	if err != nil || first.ID != id || first.Title != "Калинка" {
		t.Fatalf("create %+v %v", first, err)
	}
	again, err := e.svc.Create(ctx, ed, in)
	if err != nil || again.ID != id || !again.CreatedAt.Equal(first.CreatedAt) {
		t.Fatalf("repeat %+v %v", again, err)
	}
	// Concurrent identical creates with a fresh id: exactly one row.
	id2 := newUUIDForTest(t)
	var wg sync.WaitGroup
	errs := make([]error, 6)
	ids := make([]string, 6)
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			p, err := e.svc.Create(ctx, ed, CreateInput{ID: id2, Title: "Song", Artist: "", Language: "en"})
			ids[i], errs[i] = p.ID, err
		}(i)
	}
	wg.Wait()
	for i := range errs {
		if errs[i] != nil || ids[i] != id2 {
			t.Fatalf("concurrent %d: %v %s", i, errs[i], ids[i])
		}
	}
	if n := e.count(t, `SELECT count(*) FROM productions WHERE id = $1::uuid`, id2); n != 1 {
		t.Fatalf("rows %d", n)
	}
	// Same id, different metadata: conflict, the stored production is unchanged.
	_, err = e.svc.Create(ctx, ed, CreateInput{ID: id, Title: "Другая", Artist: "Народная", Language: "ru"})
	var pe *Error
	if !errors.As(err, &pe) || pe.Kind != KindConflict || pe.Code != "production_id_in_use" {
		t.Fatalf("altered metadata: %v", err)
	}
	// Another user cannot claim or read it through the id.
	_, err = e.svc.Create(ctx, other, in)
	if !errors.As(err, &pe) || pe.Code != "production_id_in_use" || strings.Contains(pe.Message, "Калинка") {
		t.Fatalf("other user: %v", err)
	}
	if got, err := e.svc.Get(ctx, ed, id); err != nil || got.Title != "Калинка" {
		t.Fatalf("stored %+v %v", got, err)
	}
	// Without an id the old behaviour stays: every call creates a production.
	a, err1 := e.svc.Create(ctx, ed, CreateInput{Title: "Plain", Language: "en"})
	b, err2 := e.svc.Create(ctx, ed, CreateInput{Title: "Plain", Language: "en"})
	if err1 != nil || err2 != nil || a.ID == b.ID {
		t.Fatalf("plain creates %v %v", err1, err2)
	}
	if _, err := e.svc.Create(ctx, ed, CreateInput{ID: "not-a-uuid", Title: "x", Language: "en"}); !errors.As(err, &pe) || pe.Kind != KindInvalid {
		t.Fatalf("bad id: %v", err)
	}
}

func newUUIDForTest(t *testing.T) string {
	t.Helper()
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b)
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}
