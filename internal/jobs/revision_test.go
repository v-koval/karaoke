package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// Initial revision creation when transcribe_score completes: the worker's
// score.json and the lyrics stage's lyrics.json are read from storage and
// become the production's editable draft revision.

// testScore is a small score document (contract v1) whose only note has pitch.
func testScore(pitch int) []byte {
	b, _ := json.Marshal(map[string]any{
		"schema_version": 1, "duration_ms": 2000, "ppq": 480,
		"tempos": []any{map[string]any{"time_ms": 0, "bpm": 120.0}},
		"tracks": []any{map[string]any{
			"id": "0b8f7c3e-2f4a-5d61-9a7e-4c2d8b1f6e93", "name": "Bass", "kind": "pitched", "channel": 0, "program": 33,
			"volume": 100, "pan": 64, "muted": false,
			"notes": []any{map[string]any{"id": "1b8f7c3e-2f4a-5d61-9a7e-4c2d8b1f6e93", "pitch": pitch, "start_ms": 0, "duration_ms": 500, "velocity": 90}},
		}},
	})
	return b
}

func testLyrics(text string) []byte {
	b, _ := json.Marshal(map[string]any{
		"schema_version": 1, "duration_ms": 2000, "language": "en",
		"lines": []any{map[string]any{"id": "2b8f7c3e-2f4a-5d61-9a7e-4c2d8b1f6e93", "text": text, "start_ms": 100, "end_ms": 900, "confidence": 0.9,
			"words": []any{map[string]any{"text": text, "start_ms": 100, "end_ms": 900, "confidence": 0.9}}}},
	})
	return b
}

// storeDraft puts body at the production's working key and returns its artifact.
func (e *env) storeDraft(productionID, kind, rel string, body []byte) AssetInput {
	key := WorkingPrefix(productionID) + rel
	e.signer.putObject(key, body)
	return AssetInput{Kind: kind, StorageKey: key, MIME: "application/json", SizeBytes: int64(len(body)), SHA256: sha(string(body))}
}

// scoreOutput stores score.json (and stand-ins for the MIDI and MusicXML
// exports) under the job's deterministic prefix and returns the worker output.
func (e *env) scoreOutput(productionID, inputHash string, score []byte) json.RawMessage {
	dir := "transcribe_score/" + inputHash + "/"
	s := e.storeDraft(productionID, "score", dir+"score.json", score)
	m := e.storeDraft(productionID, "midi", dir+"score.mid", []byte("MThd"))
	m.MIME = "audio/midi"
	x := e.storeDraft(productionID, "musicxml", dir+"score.musicxml", []byte("<?xml?>"))
	x.MIME = "application/vnd.recordare.musicxml+xml"
	b, _ := json.Marshal(map[string]any{"score": s, "midi": m, "musicxml": x, "tempo_bpm": 120.0, "track_count": 1, "note_count": 1, "warnings": []any{}})
	return b
}

func scoreAssets(output json.RawMessage) []AssetInput {
	var out map[string]AssetInput
	_ = json.Unmarshal(output, &out)
	return []AssetInput{out["score"], out["midi"], out["musicxml"]}
}

