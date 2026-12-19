package packages

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"karaoke/internal/auth"
	"karaoke/internal/contracts"
	"karaoke/internal/jobs"
	"karaoke/internal/productions"
	"karaoke/internal/storage"
	"karaoke/migrations"
)

type sessionStore struct {
	mu       *sync.Mutex
	sessions map[string]auth.SessionRecord
}

func (s sessionStore) UserByEmail(context.Context, string) (auth.UserRecord, error) {
	return auth.UserRecord{}, auth.ErrNotFound
}
func (s sessionStore) CreateSession(context.Context, string, []byte, []byte, time.Time) error {
	return nil
}
func (s sessionStore) SessionByTokenHash(_ context.Context, h []byte) (auth.SessionRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r, ok := s.sessions[string(h)]; ok {
		return r, nil
	}
	return auth.SessionRecord{}, auth.ErrNotFound
}
func (s sessionStore) DeleteSession(context.Context, []byte) error { return nil }
func (s sessionStore) CreateAdminIfNone(context.Context, string, string) (bool, error) {
	return false, nil
}

type env struct {
	pool     *pgxpool.Pool
	store    *storage.S3
	svc      *Service
	jobs     *jobs.Service
	verifier *Verifier
	h        http.Handler
	sessions sessionStore
	toks     map[string][2]string
}

func s3Config(t *testing.T) storage.Config {
	ep := os.Getenv("KARAOKE_TEST_S3_ENDPOINT")
	if ep == "" {
		t.Skip("KARAOKE_TEST_S3_ENDPOINT not set; skipping packages integration test")
	}
	get := func(k, def string) string {
		if v := os.Getenv(k); v != "" {
			return v
		}
		return def
	}
	return storage.Config{Endpoint: ep, PublicEndpoint: get("KARAOKE_TEST_S3_PUBLIC_ENDPOINT", ep), Region: "us-east-1",
		Bucket: get("KARAOKE_TEST_S3_BUCKET", "karaoke-test"), AccessKey: get("KARAOKE_TEST_S3_ACCESS_KEY", "karaoke"),
		SecretKey: get("KARAOKE_TEST_S3_SECRET_KEY", "karaoke-local-only")}
}

const testMaxSoundFont = 1 << 20

func newEnv(t *testing.T) *env {
	t.Helper()
	if testDatabaseURL == "" {
		t.Skip("KARAOKE_TEST_DATABASE_URL not set; skipping packages integration test")
	}
	cfg := s3Config(t)
	ctx := context.Background()
	store, err := storage.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.EnsureBucket(ctx); err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.New(ctx, testDatabaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	e := &env{pool: pool, store: store, toks: map[string][2]string{},
		sessions: sessionStore{mu: &sync.Mutex{}, sessions: map[string]auth.SessionRecord{}}}
	e.svc = NewService(NewRepository(pool), store, Options{MaxSoundFontBytes: testMaxSoundFont, RendererVersion: "test-renderer-1"})
	e.verifier = NewVerifier(store, contracts.Default())
	e.jobs = jobs.NewService(jobs.NewRepository(pool), store, jobs.Options{Objects: store, VerifyPackage: e.verifier.Verify})
	mux := http.NewServeMux()
	NewHandler(e.svc).Register(mux)
	e.h = auth.NewService(e.sessions, auth.Options{TTL: time.Hour}).Middleware(mux)
	return e
}

func (e *env) user(t *testing.T, role string) auth.User {
	t.Helper()
	var id string
	email := "pkg-" + role + "-" + randHex(6) + "@pkgtest.example.com"
	if err := e.pool.QueryRow(context.Background(), `INSERT INTO users (email, password_hash, role) VALUES ($1, 'x', $2::user_role) RETURNING id::text`,
		email, role).Scan(&id); err != nil {
		t.Fatal(err)
	}
	u := auth.User{ID: id, Email: email, Role: role}
	tok, th, _ := auth.NewToken()
	csrf, ch, _ := auth.NewToken()
	e.sessions.mu.Lock()
	e.sessions.sessions[string(th)] = auth.SessionRecord{User: u, Active: true, CSRFHash: ch, ExpiresAt: time.Now().Add(time.Hour)}
	e.sessions.mu.Unlock()
	e.toks[id] = [2]string{tok, csrf}
	return u
}

func (e *env) do(t *testing.T, u *auth.User, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var rd io.Reader = strings.NewReader("")
	switch b := body.(type) {
	case nil:
	case string:
		rd = strings.NewReader(b)
	default:
		raw, _ := json.Marshal(b)
		rd = bytes.NewReader(raw)
	}
	r := httptest.NewRequest(method, path, rd)
	if u != nil {
		tk := e.toks[u.ID]
		r.AddCookie(&http.Cookie{Name: auth.SessionCookie, Value: tk[0]})
		r.AddCookie(&http.Cookie{Name: auth.CSRFCookie, Value: tk[1]})
		r.Header.Set(auth.CSRFHeader, tk[1])
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, r)
	return rec
}

func decodeBody[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatalf("decode %d %q: %v", rec.Code, rec.Body, err)
	}
	return v
}

func compactJSON(t *testing.T, raw []byte) []byte {
	t.Helper()
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatal(err)
	}
	canonical, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return canonical
}

func code(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	return decodeBody[map[string]any](t, rec)["code"].(string)
}

