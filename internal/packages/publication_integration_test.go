//go:build integration

package packages

// Final publication acceptance (Task 16) against real PostgreSQL and MinIO:
//
//	go test ./internal/packages -tags=integration -run TestPublicationAcceptance -v
//
// The worker side goes through the real internal HTTP handler of the jobs
// package, the staff side through the packages handler, and every package
// byte through MinIO (renderPackage stages it like the Python worker).

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"karaoke/internal/jobs"
	"karaoke/internal/storage"
)

const publicationWorkerToken = "publication-worker-token-0123456789abcd"

func (e *env) workerComplete(t *testing.T, h http.Handler, jobID, token string, output json.RawMessage) (int, string) {
	t.Helper()
	raw, _ := json.Marshal(map[string]any{"lease_token": token, "output": output, "warnings": []any{}, "assets": []any{}})
	r := httptest.NewRequest("POST", "/internal/v1/jobs/"+jobID+"/complete", strings.NewReader(string(raw)))
	r.Header.Set("Authorization", "Bearer "+publicationWorkerToken)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	var body map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	c, _ := body["code"].(string)
	return rec.Code, c
}

func (e *env) workerHandler() http.Handler {
	mux := http.NewServeMux()
	jobs.NewHandler(e.jobs, publicationWorkerToken).Register(mux)
	return mux
}

type packageRow struct {
	ID, Revision, Config, Manifest, ManifestKey string
	Version                                     int
}

func (e *env) packageRows(t *testing.T, productionID string) []packageRow {
	t.Helper()
	rows, err := e.pool.Query(context.Background(), `
SELECT k.id::text, k.revision_id::text, k.render_config_hash, k.manifest::text, a.storage_key, k.version
FROM packages k JOIN assets a ON a.id = k.manifest_asset_id WHERE k.production_id = $1::uuid ORDER BY k.version`, productionID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []packageRow
	for rows.Next() {
		var r packageRow
		if err := rows.Scan(&r.ID, &r.Revision, &r.Config, &r.Manifest, &r.ManifestKey, &r.Version); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

// Two identical render requests and two identical completions racing each
// other publish exactly one package, version 1, with one set of final files.
func TestPublicationAcceptanceConcurrentIdenticalCompletionsPublishExactlyOnePackage(t *testing.T) {
	e := newEnv(t)
	admin, owner := e.user(t, "admin"), e.user(t, "editor")
	sf := e.soundfont(t, admin, sf2("race-"+randHex(8)))
	p := e.production(t, owner, 3)

	var wg sync.WaitGroup
	results := make([]RenderResult, 2)
	codes := make([]int, 2)
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			rec, res := e.requestRender(t, owner, p.Revision, renderBody(sf))
			codes[i], results[i] = rec.Code, res
		}(i)
	}
	wg.Wait()
	if results[0].Job == nil || results[1].Job == nil || results[0].Job.ID != results[1].Job.ID {
		t.Fatalf("identical render requests created different jobs: %v %+v %+v", codes, results[0], results[1])
	}
	jobID := results[0].Job.ID
	tok := e.lease(t, jobID)
	r := e.renderPackage(t, jobID, nil)

	h := e.workerHandler()
	status := make([]int, 2)
	problems := make([]string, 2)
	for i := range status {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			status[i], problems[i] = e.workerComplete(t, h, jobID, tok, r.output)
		}(i)
	}
	wg.Wait()
	ok, lost := 0, 0
	for i := range status {
		switch {
		case status[i] == http.StatusOK:
			ok++
		case status[i] == http.StatusConflict && problems[i] == "lease_lost":
			lost++
		}
	}
	if ok != 1 || lost != 1 {
		t.Fatalf("completions %v %v", status, problems)
	}
	pkgs := e.packageRows(t, p.ID)
	if len(pkgs) != 1 || pkgs[0].ID != jobID || pkgs[0].Version != 1 || pkgs[0].Revision != p.Revision {
		t.Fatalf("packages %+v", pkgs)
	}
	if n := e.scalar(t, `SELECT count(*)::text FROM assets WHERE production_id=$1::uuid AND storage_key LIKE 'packages/%'`, p.ID); n != "10" {
		t.Fatalf("package assets %s", n)
	}
	if e.status(t, p.ID) != "published" {
		t.Fatalf("status %s", e.status(t, p.ID))
	}
	final := e.finalBytes(t, p.ID, jobID)
	for path, body := range r.files {
		if final[path] != sha(body) {
			t.Fatalf("final %s does not match the staged bytes", path)
		}
	}
}

