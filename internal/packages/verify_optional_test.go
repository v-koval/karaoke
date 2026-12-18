package packages

import (
	"context"
	"testing"

	"karaoke/internal/jobs"
)

func TestVerifyPublishesOptionalFiles(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	admin, owner := e.user(t, "admin"), e.user(t, "editor")
	sf := e.soundfont(t, admin, sf2("optional-"+randHex(8)))
	p := e.production(t, owner, 3)
	_, res := e.requestRender(t, owner, p.Revision, renderBody(sf))
	tok := e.lease(t, res.Job.ID)
	staged := e.renderPackage(t, res.Job.ID, withOptionalFiles)
	if err := e.jobs.Complete(ctx, res.Job.ID, jobs.CompleteInput{LeaseToken: tok, Output: staged.output}); err != nil {
		t.Fatal(err)
	}
	if n := e.scalar(t, `SELECT count(*)::text FROM assets WHERE storage_key LIKE $1`, jobs.PackagePrefix(p.ID, res.Job.ID)+"%"); n != "12" {
		t.Fatalf("package assets %s", n)
	}
	for _, f := range OptionalPackageFiles {
		signed, err := e.svc.FileURL(ctx, owner, res.Job.ID, f.Path)
		if err != nil {
			t.Fatalf("FileURL %s: %v", f.Path, err)
		}
		if status, body := httpGet(t, signed.URL); status != 200 || string(body) != string(staged.files[f.Path]) {
			t.Fatalf("GET %s status=%d body=%q", f.Path, status, body)
		}
	}
}

func TestVerifyRejectsUnknownOrMislabelledOptionalFiles(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	admin, owner := e.user(t, "admin"), e.user(t, "editor")
	sf := e.soundfont(t, admin, sf2("unknown-"+randHex(8)))
	p := e.production(t, owner, 3)
	_, res := e.requestRender(t, owner, p.Revision, renderBody(sf))
	tok := e.lease(t, res.Job.ID)
	cases := map[string]func(r *rendered){
		"unknown extra file": func(r *rendered) {
			r.files["extra.bin"] = []byte("x")
			r.manifest["files"] = append(r.manifest["files"].([]any),
				map[string]any{"path": "extra.bin", "mime": "application/octet-stream", "size_bytes": 1, "sha256": sha([]byte("x"))})
		},
		"optional file with wrong MIME": func(r *rendered) {
			withOptionalFiles(r)
			files := r.manifest["files"].([]any)
			files[len(files)-1].(map[string]any)["mime"] = "text/plain"
		},
		"duplicate optional file": func(r *rendered) {
			withOptionalFiles(r)
			files := r.manifest["files"].([]any)
			files[len(files)-1] = files[len(files)-2]
		},
		"optional file instead of a required one": func(r *rendered) {
			withOptionalFiles(r)
			r.manifest["files"] = r.manifest["files"].([]any)[1:]
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			r := e.renderPackage(t, res.Job.ID, mutate)
			err := e.jobs.Complete(ctx, res.Job.ID, jobs.CompleteInput{LeaseToken: tok, Output: r.output})
			var je *jobs.Error
			if !asJobsError(err, &je) || je.Code != "invalid_output" {
				t.Fatalf("want invalid_output, got %v", err)
			}
			if e.scalar(t, `SELECT count(*)::text FROM packages WHERE production_id=$1::uuid`, p.ID) != "0" {
				t.Fatal("invalid output published a package")
			}
		})
	}
}
