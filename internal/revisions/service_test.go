package revisions

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"karaoke/internal/auth"
	"karaoke/internal/database"
)

// These tests run against a scratch database created next to
// KARAOKE_TEST_DATABASE_URL (dropped afterwards); without it they skip.
var testDatabaseURL string

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func TestMain(m *testing.M) {
	base := os.Getenv("KARAOKE_TEST_DATABASE_URL")
	if base == "" {
		os.Exit(m.Run())
	}
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, base)
	if err != nil {
		fmt.Fprintln(os.Stderr, "revisions tests:", err)
		os.Exit(1)
	}
	name := "karaoke_revisions_test_" + randHex(6)
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		fmt.Fprintln(os.Stderr, "revisions tests: create database:", err)
		os.Exit(1)
	}
	u, _ := url.Parse(base)
	u.Path = "/" + name
	drop := func() {
		_, _ = admin.Exec(context.Background(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
		admin.Close(context.Background())
	}
	if err := database.Up(ctx, u.String()); err != nil {
		drop()
		fmt.Fprintln(os.Stderr, "revisions tests: migrate:", err)
		os.Exit(1)
	}
	testDatabaseURL = u.String()
	code := m.Run()
	drop()
	os.Exit(code)
}

type env struct {
	pool *pgxpool.Pool
	svc  *Service
}

func newEnv(t *testing.T) *env {
	t.Helper()
	if testDatabaseURL == "" {
		t.Skip("KARAOKE_TEST_DATABASE_URL not set; skipping PostgreSQL revision test")
	}
	pool, err := pgxpool.New(context.Background(), testDatabaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return &env{pool: pool, svc: NewService(NewRepository(pool), Options{})}
}

func (e *env) exec(t *testing.T, q string, args ...any) {
	t.Helper()
	if _, err := e.pool.Exec(context.Background(), q, args...); err != nil {
		t.Fatal(err)
	}
}

func (e *env) scan(t *testing.T, q string, args []any, dst ...any) {
	t.Helper()
	if err := e.pool.QueryRow(context.Background(), q, args...).Scan(dst...); err != nil {
		t.Fatal(err)
	}
}

func (e *env) user(t *testing.T, role string) auth.User {
	t.Helper()
	email := "rev-" + role + "-" + randHex(6) + "@revtest.example.com"
	var id string
	e.scan(t, `INSERT INTO users (email, password_hash, role) VALUES ($1, 'x', $2::user_role) RETURNING id::text`, []any{email, role}, &id)
	return auth.User{ID: id, Email: email, Role: role}
}

const (
	trackA = "d0f43cf6-fb6c-4f17-b5fd-366084c2a502"
	trackB = "0b8f7c3e-2f4a-4d61-9a7e-4c2d8b1f6e93"
	noteA1 = "8b2c7048-23ef-45aa-9767-efabf17fbf55"
	noteA2 = "1b8f7c3e-2f4a-4d61-9a7e-4c2d8b1f6e93"
	noteB1 = "2b8f7c3e-2f4a-4d61-9a7e-4c2d8b1f6e93"
	line1  = "219f3c3b-99b0-4970-a1ed-315f1630bb6b"
	line2  = "5d0f2a64-1b7e-4c1a-8f43-9a1b2c3d4e5f"
)

type note struct {
	ID       string `json:"id"`
	Pitch    int    `json:"pitch"`
	Start    int    `json:"start_ms"`
	Duration int    `json:"duration_ms"`
	Velocity int    `json:"velocity"`
}

type track struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Kind    string `json:"kind"`
	Channel int    `json:"channel"`
	Program int    `json:"program"`
	Volume  int    `json:"volume"`
	Pan     int    `json:"pan"`
	Muted   bool   `json:"muted"`
	Notes   []note `json:"notes"`
}

type score struct {
	SchemaVersion int              `json:"schema_version"`
	DurationMS    int              `json:"duration_ms"`
	PPQ           int              `json:"ppq"`
	Tempos        []map[string]any `json:"tempos"`
	Tracks        []track          `json:"tracks"`
}

type word struct {
	Text       string  `json:"text"`
	Start      int     `json:"start_ms"`
	End        int     `json:"end_ms"`
	Confidence float64 `json:"confidence"`
}

type line struct {
	ID         string  `json:"id"`
	Text       string  `json:"text"`
	Start      int     `json:"start_ms"`
	End        int     `json:"end_ms"`
	Confidence float64 `json:"confidence"`
	Words      []word  `json:"words"`
}

type lyrics struct {
	SchemaVersion int    `json:"schema_version"`
	DurationMS    int    `json:"duration_ms"`
	Language      string `json:"language"`
	Lines         []line `json:"lines"`
}

func baseScore() score {
	return score{SchemaVersion: 1, DurationMS: 4000, PPQ: 480, Tempos: []map[string]any{{"time_ms": 0, "bpm": 120}},
		Tracks: []track{
			{ID: trackA, Name: "Bass", Kind: "pitched", Channel: 1, Program: 33, Volume: 100, Pan: 64,
				Notes: []note{{noteA1, 48, 0, 500, 90}, {noteA2, 50, 500, 500, 90}}},
			{ID: trackB, Name: "Drums", Kind: "drums", Channel: 9, Volume: 100, Pan: 64,
				Notes: []note{{noteB1, 36, 0, 100, 100}}},
		}}
}

func baseLyrics() lyrics {
	return lyrics{SchemaVersion: 1, DurationMS: 4000, Language: "en", Lines: []line{
		{ID: line1, Text: "Hello world", Start: 0, End: 1000, Confidence: 0.9,
			Words: []word{{"Hello", 0, 400, 0.9}, {"world", 500, 1000, 0.8}}},
	}}
}

const visualizer = `{"schema_version":1,"theme":"dark","background":"#101828","foreground":"#F4F4F5","show_wave":true}`

func mustJSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

type prod struct {
	ID      string
	Owner   auth.User
	Initial string // revision 1
}

// production creates a needs_editing production whose revision 1 (authored
// by the owner, settings {"tempo_lock":true}) is current.
func (e *env) production(t *testing.T, owner auth.User) prod {
	t.Helper()
	p := prod{Owner: owner}
	e.scan(t, `INSERT INTO productions (title, language, created_by, status) VALUES ('Song', 'en', $1::uuid, 'needs_editing') RETURNING id::text`,
		[]any{owner.ID}, &p.ID)
	e.scan(t, `INSERT INTO revisions (production_id, number, version, score, lyrics, visualizer, settings, change_summary, created_by)
VALUES ($1::uuid, 1, 1, $2::jsonb, $3::jsonb, $4::jsonb, '{"tempo_lock":true}'::jsonb, 'Automatic draft', $5::uuid) RETURNING id::text`,
		[]any{p.ID, string(mustJSON(baseScore())), string(mustJSON(baseLyrics())), visualizer, owner.ID}, &p.Initial)
	e.exec(t, `UPDATE productions SET current_revision_id = $2::uuid WHERE id = $1::uuid`, p.ID, p.Initial)
	return p
}

func childInput(base int64, s score, l lyrics) ChildInput {
	b := base
	return ChildInput{BaseVersion: &b, Score: mustJSON(s), Lyrics: mustJSON(l), Visualizer: json.RawMessage(visualizer), ChangeSummary: "Fix bass"}
}

func (e *env) current(t *testing.T, productionID string) (string, string, *string) {
	t.Helper()
	var cur, status string
	var pub *string
	e.scan(t, `SELECT current_revision_id::text, status::text, published_revision_id::text FROM productions WHERE id = $1::uuid`,
		[]any{productionID}, &cur, &status, &pub)
	return cur, status, pub
}

func (e *env) revisionCount(t *testing.T, productionID string) int {
	t.Helper()
	var n int
	e.scan(t, `SELECT count(*) FROM revisions WHERE production_id = $1::uuid`, []any{productionID}, &n)
	return n
}

// snapshot is the stored row of a revision, for immutability checks.
func (e *env) snapshot(t *testing.T, id string) string {
	t.Helper()
	var s string
	e.scan(t, `SELECT row_to_json(r)::text FROM revisions r WHERE id = $1::uuid`, []any{id}, &s)
	return s
}

func asError(t *testing.T, err error) *Error {
	t.Helper()
	var re *Error
	if !errors.As(err, &re) {
		t.Fatalf("want *revisions.Error, got %v", err)
	}
	return re
}

func TestGetReturnsDocumentsAndMetadata(t *testing.T) {
	e := newEnv(t)
	owner := e.user(t, "editor")
	p := e.production(t, owner)
	r, err := e.svc.Get(context.Background(), owner, p.Initial)
	if err != nil {
		t.Fatal(err)
	}
	if r.ID != p.Initial || r.ProductionID != p.ID || r.Number != 1 || r.Version != 1 || r.ParentID != nil || r.BaseVersion != nil ||
		r.ChangeSummary != "Automatic draft" || r.CreatedBy != owner.ID || r.CreatedAt.IsZero() || !r.Current || r.Published {
		t.Fatalf("metadata %+v", r)
	}
	var s score
	var l lyrics
	var v map[string]any
	if json.Unmarshal(r.Score, &s) != nil || json.Unmarshal(r.Lyrics, &l) != nil || json.Unmarshal(r.Visualizer, &v) != nil {
		t.Fatal("documents are not JSON")
	}
	if len(s.Tracks) != 2 || l.Lines[0].Text != "Hello world" || v["theme"] != "dark" {
		t.Fatalf("documents %+v %+v %v", s, l, v)
	}
	if string(r.Settings) != `{"tempo_lock": true}` && string(r.Settings) != `{"tempo_lock":true}` {
		t.Fatalf("settings %s", r.Settings)
	}
}

func TestCreateChildMakesNewCurrentRevision(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	owner := e.user(t, "editor")
	admin := e.user(t, "admin")
	p := e.production(t, owner)
	before := e.snapshot(t, p.Initial)
	s := baseScore()
	s.Tracks[0].Notes[0].Pitch = 47
	child, err := e.svc.CreateChild(ctx, admin, p.Initial, childInput(1, s, baseLyrics()))
	if err != nil {
		t.Fatal(err)
	}
	if child.Number != 2 || child.Version != 2 || child.ParentID == nil || *child.ParentID != p.Initial || child.BaseVersion == nil ||
		*child.BaseVersion != 1 || child.CreatedBy != admin.ID || child.ChangeSummary != "Fix bass" || !child.Current || child.ProductionID != p.ID {
		t.Fatalf("child %+v", child)
	}
	var got score
	_ = json.Unmarshal(child.Score, &got)
	if got.Tracks[0].Notes[0].Pitch != 47 {
		t.Fatalf("score %s", child.Score)
	}
	var settings map[string]any
	_ = json.Unmarshal(child.Settings, &settings)
	if settings["tempo_lock"] != true {
		t.Fatalf("settings not inherited: %s", child.Settings)
	}
	if cur, status, _ := e.current(t, p.ID); cur != child.ID || status != "needs_editing" {
		t.Fatalf("current %s status %s", cur, status)
	}
	if e.snapshot(t, p.Initial) != before {
		t.Fatal("parent revision was modified")
	}
	// A second edit builds on the child.
	grand, err := e.svc.CreateChild(ctx, owner, child.ID, childInput(2, s, baseLyrics()))
	if err != nil {
		t.Fatal(err)
	}
	if grand.Number != 3 || grand.Version != 3 || *grand.BaseVersion != 2 || grand.CreatedBy != owner.ID {
		t.Fatalf("grandchild %+v", grand)
	}
	got1, _ := e.svc.Get(ctx, owner, p.Initial)
	if got1.Current {
		t.Fatal("old revision still reported current")
	}
}

func TestCreateChildInheritsParentSourceIdentity(t *testing.T) {
	e := newEnv(t)
	owner := e.user(t, "editor")
	p := e.production(t, owner)
	want := strings.Repeat("ab", 32)
	e.exec(t, `UPDATE revisions SET source_sha256=$2 WHERE id=$1::uuid`, p.Initial, want)
	child, err := e.svc.CreateChild(context.Background(), owner, p.Initial, childInput(1, baseScore(), baseLyrics()))
	if err != nil {
		t.Fatal(err)
	}
	var got *string
	e.scan(t, `SELECT source_sha256 FROM revisions WHERE id=$1::uuid`, []any{child.ID}, &got)
	if got == nil || *got != want {
		t.Fatalf("source_sha256=%v, want %s", got, want)
	}
}

func TestConcurrentSavesFromSameVersionExactlyOneWins(t *testing.T) {
	e := newEnv(t)
	owner := e.user(t, "editor")
	p := e.production(t, owner)
	const n = 8
	var wg sync.WaitGroup
	results := make([]error, n)
	ids := make([]string, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			s := baseScore()
			s.Tracks[0].Notes[0].Pitch = 40 + i
			r, err := e.svc.CreateChild(context.Background(), owner, p.Initial, childInput(1, s, baseLyrics()))
			results[i], ids[i] = err, r.ID
		}(i)
	}
	wg.Wait()
	var winner string
	for i, err := range results {
		if err == nil {
			if winner != "" {
				t.Fatal("two saves from the same base version both succeeded")
			}
			winner = ids[i]
			continue
		}
		re := asError(t, err)
		if re.Kind != KindConflict || re.CurrentVersion != 2 || re.CurrentRevisionID == "" {
			t.Fatalf("loser %+v", re)
		}
	}
	if winner == "" {
		t.Fatal("no save succeeded")
	}
	if c := e.revisionCount(t, p.ID); c != 2 {
		t.Fatalf("%d revisions", c)
	}
	if cur, _, _ := e.current(t, p.ID); cur != winner {
		t.Fatalf("current %s, winner %s", cur, winner)
	}
}