func (e *env) exec(t *testing.T, q string, args ...any) {
	t.Helper()
	if _, err := e.pool.Exec(context.Background(), q, args...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

func (e *env) scalar(t *testing.T, q string, args ...any) string {
	t.Helper()
	var v *string
	if err := e.pool.QueryRow(context.Background(), q, args...).Scan(&v); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	if v == nil {
		return ""
	}
	return *v
}

func sha(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// ---- fixtures ----

// sf2 builds a structurally valid (tiny) SoundFont 2 file; seed makes its hash unique.
func sf2(seed string) []byte {
	chunk := func(id string, body []byte) []byte {
		var b bytes.Buffer
		b.WriteString(id)
		_ = binary.Write(&b, binary.LittleEndian, uint32(len(body)))
		b.Write(body)
		if len(body)%2 == 1 {
			b.WriteByte(0)
		}
		return b.Bytes()
	}
	list := func(kind string, body []byte) []byte { return chunk("LIST", append([]byte(kind), body...)) }
	body := []byte("sfbk")
	body = append(body, list("INFO", append(chunk("ifil", []byte{2, 0, 1, 0}), chunk("INAM", []byte(seed))...))...)
	body = append(body, list("sdta", nil)...)
	body = append(body, list("pdta", nil)...)
	var out bytes.Buffer
	out.WriteString("RIFF")
	_ = binary.Write(&out, binary.LittleEndian, uint32(len(body)))
	out.Write(body)
	return out.Bytes()
}

func httpPut(t *testing.T, method, u string, headers map[string]string, body []byte) int {
	t.Helper()
	req, err := http.NewRequest(method, u, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	return resp.StatusCode
}

func httpGet(t *testing.T, u string) (int, []byte) {
	t.Helper()
	resp, err := http.Get(u)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

func (e *env) putObject(t *testing.T, key, mime string, body []byte) {
	t.Helper()
	req, err := e.store.PresignPut(context.Background(), storage.Internal, key, mime, int64(len(body)), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if c := httpPut(t, req.Method, req.URL, req.Headers, body); c != 200 {
		t.Fatalf("put %s: %d", key, c)
	}
}

func uploadBody(name string, size int) map[string]any {
	return map[string]any{"filename": name, "size": size, "name": "Test Font", "version": "1.0", "license_text": "MIT License\nCopyright test"}
}

// soundfont uploads data as a new SoundFont through the admin routes.
func (e *env) soundfont(t *testing.T, admin auth.User, data []byte) SoundFont {
	t.Helper()
	rec := e.do(t, &admin, "POST", "/v1/soundfonts/upload", uploadBody("font.sf2", len(data)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("upload ticket %d %s", rec.Code, rec.Body)
	}
	ticket := decodeBody[UploadTicket](t, rec)
	if c := httpPut(t, ticket.Method, ticket.URL, ticket.Headers, data); c != 200 {
		t.Fatalf("put soundfont %d", c)
	}
	rec = e.do(t, &admin, "POST", "/v1/soundfonts/complete", map[string]string{"key": ticket.Key})
	if rec.Code != http.StatusCreated {
		t.Fatalf("complete %d %s", rec.Code, rec.Body)
	}
	return decodeBody[SoundFontResult](t, rec).SoundFont
}

const durationMS = 5000

func scoreDoc(notes int) string {
	ns := []any{}
	for i := 0; i < notes; i++ {
		ns = append(ns, map[string]any{"id": "0b8f7c3e-2f4a-5d61-9a7e-4c2d8b1f6e" + hex.EncodeToString([]byte{byte(i)}), "pitch": 60 + i,
			"start_ms": i * 400, "duration_ms": 300, "velocity": 90})
	}
	b, _ := json.Marshal(map[string]any{"schema_version": 1, "duration_ms": durationMS, "ppq": 480,
		"tempos": []any{map[string]any{"time_ms": 0, "bpm": 120.0}},
		"tracks": []any{
			map[string]any{"id": "1b8f7c3e-2f4a-5d61-9a7e-4c2d8b1f6e93", "name": "Keys", "kind": "pitched", "channel": 0, "program": 0,
				"volume": 100, "pan": 64, "muted": false, "notes": ns},
			map[string]any{"id": "2b8f7c3e-2f4a-5d61-9a7e-4c2d8b1f6e93", "name": "Vocal reference", "kind": "pitched", "channel": 2, "program": 53,
				"volume": 100, "pan": 64, "muted": true, "notes": []any{map[string]any{"id": "3b8f7c3e-2f4a-5d61-9a7e-4c2d8b1f6e93",
					"pitch": 70, "start_ms": 0, "duration_ms": 500, "velocity": 90}}},
		}})
	return string(b)
}

const lyricsDoc = `{"schema_version":1,"duration_ms":5000,"language":"ru","lines":[{"id":"219f3c3b-99b0-4970-a1ed-315f1630bb6b","text":"Привет","start_ms":0,"end_ms":500,"confidence":0.9,"words":[{"text":"Привет","start_ms":0,"end_ms":500,"confidence":0.9}]}]}`
const visualizerDoc = `{"schema_version":1,"theme":"dark","background":"#101828","foreground":"#F4F4F5","show_wave":true}`

type prod struct {
	ID, SourceKey, SourceSHA, Revision string
}

// production creates a needs_editing production (5 s audio source) whose
// current revision 1 has `notes` audible notes.
func (e *env) production(t *testing.T, owner auth.User, notes int) prod {
	t.Helper()
	ctx := context.Background()
	var p prod
	if err := e.pool.QueryRow(ctx, `INSERT INTO productions (title, artist, language, created_by, status, duration_ms)
VALUES ('Песня', 'Артист', 'ru', $1::uuid, 'needs_editing', 5000) RETURNING id::text`, owner.ID).Scan(&p.ID); err != nil {
		t.Fatal(err)
	}
	p.SourceSHA = randHex(32)
	p.SourceKey = "sources/" + p.ID + "/" + p.SourceSHA
	var sid string
	if err := e.pool.QueryRow(ctx, `INSERT INTO sources (production_id, storage_key, sha256, size_bytes, mime, media_kind, duration_ms)
VALUES ($1::uuid, $2, $3, 10, 'audio/mpeg', 'audio', 5000) RETURNING id::text`, p.ID, p.SourceKey, p.SourceSHA).Scan(&sid); err != nil {
		t.Fatal(err)
	}
	e.exec(t, `UPDATE productions SET source_id = $2::uuid WHERE id = $1::uuid`, p.ID, sid)
	p.Revision = e.revision(t, p, owner, notes)
	return p
}

func (e *env) revision(t *testing.T, p prod, owner auth.User, notes int) string {
	t.Helper()
	var id string
	if err := e.pool.QueryRow(context.Background(), `
INSERT INTO revisions (production_id, number, version, score, lyrics, visualizer, created_by)
SELECT $1::uuid, COALESCE(max(number), 0) + 1, COALESCE(max(version), 0) + 1, $2::jsonb, $3::jsonb, $4::jsonb, $5::uuid
FROM revisions WHERE production_id = $1::uuid RETURNING id::text`, p.ID, scoreDoc(notes), lyricsDoc, visualizerDoc, owner.ID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	e.exec(t, `UPDATE productions SET current_revision_id = $2::uuid WHERE id = $1::uuid`, p.ID, id)
	return id
}

func (e *env) status(t *testing.T, productionID string) string {
	return e.scalar(t, `SELECT status::text FROM productions WHERE id = $1::uuid`, productionID)
}

func (e *env) lease(t *testing.T, jobID string) string {
	t.Helper()
	raw, hash, err := auth.NewToken()
	if err != nil {
		t.Fatal(err)
	}
	e.exec(t, `UPDATE jobs SET status='leased', attempts=attempts+1, lease_owner='w', lease_token_hash=$2,
  lease_expires_at=now()+interval '10 minutes', heartbeat_at=now() WHERE id=$1::uuid`, jobID, hash)
	return raw
}

func (e *env) jobInput(t *testing.T, jobID string) map[string]any {
	t.Helper()
	var raw []byte
	if err := e.pool.QueryRow(context.Background(), `SELECT input FROM jobs WHERE id = $1::uuid`, jobID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	return m
}

var packageMIMEs = map[string]string{
	"cover.jpg": "image/jpeg", "audio/accompaniment.flac": "audio/flac", "audio/accompaniment.m4a": "audio/mp4",
	"video/final.mp4": "video/mp4", "score/score.mid": "audio/midi", "score/score.musicxml": "application/vnd.recordare.musicxml+xml",
	"lyrics/cues.vtt": "text/vtt", "lyrics/words.json": "application/json", "visualizer.json": "application/json",
}

type rendered struct {
	files    map[string][]byte
	manifest map[string]any
	output   json.RawMessage
}

// renderPackage plays the worker: it writes the nine files and the manifest
// (last) under the job's staging prefix in MinIO and returns the output.
// mutate may change files or manifest before upload.
func (e *env) renderPackage(t *testing.T, jobID string, mutate func(r *rendered)) rendered {
	t.Helper()
	in := e.jobInput(t, jobID)
	prodID := e.scalar(t, `SELECT production_id::text FROM jobs WHERE id = $1::uuid`, jobID)
	r := rendered{files: map[string][]byte{}}
	paths := make([]string, 0, len(packageMIMEs))
	for p := range packageMIMEs {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		r.files[p] = []byte("media " + p + " of " + jobID)
	}
	production := in["production"].(map[string]any)
	sf := in["soundfont"].(map[string]any)
	r.manifest = map[string]any{"format_version": 1, "package_id": jobID, "revision_id": in["revision_id"],
		"title": production["title"], "artist": production["artist"], "language": production["language"],
		"duration_ms":       production["duration_ms"],
		"soundfont":         map[string]any{"id": sf["id"], "version": sf["version"], "sha256": sf["sha256"]},
		"renderer_versions": map[string]any{"fluidsynth": "2.3.1", "ffmpeg": "6.1", "worker_format": "1"}}
	fill := func() {
		files := []any{}
		for _, p := range paths {
			files = append(files, map[string]any{"path": p, "mime": packageMIMEs[p], "size_bytes": len(r.files[p]), "sha256": sha(r.files[p])})
		}
		r.manifest["files"] = files
	}
	fill()
	if mutate != nil {
		mutate(&r)
	}
	e.stageFiles(t, jobs.StagingPrefix(prodID, jobID), r.files)
	prefix := jobs.StagingPrefix(prodID, jobID)
	mb, _ := json.Marshal(r.manifest)
	e.putObject(t, prefix+"manifest.json", "application/json", mb)
	r.output, _ = json.Marshal(map[string]any{"package_id": jobID, "revision_id": in["revision_id"], "render_config_hash": in["render_config_hash"],
		"duration_ms": production["duration_ms"], "manifest": map[string]any{"kind": "package_manifest", "storage_key": prefix + "manifest.json",
			"mime": "application/json", "size_bytes": len(mb), "sha256": sha(mb)}, "renderer_versions": map[string]any{"fluidsynth": "2.3.1"}})
	return r
}

// renderSeparatedPackage stages a format-v2 package from the exact immutable
// separated job input. Public stem descriptors contain only hashes and sizes.
func (e *env) renderSeparatedPackage(t *testing.T, jobID string, mutate func(r *rendered)) rendered {
	t.Helper()
	in := e.jobInput(t, jobID)
	prodID := e.scalar(t, `SELECT production_id::text FROM jobs WHERE id = $1::uuid`, jobID)
	r := rendered{files: map[string][]byte{}}
	paths := make([]string, 0, len(packageMIMEs))
	for p := range packageMIMEs {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		r.files[p] = []byte("media " + p + " of " + jobID)
	}
	production := in["production"].(map[string]any)
	inputStems := in["stems"].(map[string]any)
	publicStems := map[string]any{}
	for name := range inputStems {
		stem := inputStems[name].(map[string]any)
		publicStems[name] = map[string]any{"sha256": stem["sha256"], "size_bytes": stem["size_bytes"]}
	}
	mixVersion := in["mix_version"]
	r.manifest = map[string]any{"format_version": 2, "package_id": jobID, "revision_id": in["revision_id"],
		"title": production["title"], "artist": production["artist"], "language": production["language"],
		"duration_ms": production["duration_ms"],
		"accompaniment": map[string]any{"mode": in["accompaniment_mode"], "demucs_model": in["demucs_model"],
			"mix_version": mixVersion, "stems": publicStems},
		"renderer_versions": map[string]any{"ffmpeg": "6.1", "worker": "test-worker", "worker_format": "2", "mix": mixVersion}}
	files := []any{}
	for _, p := range paths {
		files = append(files, map[string]any{"path": p, "mime": packageMIMEs[p], "size_bytes": len(r.files[p]), "sha256": sha(r.files[p])})
	}
	r.manifest["files"] = files
	if mutate != nil {
		mutate(&r)
	}
	e.stageFiles(t, jobs.StagingPrefix(prodID, jobID), r.files)
	prefix := jobs.StagingPrefix(prodID, jobID)
	mb, _ := json.Marshal(r.manifest)
	e.putObject(t, prefix+"manifest.json", "application/json", mb)
	r.output, _ = json.Marshal(map[string]any{"package_id": jobID, "revision_id": in["revision_id"], "render_config_hash": in["render_config_hash"],
		"duration_ms": production["duration_ms"], "manifest": map[string]any{"kind": "package_manifest", "storage_key": prefix + "manifest.json",
			"mime": "application/json", "size_bytes": len(mb), "sha256": sha(mb)}, "renderer_versions": r.manifest["renderer_versions"]})
	return r
}

// stageFiles uploads every file in files (sorted) under prefix with its
// package MIME type, so mutators can stage optional or unknown extra files.
func (e *env) stageFiles(t *testing.T, prefix string, files map[string][]byte) {
	t.Helper()
	uploads := make([]string, 0, len(files))
	for p := range files {
		uploads = append(uploads, p)
	}
	sort.Strings(uploads)
	for _, p := range uploads {
		mime, ok := packageMIME(p)
		if !ok {
			mime = "application/octet-stream"
		}
		e.putObject(t, prefix+p, mime, files[p])
	}
}

// withOptionalFiles stages audio/original.m4a and visualizer/waves.json and
// lists them in the manifest.
func withOptionalFiles(r *rendered) {
	files := r.manifest["files"].([]any)
	for _, f := range OptionalPackageFiles {
		r.files[f.Path] = []byte("optional " + f.Path)
		files = append(files, map[string]any{"path": f.Path, "mime": f.MIME, "size_bytes": len(r.files[f.Path]), "sha256": sha(r.files[f.Path])})
	}
	r.manifest["files"] = files
}

func (e *env) requestRender(t *testing.T, u auth.User, revision string, body map[string]any) (*httptest.ResponseRecorder, RenderResult) {
	t.Helper()
	rec := e.do(t, &u, "POST", "/v1/revisions/"+revision+"/render", body)
	if rec.Code >= 300 {
		return rec, RenderResult{}
	}
	return rec, decodeBody[RenderResult](t, rec)
}

func renderBody(sf SoundFont) map[string]any {
	return map[string]any{"soundfont_id": sf.ID, "reviewed": true, "allow_empty_score": false}
}

func separatedRenderBody() map[string]any {
	return map[string]any{"accompaniment_mode": AccompanimentDemucsNoVocals, "reviewed": true, "allow_empty_score": false}
}

func separatedPreviewBody() map[string]any {
	return map[string]any{"accompaniment_mode": AccompanimentDemucsNoVocals, "start_ms": 0, "end_ms": 2000}
}

func (e *env) bindRevisionSource(t *testing.T, p prod) {
	t.Helper()
	e.exec(t, `UPDATE revisions SET source_sha256=$2 WHERE id=$1::uuid`, p.Revision, p.SourceSHA)
}

type separationFixture struct {
	InputHash string
}

func (e *env) insertSeparation(t *testing.T, p prod, inputHash, sourceKey, model string, output map[string]any, completedAt time.Time) separationFixture {
	t.Helper()
	input, _ := json.Marshal(map[string]any{"source_key": sourceKey})
	parameters, _ := json.Marshal(map[string]any{"demucs_model": model})
	rawOutput, _ := json.Marshal(output)
	e.exec(t, `INSERT INTO jobs (production_id, kind, status, input_hash, input, parameters, output, created_at, completed_at)
VALUES ($1::uuid, 'separate', 'succeeded', $2, $3::jsonb, $4::jsonb, $5::jsonb, $6, $6)`,
		p.ID, inputHash, input, parameters, rawOutput, completedAt)
	return separationFixture{InputHash: inputHash}
}

func (e *env) validSeparation(t *testing.T, p prod, stemSHA string, completedAt time.Time) separationFixture {
	t.Helper()
	inputHash := randHex(32)
	return e.insertSeparation(t, p, inputHash, p.SourceKey, "htdemucs", separationOutput(p.ID, inputHash, stemSHA), completedAt)
}

func TestAccompanimentModeMigrationAndDownGuard(t *testing.T) {
	base := os.Getenv("KARAOKE_TEST_DATABASE_URL")
	if base == "" {
		t.Skip("KARAOKE_TEST_DATABASE_URL not set; skipping migration integration test")
	}
	ctx := context.Background()
	admin, err := sql.Open("pgx", base)
	if err != nil {
		t.Fatal(err)
	}
	name := "karaoke_migration_test_" + randHex(6)
	if _, err := admin.ExecContext(ctx, "CREATE DATABASE "+name); err != nil {
		admin.Close()
		t.Fatal(err)
	}
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	var db *sql.DB
	t.Cleanup(func() {
		if db != nil {
			db.Close()
		}
		_, _ = admin.ExecContext(context.Background(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
		admin.Close()
	})
	db, err = sql.Open("pgx", u.String())
	if err != nil {
		t.Fatal(err)
	}
	goose.SetBaseFS(migrations.FS)
	if err := goose.SetDialect("postgres"); err != nil {
		t.Fatal(err)
	}
	if err := goose.UpToContext(ctx, db, ".", 6); err != nil {
		t.Fatal(err)
	}

	var owner, production, revision, manifestAsset, soundfont, legacyPackage string
	if err := db.QueryRowContext(ctx, `INSERT INTO users (email, password_hash, role)
VALUES ('migration@example.com', 'x', 'editor') RETURNING id::text`).Scan(&owner); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, `INSERT INTO productions (title, language, created_by, status)
VALUES ('Song', 'en', $1::uuid, 'published') RETURNING id::text`, owner).Scan(&production); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, `INSERT INTO revisions (production_id, number, version, score, lyrics, visualizer, created_by)
VALUES ($1::uuid, 1, 1, '{}', '{}', '{}', $2::uuid) RETURNING id::text`, production, owner).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, `INSERT INTO assets (production_id, revision_id, kind, storage_key, mime, size_bytes, sha256)
VALUES ($1::uuid, $2::uuid, 'package_manifest', $3, 'application/json', 2, $4) RETURNING id::text`,
		production, revision, "packages/"+production+"/legacy/manifest.json", strings.Repeat("aa", 32)).Scan(&manifestAsset); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, `INSERT INTO soundfonts (name, version, license_text, storage_key, sha256, size_bytes, created_by)
VALUES ('Font', '1', 'MIT', $1, $2, 100, $3::uuid) RETURNING id::text`,
		"soundfonts/"+production+"/font.sf2", strings.Repeat("ef", 32), owner).Scan(&soundfont); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, `INSERT INTO packages (production_id, revision_id, version, render_config_hash,
  manifest_asset_id, created_by, soundfont_id, duration_ms, manifest)
VALUES ($1::uuid, $2::uuid, 1, $3, $4::uuid, $5::uuid, $6::uuid, 2000, '{"format_version":1}') RETURNING id::text`,
		production, revision, strings.Repeat("10", 32), manifestAsset, owner, soundfont).Scan(&legacyPackage); err != nil {
		t.Fatal(err)
	}

	if err := goose.UpToContext(ctx, db, ".", 10); err != nil {
		t.Fatal(err)
	}
	var mode string
	if err := db.QueryRowContext(ctx, `SELECT accompaniment_mode FROM packages WHERE id=$1::uuid`, legacyPackage).Scan(&mode); err != nil {
		t.Fatal(err)
	}
	if mode != "synth" {
		t.Fatalf("legacy package mode=%q, want synth", mode)
	}

	insert := `INSERT INTO packages (production_id, revision_id, version, render_config_hash,
  manifest_asset_id, created_by, soundfont_id, duration_ms, manifest, accompaniment_mode)
VALUES ($1::uuid, $2::uuid, $3, $4, $5::uuid, $6::uuid, $7::uuid, 2000, '{"format_version":1}', $8)`
	if _, err := db.ExecContext(ctx, insert, production, revision, 2, strings.Repeat("11", 32), manifestAsset, owner, nil, "demucs_no_vocals"); err != nil {
		t.Fatalf("separated package without SoundFont rejected: %v", err)
	}
	for _, tc := range []struct {
		name      string
		version   int
		hash      string
		soundfont any
		mode      string
	}{
		{"synth without SoundFont", 3, strings.Repeat("12", 32), nil, "synth"},
		{"separated with SoundFont", 4, strings.Repeat("13", 32), soundfont, "demucs_no_vocals"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := db.ExecContext(ctx, insert, production, revision, tc.version, tc.hash, manifestAsset, owner, tc.soundfont, tc.mode)
			if err == nil || !strings.Contains(err.Error(), "packages_mode_soundfont") {
				t.Fatalf("want packages_mode_soundfont violation, got %v", err)
			}
		})
	}
	if err := goose.DownContext(ctx, db, "."); err != nil {
		t.Fatal(err)
	} // migration 10
	if err := goose.DownContext(ctx, db, "."); err != nil {
		t.Fatal(err)
	} // migration 9
	if err := goose.DownContext(ctx, db, "."); err != nil {
		t.Fatal(err)
	} // migration 8
	err = goose.DownContext(ctx, db, ".")
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "P0001" || pgErr.Message != "cannot downgrade while separated packages exist" {
		t.Fatalf("down migration with separated package: %v", err)
	}
}

// ---- SoundFonts ----

func TestSoundFontUploadVerifiesStructureAndStoresImmutableKey(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	admin, editor := e.user(t, "admin"), e.user(t, "editor")
	data := sf2("font-" + randHex(8))
	rec := e.do(t, &admin, "POST", "/v1/soundfonts/upload", uploadBody("Font.SF2", len(data)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("ticket %d %s", rec.Code, rec.Body)
	}
	ticket := decodeBody[UploadTicket](t, rec)
	if !strings.HasPrefix(ticket.Key, "soundfonts/uploads/") || ticket.Method != "PUT" {
		t.Fatalf("ticket %+v", ticket)
	}
	if c := httpPut(t, ticket.Method, ticket.URL, ticket.Headers, data); c != 200 {
		t.Fatalf("put %d", c)
	}
	rec = e.do(t, &admin, "POST", "/v1/soundfonts/complete", map[string]string{"key": ticket.Key})
	if rec.Code != http.StatusCreated {
		t.Fatalf("complete %d %s", rec.Code, rec.Body)
	}
	sf := decodeBody[SoundFontResult](t, rec).SoundFont
	if sf.SHA256 != sha(data) || sf.SizeBytes != int64(len(data)) || sf.Name != "Test Font" || sf.Version != "1.0" ||
		!strings.Contains(sf.LicenseText, "MIT") || sf.CreatedBy != admin.ID {
		t.Fatalf("soundfont %+v", sf)
	}
	key := e.scalar(t, `SELECT storage_key FROM soundfonts WHERE id = $1::uuid`, sf.ID)
	if key != "soundfonts/"+sf.ID+"/"+sf.SHA256+".sf2" {
		t.Fatalf("key %s", key)
	}
	got, err := e.store.ReadSmall(ctx, key, 1<<20)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("final object %v", err)
	}
	if _, err := e.store.Head(ctx, ticket.Key); err != storage.ErrNotFound {
		t.Fatalf("upload object not cleaned up: %v", err)
	}
	if e.scalar(t, `SELECT consumed_at::text FROM soundfont_uploads WHERE storage_key = $1`, ticket.Key) == "" {
		t.Fatal("ticket not consumed")
	}
	// A repeated completion answers from the consumed ticket.
	rec = e.do(t, &admin, "POST", "/v1/soundfonts/complete", map[string]string{"key": ticket.Key})
	if rec.Code != http.StatusOK || decodeBody[SoundFontResult](t, rec).SoundFont.ID != sf.ID {
		t.Fatalf("repeat %d %s", rec.Code, rec.Body)
	}
	// Editors can list (to select), not manage.
	rec = e.do(t, &editor, "GET", "/v1/soundfonts", nil)
	items := decodeBody[map[string][]SoundFont](t, rec)["items"]
	found := false
	for _, it := range items {
		found = found || it.ID == sf.ID
	}
	if rec.Code != 200 || !found || strings.Contains(rec.Body.String(), "storage_key") {
		t.Fatalf("list %d %s", rec.Code, rec.Body)
	}
	for _, rt := range [][2]string{{"POST", "/v1/soundfonts/upload"}, {"POST", "/v1/soundfonts/complete"}, {"GET", "/v1/soundfonts/" + sf.ID + "/url"}} {
		if rec := e.do(t, &editor, rt[0], rt[1], `{}`); rec.Code != http.StatusForbidden {
			t.Errorf("editor %v: %d", rt, rec.Code)
		}
	}
	rec = e.do(t, &admin, "GET", "/v1/soundfonts/"+sf.ID+"/url", nil)
	if rec.Code != 200 {
		t.Fatalf("url %d", rec.Code)
	}
	if c, b := httpGet(t, decodeBody[SignedURL](t, rec).URL); c != 200 || !bytes.Equal(b, data) {
		t.Fatalf("signed soundfont GET %d", c)
	}
}

func TestSoundFontUploadValidation(t *testing.T) {
	e := newEnv(t)
	admin := e.user(t, "admin")
	for name, body := range map[string]map[string]any{
		"extension":    uploadBody("font.wav", 100),
		"no name":      func() map[string]any { b := uploadBody("f.sf2", 100); b["name"] = " "; return b }(),
		"no version":   func() map[string]any { b := uploadBody("f.sf2", 100); b["version"] = ""; return b }(),
		"no license":   func() map[string]any { b := uploadBody("f.sf2", 100); b["license_text"] = ""; return b }(),
		"zero size":    uploadBody("f.sf2", 0),
		"path in name": uploadBody("../f.sf2", 100),
	} {
		if rec := e.do(t, &admin, "POST", "/v1/soundfonts/upload", body); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
	if rec := e.do(t, &admin, "POST", "/v1/soundfonts/upload", uploadBody("f.sf2", testMaxSoundFont+1)); rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("too large: %d", rec.Code)
	}
	if rec := e.do(t, &admin, "POST", "/v1/soundfonts/complete", map[string]string{"key": "soundfonts/uploads/" + "11111111-1111-4111-8111-111111111111"}); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("unknown ticket: %d", rec.Code)
	}
}

func TestNonSoundFontBytesAreRejected(t *testing.T) {
	e := newEnv(t)
	admin := e.user(t, "admin")
	wav := append([]byte("RIFF\x04\x00\x00\x00WAVE"), []byte(randHex(4))...)
	data := sf2("x")
	data[8] = 'X' // RIFF form type is no longer sfbk
	for _, bad := range [][]byte{wav, data} {
		rec := e.do(t, &admin, "POST", "/v1/soundfonts/upload", uploadBody("f.sf2", len(bad)))
		ticket := decodeBody[UploadTicket](t, rec)
		httpPut(t, ticket.Method, ticket.URL, ticket.Headers, bad)
		rec = e.do(t, &admin, "POST", "/v1/soundfonts/complete", map[string]string{"key": ticket.Key})
		if rec.Code != http.StatusUnprocessableEntity || code(t, rec) != "invalid_soundfont" {
			t.Fatalf("bad soundfont %d %s", rec.Code, rec.Body)
		}
	}
	if n := e.scalar(t, `SELECT count(*)::text FROM soundfonts WHERE sha256 = $1`, sha(data)); n != "0" {
		t.Fatal("invalid soundfont stored")
	}
}

func TestDuplicateSoundFontHashIsRejected(t *testing.T) {
	e := newEnv(t)
	admin := e.user(t, "admin")
	data := sf2("dup-" + randHex(8))
	first := e.soundfont(t, admin, data)
	rec := e.do(t, &admin, "POST", "/v1/soundfonts/upload", uploadBody("again.sf2", len(data)))
	ticket := decodeBody[UploadTicket](t, rec)
	httpPut(t, ticket.Method, ticket.URL, ticket.Headers, data)
	rec = e.do(t, &admin, "POST", "/v1/soundfonts/complete", map[string]string{"key": ticket.Key})
	body := decodeBody[map[string]any](t, rec)
	if rec.Code != http.StatusConflict || body["code"] != "duplicate_soundfont" || body["existing_id"] != first.ID {
		t.Fatalf("duplicate %d %s", rec.Code, rec.Body)
	}
	if _, err := e.store.Head(context.Background(), ticket.Key); err != storage.ErrNotFound {
		t.Fatalf("duplicate upload not cleaned up: %v", err)
	}
	if n := e.scalar(t, `SELECT count(*)::text FROM soundfonts WHERE sha256 = $1`, sha(data)); n != "1" {
		t.Fatalf("soundfonts with hash: %s", n)
	}
}

// ---- previews ----

func TestPreviewRequestCreatesIdempotentJobForExactRevision(t *testing.T) {
	e := newEnv(t)
	admin, owner, stranger := e.user(t, "admin"), e.user(t, "editor"), e.user(t, "editor")
	sf := e.soundfont(t, admin, sf2("pv-"+randHex(8)))
	p := e.production(t, owner, 3)
	body := map[string]any{"start_ms": 1000, "end_ms": 4000, "soundfont_id": sf.ID}
	rec := e.do(t, &owner, "POST", "/v1/revisions/"+p.Revision+"/previews", body)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("preview %d %s", rec.Code, rec.Body)
	}
	res := decodeBody[PreviewResult](t, rec)
	if !res.Created || res.Job.Kind != "render_preview" || res.Job.RevisionID != p.Revision || res.Job.Status != "queued" {
		t.Fatalf("result %+v", res)
	}
	in := e.jobInput(t, res.Job.ID)
	sfIn := in["soundfont"].(map[string]any)
	if in["start_ms"].(float64) != 1000 || in["end_ms"].(float64) != 4000 || in["revision_id"] != p.Revision ||
		sfIn["storage_key"] != "soundfonts/"+sf.ID+"/"+sf.SHA256+".sf2" || sfIn["sha256"] != sf.SHA256 {
		t.Fatalf("input %v", in)
	}
	again := e.do(t, &owner, "POST", "/v1/revisions/"+p.Revision+"/previews", body)
	if again.Code != http.StatusOK || decodeBody[PreviewResult](t, again).Job.ID != res.Job.ID {
		t.Fatalf("idempotent preview %d %s", again.Code, again.Body)
	}
	if e.status(t, p.ID) != "needs_editing" {
		t.Fatal("preview changed production status")
	}
	if rec := e.do(t, &stranger, "POST", "/v1/revisions/"+p.Revision+"/previews", body); rec.Code != http.StatusNotFound {
		t.Fatalf("stranger %d", rec.Code)
	}
	if rec := e.do(t, &admin, "POST", "/v1/revisions/"+p.Revision+"/previews", body); rec.Code != http.StatusOK {
		t.Fatalf("admin %d", rec.Code)
	}
	for name, b := range map[string]map[string]any{
		"negative":  {"start_ms": -1, "end_ms": 1000, "soundfont_id": sf.ID},
		"empty":     {"start_ms": 1000, "end_ms": 1000, "soundfont_id": sf.ID},
		"past end":  {"start_ms": 1000, "end_ms": 5001, "soundfont_id": sf.ID},
		"no end":    {"start_ms": 1000, "soundfont_id": sf.ID},
		"soundfont": {"start_ms": 0, "end_ms": 1000, "soundfont_id": "11111111-1111-4111-8111-111111111111"},
		"bad uuid":  {"start_ms": 0, "end_ms": 1000, "soundfont_id": "x"},
	} {
		if rec := e.do(t, &owner, "POST", "/v1/revisions/"+p.Revision+"/previews", b); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
}

func TestPreviewLongerThanThirtySecondsIsRejected(t *testing.T) {
	e := newEnv(t)
	admin, owner := e.user(t, "admin"), e.user(t, "editor")
	sf := e.soundfont(t, admin, sf2("pv30-"+randHex(8)))
	p := e.production(t, owner, 3)
	long := strings.Replace(scoreDoc(1), `"duration_ms":5000`, `"duration_ms":60000`, 1)
	e.exec(t, `UPDATE productions SET duration_ms = 60000 WHERE id = $1::uuid`, p.ID)
	var rev string
	if err := e.pool.QueryRow(context.Background(), `INSERT INTO revisions (production_id, number, version, score, lyrics, visualizer, created_by)
VALUES ($1::uuid, 2, 2, $2::jsonb, $3::jsonb, $4::jsonb, $5::uuid) RETURNING id::text`, p.ID, long,
		strings.Replace(lyricsDoc, `"duration_ms":5000`, `"duration_ms":60000`, 1), visualizerDoc, owner.ID).Scan(&rev); err != nil {
		t.Fatal(err)
	}
	if rec := e.do(t, &owner, "POST", "/v1/revisions/"+rev+"/previews", map[string]any{"start_ms": 0, "end_ms": 30001, "soundfont_id": sf.ID}); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("31 s preview %d", rec.Code)
	}
	if rec := e.do(t, &owner, "POST", "/v1/revisions/"+rev+"/previews", map[string]any{"start_ms": 10000, "end_ms": 40000, "soundfont_id": sf.ID}); rec.Code != http.StatusAccepted {
		t.Fatalf("30 s preview %d %s", rec.Code, rec.Body)
	}
}

func TestPreviewURLOnlyForSucceededPreview(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	admin, owner, stranger := e.user(t, "admin"), e.user(t, "editor"), e.user(t, "editor")
	sf := e.soundfont(t, admin, sf2("pvu-"+randHex(8)))
	p := e.production(t, owner, 3)
	res := decodeBody[PreviewResult](t, e.do(t, &owner, "POST", "/v1/revisions/"+p.Revision+"/previews",
		map[string]any{"start_ms": 0, "end_ms": 2000, "soundfont_id": sf.ID}))
	if rec := e.do(t, &owner, "GET", "/v1/jobs/"+res.Job.ID+"/preview-url", nil); rec.Code != http.StatusConflict {
		t.Fatalf("queued preview url %d", rec.Code)
	}
	tok := e.lease(t, res.Job.ID)
	key := jobs.PreviewPrefix(p.ID, res.Job.InputHash) + jobs.PreviewName
	audio := []byte("m4a preview bytes " + randHex(4))
	e.putObject(t, key, "audio/mp4", audio)
	out, _ := json.Marshal(map[string]any{"preview": map[string]any{"kind": "preview", "storage_key": key, "mime": "audio/mp4",
		"size_bytes": len(audio), "sha256": sha(audio)}, "duration_ms": 2000})
	if err := e.jobs.Complete(ctx, res.Job.ID, jobs.CompleteInput{LeaseToken: tok, Output: out}); err != nil {
		t.Fatal(err)
	}
	rec := e.do(t, &owner, "GET", "/v1/jobs/"+res.Job.ID+"/preview-url", nil)
	if rec.Code != 200 {
		t.Fatalf("preview url %d %s", rec.Code, rec.Body)
	}
	if c, b := httpGet(t, decodeBody[SignedURL](t, rec).URL); c != 200 || !bytes.Equal(b, audio) {
		t.Fatalf("signed preview GET %d", c)
	}
	if rec := e.do(t, &stranger, "GET", "/v1/jobs/"+res.Job.ID+"/preview-url", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("stranger %d", rec.Code)
	}
	// failed and cancelled previews have no URL
	res2 := decodeBody[PreviewResult](t, e.do(t, &owner, "POST", "/v1/revisions/"+p.Revision+"/previews",
		map[string]any{"start_ms": 0, "end_ms": 1000, "soundfont_id": sf.ID}))
	tok2 := e.lease(t, res2.Job.ID)
	if _, err := e.jobs.Fail(ctx, res2.Job.ID, jobs.FailInput{LeaseToken: tok2, Code: "render_failed", Message: "x"}); err != nil {
		t.Fatal(err)
	}
	if rec := e.do(t, &owner, "GET", "/v1/jobs/"+res2.Job.ID+"/preview-url", nil); rec.Code != http.StatusConflict {
		t.Fatalf("failed preview url %d", rec.Code)
	}
	res3 := decodeBody[PreviewResult](t, e.do(t, &owner, "POST", "/v1/revisions/"+p.Revision+"/previews",
		map[string]any{"start_ms": 0, "end_ms": 1500, "soundfont_id": sf.ID}))
	if _, err := e.jobs.Cancel(ctx, owner, res3.Job.ID); err != nil {
		t.Fatal(err)
	}
	if rec := e.do(t, &owner, "GET", "/v1/jobs/"+res3.Job.ID+"/preview-url", nil); rec.Code != http.StatusConflict {
		t.Fatalf("cancelled preview url %d", rec.Code)
	}
	if e.status(t, p.ID) != "needs_editing" {
		t.Fatal("previews changed production status")
	}
	// a pipeline job is not a preview
	var ingest string
	if err := e.pool.QueryRow(ctx, `INSERT INTO jobs (production_id, kind, input_hash) VALUES ($1::uuid, 'ingest', $2) RETURNING id::text`, p.ID, randHex(32)).Scan(&ingest); err != nil {
		t.Fatal(err)
	}
	if rec := e.do(t, &owner, "GET", "/v1/jobs/"+ingest+"/preview-url", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("ingest preview url %d", rec.Code)
	}
}

// ---- render requests ----

func TestRenderRequestRules(t *testing.T) {
	e := newEnv(t)
	admin, owner, stranger := e.user(t, "admin"), e.user(t, "editor"), e.user(t, "editor")
	sf := e.soundfont(t, admin, sf2("rr-"+randHex(8)))
	p := e.production(t, owner, 3)

	for name, body := range map[string]map[string]any{
		"not reviewed": {"soundfont_id": sf.ID, "reviewed": false},
		"no review":    {"soundfont_id": sf.ID},
		"soundfont":    {"soundfont_id": "11111111-1111-4111-8111-111111111111", "reviewed": true},
	} {
		if rec, _ := e.requestRender(t, owner, p.Revision, body); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
	if rec, _ := e.requestRender(t, stranger, p.Revision, renderBody(sf)); rec.Code != http.StatusNotFound {
		t.Fatalf("stranger %d", rec.Code)
	}
	rec, res := e.requestRender(t, owner, p.Revision, renderBody(sf))
	if rec.Code != http.StatusAccepted || res.Job == nil || !res.Created || res.Job.Kind != "render_package" || res.Package != nil {
		t.Fatalf("render %d %s", rec.Code, rec.Body)
	}
	if e.status(t, p.ID) != "rendering" {
		t.Fatalf("status %s", e.status(t, p.ID))
	}
	in := e.jobInput(t, res.Job.ID)
	prodIn := in["production"].(map[string]any)
	if in["package_id"] != res.Job.ID || in["render_config_hash"] != res.Job.InputHash || res.RenderConfigHash != res.Job.InputHash ||
		in["source_key"] != p.SourceKey || in["revision_id"] != p.Revision || prodIn["title"] != "Песня" || prodIn["duration_ms"].(float64) != 5000 ||
		in["requested_by"] != owner.ID || in["renderer_version"] != "test-renderer-1" {
		t.Fatalf("input %v", in)
	}
	// identical active request returns the same job
	rec, again := e.requestRender(t, admin, p.Revision, renderBody(sf))
	if rec.Code != http.StatusOK || again.Job == nil || again.Job.ID != res.Job.ID || again.Created {
		t.Fatalf("repeat %d %s", rec.Code, rec.Body)
	}
	// a different SoundFont is a different render configuration
	sf2nd := e.soundfont(t, admin, sf2("rr2-"+randHex(8)))
	_, other := e.requestRender(t, owner, p.Revision, renderBody(sf2nd))
	if other.Job == nil || other.Job.ID == res.Job.ID || other.Job.InputHash == res.Job.InputHash {
		t.Fatalf("other config %+v", other)
	}
	// a newer draft makes the rendered revision historical
	old := p.Revision
	e.revision(t, p, owner, 4)
	if rec, _ := e.requestRender(t, owner, old, renderBody(sf)); rec.Code != http.StatusConflict || code(t, rec) != "stale_revision" {
		t.Fatalf("historical %d %s", rec.Code, rec.Body)
	}
	// the queued job still targets the immutable revision it was requested for
	if e.scalar(t, `SELECT revision_id::text FROM jobs WHERE id = $1::uuid`, res.Job.ID) != old {
		t.Fatal("render job revision changed")
	}
}

func TestZeroAudibleNotesNeedExplicitConfirmation(t *testing.T) {
	e := newEnv(t)
	admin, owner := e.user(t, "admin"), e.user(t, "editor")
	sf := e.soundfont(t, admin, sf2("zero-"+randHex(8)))
	p := e.production(t, owner, 0) // only the muted reference track has a note
	rec, _ := e.requestRender(t, owner, p.Revision, renderBody(sf))
	if rec.Code != http.StatusUnprocessableEntity || code(t, rec) != "empty_score" {
		t.Fatalf("empty score %d %s", rec.Code, rec.Body)
	}
	if e.status(t, p.ID) != "needs_editing" {
		t.Fatal("status changed")
	}
	body := renderBody(sf)
	body["allow_empty_score"] = true
	rec, res := e.requestRender(t, owner, p.Revision, body)
	if rec.Code != http.StatusAccepted || e.jobInput(t, res.Job.ID)["allow_empty_score"] != true {
		t.Fatalf("confirmed silence %d %s", rec.Code, rec.Body)
	}
}

func TestAbsentAccompanimentModePreservesLegacySynthMaps(t *testing.T) {
	e := newEnv(t)
	admin, owner := e.user(t, "admin"), e.user(t, "editor")
	sf := e.soundfont(t, admin, sf2("legacy-"+randHex(8)))
	p := e.production(t, owner, 3)
	legacySF := map[string]any{"id": sf.ID, "version": sf.Version, "sha256": sf.SHA256, "storage_key": "soundfonts/" + sf.ID + "/" + sf.SHA256 + ".sf2"}

	previewBody := map[string]any{"start_ms": 1000, "end_ms": 4000, "soundfont_id": sf.ID}
	rec := e.do(t, &owner, "POST", "/v1/revisions/"+p.Revision+"/previews", previewBody)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("preview %d %s", rec.Code, rec.Body)
	}
	preview := decodeBody[PreviewResult](t, rec)
	expectedPreview := map[string]any{"revision_id": p.Revision, "soundfont": legacySF, "start_ms": int64(1000), "end_ms": int64(4000),
		"renderer_version": "test-renderer-1"}
	wantRaw, _ := json.Marshal(expectedPreview)
	var gotRaw []byte
	var gotHash string
	if err := e.pool.QueryRow(context.Background(), `SELECT input, input_hash FROM jobs WHERE id=$1::uuid`, preview.Job.ID).Scan(&gotRaw, &gotHash); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(compactJSON(t, gotRaw), wantRaw) {
		t.Fatalf("legacy preview input changed\n got %s\nwant %s", gotRaw, wantRaw)
	}
	hashed, _ := json.Marshal(map[string]any{"kind": "render_preview", "input": expectedPreview})
	if gotHash != sha(hashed) {
		t.Fatalf("legacy preview hash %s, want %s", gotHash, sha(hashed))
	}
	previewBody["accompaniment_mode"] = AccompanimentSynth
	rec = e.do(t, &owner, "POST", "/v1/revisions/"+p.Revision+"/previews", previewBody)
	if rec.Code != http.StatusOK || decodeBody[PreviewResult](t, rec).Job.ID != preview.Job.ID {
		t.Fatalf("explicit synth changed legacy preview %d %s", rec.Code, rec.Body)
	}

	rec, render := e.requestRender(t, owner, p.Revision, renderBody(sf))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("render %d %s", rec.Code, rec.Body)
	}
	revisionSHA := e.scalar(t, `SELECT encode(sha256(convert_to(jsonb_build_object('score', score, 'lyrics', lyrics, 'visualizer', visualizer, 'settings', settings)::text, 'UTF8')), 'hex') FROM revisions WHERE id=$1::uuid`, p.Revision)
	production := map[string]any{"title": "Песня", "artist": "Артист", "language": "ru", "duration_ms": int64(5000)}
	config := map[string]any{"revision_id": p.Revision, "revision_sha256": revisionSHA, "source_sha256": p.SourceSHA,
		"soundfont": map[string]any{"id": sf.ID, "version": sf.Version, "sha256": sf.SHA256}, "production": production,
		"cover_sha256": nil, "renderer_version": "test-renderer-1"}
	configRaw, _ := json.Marshal(config)
	if render.RenderConfigHash != sha(configRaw) {
		t.Fatalf("legacy config hash %s, want %s", render.RenderConfigHash, sha(configRaw))
	}
	expectedInput := map[string]any{
		"package_id": render.Job.ID, "revision_id": p.Revision, "revision_sha256": revisionSHA, "render_config_hash": render.RenderConfigHash,
		"renderer_version": "test-renderer-1", "source_key": p.SourceKey,
		"source":    map[string]any{"key": p.SourceKey, "sha256": p.SourceSHA, "media_kind": "audio", "duration_ms": int64(5000)},
		"soundfont": legacySF, "production": production, "cover": nil, "allow_empty_score": false,
		"model_versions": map[string]string{}, "requested_by": owner.ID,
	}
	wantRaw, _ = json.Marshal(expectedInput)
	if err := e.pool.QueryRow(context.Background(), `SELECT input FROM jobs WHERE id=$1::uuid`, render.Job.ID).Scan(&gotRaw); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(compactJSON(t, gotRaw), wantRaw) {
		t.Fatalf("legacy package input changed\n got %s\nwant %s", gotRaw, wantRaw)
	}
	body := renderBody(sf)
	body["accompaniment_mode"] = AccompanimentSynth
	rec, again := e.requestRender(t, owner, p.Revision, body)
	if rec.Code != http.StatusOK || again.Job == nil || again.Job.ID != render.Job.ID {
		t.Fatalf("explicit synth changed legacy render %d %s", rec.Code, rec.Body)
	}
}

func TestAccompanimentRequestValidation(t *testing.T) {
	e := newEnv(t)
	admin, owner := e.user(t, "admin"), e.user(t, "editor")
	sf := e.soundfont(t, admin, sf2("modes-"+randHex(8)))
	p := e.production(t, owner, 3)
	previewCases := map[string]map[string]any{
		"unknown mode":            {"start_ms": 0, "end_ms": 1000, "soundfont_id": sf.ID, "accompaniment_mode": "other"},
		"missing synth soundfont": {"start_ms": 0, "end_ms": 1000},
		"empty synth soundfont":   {"start_ms": 0, "end_ms": 1000, "soundfont_id": ""},
		"explicit synth missing":  {"start_ms": 0, "end_ms": 1000, "accompaniment_mode": "synth"},
		"separated soundfont":     {"start_ms": 0, "end_ms": 1000, "soundfont_id": sf.ID, "accompaniment_mode": "demucs_no_vocals"},
		"separated empty font":    {"start_ms": 0, "end_ms": 1000, "soundfont_id": "", "accompaniment_mode": "demucs_no_vocals"},
		"browser object keys":     {"start_ms": 0, "end_ms": 1000, "accompaniment_mode": "demucs_no_vocals", "stems": map[string]any{"drums": map[string]any{"storage_key": "foreign"}}},
	}
	for name, body := range previewCases {
		if rec := e.do(t, &owner, "POST", "/v1/revisions/"+p.Revision+"/previews", body); rec.Code != http.StatusBadRequest {
			t.Errorf("preview %s: %d %s", name, rec.Code, rec.Body)
		}
	}
	renderCases := map[string]map[string]any{
		"unknown mode":            {"reviewed": true, "soundfont_id": sf.ID, "accompaniment_mode": "other"},
		"missing synth soundfont": {"reviewed": true},
		"empty synth soundfont":   {"reviewed": true, "soundfont_id": ""},
		"explicit synth missing":  {"reviewed": true, "accompaniment_mode": "synth"},
		"separated soundfont":     {"reviewed": true, "soundfont_id": sf.ID, "accompaniment_mode": "demucs_no_vocals"},
		"separated empty font":    {"reviewed": true, "soundfont_id": "", "accompaniment_mode": "demucs_no_vocals"},
	}
	for name, body := range renderCases {
		if rec, _ := e.requestRender(t, owner, p.Revision, body); rec.Code != http.StatusBadRequest {
			t.Errorf("render %s: %d %s", name, rec.Code, rec.Body)
		}
	}
	rec, _ := e.requestRender(t, owner, p.Revision, map[string]any{"accompaniment_mode": "demucs_no_vocals", "reviewed": false})
	if rec.Code != http.StatusUnprocessableEntity || code(t, rec) != "review_required" {
		t.Fatalf("separated review: %d %s", rec.Code, rec.Body)
	}
	if n := e.scalar(t, `SELECT count(*)::text FROM jobs WHERE production_id=$1::uuid AND kind IN ('render_preview','render_package')`, p.ID); n != "0" {
		t.Fatalf("invalid requests inserted %s jobs", n)
	}
}

func TestAccompanimentRequestRejectsExplicitJSONNulls(t *testing.T) {
	e := newEnv(t)
	admin, owner := e.user(t, "admin"), e.user(t, "editor")
	sf := e.soundfont(t, admin, sf2("nulls-"+randHex(8)))
	p := e.production(t, owner, 3)
	e.bindRevisionSource(t, p)
	e.validSeparation(t, p, strings.Repeat("c", 64), time.Now())
	const jobsForRequest = `SELECT count(*)::text FROM jobs WHERE production_id=$1::uuid AND kind IN ('render_preview','render_package')`
	tests := []struct {
		name, path, body, wantCode string
	}{
		{"preview null separated soundfont", "/v1/revisions/" + p.Revision + "/previews",
			`{"start_ms":0,"end_ms":1000,"accompaniment_mode":"demucs_no_vocals","soundfont_id":null}`, "soundfont_not_allowed"},
		{"render null separated soundfont", "/v1/revisions/" + p.Revision + "/render",
			`{"reviewed":true,"accompaniment_mode":"demucs_no_vocals","soundfont_id":null}`, "soundfont_not_allowed"},
		{"preview null mode", "/v1/revisions/" + p.Revision + "/previews",
			`{"start_ms":0,"end_ms":1000,"accompaniment_mode":null,"soundfont_id":"` + sf.ID + `"}`, "invalid_accompaniment_mode"},
		{"render null mode", "/v1/revisions/" + p.Revision + "/render",
			`{"reviewed":true,"accompaniment_mode":null,"soundfont_id":"` + sf.ID + `"}`, "invalid_accompaniment_mode"},
		{"preview case variant null separated soundfont", "/v1/revisions/" + p.Revision + "/previews",
			`{"start_ms":0,"end_ms":1000,"accompaniment_mode":"demucs_no_vocals","SoundFont_ID":null}`, "soundfont_not_allowed"},
		{"render case variant null separated soundfont", "/v1/revisions/" + p.Revision + "/render",
			`{"reviewed":true,"accompaniment_mode":"demucs_no_vocals","SoundFont_ID":null}`, "soundfont_not_allowed"},
		{"preview case variant null mode", "/v1/revisions/" + p.Revision + "/previews",
			`{"start_ms":0,"end_ms":1000,"Accompaniment_Mode":null,"soundfont_id":"` + sf.ID + `"}`, "invalid_accompaniment_mode"},
		{"render case variant null mode", "/v1/revisions/" + p.Revision + "/render",
			`{"reviewed":true,"Accompaniment_Mode":null,"soundfont_id":"` + sf.ID + `"}`, "invalid_accompaniment_mode"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			before := e.scalar(t, jobsForRequest, p.ID)
			rec := e.do(t, &owner, "POST", tc.path, tc.body)
			if rec.Code != http.StatusBadRequest {
				t.Errorf("status %d, want 400: %s", rec.Code, rec.Body)
			} else if got := code(t, rec); got != tc.wantCode {
				t.Errorf("code %q, want %q", got, tc.wantCode)
			}
			if after := e.scalar(t, jobsForRequest, p.ID); after != before {
				t.Errorf("job count changed from %s to %s", before, after)
			}
		})
	}
}

func TestSeparatedRequestsRejectUnavailableSourceBoundSnapshots(t *testing.T) {
	e := newEnv(t)
	owner := e.user(t, "editor")
	for _, name := range []string{"legacy null", "wrong source", "foreign separation", "missing separation", "missing stem", "foreign stem", "deleted source"} {
		t.Run(name, func(t *testing.T) {
			p := e.production(t, owner, 2)
			switch name {
			case "legacy null":
				e.validSeparation(t, p, strings.Repeat("c", 64), time.Now())
			case "wrong source":
				e.bindRevisionSource(t, p)
				e.validSeparation(t, p, strings.Repeat("c", 64), time.Now())
				e.exec(t, `UPDATE revisions SET source_sha256=$2 WHERE id=$1::uuid`, p.Revision, randHex(32))
			case "foreign separation":
				e.bindRevisionSource(t, p)
				hash := randHex(32)
				e.insertSeparation(t, p, hash, p.SourceKey+"/other", "htdemucs", separationOutput(p.ID, hash, strings.Repeat("c", 64)), time.Now())
			case "missing separation":
				e.bindRevisionSource(t, p)
			case "missing stem", "foreign stem":
				e.bindRevisionSource(t, p)
				hash := randHex(32)
				out := separationOutput(p.ID, hash, strings.Repeat("c", 64))
				if name == "missing stem" {
					delete(out, "bass")
				} else {
					out["drums"].(map[string]any)["storage_key"] = "productions/foreign/drums.wav"
				}
				e.insertSeparation(t, p, hash, p.SourceKey, "htdemucs", out, time.Now())
			case "deleted source":
				e.bindRevisionSource(t, p)
				e.validSeparation(t, p, strings.Repeat("c", 64), time.Now())
				e.exec(t, `UPDATE sources SET deleted_at=now() WHERE production_id=$1::uuid`, p.ID)
			}
			rec := e.do(t, &owner, "POST", "/v1/revisions/"+p.Revision+"/previews", separatedPreviewBody())
			if rec.Code != http.StatusConflict || code(t, rec) != "separation_unavailable" {
				t.Fatalf("preview %d %s", rec.Code, rec.Body)
			}
			renderRec, _ := e.requestRender(t, owner, p.Revision, separatedRenderBody())
			if renderRec.Code != http.StatusConflict || code(t, renderRec) != "separation_unavailable" {
				t.Fatalf("render %d %s", renderRec.Code, renderRec.Body)
			}
			if n := e.scalar(t, `SELECT count(*)::text FROM jobs WHERE production_id=$1::uuid AND kind IN ('render_preview','render_package')`, p.ID); n != "0" {
				t.Fatalf("unavailable separation inserted %s jobs", n)
			}
		})
	}
}

func TestSeparatedPreviewSnapshotsExactStemsAndCoalesces(t *testing.T) {
	e := newEnv(t)
	owner := e.user(t, "editor")
	p := e.production(t, owner, 0)
	e.bindRevisionSource(t, p)
	stemSHA := strings.Repeat("c", 64)
	fixture := e.validSeparation(t, p, stemSHA, time.Now())
	rec := e.do(t, &owner, "POST", "/v1/revisions/"+p.Revision+"/previews", separatedPreviewBody())
	if rec.Code != http.StatusAccepted {
		t.Fatalf("preview %d %s", rec.Code, rec.Body)
	}
	res := decodeBody[PreviewResult](t, rec)
	in := e.jobInput(t, res.Job.ID)
	if len(in) != 9 || in["revision_id"] != p.Revision || in["start_ms"].(float64) != 0 || in["end_ms"].(float64) != 2000 ||
		in["renderer_version"] != "test-renderer-1" || in["accompaniment_mode"] != AccompanimentDemucsNoVocals ||
		in["source_sha256"] != p.SourceSHA || in["demucs_model"] != "htdemucs" || in["mix_version"] != DemucsNoVocalsMixVersion {
		t.Fatalf("input %#v", in)
	}
	if _, ok := in["soundfont"]; ok {
		t.Fatalf("separated preview contains SoundFont: %#v", in)
	}
	stems := in["stems"].(map[string]any)
	if len(stems) != 3 {
		t.Fatalf("stems %#v", stems)
	}
	for _, name := range []string{"drums", "bass", "other"} {
		stem := stems[name].(map[string]any)
		wantKey := "productions/" + p.ID + "/working/separate/" + fixture.InputHash + "/" + name + ".wav"
		if len(stem) != 5 || stem["kind"] != "stem_"+name || stem["storage_key"] != wantKey || stem["mime"] != "audio/wav" ||
			stem["size_bytes"].(float64) != 1 || stem["sha256"] != stemSHA {
			t.Errorf("%s: %#v", name, stem)
		}
	}
	if _, ok := stems["vocals"]; ok {
		t.Fatal("vocals entered preview snapshot")
	}
	again := e.do(t, &owner, "POST", "/v1/revisions/"+p.Revision+"/previews", separatedPreviewBody())
	if again.Code != http.StatusOK || decodeBody[PreviewResult](t, again).Job.ID != res.Job.ID {
		t.Fatalf("coalescing %d %s", again.Code, again.Body)
	}
}

func TestSeparatedRenderAllowsEmptyScoreWithoutSoundFont(t *testing.T) {
	e := newEnv(t)
	owner := e.user(t, "editor")
	p := e.production(t, owner, 0)
	e.bindRevisionSource(t, p)
	stemSHA := strings.Repeat("c", 64)
	fixture := e.validSeparation(t, p, stemSHA, time.Now())
	rec, res := e.requestRender(t, owner, p.Revision, separatedRenderBody())
	if rec.Code != http.StatusAccepted || res.Job == nil {
		t.Fatalf("render %d %s", rec.Code, rec.Body)
	}
	in := e.jobInput(t, res.Job.ID)
	if len(in) != 17 || in["accompaniment_mode"] != AccompanimentDemucsNoVocals || in["source_sha256"] != p.SourceSHA ||
		in["demucs_model"] != "htdemucs" || in["mix_version"] != DemucsNoVocalsMixVersion || in["allow_empty_score"] != false {
		t.Fatalf("input %#v", in)
	}
	if _, ok := in["soundfont"]; ok {
		t.Fatalf("separated package contains SoundFont: %#v", in)
	}
	stems := in["stems"].(map[string]any)
	if len(stems) != 3 || stems["drums"].(map[string]any)["storage_key"] != "productions/"+p.ID+"/working/separate/"+fixture.InputHash+"/drums.wav" {
		t.Fatalf("stems %#v", stems)
	}
	revisionSHA := e.scalar(t, `SELECT encode(sha256(convert_to(jsonb_build_object('score', score, 'lyrics', lyrics, 'visualizer', visualizer, 'settings', settings)::text, 'UTF8')), 'hex') FROM revisions WHERE id=$1::uuid`, p.Revision)
	expectedStems := map[string]stemDescriptor{}
	for _, name := range []string{"drums", "bass", "other"} {
		expectedStems[name] = stemDescriptor{Kind: "stem_" + name,
			StorageKey: "productions/" + p.ID + "/working/separate/" + fixture.InputHash + "/" + name + ".wav",
			MIME:       "audio/wav", SizeBytes: 1, SHA256: stemSHA}
	}
	config := map[string]any{
		"revision_id": p.Revision, "revision_sha256": revisionSHA, "source_sha256": p.SourceSHA,
		"production":   map[string]any{"title": "Песня", "artist": "Артист", "language": "ru", "duration_ms": int64(5000)},
		"cover_sha256": nil, "renderer_version": "test-renderer-1", "accompaniment_mode": AccompanimentDemucsNoVocals,
		"demucs_model": "htdemucs", "mix_version": DemucsNoVocalsMixVersion, "stems": expectedStems,
	}
	raw, _ := json.Marshal(config)
	if res.RenderConfigHash != sha(raw) {
		t.Fatalf("separated config hash %s, want %s", res.RenderConfigHash, sha(raw))
	}
}

func TestSeparatedSnapshotFieldsChangeInputAndConfigHashes(t *testing.T) {
	newStems := func() map[string]any {
		out := map[string]any{}
		for _, name := range []string{"drums", "bass", "other"} {
			out[name] = map[string]any{"kind": "stem_" + name, "storage_key": "productions/p/working/separate/h/" + name + ".wav",
				"mime": "audio/wav", "size_bytes": int64(1), "sha256": strings.Repeat("c", 64)}
		}
		return out
	}
	base := map[string]any{"accompaniment_mode": AccompanimentDemucsNoVocals, "source_sha256": strings.Repeat("b", 64),
		"demucs_model": "htdemucs", "mix_version": DemucsNoVocalsMixVersion, "stems": newStems()}
	baseHash, _, err := inputHash("render_preview", base)
	if err != nil {
		t.Fatal(err)
	}
	baseConfigRaw, _ := json.Marshal(base)
	baseConfigHash := sha(baseConfigRaw)
	tests := map[string]func(map[string]any){
		"mode":   func(v map[string]any) { v["accompaniment_mode"] = AccompanimentSynth },
		"source": func(v map[string]any) { v["source_sha256"] = strings.Repeat("d", 64) },
		"model":  func(v map[string]any) { v["demucs_model"] = "other-model" },
		"mix":    func(v map[string]any) { v["mix_version"] = "other-mix" },
	}
	for _, name := range []string{"drums", "bass", "other"} {
		stemName := name
		tests[name+" key"] = func(v map[string]any) {
			v["stems"].(map[string]any)[stemName].(map[string]any)["storage_key"] = "other-key"
		}
		tests[name+" sha"] = func(v map[string]any) {
			v["stems"].(map[string]any)[stemName].(map[string]any)["sha256"] = strings.Repeat("e", 64)
		}
		tests[name+" size"] = func(v map[string]any) {
			v["stems"].(map[string]any)[stemName].(map[string]any)["size_bytes"] = int64(2)
		}
	}
	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			raw, _ := json.Marshal(base)
			var changed map[string]any
			_ = json.Unmarshal(raw, &changed)
			mutate(changed)
			gotHash, _, err := inputHash("render_preview", changed)
			if err != nil {
				t.Fatal(err)
			}
			changedRaw, _ := json.Marshal(changed)
			if gotHash == baseHash || sha(changedRaw) == baseConfigHash {
				t.Fatal("snapshot change did not change hashes")
			}
		})
	}
}

