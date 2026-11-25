package productions

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"testing"
	"time"

	"karaoke/internal/storage"
)

// hookStore wraps the real S3 store and runs hooks between verification steps,
// to reproduce races deterministically against real MinIO.
type hookStore struct {
	*storage.S3
	afterHead func(key string)
	afterHash func(key string)
	deleteErr error
}

func (h *hookStore) Head(ctx context.Context, key string) (storage.ObjectInfo, error) {
	info, err := h.S3.Head(ctx, key)
	if err == nil && h.afterHead != nil {
		h.afterHead(key)
	}
	return info, err
}

func (h *hookStore) StreamSHA256(ctx context.Context, key, ifMatch string) (storage.Digest, error) {
	d, err := h.S3.StreamSHA256(ctx, key, ifMatch)
	if err == nil && h.afterHash != nil {
		h.afterHash(key)
	}
	return d, err
}

func (h *hookStore) Delete(ctx context.Context, key string) error {
	if h.deleteErr != nil {
		return h.deleteErr
	}
	return h.S3.Delete(ctx, key)
}

// overwrite replaces key's bytes using an internal presigned PUT, as a client
// reusing its (still valid) upload URL could.
func (e *env) overwrite(t *testing.T, key, contentType string, body []byte) {
	t.Helper()
	req, err := e.store.PresignPut(context.Background(), storage.Internal, key, contentType, int64(len(body)), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if code := doPut(t, UploadTicket{Method: req.Method, URL: req.URL, Headers: req.Headers}, body); code != http.StatusOK {
		t.Fatalf("overwrite %d", code)
	}
}

func hexSum(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func (e *env) assertUntouched(t *testing.T, p Production) {
	t.Helper()
	var status string
	var hasSource bool
	if err := e.pool.QueryRow(context.Background(), `SELECT status::text, source_id IS NOT NULL FROM productions WHERE id=$1::uuid`, p.ID).Scan(&status, &hasSource); err != nil {
		t.Fatal(err)
	}
	if hasSource || status != "uploaded" {
		t.Fatalf("production mutated: %s source=%v", status, hasSource)
	}
	if n := e.count(t, `SELECT count(*) FROM sources WHERE production_id=$1::uuid`, p.ID); n != 0 {
		t.Fatalf("sources %d", n)
	}
	if n := e.count(t, `SELECT count(*) FROM jobs WHERE production_id=$1::uuid`, p.ID); n != 0 {
		t.Fatalf("jobs %d", n)
	}
	if n := e.count(t, `SELECT count(*) FROM source_uploads WHERE production_id=$1::uuid AND consumed_at IS NOT NULL`, p.ID); n != 0 {
		t.Fatalf("ticket consumed %d", n)
	}
}

func TestMutationBetweenHeadAndHashFails(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	ed := e.user(t, "editor")
	p := e.production(t, ed)
	body := []byte("original-bytes-0001")
	tk := e.upload(t, ed, p, body)
	hs := &hookStore{S3: e.store}
	hs.afterHead = func(key string) { e.overwrite(t, key, "audio/mpeg", []byte("swapped!-bytes-0001")) }
	svc := NewService(e.repo, hs, Options{MaxSourceBytes: 10 << 20})
	if _, err := svc.CompleteUpload(ctx, ed, p.ID, tk.Key); !errors.Is(err, ErrConflict) || codeOf(err) != "object_changed" {
		t.Fatalf("want object_changed, got %v", err)
	}
	e.assertUntouched(t, p)
}

func TestMutationBetweenHashAndCopyFails(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	ed := e.user(t, "editor")
	p := e.production(t, ed)
	body := []byte("original-bytes-0002")
	tk := e.upload(t, ed, p, body)
	hs := &hookStore{S3: e.store}
	hs.afterHash = func(key string) { e.overwrite(t, key, "audio/mpeg", []byte("swapped!-bytes-0002")) }
	svc := NewService(e.repo, hs, Options{MaxSourceBytes: 10 << 20})
	if _, err := svc.CompleteUpload(ctx, ed, p.ID, tk.Key); !errors.Is(err, ErrConflict) || codeOf(err) != "object_changed" {
		t.Fatalf("want object_changed, got %v", err)
	}
	e.assertUntouched(t, p)
	if _, err := e.store.Head(ctx, "sources/"+p.ID+"/"+hexSum(body)); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("final object must not exist: %v", err)
	}
	// the ticket is still usable once the client uploads stable bytes
	e.overwrite(t, tk.Key, "audio/mpeg", body)
	if r, err := e.svc.CompleteUpload(ctx, ed, p.ID, tk.Key); err != nil || r.Source.SHA256 != hexSum(body) {
		t.Fatalf("retry after mutation: %+v %v", r, err)
	}
}

func TestRePutAfterCompletionCannotAlterSource(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	ed := e.user(t, "editor")
	p := e.production(t, ed)
	body := []byte("verified-content-03")
	tk := e.upload(t, ed, p, body)
	res, err := e.svc.CompleteUpload(ctx, ed, p.ID, tk.Key)
	if err != nil {
		t.Fatal(err)
	}
	final := res.Source.StorageKey
	if final != "sources/"+p.ID+"/"+hexSum(body) || final == tk.Key {
		t.Fatalf("final key %q", final)
	}
	// The browser's original presigned PUT is still within its lifetime.
	if code := doPut(t, tk, []byte("malicious-content03")); code != http.StatusOK {
		t.Fatalf("re-put %d", code)
	}
	if d, err := e.store.StreamSHA256(ctx, final, ""); err != nil || d.SHA256 != hexSum(body) {
		t.Fatalf("final source changed: %+v %v", d, err)
	}
	again, err := e.svc.CompleteUpload(ctx, ed, p.ID, tk.Key)
	if err != nil || again.Created || again.Job.ID != res.Job.ID || again.Source.SHA256 != hexSum(body) || again.Job.InputHash != hexSum(body) {
		t.Fatalf("repeat after re-put: %+v %v", again, err)
	}
	var key, sha string
	if err := e.pool.QueryRow(ctx, `SELECT storage_key, sha256 FROM sources WHERE production_id=$1::uuid`, p.ID).Scan(&key, &sha); err != nil || key != final || sha != hexSum(body) {
		t.Fatalf("db source %q %q %v", key, sha, err)
	}
}

// Two requests load the same ticket; A completes, an admin deletes the source,
// then B finishes. B must not reattach anything.
func TestStaleCompletionCannotResurrectDeletedSource(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	ed := e.user(t, "editor")
	admin := e.user(t, "admin")
	p := e.production(t, ed)
	body := []byte("stale-completion-04")
	tk := e.upload(t, ed, p, body)

	hashed := make(chan struct{})
	release := make(chan struct{})
	hs := &hookStore{S3: e.store}
	hs.afterHash = func(string) {
		close(hashed)
		<-release
	}
	slow := NewService(e.repo, hs, Options{MaxSourceBytes: 10 << 20})
	errB := make(chan error, 1)
	go func() {
		_, err := slow.CompleteUpload(ctx, ed, p.ID, tk.Key)
		errB <- err
	}()
	<-hashed

	a, err := e.svc.CompleteUpload(ctx, ed, p.ID, tk.Key)
	if err != nil || !a.Created {
		t.Fatalf("A: %+v %v", a, err)
	}
	if _, err := e.svc.DeleteSource(ctx, admin, p.ID); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := <-errB; !errors.Is(err, ErrConflict) || codeOf(err) != "upload_consumed" {
		t.Fatalf("B: want upload_consumed, got %v", err)
	}
	got, _ := e.svc.Get(ctx, admin, p.ID)
	if got.SourceID != nil || got.Status == "processing" {
		t.Fatalf("B resurrected the source: %+v", got)
	}
	if n := e.count(t, `SELECT count(*) FROM sources WHERE production_id=$1::uuid AND deleted_at IS NULL`, p.ID); n != 0 {
		t.Fatalf("live sources %d", n)
	}
	if n := e.count(t, `SELECT count(*) FROM jobs WHERE production_id=$1::uuid AND status IN ('queued','leased')`, p.ID); n != 0 {
		t.Fatalf("active jobs %d", n)
	}
	if _, err := e.store.Head(ctx, a.Source.StorageKey); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("final object resurrected: %v", err)
	}
	// a later plain retry of the consumed ticket is refused the same way
	if _, err := e.svc.CompleteUpload(ctx, ed, p.ID, tk.Key); codeOf(err) != "upload_consumed" {
		t.Fatalf("retry consumed ticket: %v", err)
	}
}

