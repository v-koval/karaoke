package productions

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"karaoke/internal/storage"
)

// putRaw stores body at key through an internal presigned PUT.
func (e *env) putRaw(t *testing.T, key string, body []byte) {
	t.Helper()
	req, err := e.store.PresignPut(context.Background(), storage.Internal, key, "application/octet-stream", int64(len(body)), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if code := doPut(t, UploadTicket{Method: req.Method, URL: req.URL, Headers: req.Headers}, body); code != 200 {
		t.Fatalf("put %s: %d", key, code)
	}
	e.keys = append(e.keys, key)
}

func (e *env) exists(t *testing.T, key string) bool {
	t.Helper()
	_, err := e.store.Head(context.Background(), key)
	if errors.Is(err, storage.ErrNotFound) {
		return false
	}
	if err != nil {
		t.Fatal(err)
	}
	return true
}

func (e *env) task(t *testing.T, key string) (attempts int, lastErr string, ok bool) {
	t.Helper()
	var le *string
	err := e.pool.QueryRow(context.Background(), `SELECT attempts, last_error FROM deletion_tasks WHERE storage_key = $1`, key).Scan(&attempts, &le)
	if err != nil {
		return 0, "", false
	}
	if le != nil {
		lastErr = *le
	}
	return attempts, lastErr, true
}

func (e *env) addTask(t *testing.T, key, requestedBy string) {
	t.Helper()
	if _, err := e.pool.Exec(context.Background(), `INSERT INTO deletion_tasks (storage_key, requested_by) VALUES ($1, $2::uuid)`, key, requestedBy); err != nil {
		t.Fatal(err)
	}
}

// countingStore lets the janitor's deletes fail until healed, counting calls.
type countingStore struct {
	*storage.S3
	failing atomic.Bool
	calls   atomic.Int64
	keys    chan string
}

func (c *countingStore) Delete(ctx context.Context, key string) error {
	c.calls.Add(1)
	if c.keys != nil {
		select {
		case c.keys <- key:
		default:
		}
	}
	if c.failing.Load() {
		return errors.New("s3 unavailable (injected)")
	}
	return c.S3.Delete(ctx, key)
}

// The janitor retries every kind of deletion task in the background, without
// a user request, and never deletes a live or immutable object.
func TestDeletionJanitorRetriesFailedTasksAndProtectsLiveObjects(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	ed := e.user(t, "editor")
	admin := e.user(t, "admin")
	store := &countingStore{S3: e.store}
	store.failing.Store(true)
	flaky := NewService(e.repo, store, Options{MaxSourceBytes: 10 << 20})

	// A detached source whose delete failed during the admin request.
	p := e.production(t, ed)
	tk := e.upload(t, ed, p, []byte("detached source bytes"))
	done, err := e.svc.CompleteUpload(ctx, ed, p.ID, tk.Key)
	if err != nil {
		t.Fatal(err)
	}
	sourceKey := done.Source.StorageKey
	if res, err := flaky.DeleteSource(ctx, admin, p.ID); err != nil || !res.CleanupPending {
		t.Fatalf("flaky delete: %+v %v", res, err)
	}
	// Leftover upload objects of the other task kinds.
	coverUpload := "cover-uploads/" + p.ID + "/" + newUUIDForTest(t)
	sfUpload := "soundfonts/uploads/" + newUUIDForTest(t)
	e.putRaw(t, coverUpload, []byte("cover upload"))
	e.putRaw(t, sfUpload, []byte("soundfont upload"))
	e.addTask(t, coverUpload, ed.ID)
	e.addTask(t, sfUpload, admin.ID)
	// A task naming another production's live source (it must be dropped, not executed).
	live := e.production(t, ed)
	ltk := e.upload(t, ed, live, []byte("live source bytes"))
	ldone, err := e.svc.CompleteUpload(ctx, ed, live.ID, ltk.Key)
	if err != nil {
		t.Fatal(err)
	}
	liveKey := ldone.Source.StorageKey
	e.addTask(t, liveKey, admin.ID)
	// A task naming a final package object (never deletable by the janitor).
	pkgKey := "packages/" + p.ID + "/" + newUUIDForTest(t) + "/video/final.mp4"
	e.putRaw(t, pkgKey, []byte("published package object"))
	e.addTask(t, pkgKey, admin.ID)

	scope := []string{storage.SourcePrefix(p.ID), storage.SourcePrefix(live.ID), "cover-uploads/" + p.ID + "/", sfUpload, "packages/" + p.ID + "/"}
	opts := JanitorOptions{Batch: 50, ObjectTimeout: 5 * time.Second, Scope: scope}

	// 1) Storage still down: every eligible task records another attempt.
	res, err := flaky.SweepDeletions(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	if res.Failed != 3 || res.Deleted != 0 || res.Dropped != 1 || res.Refused != 1 {
		t.Fatalf("sweep while failing: %+v", res)
	}
	if a, le, ok := e.task(t, sourceKey); !ok || a != 2 || !strings.Contains(le, "injected") {
		t.Fatalf("source task: %d %q %v", a, le, ok)
	}
	for _, k := range []string{coverUpload, sfUpload} {
		if a, _, ok := e.task(t, k); !ok || a != 1 {
			t.Fatalf("task %s: attempts %d ok %v", k, a, ok)
		}
	}
	if _, _, ok := e.task(t, liveKey); ok {
		t.Fatal("a task naming a live source must be dropped")
	}
	if !e.exists(t, liveKey) {
		t.Fatal("live source object deleted")
	}
	if a, le, ok := e.task(t, pkgKey); !ok || a != 0 || !strings.Contains(le, "refused") {
		t.Fatalf("package task: %d %q %v", a, le, ok)
	}

	// 2) Storage recovers: the background loop finishes the tasks by itself.
	store.failing.Store(false)
	loopCtx, stop := context.WithCancel(ctx)
	finished := make(chan struct{})
	go func() {
		flaky.RunDeletionJanitor(loopCtx, JanitorOptions{Interval: 50 * time.Millisecond, Batch: 50, ObjectTimeout: 5 * time.Second, Scope: scope})
		close(finished)
	}()
	deadline := time.Now().Add(10 * time.Second)
	for {
		_, _, a := e.task(t, sourceKey)
		_, _, b := e.task(t, coverUpload)
		_, _, c := e.task(t, sfUpload)
		if !a && !b && !c {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the janitor did not finish the tasks in the background")
		}
		time.Sleep(20 * time.Millisecond)
	}
	stop()
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("the janitor did not stop with its context")
	}
	for _, k := range []string{sourceKey, coverUpload, sfUpload} {
		if e.exists(t, k) {
			t.Fatalf("%s survived the janitor", k)
		}
	}
	if !e.exists(t, liveKey) || !e.exists(t, pkgKey) {
		t.Fatal("a live or package object was deleted")
	}
	if _, _, ok := e.task(t, pkgKey); !ok {
		t.Fatal("the refused package task must stay for an operator")
	}
}

// A task a request is processing (row locked) is skipped by the janitor, not
// awaited, and its object is left alone.
func TestDeletionJanitorSkipsTasksLockedByARequest(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	ed := e.user(t, "editor")
	p := e.production(t, ed)
	key := "cover-uploads/" + p.ID + "/" + newUUIDForTest(t)
	e.putRaw(t, key, []byte("x"))
	e.addTask(t, key, ed.ID)
	store := &countingStore{S3: e.store}
	svc := NewService(e.repo, store, Options{MaxSourceBytes: 10 << 20})

	tx, err := e.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `SELECT 1 FROM deletion_tasks WHERE storage_key = $1 FOR UPDATE`, key); err != nil {
		t.Fatal(err)
	}
	sweepCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	res, err := svc.SweepDeletions(sweepCtx, JanitorOptions{Batch: 10, ObjectTimeout: time.Second, Scope: []string{"cover-uploads/" + p.ID + "/"}})
	cancel()
	_ = tx.Rollback(ctx)
	if err != nil || res.Deleted+res.Failed+res.Dropped != 0 || store.calls.Load() != 0 {
		t.Fatalf("locked task must be skipped: %+v %v calls %d", res, err, store.calls.Load())
	}
	if !e.exists(t, key) {
		t.Fatal("object deleted while its task was locked")
	}
}