func TestSeparatedRetryKeepsSnapshotAndNewRequestUsesLatest(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	owner := e.user(t, "editor")
	p := e.production(t, owner, 2)
	e.bindRevisionSource(t, p)
	e.validSeparation(t, p, strings.Repeat("c", 64), time.Now())
	rec, first := e.requestRender(t, owner, p.Revision, separatedRenderBody())
	if rec.Code != http.StatusAccepted {
		t.Fatalf("first render %d %s", rec.Code, rec.Body)
	}
	originalInput := e.scalar(t, `SELECT input::text FROM jobs WHERE id=$1::uuid`, first.Job.ID)
	tok := e.lease(t, first.Job.ID)
	if _, err := e.jobs.Fail(ctx, first.Job.ID, jobs.FailInput{LeaseToken: tok, Code: "render_failed", Message: "boom"}); err != nil {
		t.Fatal(err)
	}
	newSHA := strings.Repeat("d", 64)
	newer := e.validSeparation(t, p, newSHA, time.Now().Add(time.Minute))
	if _, err := e.jobs.Retry(ctx, owner, first.Job.ID); err != nil {
		t.Fatal(err)
	}
	if got := e.scalar(t, `SELECT input::text FROM jobs WHERE id=$1::uuid`, first.Job.ID); got != originalInput {
		t.Fatalf("retry changed immutable input\n got %s\nwant %s", got, originalInput)
	}
	rec, second := e.requestRender(t, owner, p.Revision, separatedRenderBody())
	if rec.Code != http.StatusAccepted || second.Job == nil || second.Job.ID == first.Job.ID || second.Job.InputHash == first.Job.InputHash {
		t.Fatalf("new snapshot request %d %s", rec.Code, rec.Body)
	}
	newInput := e.jobInput(t, second.Job.ID)
	stems := newInput["stems"].(map[string]any)
	if stems["drums"].(map[string]any)["sha256"] != newSHA ||
		stems["drums"].(map[string]any)["storage_key"] != "productions/"+p.ID+"/working/separate/"+newer.InputHash+"/drums.wav" {
		t.Fatalf("new request did not select latest snapshot: %#v", stems)
	}
	if got := e.scalar(t, `SELECT input::text FROM jobs WHERE id=$1::uuid`, first.Job.ID); got != originalInput {
		t.Fatal("new request changed failed retried row")
	}
}