func TestDetachCancelsActiveJobsAndClearsLeases(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	ed := e.user(t, "editor")
	admin := e.user(t, "admin")
	p := e.production(t, ed)
	tk := e.upload(t, ed, p, []byte("leased-job-bytes-05"))
	res, err := e.svc.CompleteUpload(ctx, ed, p.ID, tk.Key)
	if err != nil {
		t.Fatal(err)
	}
	// simulate a worker holding the lease, plus a finished job that is history
	if _, err := e.pool.Exec(ctx, `UPDATE jobs SET status='leased', lease_owner='w1', lease_token_hash=decode(repeat('ab',32),'hex'),
lease_expires_at=now()+interval '15 minutes', heartbeat_at=now() WHERE id=$1::uuid`, res.Job.ID); err != nil {
		t.Fatal(err)
	}
	var doneJob string
	if err := e.pool.QueryRow(ctx, `INSERT INTO jobs (production_id, kind, status, input_hash) VALUES ($1::uuid, 'separate', 'succeeded', 'h') RETURNING id::text`, p.ID).Scan(&doneJob); err != nil {
		t.Fatal(err)
	}
	var queuedOther string
	if err := e.pool.QueryRow(ctx, `INSERT INTO jobs (production_id, kind, input_hash) VALUES ($1::uuid, 'separate', 'h2') RETURNING id::text`, p.ID).Scan(&queuedOther); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.DeleteSource(ctx, admin, p.ID); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{res.Job.ID, queuedOther} {
		var status string
		var leaseCleared bool
		if err := e.pool.QueryRow(ctx, `SELECT status::text, lease_owner IS NULL AND lease_token_hash IS NULL AND lease_expires_at IS NULL AND heartbeat_at IS NULL FROM jobs WHERE id=$1::uuid`, id).Scan(&status, &leaseCleared); err != nil || status != "cancelled" || !leaseCleared {
			t.Fatalf("job %s: %s cleared=%v %v", id, status, leaseCleared, err)
		}
	}
	var st string
	_ = e.pool.QueryRow(ctx, `SELECT status::text FROM jobs WHERE id=$1::uuid`, doneJob).Scan(&st)
	if st != "succeeded" {
		t.Fatalf("terminal history changed: %s", st)
	}
	got, _ := e.svc.Get(ctx, admin, p.ID)
	if got.Status != "uploaded" || got.SourceID != nil {
		t.Fatalf("production %+v", got)
	}
}

