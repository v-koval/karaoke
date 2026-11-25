package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"karaoke/internal/auth"
)

const testVisualizer = `{"schema_version":1,"theme":"dark","background":"#101828","foreground":"#F4F4F5","show_wave":true}`

// revision inserts a revision of p (number n) and makes it current.
func (e *env) revision(t *testing.T, p prod, owner auth.User, n int) string {
	t.Helper()
	var id string
	if err := e.pool.QueryRow(context.Background(), `
INSERT INTO revisions (production_id, number, version, score, lyrics, visualizer, created_by)
VALUES ($1::uuid, $2, $2, $3::jsonb, $4::jsonb, $5::jsonb, $6::uuid) RETURNING id::text`,
		p.ID, n, string(testScore(40+n)), string(testLyrics("hello")), testVisualizer, owner.ID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	e.exec(t, `UPDATE productions SET current_revision_id = $2::uuid WHERE id = $1::uuid`, p.ID, id)
	return id
}

var testSoundFontKey = "soundfonts/4b6f6c0e-2f9a-4f3e-9d55-2a1c7e0d9b11/" + strings.Repeat("5f", 32) + ".sf2"

// enqueueRender inserts a queued render job for revision rev the way the
// packages service does (package_id = job id for render_package).
func (e *env) enqueueRender(t *testing.T, p prod, rev, kind string) (string, string) {
	t.Helper()
	hash := randHex(32)
	var id string
	if err := e.pool.QueryRow(context.Background(), `
INSERT INTO jobs (production_id, revision_id, kind, input_hash, input) VALUES ($1::uuid, $2::uuid, $3::job_kind, $4, '{}')
RETURNING id::text`, p.ID, rev, kind, hash).Scan(&id); err != nil {
		t.Fatal(err)
	}
	input := map[string]any{"revision_id": rev, "soundfont": map[string]any{"id": "4b6f6c0e-2f9a-4f3e-9d55-2a1c7e0d9b11",
		"version": "1", "sha256": strings.Repeat("5f", 32), "storage_key": testSoundFontKey}}
	if kind == "render_package" {
		input["package_id"] = id
		input["source_key"] = p.SourceKey
		input["cover"] = map[string]any{"storage_key": "productions/" + p.ID + "/covers/cover.png", "sha256": strings.Repeat("aa", 32)}
	} else {
		input["start_ms"], input["end_ms"] = 0, 1000
	}
	b, _ := json.Marshal(input)
	e.exec(t, `UPDATE jobs SET input = $2 WHERE id = $1::uuid`, id, b)
	return id, hash
}

// lease leases job id directly (claims take the oldest job of the database).
func (e *env) lease(t *testing.T, id string) string {
	t.Helper()
	raw, hash, err := auth.NewToken()
	if err != nil {
		t.Fatal(err)
	}
	e.exec(t, `UPDATE jobs SET status='leased', attempts=attempts+1, lease_owner='w', lease_token_hash=$2,
  lease_expires_at=now()+interval '10 minutes', heartbeat_at=now() WHERE id=$1::uuid`, id, hash)
	return raw
}

func TestRenderPreviewSignScope(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	ed := e.user(t, "editor")
	p := e.production(t, ed)
	rev := e.revision(t, p, ed, 1)
	id, hash := e.enqueueRender(t, p, rev, "render_preview")
	tok := e.lease(t, id)
	ok := []SignInput{
		{Key: "productions/" + p.ID + "/working/render_preview/" + hash + "/preview.m4a", Operation: "PUT", ContentType: "audio/mp4", Size: 10},
		{Key: testSoundFontKey, Operation: "GET"},
		{Key: "productions/" + p.ID + "/working/render_preview/" + hash + "/preview.m4a", Operation: "GET"},
	}
	for _, in := range ok {
		in.JobID, in.LeaseToken = id, tok
		if _, err := e.svc.Sign(ctx, in); err != nil {
			t.Errorf("%s %s: %v", in.Operation, in.Key, err)
		}
	}
	denied := []SignInput{
		{Key: "productions/" + p.ID + "/working/ingest/" + hash + "/x.wav", Operation: "PUT", ContentType: "audio/wav", Size: 1},
		{Key: "productions/" + p.ID + "/working/render_preview/" + randHex(32) + "/preview.m4a", Operation: "PUT", ContentType: "audio/mp4", Size: 1},
		{Key: "packages/" + p.ID + "/" + id + "/manifest.json", Operation: "PUT", ContentType: "application/json", Size: 1},
		{Key: "soundfonts/4b6f6c0e-2f9a-4f3e-9d55-2a1c7e0d9b11/" + strings.Repeat("00", 32) + ".sf2", Operation: "GET"},
		{Key: "soundfonts/uploads/4b6f6c0e-2f9a-4f3e-9d55-2a1c7e0d9b11", Operation: "GET"},
		{Key: testSoundFontKey, Operation: "PUT", ContentType: "application/octet-stream", Size: 1},
	}
	for _, in := range denied {
		in.JobID, in.LeaseToken = id, tok
		if _, err := e.svc.Sign(ctx, in); !errors.Is(err, ErrForbidden) {
			t.Errorf("%s %s: want forbidden, got %v", in.Operation, in.Key, err)
		}
	}
}

func TestRenderPackageSignScope(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	ed := e.user(t, "editor")
	p := e.production(t, ed)
	other := e.production(t, ed)
	rev := e.revision(t, p, ed, 1)
	id, _ := e.enqueueRender(t, p, rev, "render_package")
	tok := e.lease(t, id)
	staging := "productions/" + p.ID + "/working/render_package/" + id + "/"
	final := "packages/" + p.ID + "/" + id + "/"
	for _, in := range []SignInput{
		{Key: staging + "video/final.mp4", Operation: "PUT", ContentType: "video/mp4", Size: 10},
		{Key: staging + "manifest.json", Operation: "PUT", ContentType: "application/json", Size: 10},
		{Key: staging + "manifest.json", Operation: "GET"},
		{Key: p.SourceKey, Operation: "GET"},
		{Key: testSoundFontKey, Operation: "GET"},
		{Key: "productions/" + p.ID + "/covers/cover.png", Operation: "GET"},
	} {
		in.JobID, in.LeaseToken = id, tok
		if _, err := e.svc.Sign(ctx, in); err != nil {
			t.Errorf("%s %s: %v", in.Operation, in.Key, err)
		}
	}
	// The final package prefix never gets a presigned PUT (nor GET) for the worker.
	for _, in := range []SignInput{
		{Key: final + "video/final.mp4", Operation: "PUT", ContentType: "video/mp4", Size: 10},
		{Key: final + "manifest.json", Operation: "PUT", ContentType: "application/json", Size: 10},
		{Key: final + "manifest.json", Operation: "GET"},
		{Key: "productions/" + p.ID + "/working/render_package/11111111-1111-4111-8111-111111111111/x", Operation: "PUT", ContentType: "video/mp4", Size: 1},
		{Key: "productions/" + other.ID + "/working/render_package/" + id + "/x", Operation: "PUT", ContentType: "video/mp4", Size: 1},
		{Key: "productions/" + p.ID + "/working/ingest/x", Operation: "PUT", ContentType: "video/mp4", Size: 1},
		{Key: p.SourceKey, Operation: "PUT", ContentType: "audio/mpeg", Size: 1},
		{Key: other.SourceKey, Operation: "GET"},
		{Key: "productions/" + p.ID + "/covers/other.png", Operation: "GET"},
		{Key: "packages/" + p.ID + "/11111111-1111-4111-8111-111111111111/manifest.json", Operation: "GET"},
	} {
		in.JobID, in.LeaseToken = id, tok
		if _, err := e.svc.Sign(ctx, in); !errors.Is(err, ErrForbidden) {
			t.Errorf("%s %s: want forbidden, got %v", in.Operation, in.Key, err)
		}
	}
}

func TestRevisionEndpointReturnsTheJobsExactRevision(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	ed := e.user(t, "editor")
	p := e.production(t, ed)
	rev := e.revision(t, p, ed, 1)
	id, _ := e.enqueueRender(t, p, rev, "render_preview")
	tok := e.lease(t, id)
	e.revision(t, p, ed, 2) // a newer current revision must not leak into the job
	got, err := e.svc.Revision(ctx, id, tok)
	if err != nil {
		t.Fatal(err)
	}
	var score map[string]any
	_ = json.Unmarshal(got.Score, &score)
	note := score["tracks"].([]any)[0].(map[string]any)["notes"].([]any)[0].(map[string]any)
	if got.ID != rev || got.ProductionID != p.ID || note["pitch"].(float64) != 41 || len(got.Lyrics) == 0 || len(got.Visualizer) == 0 {
		t.Fatalf("revision %+v pitch %v", got, note["pitch"])
	}
	_, err = e.svc.Revision(ctx, id, "stale")
	wantLeaseLost(t, "revision with stale token", err)
	ing := e.enqueue(t, p, "ingest")
	itok := e.lease(t, ing)
	if _, err := e.svc.Revision(ctx, ing, itok); !errors.Is(err, ErrInvalid) {
		t.Fatalf("pipeline job revision: %v", err)
	}
}

func previewOutput(p prod, hash string) json.RawMessage {
	b, _ := json.Marshal(map[string]any{"preview": AssetInput{Kind: "preview",
		StorageKey: "productions/" + p.ID + "/working/render_preview/" + hash + "/preview.m4a", MIME: "audio/mp4", SizeBytes: 10, SHA256: strings.Repeat("ab", 32)},
		"duration_ms": 1000})
	return b
}

func TestPreviewCompletionValidatesArtifactAndKeepsStatus(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	ed := e.user(t, "editor")
	p := e.production(t, ed)
	rev := e.revision(t, p, ed, 1)
	e.exec(t, `UPDATE productions SET status='needs_editing' WHERE id=$1::uuid`, p.ID)
	id, hash := e.enqueueRender(t, p, rev, "render_preview")
	tok := e.lease(t, id)
	for _, bad := range []json.RawMessage{json.RawMessage(`{"preview_key":"k"}`), previewOutput(p, randHex(32))} {
		if err := e.svc.Complete(ctx, id, CompleteInput{LeaseToken: tok, Output: bad}); codeOf(err) != "invalid_output" {
			t.Fatalf("bad preview output: %v", err)
		}
	}
	if err := e.svc.Complete(ctx, id, CompleteInput{LeaseToken: tok, Output: previewOutput(p, hash)}); err != nil {
		t.Fatal(err)
	}
	if st, _ := e.productionStatus(t, p.ID); st != "needs_editing" {
		t.Fatalf("production %s", st)
	}
}

// setRendering prepares a production for a render: published (or not), with
// the given current revision, status rendering.
func (e *env) setRendering(t *testing.T, p prod, published *string) {
	t.Helper()
	e.exec(t, `UPDATE productions SET status='rendering', published_revision_id=$2::uuid WHERE id=$1::uuid`, p.ID, published)
}

func TestRenderFailureRestoresStatusFromPublishedRevision(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name      string
		published string // "", "current" or "old"
		otherJob  bool
		want      string
	}{
		{"never published", "", false, "needs_editing"},
		{"current published", "current", false, "published"},
		{"newer draft", "old", false, "needs_editing"},
		{"another render active", "current", true, "rendering"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			ed := e.user(t, "editor")
			p := e.production(t, ed)
			old := e.revision(t, p, ed, 1)
			cur := e.revision(t, p, ed, 2)
			var pub *string
			switch c.published {
			case "current":
				pub = &cur
			case "old":
				pub = &old
			}
			e.setRendering(t, p, pub)
			id, _ := e.enqueueRender(t, p, cur, "render_package")
			if c.otherJob {
				e.enqueueRender(t, p, cur, "render_package")
			}
			tok := e.lease(t, id)
			if _, err := e.svc.Fail(ctx, id, FailInput{LeaseToken: tok, Code: "render_failed", Message: "boom"}); err != nil {
				t.Fatal(err)
			}
			if st, _ := e.productionStatus(t, p.ID); st != c.want {
				t.Fatalf("status %s, want %s", st, c.want)
			}
		})
	}
}