// ---- publication ----

func TestPublishVerifiedPackageAndServeIt(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	admin, owner, stranger := e.user(t, "admin"), e.user(t, "editor"), e.user(t, "editor")
	sf := e.soundfont(t, admin, sf2("pub-"+randHex(8)))
	p := e.production(t, owner, 3)
	_, res := e.requestRender(t, owner, p.Revision, renderBody(sf))
	tok := e.lease(t, res.Job.ID)
	r := e.renderPackage(t, res.Job.ID, nil)
	if err := e.jobs.Complete(ctx, res.Job.ID, jobs.CompleteInput{LeaseToken: tok, Output: r.output}); err != nil {
		t.Fatal(err)
	}
	if e.status(t, p.ID) != "published" || e.scalar(t, `SELECT published_revision_id::text FROM productions WHERE id=$1::uuid`, p.ID) != p.Revision {
		t.Fatalf("status %s", e.status(t, p.ID))
	}
	if e.scalar(t, `SELECT current_revision_id::text FROM productions WHERE id=$1::uuid`, p.ID) != p.Revision {
		t.Fatal("current revision moved")
	}
	if n := e.scalar(t, `SELECT count(*)::text FROM assets WHERE storage_key LIKE $1`, jobs.PackagePrefix(p.ID, res.Job.ID)+"%"); n != "10" {
		t.Fatalf("package assets %s", n)
	}
	// list and get
	rec := e.do(t, &owner, "GET", "/v1/productions/"+p.ID+"/packages", nil)
	items := decodeBody[map[string][]Package](t, rec)["items"]
	if rec.Code != 200 || len(items) != 1 || items[0].ID != res.Job.ID || items[0].Version != 1 || items[0].RevisionID != p.Revision ||
		items[0].AccompanimentMode != AccompanimentSynth || items[0].SoundFontID == nil || *items[0].SoundFontID != sf.ID ||
		items[0].DurationMS != 5000 || items[0].RenderConfigHash != res.Job.InputHash {
		t.Fatalf("list %d %s", rec.Code, rec.Body)
	}
	rec = e.do(t, &owner, "GET", "/v1/packages/"+res.Job.ID, nil)
	pkg := decodeBody[Package](t, rec)
	var manifest map[string]any
	_ = json.Unmarshal(pkg.Manifest, &manifest)
	if rec.Code != 200 || manifest["package_id"] != res.Job.ID || len(manifest["files"].([]any)) != 9 {
		t.Fatalf("get %d %s", rec.Code, rec.Body)
	}
	// files: manifest-listed paths only, signed public redirect
	rec = e.do(t, &owner, "GET", "/v1/packages/"+res.Job.ID+"/files/lyrics/cues.vtt", nil)
	if rec.Code != http.StatusFound {
		t.Fatalf("file %d %s", rec.Code, rec.Body)
	}
	if c, b := httpGet(t, rec.Header().Get("Location")); c != 200 || !bytes.Equal(b, r.files["lyrics/cues.vtt"]) {
		t.Fatalf("signed file GET %d", c)
	}
	for _, bad := range []string{"manifest.json", "lyrics/../cover.jpg", "audio/other.flac", "..%2Fx"} {
		// 404, or the mux's 307 path-cleaning redirect: never a signed URL.
		if rec := e.do(t, &owner, "GET", "/v1/packages/"+res.Job.ID+"/files/"+bad, nil); rec.Code != http.StatusNotFound &&
			(rec.Code != http.StatusTemporaryRedirect || strings.Contains(rec.Header().Get("Location"), "X-Amz")) {
			t.Errorf("file %s: %d", bad, rec.Code)
		}
	}
	// ZIP download of exactly the manifest and the nine files
	rec = e.do(t, &owner, "GET", "/v1/packages/"+res.Job.ID+"/download", nil)
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "application/zip" || !strings.Contains(rec.Header().Get("Content-Disposition"), "attachment") {
		t.Fatalf("download %d %v", rec.Code, rec.Header())
	}
	zr, err := zip.NewReader(bytes.NewReader(rec.Body.Bytes()), int64(rec.Body.Len()))
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, f := range zr.File {
		names = append(names, f.Name)
		rc, _ := f.Open()
		b, _ := io.ReadAll(rc)
		rc.Close()
		want, ok := r.files[f.Name]
		if f.Name == "manifest.json" {
			mb, _ := json.Marshal(r.manifest)
			want, ok = mb, true
		}
		if !ok || !bytes.Equal(b, want) {
			t.Errorf("zip entry %s differs", f.Name)
		}
	}
	if len(names) != 10 || names[0] != "manifest.json" {
		t.Fatalf("zip entries %v", names)
	}
	// ownership
	for _, path := range []string{"/v1/productions/" + p.ID + "/packages", "/v1/packages/" + res.Job.ID, "/v1/packages/" + res.Job.ID + "/download",
		"/v1/packages/" + res.Job.ID + "/files/cover.jpg"} {
		if rec := e.do(t, &stranger, "GET", path, nil); rec.Code != http.StatusNotFound {
			t.Errorf("stranger %s: %d", path, rec.Code)
		}
		if rec := e.do(t, &admin, "GET", path, nil); rec.Code >= 400 {
			t.Errorf("admin %s: %d", path, rec.Code)
		}
	}
	// the same revision and configuration returns the existing package
	rec, again := e.requestRender(t, owner, p.Revision, renderBody(sf))
	if rec.Code != http.StatusOK || again.Package == nil || again.Package.ID != res.Job.ID || again.Job != nil {
		t.Fatalf("published repeat %d %s", rec.Code, rec.Body)
	}
	if e.status(t, p.ID) != "published" {
		t.Fatal("repeat changed status")
	}
	// published packages and their assets are immutable
	if _, err := e.pool.Exec(ctx, `UPDATE packages SET duration_ms = 1 WHERE id = $1::uuid`, res.Job.ID); err == nil {
		t.Fatal("package updated")
	}
	if _, err := e.pool.Exec(ctx, `DELETE FROM assets WHERE storage_key LIKE $1`, jobs.PackagePrefix(p.ID, res.Job.ID)+"%"); err == nil {
		t.Fatal("package asset deleted")
	}
	if _, err := e.pool.Exec(ctx, `UPDATE assets SET sha256 = $2 WHERE storage_key = $1`, jobs.PackagePrefix(p.ID, res.Job.ID)+"cover.jpg", strings.Repeat("0", 64)); err == nil {
		t.Fatal("package asset updated")
	}
}