// The separated worker protocol has the same completion idempotency guarantees
// as v1, while its package row has no SoundFont.
func TestPublicationAcceptanceConcurrentSeparatedCompletionsPublishExactlyOneV2Package(t *testing.T) {
	e := newEnv(t)
	owner := e.user(t, "editor")
	p := e.production(t, owner, 3)
	e.bindRevisionSource(t, p)
	e.validSeparation(t, p, strings.Repeat("c", 64), time.Now())

	var wg sync.WaitGroup
	results := make([]RenderResult, 2)
	codes := make([]int, 2)
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			rec, res := e.requestRender(t, owner, p.Revision, separatedRenderBody())
			codes[i], results[i] = rec.Code, res
		}(i)
	}
	wg.Wait()
	if results[0].Job == nil || results[1].Job == nil || results[0].Job.ID != results[1].Job.ID {
		t.Fatalf("identical separated requests created different jobs: %v %+v %+v", codes, results[0], results[1])
	}
	jobID := results[0].Job.ID
	tok := e.lease(t, jobID)
	r := e.renderSeparatedPackage(t, jobID, nil)
	h := e.workerHandler()
	status := make([]int, 2)
	problems := make([]string, 2)
	for i := range status {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			status[i], problems[i] = e.workerComplete(t, h, jobID, tok, r.output)
		}(i)
	}
	wg.Wait()
	ok, lost := 0, 0
	for i := range status {
		switch {
		case status[i] == http.StatusOK:
			ok++
		case status[i] == http.StatusConflict && problems[i] == "lease_lost":
			lost++
		}
	}
	if ok != 1 || lost != 1 {
		t.Fatalf("separated completions %v %v", status, problems)
	}
	pkgs := e.packageRows(t, p.ID)
	if len(pkgs) != 1 || pkgs[0].ID != jobID || pkgs[0].Version != 1 || pkgs[0].Revision != p.Revision {
		t.Fatalf("separated packages %+v", pkgs)
	}
	if e.scalar(t, `SELECT accompaniment_mode FROM packages WHERE id=$1::uuid`, jobID) != AccompanimentDemucsNoVocals ||
		e.scalar(t, `SELECT soundfont_id::text FROM packages WHERE id=$1::uuid`, jobID) != "" {
		t.Fatal("separated package did not persist mode and NULL SoundFont")
	}
	if n := e.scalar(t, `SELECT count(*)::text FROM assets WHERE production_id=$1::uuid AND storage_key LIKE 'packages/%'`, p.ID); n != "10" {
		t.Fatalf("separated package assets %s", n)
	}
}