func TestStaleBaseVersionIsConflict(t *testing.T) {
	e := newEnv(t)
	owner := e.user(t, "editor")
	p := e.production(t, owner)
	for _, base := range []int64{0, 2, 7} {
		_, err := e.svc.CreateChild(context.Background(), owner, p.Initial, childInput(base, baseScore(), baseLyrics()))
		re := asError(t, err)
		if re.Kind != KindConflict || re.Code != "version_conflict" || re.CurrentVersion != 1 || re.CurrentRevisionID != p.Initial {
			t.Fatalf("base %d: %+v", base, re)
		}
	}
	if c := e.revisionCount(t, p.ID); c != 1 {
		t.Fatalf("%d revisions", c)
	}
}

func TestEditingHistoricalRevisionIsConflict(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	owner := e.user(t, "editor")
	p := e.production(t, owner)
	child, err := e.svc.CreateChild(ctx, owner, p.Initial, childInput(1, baseScore(), baseLyrics()))
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.svc.CreateChild(ctx, owner, p.Initial, childInput(1, baseScore(), baseLyrics()))
	re := asError(t, err)
	if re.Kind != KindConflict || re.Code != "stale_revision" || re.CurrentRevisionID != child.ID || re.CurrentVersion != 2 {
		t.Fatalf("historical edit %+v", re)
	}
	if c := e.revisionCount(t, p.ID); c != 2 {
		t.Fatalf("%d revisions", c)
	}
	if cur, _, _ := e.current(t, p.ID); cur != child.ID {
		t.Fatal("current changed")
	}
}