func TestPublishSeparatedPackageV2AndServeIt(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	owner := e.user(t, "editor")
	p := e.production(t, owner, 3)
	e.bindRevisionSource(t, p)
	stemSHA := strings.Repeat("c", 64)
	e.validSeparation(t, p, stemSHA, time.Now())
	rec, res := e.requestRender(t, owner, p.Revision, separatedRenderBody())
	if rec.Code != http.StatusAccepted || res.Job == nil {
		t.Fatalf("render %d %s", rec.Code, rec.Body)
	}
	tok := e.lease(t, res.Job.ID)
	r := e.renderSeparatedPackage(t, res.Job.ID, nil)
	if err := e.jobs.Complete(ctx, res.Job.ID, jobs.CompleteInput{LeaseToken: tok, Output: r.output}); err != nil {
		t.Fatal(err)
	}
	if got := e.scalar(t, `SELECT accompaniment_mode FROM packages WHERE id=$1::uuid`, res.Job.ID); got != AccompanimentDemucsNoVocals {
		t.Fatalf("database accompaniment mode %q", got)
	}
	if got := e.scalar(t, `SELECT soundfont_id::text FROM packages WHERE id=$1::uuid`, res.Job.ID); got != "" {
		t.Fatalf("separated package SoundFont %q", got)
	}
	if n := e.scalar(t, `SELECT count(*)::text FROM assets WHERE storage_key LIKE $1`, jobs.PackagePrefix(p.ID, res.Job.ID)+"%"); n != "10" {
		t.Fatalf("package assets %s", n)
	}

	rec = e.do(t, &owner, "GET", "/v1/productions/"+p.ID+"/packages", nil)
	list := decodeBody[map[string][]map[string]any](t, rec)
	if rec.Code != http.StatusOK || len(list["items"]) != 1 {
		t.Fatalf("list %d %s", rec.Code, rec.Body)
	}
	item := list["items"][0]
	if item["id"] != res.Job.ID || item["accompaniment_mode"] != AccompanimentDemucsNoVocals {
		t.Fatalf("list item %#v", item)
	}
	if _, present := item["soundfont_id"]; present {
		t.Fatalf("separated list leaked soundfont_id: %s", rec.Body)
	}
	rec = e.do(t, &owner, "GET", "/v1/packages/"+res.Job.ID, nil)
	detail := decodeBody[map[string]any](t, rec)
	if rec.Code != http.StatusOK || detail["accompaniment_mode"] != AccompanimentDemucsNoVocals {
		t.Fatalf("detail %d %s", rec.Code, rec.Body)
	}
	if _, present := detail["soundfont_id"]; present {
		t.Fatalf("separated detail leaked soundfont_id: %s", rec.Body)
	}
	manifest := detail["manifest"].(map[string]any)
	accompaniment := manifest["accompaniment"].(map[string]any)
	stems := accompaniment["stems"].(map[string]any)
	if manifest["format_version"].(float64) != 2 || accompaniment["mode"] != AccompanimentDemucsNoVocals || len(stems) != 3 {
		t.Fatalf("manifest %#v", manifest)
	}
	for _, name := range []string{"drums", "bass", "other"} {
		stem := stems[name].(map[string]any)
		if len(stem) != 2 || stem["sha256"] != stemSHA || stem["size_bytes"].(float64) != 1 {
			t.Fatalf("public stem %s: %#v", name, stem)
		}
	}

	rec = e.do(t, &owner, "GET", "/v1/packages/"+res.Job.ID+"/files/lyrics/cues.vtt", nil)
	if rec.Code != http.StatusFound {
		t.Fatalf("file %d %s", rec.Code, rec.Body)
	}
	if c, b := httpGet(t, rec.Header().Get("Location")); c != http.StatusOK || !bytes.Equal(b, r.files["lyrics/cues.vtt"]) {
		t.Fatalf("signed file GET %d", c)
	}
	rec = e.do(t, &owner, "GET", "/v1/packages/"+res.Job.ID+"/download", nil)
	zr, err := zip.NewReader(bytes.NewReader(rec.Body.Bytes()), int64(rec.Body.Len()))
	if rec.Code != http.StatusOK || err != nil || len(zr.File) != 10 || zr.File[0].Name != ManifestName {
		t.Fatalf("separated ZIP %d %v", rec.Code, err)
	}
	for _, f := range zr.File {
		rc, _ := f.Open()
		body, _ := io.ReadAll(rc)
		rc.Close()
		want, ok := r.files[f.Name]
		if f.Name == ManifestName {
			want, err = json.Marshal(r.manifest)
			ok = err == nil
		}
		if !ok || !bytes.Equal(body, want) {
			t.Errorf("ZIP entry %s differs", f.Name)
		}
	}

	rec, again := e.requestRender(t, owner, p.Revision, separatedRenderBody())
	if rec.Code != http.StatusOK || again.Package == nil || again.Package.ID != res.Job.ID || again.Job != nil {
		t.Fatalf("exact separated configuration did not reuse package: %d %s", rec.Code, rec.Body)
	}
}

