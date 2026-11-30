package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// fakePublication is a verified publication whose Finalize is instrumented.
func (e *env) fakePublication(t *testing.T, p prod, jobID, rev, hash string, finalize func(ctx context.Context) error) *PackagePublication {
	t.Helper()
	var sf string
	if err := e.pool.QueryRow(context.Background(), `INSERT INTO soundfonts (name, version, license_text, storage_key, sha256, size_bytes, created_by)
SELECT 'F', '1', 'MIT', 'soundfonts/' || $1 || '.sf2', $2, 10, created_by FROM productions WHERE id = $3::uuid RETURNING id::text`,
		randHex(8), randHex(32), p.ID).Scan(&sf); err != nil {
		t.Fatal(err)
	}
	final := PackagePrefix(p.ID, jobID)
	file := func(path, mime string) PackageFile {
		return PackageFile{Path: path, MIME: mime, StorageKey: final + path, SizeBytes: 1, SHA256: strings.Repeat("ab", 32),
			SourceKey: StagingPrefix(p.ID, jobID) + path, SourceETag: "e"}
	}
	return &PackagePublication{PackageID: jobID, RevisionID: rev, ConfigHash: hash, SoundFontID: sf, DurationMS: 2000,
		Manifest: json.RawMessage(`{"format_version":1}`), ManifestKey: file("manifest.json", "application/json"),
		Files: []PackageFile{file("cover.jpg", "image/jpeg")}, Finalize: finalize}
}

// openTransactions counts other sessions of this database inside a transaction.
func (e *env) openTransactions(ctx context.Context, probe *pgx.Conn) (int, error) {
	var n int
	err := probe.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity
WHERE datname = current_database() AND pid <> pg_backend_pid() AND xact_start IS NOT NULL`).Scan(&n)
	return n, err
}

// rowsLockable reports whether the production and job rows can be locked
// right now from another connection (NOWAIT): they are, if no completion
// transaction holds them.
func rowsLockable(ctx context.Context, probe *pgx.Conn, productionID, jobID string) error {
	tx, err := probe.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT 1 FROM productions WHERE id = $1::uuid FOR NO KEY UPDATE NOWAIT`, productionID); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `SELECT 1 FROM jobs WHERE id = $1::uuid FOR UPDATE NOWAIT`, jobID)
	return err
}