func TestRetryableRenderFailureKeepsRendering(t *testing.T) {
	e := newEnv(t)
	ed := e.user(t, "editor")
	p := e.production(t, ed)
	cur := e.revision(t, p, ed, 1)
	e.setRendering(t, p, nil)
	id, _ := e.enqueueRender(t, p, cur, "render_package")
	tok := e.lease(t, id)
	j, err := e.svc.Fail(context.Background(), id, FailInput{LeaseToken: tok, Code: "storage_unavailable", Message: "x", Retryable: true})
	if err != nil || j.Status != "queued" {
		t.Fatalf("%+v %v", j, err)
	}
	if st, _ := e.productionStatus(t, p.ID); st != "rendering" {
		t.Fatalf("status %s", st)
	}
}

func TestRenderCancelAndExhaustedLeaseRestoreStatus(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	ed := e.user(t, "editor")
	p := e.production(t, ed)
	cur := e.revision(t, p, ed, 1)
	e.setRendering(t, p, &cur)
	id, _ := e.enqueueRender(t, p, cur, "render_package")
	e.lease(t, id)
	if _, err := e.svc.Cancel(ctx, ed, id); err != nil {
		t.Fatal(err)
	}
	if st, _ := e.productionStatus(t, p.ID); st != "published" {
		t.Fatalf("after cancel %s", st)
	}

	e.setRendering(t, p, nil)
	id2, _ := e.enqueueRender(t, p, cur, "render_package")
	e.lease(t, id2)
	e.exec(t, `UPDATE jobs SET attempts = max_attempts, lease_expires_at = now() - interval '1 second' WHERE id=$1::uuid`, id2)
	if _, err := e.svc.RequeueExpired(ctx); err != nil {
		t.Fatal(err)
	}
	if e.job(t, id2).Status != "failed" {
		t.Fatal("exhausted render not failed")
	}
	if st, _ := e.productionStatus(t, p.ID); st != "needs_editing" {
		t.Fatalf("after exhausted lease %s", st)
	}
}