func TestDifferentAccompanimentConfigurationsPublishDistinctImmutableVersions(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	admin, owner := e.user(t, "admin"), e.user(t, "editor")
	p := e.production(t, owner, 3)
	e.bindRevisionSource(t, p)
	e.validSeparation(t, p, strings.Repeat("c", 64), time.Now())

	publish := func(body map[string]any, separated bool) (RenderResult, rendered) {
		t.Helper()
		rec, res := e.requestRender(t, owner, p.Revision, body)
		if rec.Code != http.StatusAccepted || res.Job == nil {
			t.Fatalf("render %d %s", rec.Code, rec.Body)
		}
		tok := e.lease(t, res.Job.ID)
		var r rendered
		if separated {
			r = e.renderSeparatedPackage(t, res.Job.ID, nil)
		} else {
			r = e.renderPackage(t, res.Job.ID, nil)
		}
		if err := e.jobs.Complete(ctx, res.Job.ID, jobs.CompleteInput{LeaseToken: tok, Output: r.output}); err != nil {
			t.Fatal(err)
		}
		return res, r
	}

	first, _ := publish(separatedRenderBody(), true)
	firstBytes := e.finalBytes(t, p.ID, first.Job.ID)
	sf := e.soundfont(t, admin, sf2("immutable-mode-"+randHex(8)))
	synth, _ := publish(renderBody(sf), false)
	synthBytes := e.finalBytes(t, p.ID, synth.Job.ID)
	if synth.Job.InputHash == first.Job.InputHash || e.scalar(t, `SELECT version::text FROM packages WHERE id=$1::uuid`, synth.Job.ID) != "2" ||
		e.scalar(t, `SELECT accompaniment_mode FROM packages WHERE id=$1::uuid`, synth.Job.ID) != AccompanimentSynth ||
		e.scalar(t, `SELECT soundfont_id::text FROM packages WHERE id=$1::uuid`, synth.Job.ID) != sf.ID {
		t.Fatal("synth mode did not create a distinct v1 package")
	}
	var synthManifest map[string]any
	if err := json.Unmarshal([]byte(e.scalar(t, `SELECT manifest::text FROM packages WHERE id=$1::uuid`, synth.Job.ID)), &synthManifest); err != nil ||
		synthManifest["format_version"].(float64) != 1 {
		t.Fatalf("synth manifest changed: %#v (%v)", synthManifest, err)
	}

	e.validSeparation(t, p, strings.Repeat("d", 64), time.Now().Add(time.Minute))
	changed, _ := publish(separatedRenderBody(), true)
	if changed.Job.InputHash == first.Job.InputHash || changed.Job.InputHash == synth.Job.InputHash ||
		e.scalar(t, `SELECT version::text FROM packages WHERE id=$1::uuid`, changed.Job.ID) != "3" {
		t.Fatal("changed stem snapshot did not create a distinct package version")
	}
	for packageID, before := range map[string]map[string]string{first.Job.ID: firstBytes, synth.Job.ID: synthBytes} {
		after := e.finalBytes(t, p.ID, packageID)
		for path, hash := range before {
			if after[path] != hash {
				t.Fatalf("old package %s file %s changed", packageID, path)
			}
		}
	}
}

func TestSixStemSeparatedPackageVerification(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	owner := e.user(t, "editor")
	for name, mutate := range map[string]func(r *rendered){
		"five stems match":    nil,
		"manifest drops both": func(r *rendered) {
			stems := r.manifest["accompaniment"].(map[string]any)["stems"].(map[string]any)
			delete(stems, "piano")
			delete(stems, "guitar")
		},
	} {
		t.Run(name, func(t *testing.T) {
			p := e.production(t, owner, 3)
			e.bindRevisionSource(t, p)
			inputHash := randHex(32)
			e.insertSeparation(t, p, inputHash, p.SourceKey, "htdemucs_6s", sixStemOutput(p.ID, inputHash, strings.Repeat("c", 64)), time.Now())
			rec, res := e.requestRender(t, owner, p.Revision, separatedRenderBody())
			if rec.Code != http.StatusAccepted || res.Job == nil {
				t.Fatalf("render %d %s", rec.Code, rec.Body)
			}
			tok := e.lease(t, res.Job.ID)
			r := e.renderSeparatedPackage(t, res.Job.ID, mutate)
			err := e.jobs.Complete(ctx, res.Job.ID, jobs.CompleteInput{LeaseToken: tok, Output: r.output})
			if mutate == nil {
				if err != nil {
					t.Fatalf("five-stem package rejected: %v", err)
				}
				return
			}
			var je *jobs.Error
			if !asJobsError(err, &je) || je.Code != "invalid_output" {
				t.Fatalf("want invalid_output, got %v", err)
			}
		})
	}
}

func TestThreeStemRequestRejectsFiveStemManifest(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	owner := e.user(t, "editor")
	p := e.production(t, owner, 3)
	e.bindRevisionSource(t, p)
	e.validSeparation(t, p, strings.Repeat("c", 64), time.Now())
	rec, res := e.requestRender(t, owner, p.Revision, separatedRenderBody())
	if rec.Code != http.StatusAccepted || res.Job == nil {
		t.Fatalf("render %d %s", rec.Code, rec.Body)
	}
	tok := e.lease(t, res.Job.ID)
	r := e.renderSeparatedPackage(t, res.Job.ID, func(r *rendered) {
		stems := r.manifest["accompaniment"].(map[string]any)["stems"].(map[string]any)
		for _, name := range []string{"piano", "guitar"} {
			stems[name] = map[string]any{"sha256": strings.Repeat("ab", 32), "size_bytes": 1}
		}
	})
	err := e.jobs.Complete(ctx, res.Job.ID, jobs.CompleteInput{LeaseToken: tok, Output: r.output})
	var je *jobs.Error
	if !asJobsError(err, &je) || je.Code != "invalid_output" {
		t.Fatalf("want invalid_output, got %v", err)
	}
}