func TestInvalidDocumentsAre422WithFieldPaths(t *testing.T) {
	e := newEnv(t)
	owner := e.user(t, "editor")
	p := e.production(t, owner)
	outside := baseScore()
	outside.Tracks[0].Notes[0].Start = 5000
	wordOutside := baseLyrics()
	wordOutside.Lines[0].Words[1].End = 2000
	nul := baseLyrics()
	nul.Lines[0].Text = "Hello\x00"
	duplicateChannel := baseScore()
	duplicateChannel.Tracks[1].Kind = "pitched"
	duplicateChannel.Tracks[1].Channel = 1
	subTickCollision := baseScore()
	subTickCollision.Tempos = []map[string]any{{"time_ms": 0, "bpm": 20.7}}
	subTickCollision.Tracks[0].Notes = []note{
		{noteA1, 48, 624, 1, 90},
		{noteA2, 48, 625, 1, 90},
	}
	cases := []struct {
		name      string
		in        ChildInput
		doc, path string
	}{
		{"note outside duration", childInput(1, outside, baseLyrics()), "score", "$.tracks[0].notes[0].start_ms"},
		{"duplicate unmuted channel", childInput(1, duplicateChannel, baseLyrics()), "score", "$.tracks[1].channel"},
		{"same-pitch sub-tick collision", childInput(1, subTickCollision, baseLyrics()), "score", "$.tracks[0].notes[1].start_ms"},
		{"word outside line", childInput(1, baseScore(), wordOutside), "lyrics", "$.lines[0].words[1].end_ms"},
		{"NUL text", childInput(1, baseScore(), nul), "lyrics", "$.lines[0].text"},
		{"bad visualizer", func() ChildInput {
			in := childInput(1, baseScore(), baseLyrics())
			in.Visualizer = json.RawMessage(`{"schema_version":1,"theme":"dark","background":"red","foreground":"#FFFFFF","show_wave":true}`)
			return in
		}(), "visualizer", "$.background"},
		{"missing score", func() ChildInput { in := childInput(1, baseScore(), baseLyrics()); in.Score = nil; return in }(), "score", "$"},
		{"missing base version", func() ChildInput {
			in := childInput(1, baseScore(), baseLyrics())
			in.BaseVersion = nil
			return in
		}(), "request", "$.base_version"},
		{"long summary", func() ChildInput {
			in := childInput(1, baseScore(), baseLyrics())
			in.ChangeSummary = strings.Repeat("я", MaxChangeSummary+1)
			return in
		}(), "request", "$.change_summary"},
		{"NUL summary", func() ChildInput {
			in := childInput(1, baseScore(), baseLyrics())
			in.ChangeSummary = "a\x00b"
			return in
		}(), "request", "$.change_summary"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := e.svc.CreateChild(context.Background(), owner, p.Initial, tc.in)
			re := asError(t, err)
			if re.Kind != KindInvalid || re.Code != "validation_failed" || len(re.Fields) == 0 {
				t.Fatalf("error %+v", re)
			}
			if f := re.Fields[0]; f.Document != tc.doc || f.Path != tc.path || f.Message == "" {
				t.Fatalf("field %+v", f)
			}
			if c := e.revisionCount(t, p.ID); c != 1 {
				t.Fatalf("%d revisions", c)
			}
		})
	}
	// Exactly MaxChangeSummary characters is accepted.
	in := childInput(1, baseScore(), baseLyrics())
	in.ChangeSummary = strings.Repeat("я", MaxChangeSummary)
	if _, err := e.svc.CreateChild(context.Background(), owner, p.Initial, in); err != nil {
		t.Fatal(err)
	}
}