// enqueueScore inserts a queued transcribe_score job whose input carries the
// lyrics stage output, as the pipeline composes it.
func (e *env) enqueueScore(t *testing.T, p prod, lyrics []byte) string {
	t.Helper()
	hash := randHex(32)
	art := e.storeDraft(p.ID, "lyrics", "transcribe_lyrics/"+randHex(32)+"/lyrics.json", lyrics)
	input, _ := json.Marshal(map[string]any{"source_key": p.SourceKey, "transcribe_lyrics": map[string]any{"lyrics": art, "language": "en"}})
	var id string
	if err := e.pool.QueryRow(context.Background(), `
INSERT INTO jobs (production_id, kind, input_hash, input, parameters) VALUES ($1::uuid, 'transcribe_score', $2, $3, '{}')
RETURNING id::text`, p.ID, hash, input).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

type revisionRow struct {
	ID, Parent, CreatedBy, Summary string
	Number, Version                int64
	Base                           *int64
	Score, Lyrics, Visualizer      map[string]any
	Settings                       map[string]any
}

func (e *env) revisions(t *testing.T, productionID string) []revisionRow {
	t.Helper()
	rows, err := e.pool.Query(context.Background(), `
SELECT id::text, COALESCE(parent_id::text, ''), created_by::text, change_summary, number, version, base_version, score, lyrics, visualizer, settings
FROM revisions WHERE production_id = $1::uuid ORDER BY number`, productionID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []revisionRow
	for rows.Next() {
		var r revisionRow
		var s, l, v, st []byte
		if err := rows.Scan(&r.ID, &r.Parent, &r.CreatedBy, &r.Summary, &r.Number, &r.Version, &r.Base, &s, &l, &v, &st); err != nil {
			t.Fatal(err)
		}
		_ = json.Unmarshal(s, &r.Score)
		_ = json.Unmarshal(l, &r.Lyrics)
		_ = json.Unmarshal(v, &r.Visualizer)
		_ = json.Unmarshal(st, &r.Settings)
		out = append(out, r)
	}
	return out
}

func (e *env) currentRevision(t *testing.T, productionID string) string {
	t.Helper()
	var id *string
	if err := e.pool.QueryRow(context.Background(), `SELECT current_revision_id::text FROM productions WHERE id = $1::uuid`, productionID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if id == nil {
		return ""
	}
	return *id
}

func jsonEqual(t *testing.T, got map[string]any, want []byte) bool {
	t.Helper()
	var w map[string]any
	if err := json.Unmarshal(want, &w); err != nil {
		t.Fatal(err)
	}
	a, _ := json.Marshal(got)
	b, _ := json.Marshal(w)
	return string(a) == string(b)
}

// completeScore claims the queued score job id and completes it with score.
func (e *env) completeScore(t *testing.T, p prod, id string, score []byte) error {
	t.Helper()
	c := e.claim(t)
	if c.ID != id {
		t.Fatalf("claimed %s, want %s", c.ID, id)
	}
	out := e.scoreOutput(p.ID, c.InputHash, score)
	return e.svc.Complete(context.Background(), id, CompleteInput{LeaseToken: c.LeaseToken, Output: out, Assets: scoreAssets(out)})
}

func TestScoreCompletionPersistsSourceIdentity(t *testing.T) {
	e := newEnv(t)
	owner := e.user(t, "editor")
	p := e.production(t, owner)
	id := e.enqueueScore(t, p, testLyrics("Hello"))
	if err := e.completeScore(t, p, id, testScore(60)); err != nil {
		t.Fatal(err)
	}
	var got *string
	if err := e.pool.QueryRow(context.Background(),
		`SELECT source_sha256 FROM revisions WHERE production_id=$1::uuid`, p.ID).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got == nil || *got != p.SHA {
		t.Fatalf("source_sha256=%v, want %s", got, p.SHA)
	}
}

func TestScoreCompletionCreatesInitialRevision(t *testing.T) {
	e := newEnv(t)
	owner := e.user(t, "editor")
	p := e.production(t, owner)
	id := e.enqueueScore(t, p, testLyrics("Hello"))
	if err := e.completeScore(t, p, id, testScore(60)); err != nil {
		t.Fatal(err)
	}
	revs := e.revisions(t, p.ID)
	if len(revs) != 1 {
		t.Fatalf("revisions %d", len(revs))
	}
	r := revs[0]
	if r.Number != 1 || r.Version != 1 || r.Parent != "" || r.Base != nil || r.CreatedBy != owner.ID {
		t.Fatalf("revision %+v", r)
	}
	if !jsonEqual(t, r.Score, testScore(60)) || !jsonEqual(t, r.Lyrics, testLyrics("Hello")) {
		t.Fatalf("draft content score=%v lyrics=%v", r.Score, r.Lyrics)
	}
	wantVis := []byte(`{"schema_version":1,"theme":"dark","background":"#101828","foreground":"#F4F4F5","show_wave":true}`)
	if !jsonEqual(t, r.Visualizer, wantVis) || len(r.Settings) != 0 {
		t.Fatalf("visualizer %v settings %v", r.Visualizer, r.Settings)
	}
	if e.currentRevision(t, p.ID) != r.ID {
		t.Fatal("current revision not set")
	}
	if st, _ := e.productionStatus(t, p.ID); st != "needs_editing" {
		t.Fatalf("production %s", st)
	}
	if j := e.job(t, id); j.Status != "succeeded" {
		t.Fatalf("job %+v", j)
	}
	if n := e.count(t, `SELECT count(*) FROM assets WHERE production_id=$1::uuid AND kind IN ('score','midi','musicxml')`, p.ID); n != 3 {
		t.Fatalf("score assets %d", n)
	}
}

// Re-attaching identical media yields identical drafts: the current revision
// stays, and no duplicate is created.
func TestIdenticalScoreDraftKeepsCurrentRevision(t *testing.T) {
	e := newEnv(t)
	p := e.production(t, e.user(t, "editor"))
	if err := e.completeScore(t, p, e.enqueueScore(t, p, testLyrics("Hello")), testScore(60)); err != nil {
		t.Fatal(err)
	}
	first := e.currentRevision(t, p.ID)
	e.exec(t, `UPDATE productions SET status='processing' WHERE id=$1::uuid`, p.ID)
	// Same content, different key order and whitespace.
	var doc map[string]any
	_ = json.Unmarshal(testScore(60), &doc)
	reordered, _ := json.MarshalIndent(doc, "", "  ")
	if err := e.completeScore(t, p, e.enqueueScore(t, p, testLyrics("Hello")), reordered); err != nil {
		t.Fatal(err)
	}
	if revs := e.revisions(t, p.ID); len(revs) != 1 || e.currentRevision(t, p.ID) != first {
		t.Fatalf("revisions %d current %s want %s", len(revs), e.currentRevision(t, p.ID), first)
	}
	if st, _ := e.productionStatus(t, p.ID); st != "needs_editing" {
		t.Fatalf("production %s", st)
	}

	// The same documents from a different immutable source are a distinct
	// source-bound child, not a duplicate of the current revision.
	p.SHA = strings.Repeat("cd", 32)
	p.SourceKey = "sources/" + p.ID + "/" + p.SHA
	e.exec(t, `UPDATE sources SET storage_key=$2, sha256=$3 WHERE production_id=$1::uuid`, p.ID, p.SourceKey, p.SHA)
	e.exec(t, `UPDATE productions SET status='processing' WHERE id=$1::uuid`, p.ID)
	if err := e.completeScore(t, p, e.enqueueScore(t, p, testLyrics("Hello")), testScore(60)); err != nil {
		t.Fatal(err)
	}
	revs := e.revisions(t, p.ID)
	if len(revs) != 2 || revs[1].Parent != first || e.currentRevision(t, p.ID) != revs[1].ID {
		t.Fatalf("new source revisions %+v", revs)
	}
	var got *string
	if err := e.pool.QueryRow(context.Background(), `SELECT source_sha256 FROM revisions WHERE id=$1::uuid`, revs[1].ID).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got == nil || *got != p.SHA {
		t.Fatalf("new source_sha256=%v, want %s", got, p.SHA)
	}
}

// A genuinely new source becomes a child of the current (possibly edited)
// revision; existing revisions are never overwritten.
func TestNewSourceDraftBecomesChildOfCurrentRevision(t *testing.T) {
	e := newEnv(t)
	owner := e.user(t, "editor")
	p := e.production(t, owner)
	if err := e.completeScore(t, p, e.enqueueScore(t, p, testLyrics("Hello")), testScore(60)); err != nil {
		t.Fatal(err)
	}
	initial := e.currentRevision(t, p.ID)
	// An editor saved revision 2 on top of the draft.
	var edited string
	if err := e.pool.QueryRow(context.Background(), `
INSERT INTO revisions (production_id, parent_id, number, version, base_version, score, lyrics, visualizer, change_summary, created_by)
SELECT production_id, id, 2, 2, 1, score, '{"edited":true}'::jsonb, visualizer, 'Manual edit', created_by FROM revisions WHERE id = $1::uuid
RETURNING id::text`, initial).Scan(&edited); err != nil {
		t.Fatal(err)
	}
	e.exec(t, `UPDATE productions SET current_revision_id=$2::uuid, status='processing' WHERE id=$1::uuid`, p.ID, edited)

	if err := e.completeScore(t, p, e.enqueueScore(t, p, testLyrics("World")), testScore(64)); err != nil {
		t.Fatal(err)
	}
	revs := e.revisions(t, p.ID)
	if len(revs) != 3 {
		t.Fatalf("revisions %d", len(revs))
	}
	child := revs[2]
	if child.Number != 3 || child.Version != 3 || child.Parent != edited || child.Base == nil || *child.Base != 2 ||
		child.Summary != "Automatic draft from new source" || child.CreatedBy != owner.ID {
		t.Fatalf("child %+v", child)
	}
	if !jsonEqual(t, child.Score, testScore(64)) || !jsonEqual(t, child.Lyrics, testLyrics("World")) {
		t.Fatal("child content")
	}
	if !jsonEqual(t, revs[0].Score, testScore(60)) || !jsonEqual(t, revs[0].Lyrics, testLyrics("Hello")) || revs[1].Lyrics["edited"] != true {
		t.Fatal("existing revisions were modified")
	}
	if e.currentRevision(t, p.ID) != child.ID {
		t.Fatal("current revision is not the new child")
	}
	if st, _ := e.productionStatus(t, p.ID); st != "needs_editing" {
		t.Fatalf("production %s", st)
	}
}

func TestScoreCompletionRejectsReplacedSource(t *testing.T) {
	e := newEnv(t)
	p := e.production(t, e.user(t, "editor"))
	id := e.enqueueScore(t, p, testLyrics("Hello"))
	c := e.claim(t)
	out := e.scoreOutput(p.ID, c.InputHash, testScore(60))
	newSHA := strings.Repeat("cd", 32)
	e.exec(t, `UPDATE sources SET storage_key=$2, sha256=$3 WHERE production_id=$1::uuid`, p.ID,
		"sources/"+p.ID+"/"+newSHA, newSHA)
	err := e.svc.Complete(context.Background(), id, CompleteInput{LeaseToken: c.LeaseToken, Output: out, Assets: scoreAssets(out)})
	if !errors.Is(err, ErrConflict) || codeOf(err) != "source_changed" {
		t.Fatalf("want source_changed, got %v", err)
	}
	if n := e.count(t, `SELECT count(*) FROM revisions WHERE production_id=$1::uuid`, p.ID); n != 0 {
		t.Fatalf("revisions %d", n)
	}
	if j := e.job(t, id); j.Status != "leased" {
		t.Fatalf("job %+v", j)
	}
}

func TestInvalidScoreOutputIsRejectedWithoutMutation(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	p := e.production(t, e.user(t, "editor"))
	tooBig := append([]byte(`{"pad":"`), append([]byte(strings.Repeat("x", 2000)), []byte(`"}`)...)...)
	e.svc.opts.MaxDraftBytes = 1024
	cases := map[string]struct {
		lyrics []byte
		mutate func(c Claim, out map[string]AssetInput)
	}{
		"missing score":    {mutate: func(_ Claim, o map[string]AssetInput) { delete(o, "score") }},
		"missing midi":     {mutate: func(_ Claim, o map[string]AssetInput) { delete(o, "midi") }},
		"missing musicxml": {mutate: func(_ Claim, o map[string]AssetInput) { delete(o, "musicxml") }},
		"wrong score kind": {mutate: func(_ Claim, o map[string]AssetInput) { a := o["score"]; a.Kind = "lyrics"; o["score"] = a }},
		"foreign stage key": {mutate: func(_ Claim, o map[string]AssetInput) {
			o["score"] = e.storeDraft(p.ID, "score", "separate/x/score.json", testScore(60))
		}},
		"other job hash": {mutate: func(_ Claim, o map[string]AssetInput) {
			o["score"] = e.storeDraft(p.ID, "score", "transcribe_score/"+randHex(32)+"/score.json", testScore(60))
		}},
		"object missing": {mutate: func(c Claim, o map[string]AssetInput) {
			a := o["score"]
			a.StorageKey = WorkingPrefix(p.ID) + "transcribe_score/" + c.InputHash + "/gone.json"
			o["score"] = a
		}},
		"sha mismatch": {mutate: func(_ Claim, o map[string]AssetInput) {
			a := o["score"]
			a.SHA256 = strings.Repeat("0", 64)
			o["score"] = a
		}},
		"size mismatch": {mutate: func(_ Claim, o map[string]AssetInput) { a := o["score"]; a.SizeBytes++; o["score"] = a }},
		"not json": {mutate: func(c Claim, o map[string]AssetInput) {
			o["score"] = e.storeDraft(p.ID, "score", "transcribe_score/"+c.InputHash+"/score.json", []byte("{nope"))
		}},
		"json array": {mutate: func(c Claim, o map[string]AssetInput) {
			o["score"] = e.storeDraft(p.ID, "score", "transcribe_score/"+c.InputHash+"/score.json", []byte("[1]"))
		}},
		"invalid utf8": {mutate: func(c Claim, o map[string]AssetInput) {
			o["score"] = e.storeDraft(p.ID, "score", "transcribe_score/"+c.InputHash+"/score.json", []byte("{\"a\":\"\xff\"}"))
		}},
		"too large": {mutate: func(c Claim, o map[string]AssetInput) {
			o["score"] = e.storeDraft(p.ID, "score", "transcribe_score/"+c.InputHash+"/score.json", tooBig)
		}},
		"lyrics not object":  {lyrics: []byte(`"text"`)},
		"lyrics not utf8":    {lyrics: []byte("{\"a\":\"\xfe\"}")},
		"lyrics missing key": {lyrics: nil},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var id string
			if name == "lyrics missing key" {
				id = e.enqueue(t, p, "transcribe_score") // input has no transcribe_lyrics output
			} else {
				lyrics := tc.lyrics
				if lyrics == nil {
					lyrics = testLyrics("Hello")
				}
				id = e.enqueueScore(t, p, lyrics)
			}
			c := e.claim(t)
			raw := e.scoreOutput(p.ID, c.InputHash, testScore(60))
			var out map[string]AssetInput
			_ = json.Unmarshal(raw, &out)
			if tc.mutate != nil {
				tc.mutate(c, out)
			}
			b, _ := json.Marshal(out)
			err := e.svc.Complete(ctx, id, CompleteInput{LeaseToken: c.LeaseToken, Output: b})
			if !errors.Is(err, ErrInvalid) || codeOf(err) != "invalid_output" {
				t.Fatalf("want 422 invalid_output, got %v", err)
			}
			if j := e.job(t, id); j.Status != "leased" || j.Output != nil {
				t.Fatalf("job mutated: %+v", j)
			}
			if n := e.count(t, `SELECT count(*) FROM revisions WHERE production_id=$1::uuid`, p.ID); n != 0 {
				t.Fatalf("%d revisions", n)
			}
			if st, _ := e.productionStatus(t, p.ID); st != "processing" || e.currentRevision(t, p.ID) != "" {
				t.Fatalf("production %s", st)
			}
			// Leave the queue empty for the next case.
			e.exec(t, `UPDATE jobs SET status='cancelled' WHERE id=$1::uuid`, id)
		})
	}
}

// A storage outage is not the worker's fault: the completion fails with a
// non-validation error (HTTP 500), nothing changes, and the worker's
// retryable failure requeues the job.
func TestTransientStorageFailureKeepsScoreJobRetryable(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	p := e.production(t, e.user(t, "editor"))
	id := e.enqueueScore(t, p, testLyrics("Hello"))
	c := e.claim(t)
	out := e.scoreOutput(p.ID, c.InputHash, testScore(60))
	e.signer.readErr = errors.New("storage: get: connection reset")
	err := e.svc.Complete(ctx, id, CompleteInput{LeaseToken: c.LeaseToken, Output: out})
	var je *Error
	if err == nil || errors.As(err, &je) {
		t.Fatalf("want an internal (retryable) error, got %v", err)
	}
	if j := e.job(t, id); j.Status != "leased" || e.count(t, `SELECT count(*) FROM revisions`) != 0 {
		t.Fatalf("mutated after storage failure: %+v", j)
	}
	if _, err := e.svc.Fail(ctx, id, FailInput{LeaseToken: c.LeaseToken, Code: "api_error", Message: "The API answered HTTP 500", Retryable: true}); err != nil {
		t.Fatal(err)
	}
	if j := e.job(t, id); j.Status != "queued" {
		t.Fatalf("job %+v", j)
	}
	e.signer.readErr = nil
	e.makeAvailable(t, id)
	if err := e.completeScore(t, p, id, testScore(60)); err != nil {
		t.Fatal(err)
	}
	if n := e.count(t, `SELECT count(*) FROM revisions WHERE production_id=$1::uuid`, p.ID); n != 1 {
		t.Fatalf("revisions %d", n)
	}
}

func TestScoreCompletionNeedsTheActiveLease(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	p := e.production(t, e.user(t, "editor"))
	id := e.enqueueScore(t, p, testLyrics("Hello"))
	c := e.claim(t)
	out := e.scoreOutput(p.ID, c.InputHash, testScore(60))
	reads := len(e.signer.reads)
	wantLeaseLost(t, "stale token", e.svc.Complete(ctx, id, CompleteInput{LeaseToken: "stale-" + c.LeaseToken, Output: out}))
	if len(e.signer.reads) != reads {
		t.Fatal("storage was read before the lease was verified")
	}
	if err := e.svc.Complete(ctx, id, CompleteInput{LeaseToken: c.LeaseToken, Output: out}); err != nil {
		t.Fatal(err)
	}
	wantLeaseLost(t, "second completion", e.svc.Complete(ctx, id, CompleteInput{LeaseToken: c.LeaseToken, Output: out}))
	if n := e.count(t, `SELECT count(*) FROM revisions WHERE production_id=$1::uuid`, p.ID); n != 1 {
		t.Fatalf("revisions %d", n)
	}

	// A cancelled job's token cannot create a revision either.
	e.exec(t, `UPDATE productions SET status='processing' WHERE id=$1::uuid`, p.ID)
	id2 := e.enqueueScore(t, p, testLyrics("Other"))
	c2 := e.claim(t)
	out2 := e.scoreOutput(p.ID, c2.InputHash, testScore(70))
	if _, err := e.svc.Cancel(ctx, e.user(t, "admin"), id2); err != nil {
		t.Fatal(err)
	}
	wantLeaseLost(t, "cancelled job", e.svc.Complete(ctx, id2, CompleteInput{LeaseToken: c2.LeaseToken, Output: out2}))
	if n := e.count(t, `SELECT count(*) FROM revisions WHERE production_id=$1::uuid`, p.ID); n != 1 {
		t.Fatalf("revisions %d", n)
	}
	if st, _ := e.productionStatus(t, p.ID); st != "cancelled" {
		t.Fatalf("production %s", st)
	}
}

// A failure late in the completion transaction rolls back the revision, the
// production pointer/status and the job state together.
func TestScoreCompletionRollsBackRevisionOnFailure(t *testing.T) {
	e := newEnv(t)
	p := e.production(t, e.user(t, "editor"))
	e.exec(t, `CREATE FUNCTION fail_current_revision() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN RAISE EXCEPTION 'injected failure'; END $$`)
	e.exec(t, `CREATE TRIGGER fail_current_revision BEFORE UPDATE OF current_revision_id ON productions
FOR EACH ROW WHEN (NEW.current_revision_id IS DISTINCT FROM OLD.current_revision_id) EXECUTE FUNCTION fail_current_revision()`)
	t.Cleanup(func() {
		_, _ = e.pool.Exec(context.Background(), `DROP TRIGGER IF EXISTS fail_current_revision ON productions`)
		_, _ = e.pool.Exec(context.Background(), `DROP FUNCTION IF EXISTS fail_current_revision()`)
	})
	id := e.enqueueScore(t, p, testLyrics("Hello"))
	if err := e.completeScore(t, p, id, testScore(60)); err == nil {
		t.Fatal("injected failure did not surface")
	}
	if n := e.count(t, `SELECT count(*) FROM revisions`); n != 0 {
		t.Fatalf("%d revisions survived the rollback", n)
	}
	if j := e.job(t, id); j.Status != "leased" || j.Output != nil {
		t.Fatalf("job %+v", j)
	}
	if st, _ := e.productionStatus(t, p.ID); st != "processing" || e.currentRevision(t, p.ID) != "" {
		t.Fatalf("production %s", st)
	}
	if n := e.count(t, `SELECT count(*) FROM assets WHERE production_id=$1::uuid`, p.ID); n != 0 {
		t.Fatalf("%d assets survived the rollback", n)
	}
}

// The whole automatic chain ends with revision 1 as the current draft.
func TestPipelineChainCreatesInitialRevision(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	p := e.production(t, e.user(t, "editor"))
	e.enqueue(t, p, "ingest")
	for _, kind := range []string{"ingest", "separate", "transcribe_lyrics", "transcribe_score"} {
		c := e.claim(t)
		if c.Kind != kind {
			t.Fatalf("claimed %s, want %s", c.Kind, kind)
		}
		if err := e.svc.Complete(ctx, c.ID, CompleteInput{LeaseToken: c.LeaseToken, Output: e.stageOutput(t, p, c)}); err != nil {
			t.Fatal(err)
		}
	}
	revs := e.revisions(t, p.ID)
	if len(revs) != 1 || revs[0].Number != 1 || e.currentRevision(t, p.ID) != revs[0].ID || !jsonEqual(t, revs[0].Lyrics, testLyrics("Hello")) {
		t.Fatalf("revisions %+v", revs)
	}
}

// The worker's drafts are validated against the full Go contracts (schema and
// semantics) before anything is written: a contract violation is a
// deterministic 422 invalid_output carrying the field paths, and no job,
// asset, revision or production row changes. NUL text, which jsonb cannot
// store, is a validation error rather than a retryable 500.
func TestContractViolatingDraftIsRejectedWithFieldPaths(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	p := e.production(t, e.user(t, "editor"))
	var outside map[string]any
	_ = json.Unmarshal(testScore(60), &outside)
	outside["tracks"].([]any)[0].(map[string]any)["notes"].([]any)[0].(map[string]any)["start_ms"] = 5000
	badScore, _ := json.Marshal(outside)
	cases := []struct {
		name          string
		score, lyrics []byte
		doc, path     string
	}{
		{"note outside duration", badScore, testLyrics("Hello"), "score", "$.tracks[0].notes[0].start_ms"},
		{"extra score property", []byte(strings.Replace(string(testScore(60)), `"ppq":480`, `"ppq":480,"x":1`, 1)), testLyrics("Hello"), "score", "$"},
		{"NUL in lyrics", testScore(60), testLyrics("Hel\x00lo"), "lyrics", "$.lines[0].text"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			id := e.enqueueScore(t, p, tc.lyrics)
			c := e.claim(t)
			out := e.scoreOutput(p.ID, c.InputHash, tc.score)
			err := e.svc.Complete(ctx, id, CompleteInput{LeaseToken: c.LeaseToken, Output: out, Assets: scoreAssets(out)})
			var je *Error
			if !errors.As(err, &je) || je.Kind != KindInvalid || je.Code != "invalid_output" || len(je.Fields) == 0 {
				t.Fatalf("want 422 invalid_output with fields, got %#v", err)
			}
			if f := je.Fields[0]; f.Document != tc.doc || f.Path != tc.path {
				t.Fatalf("field %+v", f)
			}
			if j := e.job(t, id); j.Status != "leased" || j.Output != nil {
				t.Fatalf("job mutated: %+v", j)
			}
			if n := e.count(t, `SELECT count(*) FROM revisions WHERE production_id=$1::uuid`, p.ID); n != 0 {
				t.Fatalf("%d revisions", n)
			}
			if n := e.count(t, `SELECT count(*) FROM assets WHERE production_id=$1::uuid`, p.ID); n != 0 {
				t.Fatalf("%d assets", n)
			}
			if st, _ := e.productionStatus(t, p.ID); st != "processing" || e.currentRevision(t, p.ID) != "" {
				t.Fatalf("production %s", st)
			}
			e.exec(t, `UPDATE jobs SET status='cancelled' WHERE id=$1::uuid`, id)
		})
	}
}

// A numeric overflow (SQLSTATE 22003) while writing a draft revision is a
// deterministic 422 invalid_output, never a retryable 500 (backstop behind
// the contract validator).
func TestDraftNumericOverflowIsInvalidOutput(t *testing.T) {
	err := draftWriteError(fmt.Errorf("insert: %w", &pgconn.PgError{Code: "22003"}))
	var je *Error
	if !errors.As(err, &je) || je.Kind != KindInvalid || je.Code != "invalid_output" || len(je.Fields) != 1 || je.Fields[0].Message != "number is out of range" {
		t.Fatalf("mapped %#v", err)
	}
	other := errors.New("boom")
	if draftWriteError(other) != other {
		t.Fatal("other errors must pass through")
	}
}