func TestSeparatedPublicationVerificationFailuresCreateNoPackageOrFinalAssets(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	owner := e.user(t, "editor")
	p := e.production(t, owner, 3)
	e.bindRevisionSource(t, p)
	e.validSeparation(t, p, strings.Repeat("c", 64), time.Now())
	rec, res := e.requestRender(t, owner, p.Revision, separatedRenderBody())
	if rec.Code != http.StatusAccepted || res.Job == nil {
		t.Fatalf("render %d %s", rec.Code, rec.Body)
	}
	tok := e.lease(t, res.Job.ID)
	accompaniment := func(r *rendered) map[string]any {
		return r.manifest["accompaniment"].(map[string]any)
	}
	stem := func(r *rendered, name string) map[string]any {
		return accompaniment(r)["stems"].(map[string]any)[name].(map[string]any)
	}
	versions := func(r *rendered) map[string]any { return r.manifest["renderer_versions"].(map[string]any) }
	file := func(r *rendered) map[string]any { return r.manifest["files"].([]any)[0].(map[string]any) }
	cases := map[string]func(r *rendered){
		"missing accompaniment": func(r *rendered) { delete(r.manifest, "accompaniment") },
		"soundfont": func(r *rendered) {
			r.manifest["soundfont"] = map[string]any{"id": "e0af75c1-b57f-4a24-b2ff-a0f775aaf37f", "version": "1", "sha256": strings.Repeat("ab", 32)}
		},
		"storage key": func(r *rendered) { stem(r, "drums")["storage_key"] = "internal/drums.wav" },
		"kind":        func(r *rendered) { stem(r, "drums")["kind"] = "stem_drums" },
		"mime":        func(r *rendered) { stem(r, "drums")["mime"] = "audio/wav" },
		"vocals": func(r *rendered) {
			accompaniment(r)["stems"].(map[string]any)["vocals"] = map[string]any{"sha256": strings.Repeat("ab", 32), "size_bytes": 1}
		},
		"extra stem": func(r *rendered) {
			accompaniment(r)["stems"].(map[string]any)["guitar"] = map[string]any{"sha256": strings.Repeat("ab", 32), "size_bytes": 1}
		},
		"extra field":            func(r *rendered) { r.manifest["extra"] = true },
		"wrong model":            func(r *rendered) { accompaniment(r)["demucs_model"] = "other-model" },
		"wrong mix":              func(r *rendered) { accompaniment(r)["mix_version"] = "other-mix" },
		"wrong renderer mix":     func(r *rendered) { versions(r)["mix"] = "other-mix" },
		"worker format mismatch": func(r *rendered) { versions(r)["worker_format"] = "1" },
		"wrong stem hash":        func(r *rendered) { stem(r, "bass")["sha256"] = strings.Repeat("d", 64) },
		"wrong stem size":        func(r *rendered) { stem(r, "other")["size_bytes"] = 2 },
		"missing ffmpeg":         func(r *rendered) { delete(versions(r), "ffmpeg") },
		"missing worker format":  func(r *rendered) { delete(versions(r), "worker_format") },
		"missing renderer mix":   func(r *rendered) { delete(versions(r), "mix") },
		"wrong file count":       func(r *rendered) { r.manifest["files"] = r.manifest["files"].([]any)[:8] },
		"wrong file MIME":        func(r *rendered) { file(r)["mime"] = "image/png" },
		"wrong file hash":        func(r *rendered) { file(r)["sha256"] = strings.Repeat("e", 64) },
		"wrong file size":        func(r *rendered) { file(r)["size_bytes"] = file(r)["size_bytes"].(int) + 1 },
		"tampered file":          func(r *rendered) { r.files["cover.jpg"] = []byte("tampered") },
		"v1 manifest":            func(r *rendered) { r.manifest["format_version"] = 1 },
		"unknown manifest":       func(r *rendered) { r.manifest["format_version"] = 99 },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			r := e.renderSeparatedPackage(t, res.Job.ID, mutate)
			err := e.jobs.Complete(ctx, res.Job.ID, jobs.CompleteInput{LeaseToken: tok, Output: r.output})
			var je *jobs.Error
			if !asJobsError(err, &je) || je.Code != "invalid_output" {
				t.Fatalf("want invalid_output, got %v", err)
			}
			if e.scalar(t, `SELECT count(*)::text FROM packages WHERE production_id=$1::uuid`, p.ID) != "0" ||
				e.scalar(t, `SELECT count(*)::text FROM assets WHERE production_id=$1::uuid AND storage_key LIKE 'packages/%'`, p.ID) != "0" {
				t.Fatal("invalid separated output changed publication state")
			}
			final := jobs.PackagePrefix(p.ID, res.Job.ID)
			for _, path := range append([]string{ManifestName}, func() []string {
				paths := make([]string, 0, len(PackageFiles))
				for _, f := range PackageFiles {
					paths = append(paths, f.Path)
				}
				return paths
			}()...) {
				if _, err := e.store.Head(ctx, final+path); err != storage.ErrNotFound {
					t.Fatalf("final asset %s exists after rejected output: %v", path, err)
				}
			}
		})
	}
}

func TestVerifierAcceptsIntegralJSONManifestVersionSpellings(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	admin, owner := e.user(t, "admin"), e.user(t, "editor")
	sf := e.soundfont(t, admin, sf2("numeric-version-"+randHex(8)))
	for _, tc := range []struct {
		name      string
		literal   string
		separated bool
		want      float64
	}{
		{name: "v1 decimal", literal: "1.0", want: 1},
		{name: "v1 exponent", literal: "1e0", want: 1},
		{name: "v2 decimal", literal: "2.0", separated: true, want: 2},
		{name: "v2 exponent", literal: "2e0", separated: true, want: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := e.production(t, owner, 3)
			body := renderBody(sf)
			if tc.separated {
				e.bindRevisionSource(t, p)
				e.validSeparation(t, p, strings.Repeat("c", 64), time.Now())
				body = separatedRenderBody()
			}
			_, res := e.requestRender(t, owner, p.Revision, body)
			tok := e.lease(t, res.Job.ID)
			var r rendered
			mutate := func(r *rendered) { r.manifest["format_version"] = json.Number(tc.literal) }
			if tc.separated {
				r = e.renderSeparatedPackage(t, res.Job.ID, mutate)
			} else {
				r = e.renderPackage(t, res.Job.ID, mutate)
			}
			if err := e.jobs.Complete(ctx, res.Job.ID, jobs.CompleteInput{LeaseToken: tok, Output: r.output}); err != nil {
				t.Fatalf("integral JSON version %s was rejected: %v", tc.literal, err)
			}
			var got any
			raw := e.scalar(t, `SELECT manifest::text FROM packages WHERE id=$1::uuid`, res.Job.ID)
			if err := json.Unmarshal([]byte(raw), &got); err != nil {
				t.Fatal(err)
			}
			if got.(map[string]any)["format_version"].(float64) != tc.want {
				t.Fatalf("published manifest version %s: %s", tc.literal, raw)
			}
		})
	}
}

func TestVerifierManifestVersionDispatchFailsClosedExactly(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	admin, owner := e.user(t, "admin"), e.user(t, "editor")
	sf := e.soundfont(t, admin, sf2("invalid-version-"+randHex(8)))
	p := e.production(t, owner, 3)
	_, res := e.requestRender(t, owner, p.Revision, renderBody(sf))
	tok := e.lease(t, res.Job.ID)
	for _, tc := range []struct {
		name  string
		value any
	}{
		{name: "non-integral", value: json.Number("1.5")},
		{name: "near integer", value: json.Number("1.0000000000000000001")},
		{name: "unknown", value: json.Number("3")},
		{name: "string", value: "1"},
		{name: "boolean", value: true},
		{name: "null", value: nil},
		{name: "huge exponent", value: json.Number("1e9999999")},
		{name: "overlong integral", value: json.Number("1." + strings.Repeat("0", 64))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := e.renderPackage(t, res.Job.ID, func(r *rendered) { r.manifest["format_version"] = tc.value })
			err := e.jobs.Complete(ctx, res.Job.ID, jobs.CompleteInput{LeaseToken: tok, Output: r.output})
			var je *jobs.Error
			if !asJobsError(err, &je) || je.Code != "invalid_output" {
				t.Fatalf("want invalid_output, got %v", err)
			}
			if e.scalar(t, `SELECT count(*)::text FROM packages WHERE production_id=$1::uuid`, p.ID) != "0" {
				t.Fatal("invalid version published a package")
			}
			if _, err := e.store.Head(ctx, jobs.PackagePrefix(p.ID, res.Job.ID)+ManifestName); err != storage.ErrNotFound {
				t.Fatalf("invalid version copied a final manifest: %v", err)
			}
		})
	}
}

func TestV2ManifestOnSynthInputCreatesNoPackageOrFinalAssets(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	admin, owner := e.user(t, "admin"), e.user(t, "editor")
	sf := e.soundfont(t, admin, sf2("v2-synth-"+randHex(8)))
	p := e.production(t, owner, 3)
	_, res := e.requestRender(t, owner, p.Revision, renderBody(sf))
	tok := e.lease(t, res.Job.ID)
	r := e.renderPackage(t, res.Job.ID, func(r *rendered) {
		delete(r.manifest, "soundfont")
		r.manifest["format_version"] = 2
		stems := map[string]any{}
		for _, name := range []string{"drums", "bass", "other"} {
			stems[name] = map[string]any{"sha256": strings.Repeat("ab", 32), "size_bytes": 1}
		}
		r.manifest["accompaniment"] = map[string]any{"mode": AccompanimentDemucsNoVocals, "demucs_model": "htdemucs",
			"mix_version": DemucsNoVocalsMixVersion, "stems": stems}
		r.manifest["renderer_versions"] = map[string]any{"ffmpeg": "6", "worker_format": "2", "mix": DemucsNoVocalsMixVersion}
	})
	err := e.jobs.Complete(ctx, res.Job.ID, jobs.CompleteInput{LeaseToken: tok, Output: r.output})
	var je *jobs.Error
	if !asJobsError(err, &je) || je.Code != "invalid_output" {
		t.Fatalf("want invalid_output, got %v", err)
	}
	if e.scalar(t, `SELECT count(*)::text FROM packages WHERE production_id=$1::uuid`, p.ID) != "0" ||
		e.scalar(t, `SELECT count(*)::text FROM assets WHERE production_id=$1::uuid AND storage_key LIKE 'packages/%'`, p.ID) != "0" {
		t.Fatal("v2 output on synth input changed publication state")
	}
	if _, err := e.store.Head(ctx, jobs.PackagePrefix(p.ID, res.Job.ID)+ManifestName); err != storage.ErrNotFound {
		t.Fatalf("v2-on-synth final manifest exists: %v", err)
	}
}

func TestNewerDraftKeepsPublishedPackageAndNeedsEditing(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	admin, owner := e.user(t, "admin"), e.user(t, "editor")
	sf := e.soundfont(t, admin, sf2("draft-"+randHex(8)))
	p := e.production(t, owner, 3)
	_, res := e.requestRender(t, owner, p.Revision, renderBody(sf))
	tok := e.lease(t, res.Job.ID)
	newer := e.revision(t, p, owner, 5) // edited while rendering
	r := e.renderPackage(t, res.Job.ID, nil)
	if err := e.jobs.Complete(ctx, res.Job.ID, jobs.CompleteInput{LeaseToken: tok, Output: r.output}); err != nil {
		t.Fatal(err)
	}
	if st := e.status(t, p.ID); st != "needs_editing" {
		t.Fatalf("status %s", st)
	}
	if e.scalar(t, `SELECT current_revision_id::text FROM productions WHERE id=$1::uuid`, p.ID) != newer ||
		e.scalar(t, `SELECT published_revision_id::text FROM productions WHERE id=$1::uuid`, p.ID) != p.Revision {
		t.Fatal("current/published revision pointers")
	}
	if rec := e.do(t, &owner, "GET", "/v1/packages/"+res.Job.ID, nil); rec.Code != 200 {
		t.Fatalf("published package unavailable: %d", rec.Code)
	}
	// rendering the newer draft publishes version 2 and moves published forward
	_, res2 := e.requestRender(t, owner, newer, renderBody(sf))
	tok2 := e.lease(t, res2.Job.ID)
	r2 := e.renderPackage(t, res2.Job.ID, nil)
	if err := e.jobs.Complete(ctx, res2.Job.ID, jobs.CompleteInput{LeaseToken: tok2, Output: r2.output}); err != nil {
		t.Fatal(err)
	}
	if e.status(t, p.ID) != "published" || e.scalar(t, `SELECT version::text FROM packages WHERE id=$1::uuid`, res2.Job.ID) != "2" ||
		e.scalar(t, `SELECT published_revision_id::text FROM productions WHERE id=$1::uuid`, p.ID) != newer {
		t.Fatal("second publication")
	}
}

func TestPublicationVerificationFailuresChangeNothing(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	admin, owner := e.user(t, "admin"), e.user(t, "editor")
	sf := e.soundfont(t, admin, sf2("bad-"+randHex(8)))
	p := e.production(t, owner, 3)
	_, res := e.requestRender(t, owner, p.Revision, renderBody(sf))
	tok := e.lease(t, res.Job.ID)
	cases := map[string]func(t *testing.T) json.RawMessage{
		"tampered file": func(t *testing.T) json.RawMessage {
			r := e.renderPackage(t, res.Job.ID, func(r *rendered) {
				r.files["video/final.mp4"] = []byte("different bytes than recorded")
			})
			return r.output
		},
		"missing file": func(t *testing.T) json.RawMessage {
			out := e.renderPackage(t, res.Job.ID, nil).output
			if err := e.store.Delete(ctx, jobs.StagingPrefix(p.ID, res.Job.ID)+"audio/accompaniment.m4a"); err != nil {
				t.Fatal(err)
			}
			return out
		},
		"traversal path": func(t *testing.T) json.RawMessage {
			return e.renderPackage(t, res.Job.ID, func(r *rendered) {
				r.manifest["files"].([]any)[0].(map[string]any)["path"] = "../cover.jpg"
			}).output
		},
		"wrong revision": func(t *testing.T) json.RawMessage {
			return e.renderPackage(t, res.Job.ID, func(r *rendered) { r.manifest["revision_id"] = "11111111-1111-4111-8111-111111111111" }).output
		},
		"wrong soundfont": func(t *testing.T) json.RawMessage {
			return e.renderPackage(t, res.Job.ID, func(r *rendered) {
				r.manifest["soundfont"].(map[string]any)["sha256"] = strings.Repeat("1", 64)
			}).output
		},
		"extra field": func(t *testing.T) json.RawMessage {
			return e.renderPackage(t, res.Job.ID, func(r *rendered) { r.manifest["extra"] = true }).output
		},
		"manifest hash": func(t *testing.T) json.RawMessage {
			out := e.renderPackage(t, res.Job.ID, nil).output
			var m map[string]any
			_ = json.Unmarshal(out, &m)
			m["manifest"].(map[string]any)["sha256"] = strings.Repeat("2", 64)
			b, _ := json.Marshal(m)
			return b
		},
		"config hash": func(t *testing.T) json.RawMessage {
			out := e.renderPackage(t, res.Job.ID, nil).output
			var m map[string]any
			_ = json.Unmarshal(out, &m)
			m["render_config_hash"] = strings.Repeat("3", 64)
			b, _ := json.Marshal(m)
			return b
		},
	}
	for name, output := range cases {
		t.Run(name, func(t *testing.T) {
			err := e.jobs.Complete(ctx, res.Job.ID, jobs.CompleteInput{LeaseToken: tok, Output: output(t)})
			var je *jobs.Error
			if !asJobsError(err, &je) || je.Code != "invalid_output" {
				t.Fatalf("want invalid_output, got %v", err)
			}
			if e.status(t, p.ID) != "rendering" || e.scalar(t, `SELECT status::text FROM jobs WHERE id=$1::uuid`, res.Job.ID) != "leased" ||
				e.scalar(t, `SELECT count(*)::text FROM packages WHERE production_id=$1::uuid`, p.ID) != "0" ||
				e.scalar(t, `SELECT published_revision_id::text FROM productions WHERE id=$1::uuid`, p.ID) != "" {
				t.Fatal("state changed")
			}
		})
	}
}

