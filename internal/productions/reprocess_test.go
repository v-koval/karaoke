package productions

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"karaoke/internal/auth"
)

// attached uploads and attaches a source, then finishes its ingest job so no
// pipeline job is active.
func (e *env) attached(t *testing.T) (Production, string) {
	t.Helper()
	u := e.user(t, "editor")
	p := e.production(t, u)
	tk := e.upload(t, u, p, []byte("ID3 reprocess source"))
	if _, err := e.svc.CompleteUpload(context.Background(), u, p.ID, tk.Key); err != nil {
		t.Fatal(err)
	}
	if _, err := e.pool.Exec(context.Background(), `UPDATE jobs SET status='succeeded', completed_at=now() WHERE production_id=$1::uuid`, p.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.pool.Exec(context.Background(), `UPDATE productions SET status='needs_editing' WHERE id=$1::uuid`, p.ID); err != nil {
		t.Fatal(err)
	}
	return p, u.ID
}

func (e *env) status(t *testing.T, id string) string {
	t.Helper()
	var s string
	if err := e.pool.QueryRow(context.Background(), `SELECT status::text FROM productions WHERE id=$1::uuid`, id).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

func (e *env) userByID(t *testing.T, id string) auth.User {
	t.Helper()
	var role string
	if err := e.pool.QueryRow(context.Background(), `SELECT role::text FROM users WHERE id=$1::uuid`, id).Scan(&role); err != nil {
		t.Fatal(err)
	}
	return auth.User{ID: id, Role: role}
}

func (e *env) addJob(t *testing.T, pid, kind, status string) {
	t.Helper()
	if _, err := e.pool.Exec(context.Background(),
		`INSERT INTO jobs (production_id, kind, status, input_hash) VALUES ($1::uuid, $2::job_kind, $3::job_status, $4)`,
		pid, kind, status, "h-"+randHex(4)); err != nil {
		t.Fatal(err)
	}
}

func reprocessEnv(t *testing.T) *env {
	e := newEnv(t)
	e.svc.opts.AllowedDemucsModels = []string{"htdemucs", "htdemucs_6s"}
	e.svc.opts.AllowedScoreTranscribers = []string{"basic_pitch", "stem_ensemble"}
	return e
}

func TestReprocessQueuesIngestWithChosenModels(t *testing.T) {
	e := reprocessEnv(t)
	p, uid := e.attached(t)
	actor := e.userByID(t, uid)
	keep := false
	job, err := e.svc.Reprocess(context.Background(), actor, p.ID, ReprocessInput{DemucsModel: "htdemucs_6s", ScoreTranscriber: "stem_ensemble", KeepLyrics: &keep})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"demucs_model": "htdemucs_6s", "score_transcriber": "stem_ensemble", "whisper_model": e.svc.opts.WhisperModel,
		"language": p.Language, "keep_lyrics": "false", "reprocess": "true"}
	for k, v := range want {
		if job.Parameters[k] != v {
			t.Errorf("%s = %q, want %q", k, job.Parameters[k], v)
		}
	}
	if job.Kind != "ingest" || job.Status != "queued" {
		t.Fatalf("job %#v", job)
	}
	if got := e.status(t, p.ID); got != "needs_editing" {
		t.Fatalf("status changed to %s", got)
	}
	if _, err := e.svc.Reprocess(context.Background(), actor, p.ID, ReprocessInput{}); codeOf(err) != "job_active" {
		t.Fatalf("second reprocess: %v", err)
	}
}

func TestReprocessDefaultsKeepLyricsAndRevivesFailedOrCancelled(t *testing.T) {
	for _, from := range []string{"failed", "cancelled"} {
		e := reprocessEnv(t)
		p, uid := e.attached(t)
		if _, err := e.pool.Exec(context.Background(), `UPDATE productions SET status=$2::production_status WHERE id=$1::uuid`, p.ID, from); err != nil {
			t.Fatal(err)
		}
		job, err := e.svc.Reprocess(context.Background(), e.userByID(t, uid), p.ID, ReprocessInput{})
		if err != nil {
			t.Fatal(err)
		}
		if job.Parameters["keep_lyrics"] != "true" || job.Parameters["score_transcriber"] != "basic_pitch" {
			t.Fatalf("params %v", job.Parameters)
		}
		if got := e.status(t, p.ID); got != "processing" {
			t.Fatalf("%s -> %s", from, got)
		}
	}
}

func TestReprocessRejections(t *testing.T) {
	e := reprocessEnv(t)
	p, uid := e.attached(t)
	actor := e.userByID(t, uid)
	cases := map[string]ReprocessInput{
		"invalid_model":       {DemucsModel: "htdemucs_ft"},
		"invalid_combination": {ScoreTranscriber: "stem_ensemble"},
	}
	for code, in := range cases {
		if _, err := e.svc.Reprocess(context.Background(), actor, p.ID, in); codeOf(err) != code {
			t.Errorf("%s: %v", code, err)
		}
	}
	huge := strings.Repeat("x", 1<<20)
	_, err := e.svc.Reprocess(context.Background(), actor, p.ID, ReprocessInput{WhisperModel: huge})
	if codeOf(err) != "invalid_model" || len(err.Error()) > 300 {
		t.Errorf("huge model: %.100v", err)
	}
	if _, err := e.svc.Reprocess(context.Background(), e.user(t, "participant"), p.ID, ReprocessInput{}); err != ErrForbidden {
		t.Fatalf("participant: %v", err)
	}
	other := e.user(t, "editor")
	if _, err := e.svc.Reprocess(context.Background(), other, p.ID, ReprocessInput{}); err != ErrNotFound {
		t.Fatalf("foreign editor: %v", err)
	}
	if _, err := e.svc.Reprocess(context.Background(), actor, "not-a-uuid", ReprocessInput{}); err != ErrNotFound {
		t.Fatalf("bad id: %v", err)
	}
	if _, err := e.pool.Exec(context.Background(), `UPDATE sources SET deleted_at=now() WHERE production_id=$1::uuid`, p.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Reprocess(context.Background(), actor, p.ID, ReprocessInput{}); codeOf(err) != "no_source" {
		t.Fatalf("deleted source: %v", err)
	}
}

func TestReprocessWithoutSource(t *testing.T) {
	e := reprocessEnv(t)
	u := e.user(t, "editor")
	p := e.production(t, u)
	if _, err := e.svc.Reprocess(context.Background(), u, p.ID, ReprocessInput{}); codeOf(err) != "no_source" {
		t.Fatalf("never attached: %v", err)
	}
}

func TestReprocessBlockingJobs(t *testing.T) {
	for kind, blocks := range map[string]bool{
		"render_preview": false, "render_package": true, "separate": true,
		"transcribe_lyrics": true, "transcribe_score": true, "ingest": true,
	} {
		for _, status := range []string{"queued", "leased"} {
			e := reprocessEnv(t)
			p, uid := e.attached(t)
			e.addJob(t, p.ID, kind, status)
			_, err := e.svc.Reprocess(context.Background(), e.userByID(t, uid), p.ID, ReprocessInput{})
			if blocks && codeOf(err) != "job_active" {
				t.Errorf("%s/%s should block: %v", kind, status, err)
			}
			if !blocks && err != nil {
				t.Errorf("%s/%s should not block: %v", kind, status, err)
			}
		}
	}
	// A finished job never blocks.
	e := reprocessEnv(t)
	p, uid := e.attached(t)
	e.addJob(t, p.ID, "render_package", "failed")
	if _, err := e.svc.Reprocess(context.Background(), e.userByID(t, uid), p.ID, ReprocessInput{}); err != nil {
		t.Fatal(err)
	}
}

func TestNewServiceAllowedListsAreOwnedAndContainDefaults(t *testing.T) {
	shared := []string{"large-v3", "medium"}
	s := NewService(nil, nil, Options{AllowedWhisperModels: shared})
	if got := s.opts.AllowedWhisperModels; len(got) != 3 || got[2] != "small" {
		t.Fatalf("default not appended: %v", got)
	}
	if len(shared) != 2 || shared[0] != "large-v3" {
		t.Fatalf("caller slice mutated: %v", shared)
	}
	s.opts.AllowedWhisperModels[0] = "changed"
	if shared[0] != "large-v3" {
		t.Fatal("allowed list aliases the caller's slice")
	}
	ok := NewService(nil, nil, Options{DemucsModel: "htdemucs", AllowedDemucsModels: []string{"htdemucs"}})
	if len(ok.opts.AllowedDemucsModels) != 1 {
		t.Fatalf("default duplicated: %v", ok.opts.AllowedDemucsModels)
	}
}

func TestHandlerReprocess(t *testing.T) {
	hs := newHarness(t)
	path := "/v1/productions/" + pid + "/reprocess"
	rec := hs.do("editor", http.MethodPost, path, `{"demucs_model":"htdemucs_6s","keep_lyrics":false}`)
	if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), `"id":"j-re"`) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if hs.api.lastReprocess.DemucsModel != "htdemucs_6s" || hs.api.lastReprocess.KeepLyrics == nil || *hs.api.lastReprocess.KeepLyrics {
		t.Fatalf("input %+v", hs.api.lastReprocess)
	}
	if rec := hs.do("editor", http.MethodPost, path, `{}`); rec.Code != http.StatusAccepted {
		t.Fatalf("empty body: %d", rec.Code)
	}
	if rec := hs.do("editor", http.MethodPost, path, `{"bogus":1}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown field: %d", rec.Code)
	}
	if rec := hs.do("participant", http.MethodPost, path, `{}`); rec.Code != http.StatusForbidden {
		t.Fatalf("participant: %d", rec.Code)
	}
	if rec := hs.do("", http.MethodPost, path, `{}`); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous: %d", rec.Code)
	}
	for _, err := range []error{
		invalid("invalid_model", "m"), invalid("invalid_combination", "c"),
		conflict("no_source", "n"), conflict("job_active", "a"),
	} {
		hs.api.err = err
		rec := hs.do("editor", http.MethodPost, path, `{}`)
		want := http.StatusUnprocessableEntity
		if err.(*Error).Kind == KindConflict {
			want = http.StatusConflict
		}
		if rec.Code != want || errCode(t, rec) != err.(*Error).Code {
			t.Errorf("%v: %d %s", err, rec.Code, rec.Body)
		}
	}
}
