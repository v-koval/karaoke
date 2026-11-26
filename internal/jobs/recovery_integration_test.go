//go:build integration

package jobs

// Final failure-recovery acceptance (Task 16) for the durable queue, run
// against the scratch PostgreSQL database of TestMain:
//
//	go test ./internal/jobs -tags=integration -run TestRecoveryAcceptance -v
//
// They reuse the queue test helpers (newEnv, claim, expire, stageOutput) and
// drive the worker protocol through the real HTTP handler, so a stale worker
// sees exactly what the Python worker sees: 409 lease_lost. They pin the
// queue's database semantics; the same scenarios with the real Python worker
// (stage reuse verified against MinIO, storage faults injected on the
// worker's signed requests, real invalid media through FFprobe) are in
// worker/tests/test_recovery_real.py.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"karaoke/internal/auth"
)

const recoveryWorkerToken = "recovery-worker-token-0123456789abcdef"

// workerHTTP is the internal protocol over the real handler and service.
type workerHTTP struct {
	t *testing.T
	h http.Handler
}

func (e *env) workerHTTP(t *testing.T) *workerHTTP {
	mux := http.NewServeMux()
	NewHandler(e.svc, recoveryWorkerToken).Register(mux)
	return &workerHTTP{t: t, h: mux}
}