// Editing the published revision creates a draft child; the published
// revision, its package and assets stay as they were and the production
// returns to needs_editing.
func TestEditingPublishedRevisionLeavesPublicationIntact(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	owner := e.user(t, "editor")
	p := e.production(t, owner)
	var assetID, pkgID string
	e.scan(t, `INSERT INTO assets (production_id, revision_id, kind, storage_key, mime, size_bytes, sha256)
VALUES ($1::uuid, $2::uuid, 'manifest', $3, 'application/json', 10, $4) RETURNING id::text`,
		[]any{p.ID, p.Initial, "productions/" + p.ID + "/packages/1/manifest.json", strings.Repeat("ab", 32)}, &assetID)
	var sfID string
	e.scan(t, `INSERT INTO soundfonts (name, version, license_text, storage_key, sha256, size_bytes, created_by)
VALUES ('Font', '1', 'MIT', $1, $2, 100, $3::uuid) RETURNING id::text`,
		[]any{"soundfonts/" + p.ID + "/font.sf2", strings.Repeat("ef", 31) + p.ID[:2], owner.ID}, &sfID)
	e.scan(t, `INSERT INTO packages (production_id, revision_id, version, render_config_hash, manifest_asset_id, created_by,
  soundfont_id, duration_ms, manifest)
VALUES ($1::uuid, $2::uuid, 1, $3, $4::uuid, $5::uuid, $6::uuid, 2000, '{"format_version":1}') RETURNING id::text`,
		[]any{p.ID, p.Initial, strings.Repeat("cd", 32), assetID, owner.ID, sfID}, &pkgID)
	e.exec(t, `UPDATE productions SET status = 'published', published_revision_id = $2::uuid WHERE id = $1::uuid`, p.ID, p.Initial)
	before := e.snapshot(t, p.Initial)
	var pkgBefore string
	e.scan(t, `SELECT row_to_json(k)::text FROM packages k WHERE id = $1::uuid`, []any{pkgID}, &pkgBefore)

	published, err := e.svc.Get(ctx, owner, p.Initial)
	if err != nil || !published.Published {
		t.Fatalf("published flag %+v %v", published, err)
	}
	child, err := e.svc.CreateChild(ctx, owner, p.Initial, childInput(1, baseScore(), baseLyrics()))
	if err != nil {
		t.Fatal(err)
	}
	cur, status, pub := e.current(t, p.ID)
	if cur != child.ID || status != "needs_editing" || pub == nil || *pub != p.Initial {
		t.Fatalf("current %s status %s published %v", cur, status, pub)
	}
	if child.Published {
		t.Fatal("draft child reported as published")
	}
	if e.snapshot(t, p.Initial) != before {
		t.Fatal("published revision modified")
	}
	var pkgAfter string
	e.scan(t, `SELECT row_to_json(k)::text FROM packages k WHERE id = $1::uuid`, []any{pkgID}, &pkgAfter)
	if pkgAfter != pkgBefore {
		t.Fatal("package modified")
	}
}