func TestPackageFinalizeRunsOutsideTransactionsInVerifyFinalizePublishOrder(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	ed := e.user(t, "editor")
	p := e.production(t, ed)
	rev := e.revision(t, p, ed, 1)
	e.setRendering(t, p, nil)
	id, hash := e.enqueueRender(t, p, rev, "render_package")
	tok := e.lease(t, id)
	probe, err := pgx.Connect(ctx, testDatabaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer probe.Close(ctx)

	var mu sync.Mutex
	var calls []string
	record := func(s string) { mu.Lock(); calls = append(calls, s); mu.Unlock() }
	e.svc.opts.VerifyPackage = func(ctx context.Context, job PackageJob, output json.RawMessage) (*PackagePublication, error) {
		record("verify")
		if n, err := e.openTransactions(ctx, probe); err != nil || n != 0 {
			t.Errorf("verify: %d open transactions (%v)", n, err)
		}
		return e.fakePublication(t, p, job.ID, job.RevisionID, job.InputHash, func(ctx context.Context) error {
			record("finalize")
			if n, err := e.openTransactions(ctx, probe); err != nil || n != 0 {
				t.Errorf("finalize: %d open transactions (%v)", n, err)
			}
			if err := rowsLockable(ctx, probe, p.ID, id); err != nil {
				t.Errorf("finalize ran while production/job rows were locked: %v", err)
			}
			var pkgs int
			_ = probe.QueryRow(ctx, `SELECT count(*) FROM packages WHERE id = $1::uuid`, id).Scan(&pkgs)
			if pkgs != 0 {
				t.Error("package published before finalize")
			}
			return nil
		}), nil
	}
	if err := e.svc.Complete(ctx, id, CompleteInput{LeaseToken: tok, Output: json.RawMessage(`{"package_id":"` + id + `"}`)}); err != nil {
		t.Fatal(err)
	}
	if strings.Join(calls, ",") != "verify,finalize" {
		t.Fatalf("calls %v", calls)
	}
	if e.count(t, `SELECT count(*) FROM packages WHERE id = $1::uuid AND render_config_hash = $2`, id, hash) != 1 {
		t.Fatal("not published after finalize")
	}
	if st, _ := e.productionStatus(t, p.ID); st != "published" {
		t.Fatalf("status %s", st)
	}
}

func TestCancelDuringBlockedFinalizePublishesNothing(t *testing.T) {
	for _, interrupt := range []string{"cancel", "detach source"} {
		t.Run(interrupt, func(t *testing.T) {
			e := newEnv(t)
			ctx := context.Background()
			ed := e.user(t, "editor")
			p := e.production(t, ed)
			old := e.revision(t, p, ed, 1)
			rev := e.revision(t, p, ed, 2)
			// rendering a new revision of a production whose older revision is published
			e.setRendering(t, p, &old)
			id, _ := e.enqueueRender(t, p, rev, "render_package")
			tok := e.lease(t, id)
			entered, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			unblock := func() { once.Do(func() { close(release) }) }
			defer unblock()
			e.svc.opts.VerifyPackage = func(ctx context.Context, job PackageJob, output json.RawMessage) (*PackagePublication, error) {
				return e.fakePublication(t, p, job.ID, job.RevisionID, job.InputHash, func(ctx context.Context) error {
					close(entered)
					<-release
					return nil
				}), nil
			}
			done := make(chan error, 1)
			go func() { done <- e.svc.Complete(ctx, id, CompleteInput{LeaseToken: tok, Output: json.RawMessage(`{}`)}) }()
			<-entered
			// Neither staff cancel nor source detachment waits for the blocked copy.
			finished := make(chan error, 1)
			go func() {
				if interrupt == "cancel" {
					_, err := e.svc.Cancel(ctx, ed, id)
					finished <- err
					return
				}
				// the source detachment's database effect (productions.DetachSource)
				_, err := e.pool.Exec(ctx, `
WITH c AS (UPDATE jobs SET status = 'cancelled', lease_owner = NULL, lease_token_hash = NULL, lease_expires_at = NULL, completed_at = now()
           WHERE production_id = $1::uuid AND status IN ('queued','leased') RETURNING 1)
UPDATE productions SET source_id = NULL, status = 'needs_editing' WHERE id = $1::uuid`, p.ID)
				finished <- err
			}()
			select {
			case err := <-finished:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(10 * time.Second):
				unblock()
				<-done
				<-finished
				t.Fatal("interrupt blocked behind finalize (locks held)")
			}
			statusAfterInterrupt, _ := e.productionStatus(t, p.ID)
			unblock()
			err := <-done
			if !errors.Is(err, ErrLeaseLost) {
				t.Fatalf("completion after %s: %v", interrupt, err)
			}
			if e.count(t, `SELECT count(*) FROM packages WHERE production_id = $1::uuid`, p.ID) != 0 ||
				e.count(t, `SELECT count(*) FROM assets WHERE production_id = $1::uuid AND storage_key LIKE 'packages/%'`, p.ID) != 0 {
				t.Fatal("published after interruption")
			}
			st, _ := e.productionStatus(t, p.ID)
			if st != statusAfterInterrupt || st == "published" || st == "rendering" {
				t.Fatalf("status %s (after interrupt %s)", st, statusAfterInterrupt)
			}
			var pub *string
			_ = e.pool.QueryRow(ctx, `SELECT published_revision_id::text FROM productions WHERE id = $1::uuid`, p.ID).Scan(&pub)
			if pub == nil || *pub != old {
				t.Fatal("published revision moved")
			}
		})
	}
}

func TestPackageCompletionRejectsChangedSourceAfterFinalize(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	ed := e.user(t, "editor")
	p := e.production(t, ed)
	rev := e.revision(t, p, ed, 1)
	e.setRendering(t, p, nil)
	id, _ := e.enqueueRender(t, p, rev, "render_package")
	tok := e.lease(t, id)
	e.svc.opts.VerifyPackage = func(ctx context.Context, job PackageJob, output json.RawMessage) (*PackagePublication, error) {
		return e.fakePublication(t, p, job.ID, job.RevisionID, job.InputHash, func(ctx context.Context) error {
			// the live source changes while the lease is (still) held
			e.exec(t, `UPDATE sources SET storage_key = $2, sha256 = $3 WHERE production_id = $1::uuid`, p.ID,
				"sources/"+p.ID+"/"+strings.Repeat("cd", 32), strings.Repeat("cd", 32))
			return nil
		}), nil
	}
	err := e.svc.Complete(ctx, id, CompleteInput{LeaseToken: tok, Output: json.RawMessage(`{}`)})
	if codeOf(err) != "source_changed" {
		t.Fatalf("want source_changed, got %v", err)
	}
	if e.count(t, `SELECT count(*) FROM packages WHERE production_id = $1::uuid`, p.ID) != 0 {
		t.Fatal("published with a changed source")
	}
}

func TestPackagePublicationRequiresModeAndSoundFontAgreement(t *testing.T) {
	for _, tc := range []struct {
		name    string
		mode    string
		clearSF bool
	}{
		{name: "synth without SoundFont", mode: "synth", clearSF: true},
		{name: "legacy synth without SoundFont", clearSF: true},
		{name: "separated with SoundFont", mode: "demucs_no_vocals"},
		{name: "unknown mode", mode: "other"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			ctx := context.Background()
			ed := e.user(t, "editor")
			p := e.production(t, ed)
			rev := e.revision(t, p, ed, 1)
			e.setRendering(t, p, nil)
			id, _ := e.enqueueRender(t, p, rev, "render_package")
			tok := e.lease(t, id)
			e.svc.opts.VerifyPackage = func(ctx context.Context, job PackageJob, output json.RawMessage) (*PackagePublication, error) {
				pub := e.fakePublication(t, p, job.ID, job.RevisionID, job.InputHash, func(context.Context) error { return nil })
				pub.AccompanimentMode = tc.mode
				if tc.clearSF {
					pub.SoundFontID = ""
				}
				return pub, nil
			}
			err := e.svc.Complete(ctx, id, CompleteInput{LeaseToken: tok, Output: json.RawMessage(`{}`)})
			if codeOf(err) != "invalid_output" {
				t.Fatalf("want invalid_output, got %v", err)
			}
			if e.count(t, `SELECT count(*) FROM packages WHERE production_id=$1::uuid`, p.ID) != 0 ||
				e.count(t, `SELECT count(*) FROM assets WHERE production_id=$1::uuid AND storage_key LIKE 'packages/%'`, p.ID) != 0 {
				t.Fatal("inconsistent publication mode reached persistence")
			}
		})
	}
}