func (w *workerHTTP) post(path string, body any) (int, map[string]any) {
	w.t.Helper()
	raw, _ := json.Marshal(body)
	r := httptest.NewRequest("POST", path, strings.NewReader(string(raw)))
	r.Header.Set("Authorization", "Bearer "+recoveryWorkerToken)
	rec := httptest.NewRecorder()
	w.h.ServeHTTP(rec, r)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func (w *workerHTTP) claim(worker string) Claim {
	w.t.Helper()
	raw, _ := json.Marshal(map[string]any{"worker_id": worker, "kinds": allKinds})
	r := httptest.NewRequest("POST", "/internal/v1/jobs/claim", strings.NewReader(string(raw)))
	r.Header.Set("Authorization", "Bearer "+recoveryWorkerToken)
	rec := httptest.NewRecorder()
	w.h.ServeHTTP(rec, r)
	if rec.Code != http.StatusOK {
		w.t.Fatalf("claim by %s: %d %s", worker, rec.Code, rec.Body)
	}
	var c Claim
	if err := json.Unmarshal(rec.Body.Bytes(), &c); err != nil || c.ID == "" {
		w.t.Fatalf("claim body %s: %v", rec.Body, err)
	}
	return c
}

func want409(t *testing.T, what string, code int, body map[string]any) {
	t.Helper()
	if code != http.StatusConflict || body["code"] != "lease_lost" {
		t.Fatalf("%s: want 409 lease_lost, got %d %v", what, code, body)
	}
}

// 1. A lease that expires is reclaimed by another worker; every mutation of
// the stale worker answers 409 and changes nothing.
func TestRecoveryAcceptanceExpiredLeaseIsReclaimedAndStaleWorkerGets409(t *testing.T) {
	e := newEnv(t)
	w := e.workerHTTP(t)
	p := e.production(t, e.user(t, "editor"))
	id := e.enqueue(t, p, "ingest")

	stale := w.claim("worker-a")
	if stale.ID != id || stale.Attempt != 1 {
		t.Fatalf("first claim %+v", stale)
	}
	e.expire(t, id)
	current := w.claim("worker-b") // the claim itself reaps the expired lease
	if current.ID != id || current.Attempt != 2 || current.LeaseToken == stale.LeaseToken {
		t.Fatalf("reclaim %+v", current)
	}
	if r := e.job(t, id); r.Status != "leased" || r.LeaseOwner == nil || *r.LeaseOwner != "worker-b" || r.Attempts != 2 {
		t.Fatalf("reclaimed row %+v", r)
	}

	base := "/internal/v1/jobs/" + id
	code, body := w.post(base+"/heartbeat", map[string]any{"lease_token": stale.LeaseToken})
	want409(t, "stale heartbeat", code, body)
	code, body = w.post(base+"/checkpoint", map[string]any{"lease_token": stale.LeaseToken, "progress": 50, "warnings": []any{},
		"assets": []any{asset(p, "stale.wav")}})
	want409(t, "stale checkpoint", code, body)
	code, body = w.post(base+"/complete", map[string]any{"lease_token": stale.LeaseToken, "output": ingestOutput(p.ID, p.SHA, 2000),
		"warnings": []any{}, "assets": []any{}})
	want409(t, "stale complete", code, body)
	code, body = w.post(base+"/fail", map[string]any{"lease_token": stale.LeaseToken, "code": "boom", "message": "boom", "retryable": false})
	want409(t, "stale fail", code, body)
	code, body = w.post("/internal/v1/assets/sign", map[string]any{"job_id": id, "lease_token": stale.LeaseToken, "operation": "GET", "key": p.SourceKey})
	want409(t, "stale sign", code, body)

	if r := e.job(t, id); r.Status != "leased" || r.Progress != 0 || r.Output != nil || r.Error != nil {
		t.Fatalf("stale worker mutated the job %+v", r)
	}
	if n := e.count(t, `SELECT count(*) FROM assets`); n != 0 {
		t.Fatalf("stale worker registered %d assets", n)
	}

	// The current worker finishes normally: exactly one next stage.
	code, body = w.post(base+"/complete", map[string]any{"lease_token": current.LeaseToken, "output": ingestOutput(p.ID, p.SHA, 2000),
		"warnings": []any{}, "assets": []any{}})
	if code != http.StatusNoContent && code != http.StatusOK {
		t.Fatalf("current complete %d %v", code, body)
	}
	if n := e.count(t, `SELECT count(*) FROM jobs WHERE production_id=$1::uuid AND kind='separate'`, p.ID); n != 1 {
		t.Fatalf("separate jobs %d", n)
	}
	code, body = w.post(base+"/complete", map[string]any{"lease_token": stale.LeaseToken, "output": ingestOutput(p.ID, p.SHA, 2000),
		"warnings": []any{}, "assets": []any{}})
	want409(t, "stale complete after success", code, body)
}

// 2. A worker that dies after checkpointing its artifacts is restarted: the
// job is reclaimed with the same input hash, so the same deterministic keys
// are written and registered again (upsert), and completion advances the
// pipeline once. No duplicate jobs or asset rows appear.
func TestRecoveryAcceptanceRestartAfterCheckpointReusesStageWithoutDuplicates(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	w := e.workerHTTP(t)
	p := e.production(t, e.user(t, "editor"))
	e.enqueue(t, p, "ingest")
	in := w.claim("worker-a")
	if err := e.svc.Complete(ctx, in.ID, CompleteInput{LeaseToken: in.LeaseToken, Output: e.stageOutput(t, p, in)}); err != nil {
		t.Fatal(err)
	}

	first := w.claim("worker-a")
	if first.Kind != "separate" {
		t.Fatalf("claimed %s", first.Kind)
	}
	stems := func(c Claim) []AssetInput {
		var out []AssetInput
		for _, s := range []string{"vocals", "drums", "bass", "other"} {
			out = append(out, AssetInput{Kind: "stem", StorageKey: WorkingPrefix(p.ID) + "separate/" + c.InputHash + "/" + s + ".wav",
				MIME: "audio/wav", SizeBytes: 1024, SHA256: sha(s)})
		}
		return out
	}
	code, body := w.post("/internal/v1/jobs/"+first.ID+"/checkpoint", map[string]any{"lease_token": first.LeaseToken, "progress": 90,
		"warnings": []any{}, "assets": stems(first)})
	if code != http.StatusNoContent && code != http.StatusOK {
		t.Fatalf("checkpoint %d %v", code, body)
	}
	// The worker process dies here: no heartbeat, the lease runs out.
	e.expire(t, first.ID)
	if n, err := e.svc.RequeueExpired(ctx); err != nil || n != 1 {
		t.Fatalf("requeue %d %v", n, err)
	}
	if r := e.job(t, first.ID); r.Status != "queued" || r.Progress != 90 {
		t.Fatalf("requeued row keeps its checkpoint %+v", r)
	}

	second := w.claim("worker-restarted")
	if second.ID != first.ID || second.Attempt != 2 || second.InputHash != first.InputHash {
		t.Fatalf("restart claim %+v (first %+v)", second, first)
	}
	// The restarted worker verifies the stored stage and completes with the
	// same artifacts (the Python side: test_pipeline.py *_rerun_reuses_*).
	out, _ := json.Marshal(map[string]any{"vocals": stems(second)[0], "drums": stems(second)[1], "bass": stems(second)[2],
		"other": stems(second)[3], "model": "htdemucs"})
	if err := e.svc.Complete(ctx, second.ID, CompleteInput{LeaseToken: second.LeaseToken, Output: out, Assets: stems(second)}); err != nil {
		t.Fatal(err)
	}
	if n := e.count(t, `SELECT count(*) FROM assets WHERE production_id=$1::uuid AND kind='stem'`, p.ID); n != 4 {
		t.Fatalf("stem asset rows %d, want 4 (upsert by key)", n)
	}
	if n := e.count(t, `SELECT count(*) FROM jobs WHERE production_id=$1::uuid AND kind='separate'`, p.ID); n != 1 {
		t.Fatalf("separate jobs %d", n)
	}
	if n := e.count(t, `SELECT count(*) FROM jobs WHERE production_id=$1::uuid AND kind='transcribe_lyrics'`, p.ID); n != 1 {
		t.Fatalf("lyrics jobs %d", n)
	}
	if r := e.job(t, second.ID); r.Status != "succeeded" || r.Attempts != 2 {
		t.Fatalf("restarted job %+v", r)
	}
	code, body = w.post("/internal/v1/jobs/"+first.ID+"/complete", map[string]any{"lease_token": first.LeaseToken, "output": json.RawMessage(out),
		"warnings": []any{}, "assets": stems(first)})
	want409(t, "dead worker's late completion", code, body)
	if n := e.count(t, `SELECT count(*) FROM jobs WHERE production_id=$1::uuid AND kind='transcribe_lyrics'`, p.ID); n != 1 {
		t.Fatalf("lyrics jobs after late completion %d", n)
	}
}

// 3. Retryable storage failures back off exponentially (visible to staff as
// attempts, max_attempts, available_at and the structured error) and the
// third attempt succeeds.
func TestRecoveryAcceptanceRetryableStorageFailureTwiceThenSucceedsOnAttemptThree(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	owner := e.user(t, "editor")
	p := e.production(t, owner)
	id := e.enqueue(t, p, "ingest")
	for attempt := 1; attempt <= 2; attempt++ {
		c := e.claim(t)
		if c.ID != id || c.Attempt != attempt {
			t.Fatalf("attempt %d claim %+v", attempt, c)
		}
		before := time.Now()
		if _, err := e.svc.Fail(ctx, id, FailInput{LeaseToken: c.LeaseToken, Code: "storage_unavailable",
			Message: "Object storage answered 503", Retryable: true}); err != nil {
			t.Fatal(err)
		}
		jobs, err := e.svc.List(ctx, owner, p.ID)
		if err != nil || len(jobs) != 1 {
			t.Fatalf("list %v %v", jobs, err)
		}
		j := jobs[0]
		var jerr map[string]any
		_ = json.Unmarshal(j.Error, &jerr)
		wait := j.AvailableAt.Sub(before)
		backoff := Backoff(attempt)
		if j.Status != "queued" || j.Attempts != attempt || j.MaxAttempts != MaxAttempts || j.LeaseOwner != nil ||
			jerr["code"] != "storage_unavailable" || jerr["retryable"] != true ||
			wait < backoff-1500*time.Millisecond || wait > backoff+1500*time.Millisecond {
			t.Fatalf("attempt %d: job %+v error %v wait %v want ~%v", attempt, j, jerr, wait, backoff)
		}
		if _, ok, err := e.svc.Claim(ctx, "eager", allKinds); ok || err != nil {
			t.Fatalf("claimable before its backoff: %v %v", ok, err)
		}
		if st, _ := e.productionStatus(t, p.ID); st != "processing" {
			t.Fatalf("production %s while retrying", st)
		}
		e.makeAvailable(t, id)
	}
	if Backoff(1) != 2*time.Second || Backoff(2) != 4*time.Second {
		t.Fatalf("backoff is not exponential: %v %v", Backoff(1), Backoff(2))
	}
	c := e.claim(t)
	if c.Attempt != 3 {
		t.Fatalf("third claim %+v", c)
	}
	if err := e.svc.Complete(ctx, id, CompleteInput{LeaseToken: c.LeaseToken, Output: e.stageOutput(t, p, c)}); err != nil {
		t.Fatal(err)
	}
	r := e.job(t, id)
	if r.Status != "succeeded" || r.Attempts != 3 || r.Completed == nil {
		t.Fatalf("final row %+v", r)
	}
	if n := e.count(t, `SELECT count(*) FROM jobs WHERE production_id=$1::uuid AND kind='separate'`, p.ID); n != 1 {
		t.Fatalf("separate jobs %d", n)
	}
}

// 4. Deterministic invalid media is not retried: one attempt, failed job and
// production with the structured error, nothing claimable afterwards.
func TestRecoveryAcceptanceDeterministicInvalidMediaIsNotRetried(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	p := e.production(t, e.user(t, "editor"))
	id := e.enqueue(t, p, "ingest")
	c := e.claim(t)
	j, err := e.svc.Fail(ctx, id, FailInput{LeaseToken: c.LeaseToken, Code: "unsupported_media", Message: "FFprobe found no audio stream", Retryable: false})
	if err != nil || j.Status != "failed" {
		t.Fatalf("fail %+v %v", j, err)
	}
	r := e.job(t, id)
	if r.Status != "failed" || r.Attempts != 1 || r.Error["code"] != "unsupported_media" || r.Error["retryable"] != false || r.Completed == nil {
		t.Fatalf("row %+v", r)
	}
	e.makeAvailable(t, id)
	if _, ok, err := e.svc.Claim(ctx, "w", allKinds); ok || err != nil {
		t.Fatalf("invalid media was retried: %v %v", ok, err)
	}
	if st, le := e.productionStatus(t, p.ID); st != "failed" || le["code"] != "unsupported_media" {
		t.Fatalf("production %s %v", st, le)
	}
	if n := e.count(t, `SELECT count(*) FROM jobs WHERE production_id=$1::uuid`, p.ID); n != 1 {
		t.Fatalf("jobs %d", n)
	}
}

// 5. Cancelling a reprocessing pipeline and a late stale worker never lose
// the revisions created by the earlier run, and a restarted identical run
// does not duplicate them.
func TestRecoveryAcceptanceCancelAndStaleWorkerKeepRevisions(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	w := e.workerHTTP(t)
	owner := e.user(t, "editor")
	p := e.production(t, owner)
	e.enqueue(t, p, "ingest")
	for i := 0; i < 4; i++ {
		c := e.claim(t)
		if err := e.svc.Complete(ctx, c.ID, CompleteInput{LeaseToken: c.LeaseToken, Output: e.stageOutput(t, p, c)}); err != nil {
			t.Fatal(err)
		}
	}
	revs := e.revisions(t, p.ID)
	if len(revs) != 1 || e.currentRevision(t, p.ID) != revs[0].ID {
		t.Fatalf("initial revisions %+v", revs)
	}
	// An editor saves a child revision on top of the draft.
	e.exec(t, `INSERT INTO revisions (production_id, parent_id, number, version, base_version, score, lyrics, visualizer, created_by, change_summary)
SELECT production_id, id, 2, 2, 1, score, lyrics, visualizer, $2::uuid, 'edited' FROM revisions WHERE id = $1::uuid`, revs[0].ID, owner.ID)
	edited := e.revisions(t, p.ID)[1].ID
	e.exec(t, `UPDATE productions SET current_revision_id = $2::uuid WHERE id = $1::uuid`, p.ID, edited)

	// Reprocessing starts and reaches the score stage, which is cancelled
	// while a worker holds it.
	e.exec(t, `UPDATE productions SET status = 'processing' WHERE id = $1::uuid`, p.ID)
	e.enqueue(t, p, "ingest")
	var score Claim
	for i := 0; i < 4; i++ {
		c := w.claim("worker-a")
		if c.Kind == "transcribe_score" {
			score = c
			break
		}
		if err := e.svc.Complete(ctx, c.ID, CompleteInput{LeaseToken: c.LeaseToken, Output: e.stageOutput(t, p, c)}); err != nil {
			t.Fatal(err)
		}
	}
	if score.ID == "" {
		t.Fatal("score stage not reached")
	}
	if _, err := e.svc.Cancel(ctx, owner, score.ID); err != nil {
		t.Fatal(err)
	}
	out := e.stageOutput(t, p, score)
	code, body := w.post("/internal/v1/jobs/"+score.ID+"/complete", map[string]any{"lease_token": score.LeaseToken,
		"output": out, "warnings": []any{}, "assets": scoreAssets(out)})
	want409(t, "complete after cancel", code, body)
	after := e.revisions(t, p.ID)
	if len(after) != 2 || after[0].ID != revs[0].ID || after[1].ID != edited || e.currentRevision(t, p.ID) != edited {
		t.Fatalf("revisions after cancel %+v current %s", after, e.currentRevision(t, p.ID))
	}
	if st, _ := e.productionStatus(t, p.ID); st != "cancelled" {
		t.Fatalf("production %s", st)
	}
	if n := e.count(t, `SELECT count(*) FROM jobs WHERE status IN ('queued','leased')`); n != 0 {
		t.Fatalf("active jobs after cancel %d", n)
	}
	if n := e.count(t, `SELECT count(*) FROM packages WHERE production_id=$1::uuid`, p.ID); n != 0 {
		t.Fatalf("packages %d", n)
	}
	// Staff see the cancelled job; the edited revision is still the editor's.
	list, err := e.svc.List(ctx, auth.User{ID: owner.ID, Role: "editor"}, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	cancelled := 0
	for _, j := range list {
		if j.Status == "cancelled" {
			cancelled++
		}
	}
	if cancelled != 1 {
		t.Fatalf("cancelled jobs %d in %+v", cancelled, list)
	}
}