// A production that is rendering keeps its status, and the render job's
// input (an immutable revision) is untouched.
func TestEditingWhileRenderingKeepsRenderInput(t *testing.T) {
	e := newEnv(t)
	owner := e.user(t, "editor")
	p := e.production(t, owner)
	var jobID string
	e.scan(t, `INSERT INTO jobs (production_id, revision_id, kind, input_hash, status) VALUES ($1::uuid, $2::uuid, 'render_package', $3, 'leased')
RETURNING id::text`, []any{p.ID, p.Initial, randHex(32)}, &jobID)
	e.exec(t, `UPDATE productions SET status = 'rendering' WHERE id = $1::uuid`, p.ID)
	child, err := e.svc.CreateChild(context.Background(), owner, p.Initial, childInput(1, baseScore(), baseLyrics()))
	if err != nil {
		t.Fatal(err)
	}
	cur, status, _ := e.current(t, p.ID)
	if cur != child.ID || status != "rendering" {
		t.Fatalf("current %s status %s", cur, status)
	}
	var rev string
	e.scan(t, `SELECT revision_id::text FROM jobs WHERE id = $1::uuid`, []any{jobID}, &rev)
	if rev != p.Initial {
		t.Fatalf("render input moved to %s", rev)
	}
}

func TestAccessControl(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	owner := e.user(t, "editor")
	other := e.user(t, "editor")
	admin := e.user(t, "admin")
	p := e.production(t, owner)
	q := e.production(t, other)
	for name, id := range map[string]string{
		"foreign":   p.Initial,
		"unknown":   "7b1d9a3e-0c4f-4e8a-9b2d-5f6e7a8b9c0d",
		"malformed": "not-a-uuid",
		"empty":     "",
	} {
		if _, err := e.svc.Get(ctx, other, id); !errors.Is(err, ErrNotFound) {
			t.Errorf("get %s: %v", name, err)
		}
		if _, err := e.svc.CreateChild(ctx, other, id, childInput(1, baseScore(), baseLyrics())); !errors.Is(err, ErrNotFound) {
			t.Errorf("child %s: %v", name, err)
		}
		if _, err := e.svc.Diff(ctx, other, id, q.Initial); !errors.Is(err, ErrNotFound) {
			t.Errorf("diff %s: %v", name, err)
		}
		if _, err := e.svc.Diff(ctx, other, q.Initial, id); id != "" && !errors.Is(err, ErrNotFound) {
			t.Errorf("diff against %s: %v", name, err)
		}
	}
	for name, id := range map[string]string{"foreign": p.ID, "unknown": "7b1d9a3e-0c4f-4e8a-9b2d-5f6e7a8b9c0d", "malformed": "x"} {
		if _, err := e.svc.List(ctx, other, id); !errors.Is(err, ErrNotFound) {
			t.Errorf("list %s: %v", name, err)
		}
	}
	// A foreign body never reaches validation: an invalid body still answers 404.
	bad := childInput(1, baseScore(), baseLyrics())
	bad.Score = json.RawMessage(`{}`)
	if _, err := e.svc.CreateChild(ctx, other, p.Initial, bad); !errors.Is(err, ErrNotFound) {
		t.Errorf("foreign invalid body: %v", err)
	}
	// Uppercase IDs are the same revision.
	if _, err := e.svc.Get(ctx, owner, strings.ToUpper(p.Initial)); err != nil {
		t.Errorf("uppercase id: %v", err)
	}
	// Revisions of two productions cannot be compared.
	if _, err := e.svc.Diff(ctx, admin, p.Initial, q.Initial); !errors.Is(err, ErrNotFound) {
		t.Errorf("cross-production diff: %v", err)
	}
	if _, err := e.svc.Get(ctx, admin, p.Initial); err != nil {
		t.Errorf("admin get: %v", err)
	}
	items, err := e.svc.List(ctx, admin, q.ID)
	if err != nil || len(items) != 1 || items[0].ID != q.Initial {
		t.Errorf("admin list %+v %v", items, err)
	}
	if _, err := e.svc.CreateChild(ctx, admin, q.Initial, childInput(1, baseScore(), baseLyrics())); err != nil {
		t.Errorf("admin child: %v", err)
	}
	if _, err := e.svc.Get(ctx, auth.User{ID: owner.ID, Role: "viewer"}, p.Initial); !errors.Is(err, ErrForbidden) {
		t.Errorf("non-staff: %v", err)
	}
	if _, err := e.svc.Diff(ctx, owner, p.Initial, ""); !errors.Is(err, ErrInvalid) {
		t.Errorf("missing against: %v", err)
	}
}