func TestManualRenderRetrySetsRendering(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	ed := e.user(t, "editor")
	p := e.production(t, ed)
	cur := e.revision(t, p, ed, 1)
	e.setRendering(t, p, nil)
	id, _ := e.enqueueRender(t, p, cur, "render_package")
	tok := e.lease(t, id)
	if _, err := e.svc.Fail(ctx, id, FailInput{LeaseToken: tok, Code: "render_failed", Message: "x"}); err != nil {
		t.Fatal(err)
	}
	if st, _ := e.productionStatus(t, p.ID); st != "needs_editing" {
		t.Fatalf("after failure %s", st)
	}
	if j, err := e.svc.Retry(ctx, ed, id); err != nil || j.Status != "queued" {
		t.Fatalf("retry %+v %v", j, err)
	}
	if st, _ := e.productionStatus(t, p.ID); st != "rendering" {
		t.Fatalf("after retry %s", st)
	}
}

func TestPreviewFailureAndCancelKeepStatus(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	ed := e.user(t, "editor")
	p := e.production(t, ed)
	cur := e.revision(t, p, ed, 1)
	e.exec(t, `UPDATE productions SET status='published', published_revision_id=$2::uuid WHERE id=$1::uuid`, p.ID, cur)
	id, _ := e.enqueueRender(t, p, cur, "render_preview")
	tok := e.lease(t, id)
	if _, err := e.svc.Fail(ctx, id, FailInput{LeaseToken: tok, Code: "render_failed", Message: "x"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Retry(ctx, ed, id); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Cancel(ctx, ed, id); err != nil {
		t.Fatal(err)
	}
	if st, _ := e.productionStatus(t, p.ID); st != "published" {
		t.Fatalf("status %s", st)
	}
}

func TestRenderPackageCompletionWithoutVerifierChangesNothing(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	ed := e.user(t, "editor")
	p := e.production(t, ed)
	cur := e.revision(t, p, ed, 1)
	e.setRendering(t, p, nil)
	id, _ := e.enqueueRender(t, p, cur, "render_package")
	tok := e.lease(t, id)
	if err := e.svc.Complete(ctx, id, CompleteInput{LeaseToken: tok, Output: json.RawMessage(`{}`)}); err == nil {
		t.Fatal("render_package completed without package verification")
	}
	if e.job(t, id).Status != "leased" || e.count(t, `SELECT count(*) FROM packages`) != 0 {
		t.Fatal("state changed")
	}
	if st, _ := e.productionStatus(t, p.ID); st != "rendering" {
		t.Fatalf("status %s", st)
	}
}