// A new child of the published revision is edited and published as version
// 2; the old package row, manifest and every final object stay byte-identical.
func TestPublicationAcceptanceChildOfPublishedRevisionLeavesOldPackageUnchanged(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	admin, owner := e.user(t, "admin"), e.user(t, "editor")
	sf := e.soundfont(t, admin, sf2("child-"+randHex(8)))
	p := e.production(t, owner, 3)
	_, res := e.requestRender(t, owner, p.Revision, renderBody(sf))
	tok := e.lease(t, res.Job.ID)
	r := e.renderPackage(t, res.Job.ID, nil)
	if code, c := e.workerComplete(t, e.workerHandler(), res.Job.ID, tok, r.output); code != http.StatusOK {
		t.Fatalf("publish %d %s", code, c)
	}
	before := e.packageRows(t, p.ID)
	beforeBytes := e.finalBytes(t, p.ID, res.Job.ID)
	rec := e.do(t, &owner, "GET", "/v1/packages/"+res.Job.ID, nil)
	beforeAPI := decodeBody[Package](t, rec)

	// Child revision of the published one (edited score: five notes).
	var child string
	if err := e.pool.QueryRow(ctx, `
INSERT INTO revisions (production_id, parent_id, number, version, base_version, score, lyrics, visualizer, created_by, change_summary)
SELECT production_id, id, number + 1, version + 1, version, $2::jsonb, lyrics, visualizer, created_by, 'edit after publication'
FROM revisions WHERE id = $1::uuid RETURNING id::text`, p.Revision, scoreDoc(5)).Scan(&child); err != nil {
		t.Fatal(err)
	}
	e.exec(t, `UPDATE productions SET current_revision_id = $2::uuid, status = 'needs_editing' WHERE id = $1::uuid`, p.ID, child)
	_, res2 := e.requestRender(t, owner, child, renderBody(sf))
	if res2.Job == nil || res2.Job.ID == res.Job.ID {
		t.Fatalf("child render %+v", res2)
	}
	tok2 := e.lease(t, res2.Job.ID)
	r2 := e.renderPackage(t, res2.Job.ID, nil)
	if code, c := e.workerComplete(t, e.workerHandler(), res2.Job.ID, tok2, r2.output); code != http.StatusOK {
		t.Fatalf("publish child %d %s", code, c)
	}

	after := e.packageRows(t, p.ID)
	if len(after) != 2 || after[0] != before[0] || after[1].Version != 2 || after[1].Revision != child {
		t.Fatalf("packages before %+v after %+v", before, after)
	}
	afterBytes := e.finalBytes(t, p.ID, res.Job.ID)
	for path, h := range beforeBytes {
		if afterBytes[path] != h {
			t.Fatalf("old package %s changed", path)
		}
	}
	rec = e.do(t, &owner, "GET", "/v1/packages/"+res.Job.ID, nil)
	afterAPI := decodeBody[Package](t, rec)
	if string(afterAPI.Manifest) != string(beforeAPI.Manifest) || afterAPI.Version != 1 || afterAPI.RevisionID != p.Revision {
		t.Fatalf("old package API view changed")
	}
	if e.scalar(t, `SELECT published_revision_id::text FROM productions WHERE id=$1::uuid`, p.ID) != child {
		t.Fatal("published revision did not move to the child")
	}
	if n := e.scalar(t, `SELECT count(*)::text FROM revisions WHERE production_id=$1::uuid`, p.ID); n != "2" {
		t.Fatalf("revisions %s", n)
	}
}