func TestListIsOrderedWithoutDocuments(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	owner := e.user(t, "editor")
	p := e.production(t, owner)
	child, err := e.svc.CreateChild(ctx, owner, p.Initial, childInput(1, baseScore(), baseLyrics()))
	if err != nil {
		t.Fatal(err)
	}
	items, err := e.svc.List(ctx, owner, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 || items[0].ID != p.Initial || items[1].ID != child.ID || items[0].Current || !items[1].Current {
		t.Fatalf("items %+v", items)
	}
	if items[0].Score != nil || items[1].Lyrics != nil {
		t.Fatal("list carries documents")
	}
}

// A failure late in the transaction leaves no child and the old pointer.
func TestCreateChildRollsBackOnFailure(t *testing.T) {
	e := newEnv(t)
	owner := e.user(t, "editor")
	p := e.production(t, owner)
	fn := "fail_rev_" + randHex(4)
	e.exec(t, `CREATE FUNCTION `+fn+`() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'injected failure'; END $$`)
	e.exec(t, `CREATE TRIGGER `+fn+` BEFORE UPDATE OF current_revision_id ON productions FOR EACH ROW
WHEN (NEW.id = '`+p.ID+`'::uuid) EXECUTE FUNCTION `+fn+`()`)
	t.Cleanup(func() {
		_, _ = e.pool.Exec(context.Background(), `DROP TRIGGER IF EXISTS `+fn+` ON productions`)
		_, _ = e.pool.Exec(context.Background(), `DROP FUNCTION IF EXISTS `+fn+`()`)
	})
	_, err := e.svc.CreateChild(context.Background(), owner, p.Initial, childInput(1, baseScore(), baseLyrics()))
	var re *Error
	if err == nil || errors.As(err, &re) {
		t.Fatalf("want internal error, got %v", err)
	}
	if c := e.revisionCount(t, p.ID); c != 1 {
		t.Fatalf("%d revisions after rollback", c)
	}
	if cur, _, _ := e.current(t, p.ID); cur != p.Initial {
		t.Fatal("pointer moved")
	}
}

func TestDiffMatchesByUUID(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	owner := e.user(t, "editor")
	p := e.production(t, owner)

	// Pure reordering of tracks and notes is not a change.
	s := baseScore()
	s.Tracks[0], s.Tracks[1] = s.Tracks[1], s.Tracks[0]
	s.Tracks[1].Notes[0], s.Tracks[1].Notes[1] = s.Tracks[1].Notes[1], s.Tracks[1].Notes[0]
	reordered, err := e.svc.CreateChild(ctx, owner, p.Initial, childInput(1, s, baseLyrics()))
	if err != nil {
		t.Fatal(err)
	}
	d, err := e.svc.Diff(ctx, owner, reordered.ID, p.Initial)
	if err != nil {
		t.Fatal(err)
	}
	if !d.Empty() {
		t.Fatalf("reorder produced a diff: %+v", d)
	}

	// Real edits.
	s = baseScore()
	s.Tracks[0].Volume = 80                   // track A changed
	s.Tracks[0].Notes[0].Pitch = 49           // note A1 changed
	s.Tracks[0].Notes = s.Tracks[0].Notes[:1] // note A2 removed
	s.Tracks = s.Tracks[:1]                   // track B (and note B1) removed
	s.Tracks = append(s.Tracks, track{ID: "3c8f7c3e-2f4a-4d61-9a7e-4c2d8b1f6e93", Name: "Lead", Kind: "pitched", Channel: 2,
		Volume: 100, Pan: 64, Notes: []note{{"4c8f7c3e-2f4a-4d61-9a7e-4c2d8b1f6e93", 60, 0, 100, 80}}}) // track + note added
	s.Tempos = []map[string]any{{"time_ms": 0, "bpm": 100}}
	l := baseLyrics()
	l.Lines[0].Words[1].Text = "there" // word changed by position
	l.Lines[0].Text = "Hello there"
	l.Lines = append(l.Lines, line{ID: line2, Text: "Again", Start: 1500, End: 2000, Confidence: 0.5, Words: []word{}})
	edited, err := e.svc.CreateChild(ctx, owner, reordered.ID, childInput(2, s, l))
	if err != nil {
		t.Fatal(err)
	}
	d, err = e.svc.Diff(ctx, owner, edited.ID, p.Initial)
	if err != nil {
		t.Fatal(err)
	}
	if d.RevisionID != edited.ID || d.AgainstID != p.Initial {
		t.Fatalf("ids %+v", d)
	}
	ids := func(cs []Change) string {
		var out []string
		for _, c := range cs {
			out = append(out, c.ID)
		}
		return strings.Join(out, ",")
	}
	if ids(d.Score.Tracks.Added) != "3c8f7c3e-2f4a-4d61-9a7e-4c2d8b1f6e93" || ids(d.Score.Tracks.Removed) != trackB ||
		ids(d.Score.Tracks.Changed) != trackA || strings.Join(d.Score.Tracks.Changed[0].Fields, ",") != "volume" {
		t.Fatalf("tracks %+v", d.Score.Tracks)
	}
	if ids(d.Score.Notes.Added) != "4c8f7c3e-2f4a-4d61-9a7e-4c2d8b1f6e93" || ids(d.Score.Notes.Removed) != noteA2+","+noteB1 ||
		ids(d.Score.Notes.Changed) != noteA1 || strings.Join(d.Score.Notes.Changed[0].Fields, ",") != "pitch" ||
		d.Score.Notes.Changed[0].TrackID != trackA || d.Score.Notes.Removed[1].TrackID != trackB {
		t.Fatalf("notes %+v", d.Score.Notes)
	}
	if strings.Join(d.Score.Fields, ",") != "tempos" {
		t.Fatalf("score fields %v", d.Score.Fields)
	}
	if ids(d.Lyrics.Lines.Added) != line2 || len(d.Lyrics.Lines.Removed) != 0 || ids(d.Lyrics.Lines.Changed) != line1 ||
		strings.Join(d.Lyrics.Lines.Changed[0].Fields, ",") != "text,words" || fmt.Sprint(d.Lyrics.Lines.Changed[0].Words) != "[1]" {
		t.Fatalf("lines %+v", d.Lyrics.Lines)
	}
	if len(d.Visualizer.Fields) != 0 || len(d.Lyrics.Fields) != 0 {
		t.Fatalf("other fields %+v %+v", d.Visualizer, d.Lyrics.Fields)
	}

	// A note moving to another track is a change of its track.
	s2 := s
	s2.Tracks = []track{s.Tracks[0], s.Tracks[1]}
	s2.Tracks[0].Notes = nil
	s2.Tracks[0].Notes = []note{}
	s2.Tracks[1].Notes = append([]note{s.Tracks[0].Notes[0]}, s.Tracks[1].Notes...)
	moved, err := e.svc.CreateChild(ctx, owner, edited.ID, childInput(3, s2, l))
	if err != nil {
		t.Fatal(err)
	}
	d, err = e.svc.Diff(ctx, owner, moved.ID, edited.ID)
	if err != nil {
		t.Fatal(err)
	}
	if ids(d.Score.Notes.Changed) != noteA1 || strings.Join(d.Score.Notes.Changed[0].Fields, ",") != "track_id" ||
		d.Score.Notes.Changed[0].TrackID != "3c8f7c3e-2f4a-4d61-9a7e-4c2d8b1f6e93" || len(d.Score.Notes.Added)+len(d.Score.Notes.Removed) != 0 {
		t.Fatalf("moved note %+v", d.Score.Notes)
	}
}

// realHTTP serves the real revision handler and service behind the real auth
// middleware; sessions map tokens to the given database users.
func realHTTP(t *testing.T, e *env, users ...auth.User) (http.Handler, map[string][2]string) {
	t.Helper()
	store := sessionStore{sessions: map[string]auth.SessionRecord{}}
	toks := map[string][2]string{}
	for _, u := range users {
		tok, th, _ := auth.NewToken()
		csrf, ch, _ := auth.NewToken()
		store.sessions[string(th)] = auth.SessionRecord{User: u, Active: true, CSRFHash: ch, ExpiresAt: time.Now().Add(time.Hour)}
		toks[u.ID] = [2]string{tok, csrf}
	}
	mux := http.NewServeMux()
	h := NewHandler(e.svc)
	h.maxBody = 256
	h.Register(mux)
	return auth.NewService(store, auth.Options{TTL: time.Hour}).Middleware(mux), toks
}

func TestRealHTTPForeignRevisionIs404WhateverTheBody(t *testing.T) {
	e := newEnv(t)
	owner := e.user(t, "editor")
	other := e.user(t, "editor")
	p := e.production(t, owner)
	srv, toks := realHTTP(t, e, owner, other)
	post := func(u auth.User, id, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/v1/revisions/"+id+"/children", strings.NewReader(body))
		r.AddCookie(&http.Cookie{Name: auth.SessionCookie, Value: toks[u.ID][0]})
		r.AddCookie(&http.Cookie{Name: auth.CSRFCookie, Value: toks[u.ID][1]})
		r.Header.Set(auth.CSRFHeader, toks[u.ID][1])
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, r)
		return rec
	}
	bodies := map[string]string{
		"malformed":     `{`,
		"unknown field": `{"settings":{}}`,
		"too large":     `{"change_summary":"` + strings.Repeat("x", 400) + `"}`,
	}
	for idName, id := range map[string]string{"foreign": p.Initial, "unknown": "7b1d9a3e-0c4f-4e8a-9b2d-5f6e7a8b9c0d", "malformed": "not-a-uuid"} {
		for bodyName, b := range bodies {
			if rec := post(other, id, b); rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), `"not_found"`) {
				t.Errorf("%s id, %s body: %d %s", idName, bodyName, rec.Code, rec.Body)
			}
		}
	}
	// The owner keeps the body errors.
	if rec := post(owner, p.Initial, bodies["malformed"]); rec.Code != http.StatusBadRequest {
		t.Errorf("owner malformed %d", rec.Code)
	}
	if rec := post(owner, p.Initial, bodies["unknown field"]); rec.Code != http.StatusBadRequest {
		t.Errorf("owner unknown field %d", rec.Code)
	}
	if rec := post(owner, p.Initial, bodies["too large"]); rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("owner oversize %d", rec.Code)
	}
	if c := e.revisionCount(t, p.ID); c != 1 {
		t.Fatalf("%d revisions", c)
	}
}