func TestReattachIdenticalBytesCreatesFreshIngestJob(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	ed := e.user(t, "editor")
	admin := e.user(t, "admin")
	p := e.production(t, ed)
	body := bytes.Repeat([]byte("same-bytes"), 1000)

	first, err := e.svc.CompleteUpload(ctx, ed, p.ID, e.upload(t, ed, p, body).Key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.pool.Exec(ctx, `UPDATE jobs SET status='succeeded', completed_at=now() WHERE id=$1::uuid`, first.Job.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.DeleteSource(ctx, admin, p.ID); err != nil {
		t.Fatal(err)
	}

	tk2 := e.upload(t, ed, p, body)
	second, err := e.svc.CompleteUpload(ctx, ed, p.ID, tk2.Key)
	if err != nil {
		t.Fatal(err)
	}
	if !second.Created || second.Job.ID == first.Job.ID || second.Job.Status != "queued" || second.Job.InputHash != hexSum(body) {
		t.Fatalf("second %+v", second)
	}
	if second.Source.StorageKey != first.Source.StorageKey {
		t.Fatalf("identical bytes must map to the same immutable key: %q %q", second.Source.StorageKey, first.Source.StorageKey)
	}
	if d, err := e.store.StreamSHA256(ctx, second.Source.StorageKey, ""); err != nil || d.SHA256 != hexSum(body) {
		t.Fatalf("final object %+v %v", d, err)
	}
	got, _ := e.svc.Get(ctx, ed, p.ID)
	if got.Status != "processing" || got.SourceID == nil || *got.SourceID != second.Source.ID {
		t.Fatalf("production %+v", got)
	}
	if n := e.count(t, `SELECT count(*) FROM jobs WHERE production_id=$1::uuid AND kind='ingest' AND status IN ('queued','leased')`, p.ID); n != 1 {
		t.Fatalf("active ingest jobs %d", n)
	}
	var st string
	_ = e.pool.QueryRow(ctx, `SELECT status::text FROM jobs WHERE id=$1::uuid`, first.Job.ID).Scan(&st)
	if st != "succeeded" {
		t.Fatalf("history %s", st)
	}
	// repeated completion of the live attachment returns its latest job
	again, err := e.svc.CompleteUpload(ctx, ed, p.ID, tk2.Key)
	if err != nil || again.Job.ID != second.Job.ID {
		t.Fatalf("repeat %+v %v", again, err)
	}
}

// A pending deletion of the final key (S3 failed earlier) must not later remove
// the object once identical bytes are attached again.
func TestReattachSupersedesPendingFinalKeyDeletion(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	ed := e.user(t, "editor")
	admin := e.user(t, "admin")
	p := e.production(t, ed)
	body := []byte("pending-delete-bytes")
	first, err := e.svc.CompleteUpload(ctx, ed, p.ID, e.upload(t, ed, p, body).Key)
	if err != nil {
		t.Fatal(err)
	}
	flaky := NewService(e.repo, &hookStore{S3: e.store, deleteErr: errors.New("s3 down")}, Options{MaxSourceBytes: 10 << 20})
	if r, err := flaky.DeleteSource(ctx, admin, p.ID); err != nil || !r.CleanupPending {
		t.Fatalf("%+v %v", r, err)
	}
	second, err := e.svc.CompleteUpload(ctx, ed, p.ID, e.upload(t, ed, p, body).Key)
	if err != nil || second.Source.StorageKey != first.Source.StorageKey {
		t.Fatalf("%+v %v", second, err)
	}
	if n := e.count(t, `SELECT count(*) FROM deletion_tasks WHERE storage_key=$1`, second.Source.StorageKey); n != 0 {
		t.Fatalf("stale deletion task for live key: %d", n)
	}
	if _, err := e.store.Head(ctx, second.Source.StorageKey); err != nil {
		t.Fatalf("live object missing: %v", err)
	}
}

func TestUploadCleanupFailureKeepsTaskButAttaches(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	ed := e.user(t, "editor")
	p := e.production(t, ed)
	tk := e.upload(t, ed, p, []byte("cleanup-fails-0006"))
	flaky := NewService(e.repo, &hookStore{S3: e.store, deleteErr: errors.New("s3 down")}, Options{MaxSourceBytes: 10 << 20})
	res, err := flaky.CompleteUpload(ctx, ed, p.ID, tk.Key)
	if err != nil || !res.Created {
		t.Fatalf("attachment must succeed: %+v %v", res, err)
	}
	var attempts int
	if err := e.pool.QueryRow(ctx, `SELECT attempts FROM deletion_tasks WHERE storage_key=$1`, tk.Key).Scan(&attempts); err != nil || attempts != 1 {
		t.Fatalf("upload cleanup task %d %v", attempts, err)
	}
	if _, err := e.store.Head(ctx, res.Source.StorageKey); err != nil {
		t.Fatalf("final object: %v", err)
	}
}

// ABA: bytes swapped after HEAD and restored before the copy. The copy's ETag
// precondition alone would pass, so the hash read itself must be conditional.
func TestSwapAndRestoreDuringVerificationFails(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	ed := e.user(t, "editor")
	p := e.production(t, ed)
	body := []byte("original-bytes-0007")
	tk := e.upload(t, ed, p, body)
	hs := &hookStore{S3: e.store}
	hs.afterHead = func(key string) { e.overwrite(t, key, "audio/mpeg", []byte("swapped!-bytes-0007")) }
	hs.afterHash = func(key string) { e.overwrite(t, key, "audio/mpeg", body) }
	svc := NewService(e.repo, hs, Options{MaxSourceBytes: 10 << 20})
	if _, err := svc.CompleteUpload(ctx, ed, p.ID, tk.Key); !errors.Is(err, ErrConflict) || codeOf(err) != "object_changed" {
		t.Fatalf("want object_changed, got %v", err)
	}
	e.assertUntouched(t, p)
}