// Cancellation, a lease that expires mid-render and a restarted render never
// publish a partial package or lose revisions; stale workers get 409.
func TestPublicationAcceptanceCancelExpiryAndStaleWorkersNeverPublishPartialPackages(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	admin, owner := e.user(t, "admin"), e.user(t, "editor")
	sf := e.soundfont(t, admin, sf2("cancel-"+randHex(8)))
	p := e.production(t, owner, 3)
	h := e.workerHandler()
	revisionsBefore := e.scalar(t, `SELECT string_agg(id::text || ':' || version, ',' ORDER BY number) FROM revisions WHERE production_id=$1::uuid`, p.ID)

	_, res := e.requestRender(t, owner, p.Revision, renderBody(sf))
	jobID := res.Job.ID
	cancelled := e.lease(t, jobID)
	// The worker staged only part of the package when it was cancelled.
	r := e.renderPackage(t, jobID, nil)
	if err := e.store.Delete(ctx, jobs.StagingPrefix(p.ID, jobID)+"video/final.mp4"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.jobs.Cancel(ctx, owner, jobID); err != nil {
		t.Fatal(err)
	}
	if st := e.scalar(t, `SELECT status::text FROM jobs WHERE id=$1::uuid`, jobID); st != "cancelled" {
		t.Fatalf("job %s", st)
	}
	if code, c := e.workerComplete(t, h, jobID, cancelled, r.output); code != http.StatusConflict || c != "lease_lost" {
		t.Fatalf("complete after cancel %d %s", code, c)
	}
	assertNothingPublished := func(what string) {
		t.Helper()
		if n := e.scalar(t, `SELECT count(*)::text FROM packages WHERE production_id=$1::uuid`, p.ID); n != "0" {
			t.Fatalf("%s: packages %s", what, n)
		}
		if _, err := e.store.Head(ctx, jobs.PackagePrefix(p.ID, jobID)+ManifestName); err != storage.ErrNotFound {
			t.Fatalf("%s: final manifest exists (%v)", what, err)
		}
		if got := e.scalar(t, `SELECT string_agg(id::text || ':' || version, ',' ORDER BY number) FROM revisions WHERE production_id=$1::uuid`, p.ID); got != revisionsBefore {
			t.Fatalf("%s: revisions %s, want %s", what, got, revisionsBefore)
		}
		if e.scalar(t, `SELECT current_revision_id::text FROM productions WHERE id=$1::uuid`, p.ID) != p.Revision {
			t.Fatalf("%s: current revision moved", what)
		}
	}
	assertNothingPublished("after cancel")
	if e.status(t, p.ID) != "needs_editing" {
		t.Fatalf("status after cancel %s", e.status(t, p.ID))
	}

	// Restart: the operator renders again; the cancelled row stays history and
	// a fresh job is created for the same revision and configuration.
	_, again := e.requestRender(t, owner, p.Revision, renderBody(sf))
	if again.Job == nil || again.Job.ID == jobID {
		t.Fatalf("restart render %+v", again)
	}
	restarted := again.Job.ID
	first := e.lease(t, restarted)
	e.exec(t, `UPDATE jobs SET lease_expires_at = now() - interval '1 second' WHERE id = $1::uuid`, restarted)
	if _, err := e.jobs.RequeueExpired(ctx); err != nil {
		t.Fatal(err)
	}
	second := e.lease(t, restarted) // another worker after the expiry
	r2 := e.renderPackage(t, restarted, nil)
	if code, c := e.workerComplete(t, h, restarted, first, r2.output); code != http.StatusConflict || c != "lease_lost" {
		t.Fatalf("expired worker completion %d %s", code, c)
	}
	if code, c := e.workerComplete(t, h, restarted, cancelled, r2.output); code != http.StatusConflict || c != "lease_lost" {
		t.Fatalf("cancelled worker on new job %d %s", code, c)
	}
	if n := e.scalar(t, `SELECT count(*)::text FROM packages WHERE production_id=$1::uuid`, p.ID); n != "0" {
		t.Fatalf("stale completion published %s", n)
	}
	if code, c := e.workerComplete(t, h, restarted, second, r2.output); code != http.StatusOK {
		t.Fatalf("current completion %d %s", code, c)
	}
	pkgs := e.packageRows(t, p.ID)
	if len(pkgs) != 1 || pkgs[0].ID != restarted || pkgs[0].Version != 1 {
		t.Fatalf("packages %+v", pkgs)
	}
	if _, err := e.store.Head(ctx, jobs.PackagePrefix(p.ID, jobID)+ManifestName); err != storage.ErrNotFound {
		t.Fatalf("cancelled job has a final manifest (%v)", err)
	}
	if got := e.scalar(t, `SELECT string_agg(id::text || ':' || version, ',' ORDER BY number) FROM revisions WHERE production_id=$1::uuid`, p.ID); got != revisionsBefore {
		t.Fatalf("revisions changed by publication: %s", got)
	}
}

func assertNoFinalPackageObjects(t *testing.T, e *env, productionID, packageID string) {
	t.Helper()
	paths := []string{ManifestName}
	for _, f := range PackageFiles {
		paths = append(paths, f.Path)
	}
	for _, path := range paths {
		if _, err := e.store.Head(context.Background(), jobs.PackagePrefix(productionID, packageID)+path); err != storage.ErrNotFound {
			t.Fatalf("unexpected final object %s: %v", path, err)
		}
	}
}

func TestPublicationAcceptanceSeparatedCancelAndExpiryCreateNoV2Assets(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	owner := e.user(t, "editor")
	p := e.production(t, owner, 3)
	e.bindRevisionSource(t, p)
	e.validSeparation(t, p, strings.Repeat("c", 64), time.Now())
	h := e.workerHandler()

	_, first := e.requestRender(t, owner, p.Revision, separatedRenderBody())
	cancelledToken := e.lease(t, first.Job.ID)
	cancelledRender := e.renderSeparatedPackage(t, first.Job.ID, nil)
	if _, err := e.jobs.Cancel(ctx, owner, first.Job.ID); err != nil {
		t.Fatal(err)
	}
	if status, problem := e.workerComplete(t, h, first.Job.ID, cancelledToken, cancelledRender.output); status != http.StatusConflict || problem != "lease_lost" {
		t.Fatalf("cancelled separated completion %d %s", status, problem)
	}
	assertNoFinalPackageObjects(t, e, p.ID, first.Job.ID)

	_, restarted := e.requestRender(t, owner, p.Revision, separatedRenderBody())
	if restarted.Job == nil || restarted.Job.ID == first.Job.ID {
		t.Fatalf("separated restart %+v", restarted)
	}
	expiredToken := e.lease(t, restarted.Job.ID)
	e.exec(t, `UPDATE jobs SET lease_expires_at=now()-interval '1 second' WHERE id=$1::uuid`, restarted.Job.ID)
	if _, err := e.jobs.RequeueExpired(ctx); err != nil {
		t.Fatal(err)
	}
	currentToken := e.lease(t, restarted.Job.ID)
	r := e.renderSeparatedPackage(t, restarted.Job.ID, nil)
	if status, problem := e.workerComplete(t, h, restarted.Job.ID, expiredToken, r.output); status != http.StatusConflict || problem != "lease_lost" {
		t.Fatalf("expired separated completion %d %s", status, problem)
	}
	if e.scalar(t, `SELECT count(*)::text FROM packages WHERE production_id=$1::uuid`, p.ID) != "0" {
		t.Fatal("stale separated workers published a package")
	}
	assertNoFinalPackageObjects(t, e, p.ID, restarted.Job.ID)
	if status, problem := e.workerComplete(t, h, restarted.Job.ID, currentToken, r.output); status != http.StatusOK {
		t.Fatalf("current separated completion %d %s", status, problem)
	}
	if e.scalar(t, `SELECT accompaniment_mode FROM packages WHERE id=$1::uuid`, restarted.Job.ID) != AccompanimentDemucsNoVocals {
		t.Fatal("current separated completion did not publish v2")
	}
}

func TestPublicationAcceptanceSeparatedFinalizeFailureCreatesNoV2Assets(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	owner := e.user(t, "editor")
	p := e.production(t, owner, 3)
	e.bindRevisionSource(t, p)
	e.validSeparation(t, p, strings.Repeat("c", 64), time.Now())
	_, res := e.requestRender(t, owner, p.Revision, separatedRenderBody())
	tok := e.lease(t, res.Job.ID)
	r := e.renderSeparatedPackage(t, res.Job.ID, nil)
	staging := jobs.StagingPrefix(p.ID, res.Job.ID)
	e.verifier.beforeCopy = func(path string) {
		if path == "audio/accompaniment.flac" {
			e.putObject(t, staging+path, "audio/flac", []byte("changed before first final copy"))
		}
	}
	err := e.jobs.Complete(ctx, res.Job.ID, jobs.CompleteInput{LeaseToken: tok, Output: r.output})
	e.verifier.beforeCopy = nil
	if err == nil {
		t.Fatal("separated finalization unexpectedly succeeded")
	}
	if e.scalar(t, `SELECT count(*)::text FROM packages WHERE production_id=$1::uuid`, p.ID) != "0" ||
		e.scalar(t, `SELECT count(*)::text FROM assets WHERE production_id=$1::uuid AND storage_key LIKE 'packages/%'`, p.ID) != "0" {
		t.Fatal("failed separated finalization recorded package assets")
	}
	assertNoFinalPackageObjects(t, e, p.ID, res.Job.ID)

	r = e.renderSeparatedPackage(t, res.Job.ID, nil)
	if err := e.jobs.Complete(ctx, res.Job.ID, jobs.CompleteInput{LeaseToken: tok, Output: r.output}); err != nil {
		t.Fatalf("retry after separated finalization failure: %v", err)
	}
}