// The transaction re-checks ownership: an actor that passed preflight but no
// longer owns the production (ownership moved in between) gets 404.
func TestCreateChildRechecksOwnershipInTransaction(t *testing.T) {
	e := newEnv(t)
	owner := e.user(t, "editor")
	other := e.user(t, "editor")
	p := e.production(t, owner)
	if err := e.svc.Authorize(context.Background(), owner, p.Initial); err != nil {
		t.Fatal(err)
	}
	docs, err := e.svc.v.ValidateRevision(mustJSON(baseScore()), mustJSON(baseLyrics()), json.RawMessage(visualizer))
	if err != nil {
		t.Fatal(err)
	}
	e.exec(t, `UPDATE productions SET created_by = $2::uuid WHERE id = $1::uuid`, p.ID, other.ID)
	_, err = e.svc.repo.createChild(context.Background(), p.Initial, 1, docs, "x", owner)
	if !errors.Is(err, errNoRows) {
		t.Fatalf("want not found, got %v", err)
	}
	if c := e.revisionCount(t, p.ID); c != 1 {
		t.Fatalf("%d revisions", c)
	}
}

// PostgreSQL numeric overflow (22003) on a revision write is a 422, never a
// 500; the validator rejects such numbers first, this is the backstop.
func TestNumericOverflowOnWriteIsValidationError(t *testing.T) {
	err := mapWriteError(fmt.Errorf("insert: %w", &pgconn.PgError{Code: "22003", Message: "value overflows numeric format"}))
	re := asError(t, err)
	if re.Kind != KindInvalid || re.Code != "validation_failed" || len(re.Fields) != 1 || re.Fields[0].Path != "$" ||
		re.Fields[0].Message != "number is out of range" || strings.Contains(re.Message, "numeric format") {
		t.Fatalf("mapped %+v", re)
	}
	other := errors.New("connection reset")
	if got := mapWriteError(other); got != other {
		t.Fatalf("other errors must pass through: %v", got)
	}
	unique := &pgconn.PgError{Code: "23505"}
	if got := mapWriteError(unique); got != error(unique) {
		t.Fatalf("23505 is handled by the caller: %v", got)
	}
}