func TestDuplicateCompletionPublishesOnce(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	admin, owner := e.user(t, "admin"), e.user(t, "editor")
	sf := e.soundfont(t, admin, sf2("once-"+randHex(8)))
	p := e.production(t, owner, 3)
	_, res := e.requestRender(t, owner, p.Revision, renderBody(sf))
	tok := e.lease(t, res.Job.ID)
	r := e.renderPackage(t, res.Job.ID, nil)
	var wg sync.WaitGroup
	errs := make([]error, 4)
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs[i] = e.jobs.Complete(ctx, res.Job.ID, jobs.CompleteInput{LeaseToken: tok, Output: r.output})
		}(i)
	}
	wg.Wait()
	ok := 0
	for _, err := range errs {
		if err == nil {
			ok++
		}
	}
	if ok != 1 || e.scalar(t, `SELECT count(*)::text FROM packages WHERE production_id=$1::uuid`, p.ID) != "1" {
		t.Fatalf("completions %v", errs)
	}

	// A later job for the same revision and configuration (e.g. an old failed
	// job retried) returns the existing package instead of a duplicate.
	var dup string
	if err := e.pool.QueryRow(ctx, `INSERT INTO jobs (production_id, revision_id, kind, input_hash, input)
SELECT production_id, revision_id, kind, input_hash, input FROM jobs WHERE id = $1::uuid RETURNING id::text`, res.Job.ID).Scan(&dup); err != nil {
		t.Fatal(err)
	}
	e.exec(t, `UPDATE jobs SET input = input || jsonb_build_object('package_id', $2::text) WHERE id = $1::uuid`, dup, dup)
	dtok := e.lease(t, dup)
	r2 := e.renderPackage(t, dup, nil)
	if err := e.jobs.Complete(ctx, dup, jobs.CompleteInput{LeaseToken: dtok, Output: r2.output}); err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	_ = json.Unmarshal([]byte(e.scalar(t, `SELECT output::text FROM jobs WHERE id=$1::uuid`, dup)), &out)
	if out["published_package_id"] != res.Job.ID || e.scalar(t, `SELECT count(*)::text FROM packages WHERE production_id=$1::uuid`, p.ID) != "1" {
		t.Fatalf("duplicate publication %v", out)
	}
	// The existing package is returned without copying anything for the duplicate job.
	if _, err := e.store.Head(ctx, jobs.PackagePrefix(p.ID, dup)+ManifestName); err != storage.ErrNotFound {
		t.Fatalf("duplicate job copied a final package: %v", err)
	}
}

func TestRenderFailureCancelAndRetryStatus(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	admin, owner := e.user(t, "admin"), e.user(t, "editor")
	sf := e.soundfont(t, admin, sf2("frc-"+randHex(8)))
	p := e.production(t, owner, 3)
	_, res := e.requestRender(t, owner, p.Revision, renderBody(sf))
	tok := e.lease(t, res.Job.ID)
	if _, err := e.jobs.Fail(ctx, res.Job.ID, jobs.FailInput{LeaseToken: tok, Code: "render_failed", Message: "boom"}); err != nil {
		t.Fatal(err)
	}
	if e.status(t, p.ID) != "needs_editing" {
		t.Fatalf("after failure %s", e.status(t, p.ID))
	}
	if _, err := e.jobs.Retry(ctx, owner, res.Job.ID); err != nil {
		t.Fatal(err)
	}
	if e.status(t, p.ID) != "rendering" {
		t.Fatalf("after retry %s", e.status(t, p.ID))
	}
	if _, err := e.jobs.Cancel(ctx, owner, res.Job.ID); err != nil {
		t.Fatal(err)
	}
	if e.status(t, p.ID) != "needs_editing" {
		t.Fatalf("after cancel %s", e.status(t, p.ID))
	}
}

func asJobsError(err error, target **jobs.Error) bool {
	je, ok := err.(*jobs.Error)
	if ok {
		*target = je
	}
	return ok
}

func TestSourceDeletionDuringRenderCancelsItAndNeedsEditing(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	admin, owner := e.user(t, "admin"), e.user(t, "editor")
	sf := e.soundfont(t, admin, sf2("detach-"+randHex(8)))
	p := e.production(t, owner, 3)
	_, res := e.requestRender(t, owner, p.Revision, renderBody(sf))
	if e.status(t, p.ID) != "rendering" {
		t.Fatal("not rendering")
	}
	prods := productions.NewService(productions.NewRepository(e.pool), e.store, productions.Options{MaxSourceBytes: 1 << 20})
	if _, err := prods.DeleteSource(ctx, admin, p.ID); err != nil {
		t.Fatal(err)
	}
	if st := e.scalar(t, `SELECT status::text FROM jobs WHERE id=$1::uuid`, res.Job.ID); st != "cancelled" {
		t.Fatalf("render job %s", st)
	}
	if st := e.status(t, p.ID); st != "needs_editing" {
		t.Fatalf("production %s", st)
	}
}

// finalBytes hashes every final package object (manifest included).
func (e *env) finalBytes(t *testing.T, productionID, packageID string) map[string]string {
	t.Helper()
	paths := []string{ManifestName}
	for _, pf := range PackageFiles {
		paths = append(paths, pf.Path)
	}
	out := map[string]string{}
	for _, f := range paths {
		b, err := e.store.ReadSmall(context.Background(), jobs.PackagePrefix(productionID, packageID)+f, 1<<20)
		if err != nil {
			t.Fatalf("final %s: %v", f, err)
		}
		out[f] = sha(b)
	}
	return out
}

func TestFinalPackageKeysNeverGetPresignedPutAndLeakedStagingURLCannotChangeThem(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	admin, owner := e.user(t, "admin"), e.user(t, "editor")
	sf := e.soundfont(t, admin, sf2("leak-"+randHex(8)))
	p := e.production(t, owner, 3)
	_, res := e.requestRender(t, owner, p.Revision, renderBody(sf))
	tok := e.lease(t, res.Job.ID)
	final := jobs.PackagePrefix(p.ID, res.Job.ID)
	staging := jobs.StagingPrefix(p.ID, res.Job.ID)
	for _, key := range []string{final + "video/final.mp4", final + ManifestName} {
		if _, err := e.jobs.Sign(ctx, jobs.SignInput{JobID: res.Job.ID, LeaseToken: tok, Key: key, Operation: "PUT", ContentType: "video/mp4", Size: 10}); err == nil {
			t.Fatalf("final key %s was signed for PUT", key)
		}
	}
	r := e.renderPackage(t, res.Job.ID, nil)
	// A staging PUT URL issued during the render (e.g. leaked from the worker).
	leaked, err := e.jobs.Sign(ctx, jobs.SignInput{JobID: res.Job.ID, LeaseToken: tok, Key: staging + "video/final.mp4", Operation: "PUT",
		ContentType: "video/mp4", Size: int64(len(r.files["video/final.mp4"]))})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.jobs.Complete(ctx, res.Job.ID, jobs.CompleteInput{LeaseToken: tok, Output: r.output}); err != nil {
		t.Fatal(err)
	}
	before := e.finalBytes(t, p.ID, res.Job.ID)
	if before["video/final.mp4"] != sha(r.files["video/final.mp4"]) {
		t.Fatal("final video differs from the verified staging bytes")
	}
	evil := bytes.Repeat([]byte("X"), len(r.files["video/final.mp4"]))
	if c := httpPut(t, leaked.Method, leaked.URL, leaked.Headers, evil); c != 200 {
		t.Fatalf("leaked staging URL should still write staging: %d", c)
	}
	if got, _ := e.store.ReadSmall(ctx, staging+"video/final.mp4", 1<<20); !bytes.Equal(got, evil) {
		t.Fatal("staging was not overwritten")
	}
	after := e.finalBytes(t, p.ID, res.Job.ID)
	for k, v := range before {
		if after[k] != v {
			t.Fatalf("final %s changed", k)
		}
	}
	// Published downloads still serve the verified bytes.
	rec := e.do(t, &owner, "GET", "/v1/packages/"+res.Job.ID+"/files/video/final.mp4", nil)
	if c, b := httpGet(t, rec.Header().Get("Location")); c != 200 || !bytes.Equal(b, r.files["video/final.mp4"]) {
		t.Fatalf("published file changed (%d)", c)
	}
	rec = e.do(t, &owner, "GET", "/v1/packages/"+res.Job.ID+"/download", nil)
	zr, err := zip.NewReader(bytes.NewReader(rec.Body.Bytes()), int64(rec.Body.Len()))
	if err != nil {
		t.Fatal(err)
	}
	if len(zr.File) != 10 {
		t.Fatalf("zip entries %d", len(zr.File))
	}
	for _, f := range zr.File {
		rc, _ := f.Open()
		b, _ := io.ReadAll(rc)
		rc.Close()
		if sha(b) != before[f.Name] {
			t.Fatalf("zip entry %s changed", f.Name)
		}
	}
	// Assets and the package manifest metadata reference final keys only.
	if n := e.scalar(t, `SELECT count(*)::text FROM assets WHERE production_id = $1::uuid AND storage_key LIKE '%/working/render_package/%'`, p.ID); n != "0" {
		t.Fatalf("staging assets recorded: %s", n)
	}
	if e.scalar(t, `SELECT a.storage_key FROM packages k JOIN assets a ON a.id = k.manifest_asset_id WHERE k.id = $1::uuid`, res.Job.ID) != final+ManifestName {
		t.Fatal("manifest asset is not the final key")
	}
}

func TestCopyPreconditionFailureLeavesNoPackageAndRetryReplacesPartialCopy(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	admin, owner := e.user(t, "admin"), e.user(t, "editor")
	sf := e.soundfont(t, admin, sf2("copy-"+randHex(8)))
	p := e.production(t, owner, 3)
	_, res := e.requestRender(t, owner, p.Revision, renderBody(sf))
	tok := e.lease(t, res.Job.ID)
	r := e.renderPackage(t, res.Job.ID, nil)
	staging := jobs.StagingPrefix(p.ID, res.Job.ID)
	final := jobs.PackagePrefix(p.ID, res.Job.ID)
	// Between verification and its copy, a staged object is overwritten.
	e.verifier.beforeCopy = func(path string) {
		if path == "video/final.mp4" {
			e.putObject(t, staging+path, "video/mp4", []byte("swapped after verification"))
		}
	}
	err := e.jobs.Complete(ctx, res.Job.ID, jobs.CompleteInput{LeaseToken: tok, Output: r.output})
	e.verifier.beforeCopy = nil
	var je *jobs.Error
	if err == nil || asJobsError(err, &je) {
		t.Fatalf("want a retryable (500) copy error, got %v", err)
	}
	if e.scalar(t, `SELECT count(*)::text FROM packages WHERE production_id=$1::uuid`, p.ID) != "0" ||
		e.scalar(t, `SELECT count(*)::text FROM assets WHERE storage_key LIKE 'packages/%' AND production_id=$1::uuid`, p.ID) != "0" ||
		e.scalar(t, `SELECT status::text FROM jobs WHERE id=$1::uuid`, res.Job.ID) != "leased" || e.status(t, p.ID) != "rendering" {
		t.Fatal("copy failure changed state")
	}
	// Objects before the failed one were copied: an unpublished partial final copy.
	if _, err := e.store.Head(ctx, final+"cover.jpg"); err != nil {
		t.Fatalf("expected a partial final copy: %v", err)
	}
	if _, err := e.store.Head(ctx, final+"video/final.mp4"); err != storage.ErrNotFound {
		t.Fatalf("swapped object reached the final prefix: %v", err)
	}
	// A retry re-stages the bytes and publishes once, reusing or replacing the partial copy.
	r2 := e.renderPackage(t, res.Job.ID, nil)
	if err := e.jobs.Complete(ctx, res.Job.ID, jobs.CompleteInput{LeaseToken: tok, Output: r2.output}); err != nil {
		t.Fatal(err)
	}
	got := e.finalBytes(t, p.ID, res.Job.ID)
	for _, f := range PackageFiles {
		if got[f.Path] != sha(r2.files[f.Path]) {
			t.Fatalf("final %s is not the verified bytes", f.Path)
		}
	}
	if e.status(t, p.ID) != "published" || e.scalar(t, `SELECT count(*)::text FROM packages WHERE production_id=$1::uuid`, p.ID) != "1" {
		t.Fatal("retry did not publish the verified package")
	}
}

func TestPartialFinalCopyWithWrongBytesIsReplacedBeforePublication(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	admin, owner := e.user(t, "admin"), e.user(t, "editor")
	sf := e.soundfont(t, admin, sf2("partial-"+randHex(8)))
	p := e.production(t, owner, 3)
	_, res := e.requestRender(t, owner, p.Revision, renderBody(sf))
	tok := e.lease(t, res.Job.ID)
	r := e.renderPackage(t, res.Job.ID, nil)
	final := jobs.PackagePrefix(p.ID, res.Job.ID)
	// An unpublished leftover with unexpected content (no package row exists yet).
	e.putObject(t, final+"lyrics/cues.vtt", "text/vtt", []byte("stale partial copy"))
	if err := e.jobs.Complete(ctx, res.Job.ID, jobs.CompleteInput{LeaseToken: tok, Output: r.output}); err != nil {
		t.Fatal(err)
	}
	if got := e.finalBytes(t, p.ID, res.Job.ID); got["lyrics/cues.vtt"] != sha(r.files["lyrics/cues.vtt"]) {
		t.Fatal("stale partial copy was published")
	}
}

// Media elements may load without the session cookie (Playwright's WebKit
// on Windows does), so the player resolves a short-lived signed URL through
// an authenticated JSON route and gives the browser only that URL.
func TestPackageFileURLAsJSONForMediaElements(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	admin, owner, stranger := e.user(t, "admin"), e.user(t, "editor"), e.user(t, "editor")
	sf := e.soundfont(t, admin, sf2("url-"+randHex(8)))
	p := e.production(t, owner, 3)
	_, res := e.requestRender(t, owner, p.Revision, renderBody(sf))
	tok := e.lease(t, res.Job.ID)
	r := e.renderPackage(t, res.Job.ID, nil)
	if err := e.jobs.Complete(ctx, res.Job.ID, jobs.CompleteInput{LeaseToken: tok, Output: r.output}); err != nil {
		t.Fatal(err)
	}
	rec := e.do(t, &owner, "GET", "/v1/packages/"+res.Job.ID+"/file-url/video/final.mp4", nil)
	if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("file-url %d %v %s", rec.Code, rec.Header(), rec.Body)
	}
	signed := decodeBody[SignedURL](t, rec)
	if !strings.Contains(signed.URL, "X-Amz-Signature") || time.Until(signed.ExpiresAt) <= 0 || time.Until(signed.ExpiresAt) > 11*time.Minute {
		t.Fatalf("signed %+v", signed)
	}
	if c, b := httpGet(t, signed.URL); c != 200 || !bytes.Equal(b, r.files["video/final.mp4"]) {
		t.Fatalf("signed GET %d", c)
	}
	if rec := e.do(t, &stranger, "GET", "/v1/packages/"+res.Job.ID+"/file-url/video/final.mp4", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("stranger %d", rec.Code)
	}
	if rec := e.do(t, nil, "GET", "/v1/packages/"+res.Job.ID+"/file-url/video/final.mp4", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous %d", rec.Code)
	}
	for _, bad := range []string{"manifest.json", "audio/other.flac"} {
		if rec := e.do(t, &owner, "GET", "/v1/packages/"+res.Job.ID+"/file-url/"+bad, nil); rec.Code != http.StatusNotFound {
			t.Errorf("file-url %s: %d", bad, rec.Code)
		}
	}
}

func TestDefaultRendererVersionIsRender4(t *testing.T) {
	// karaoke-render-4: packages carry audio/original.m4a and visualizer/waves.json;
	// the wave is no longer burned into the video.
	if DefaultRendererVersion != "karaoke-render-4" {
		t.Fatalf("DefaultRendererVersion = %q, want karaoke-render-4", DefaultRendererVersion)
	}
}
