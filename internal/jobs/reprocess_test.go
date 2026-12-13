package jobs

import (
	"context"

	"karaoke/internal/auth"
	"strings"
	"testing"
)

// enqueueScoreWith is enqueueScore with explicit job parameters.
func (e *env) enqueueScoreWith(t *testing.T, p prod, lyrics []byte, params string) string {
	t.Helper()
	id := e.enqueueScore(t, p, lyrics)
	if _, err := e.pool.Exec(context.Background(), `UPDATE jobs SET parameters = $2::jsonb WHERE id = $1::uuid`, id, params); err != nil {
		t.Fatal(err)
	}
	return id
}

const reprocessJobParams = `{"demucs_model":"htdemucs_6s","score_transcriber":"stem_ensemble","whisper_model":"medium","reprocess":"true","keep_lyrics":"%s"}`

func reprocessWith(keep string) string { return strings.Replace(reprocessJobParams, "%s", keep, 1) }

// editedProduction is a production in needs_editing holding one edited revision.
func (e *env) editedProduction(t *testing.T) (prod, string) {
	t.Helper()
	owner := e.user(t, "editor")
	p := e.production(t, owner)
	if err := e.completeScore(t, p, e.enqueueScore(t, p, testLyrics("Edited")), testScore(60)); err != nil {
		t.Fatal(err)
	}
	return p, owner.ID
}

func TestReprocessKeepsCurrentLyrics(t *testing.T) {
	e := newEnv(t)
	p, _ := e.editedProduction(t)
	id := e.enqueueScoreWith(t, p, testLyrics("Recognized"), reprocessWith("true"))
	if err := e.completeScore(t, p, id, testScore(62)); err != nil {
		t.Fatal(err)
	}
	revs := e.revisions(t, p.ID)
	last := revs[len(revs)-1]
	if len(revs) != 2 || !jsonEqual(t, last.Lyrics, testLyrics("Edited")) || !jsonEqual(t, last.Score, testScore(62)) {
		t.Fatalf("lyrics %v score %v", last.Lyrics, last.Score)
	}
	if last.Summary != "Повторная обработка: demucs=htdemucs_6s, score=stem_ensemble, whisper=medium, текст сохранён" {
		t.Fatalf("summary %q", last.Summary)
	}
}

func TestReprocessWithoutKeepUsesRecognizedLyrics(t *testing.T) {
	e := newEnv(t)
	p, _ := e.editedProduction(t)
	id := e.enqueueScoreWith(t, p, testLyrics("Recognized"), reprocessWith("false"))
	if err := e.completeScore(t, p, id, testScore(60)); err != nil {
		t.Fatal(err)
	}
	revs := e.revisions(t, p.ID)
	last := revs[len(revs)-1]
	if !jsonEqual(t, last.Lyrics, testLyrics("Recognized")) || !strings.HasSuffix(last.Summary, "текст новый") {
		t.Fatalf("lyrics %v summary %q", last.Lyrics, last.Summary)
	}
}

func TestReprocessKeepWithoutRevisionUsesRecognizedLyrics(t *testing.T) {
	e := newEnv(t)
	p := e.production(t, e.user(t, "editor"))
	id := e.enqueueScoreWith(t, p, testLyrics("Recognized"), reprocessWith("true"))
	if err := e.completeScore(t, p, id, testScore(60)); err != nil {
		t.Fatal(err)
	}
	revs := e.revisions(t, p.ID)
	if len(revs) != 1 || !jsonEqual(t, revs[0].Lyrics, testLyrics("Recognized")) || revs[0].Summary != initialDraftSummary {
		t.Fatalf("revisions %+v", revs)
	}
}

func TestReprocessOfPublishedProductionStaysPublished(t *testing.T) {
	e := newEnv(t)
	p, _ := e.editedProduction(t)
	e.exec(t, `UPDATE productions SET status = 'published' WHERE id = $1::uuid`, p.ID)
	id := e.enqueueScoreWith(t, p, testLyrics("Recognized"), reprocessWith("true"))
	if err := e.completeScore(t, p, id, testScore(62)); err != nil {
		t.Fatal(err)
	}
	if status, _ := e.productionStatus(t, p.ID); status != "published" {
		t.Fatalf("after completion %s", status)
	}
	id2 := e.enqueueScoreWith(t, p, testLyrics("x"), reprocessWith("true"))
	if _, err := e.svc.Cancel(context.Background(), e.owner(t, p), id2); err != nil {
		t.Fatal(err)
	}
	if status, _ := e.productionStatus(t, p.ID); status != "published" {
		t.Fatalf("after cancel %s", status)
	}
}

func (e *env) owner(t *testing.T, p prod) auth.User {
	t.Helper()
	var u auth.User
	if err := e.pool.QueryRow(context.Background(), `SELECT id::text, email, role::text FROM users WHERE id = (SELECT created_by FROM productions WHERE id = $1::uuid)`, p.ID).
		Scan(&u.ID, &u.Email, &u.Role); err != nil {
		t.Fatal(err)
	}
	return u
}

func TestCancellingReprocessKeepsAnEditableProduction(t *testing.T) {
	e := newEnv(t)
	p, _ := e.editedProduction(t)
	owner := e.owner(t, p)
	id := e.enqueueScoreWith(t, p, testLyrics("x"), reprocessWith("true"))
	if _, err := e.svc.Cancel(context.Background(), owner, id); err != nil {
		t.Fatal(err)
	}
	if status, _ := e.productionStatus(t, p.ID); status != "needs_editing" {
		t.Fatalf("status %s", status)
	}
	// A reprocess that revived a failed production returns it to needs_editing on cancel.
	e.exec(t, `UPDATE productions SET status='processing' WHERE id=$1::uuid`, p.ID)
	id2 := e.enqueueScoreWith(t, p, testLyrics("y"), reprocessWith("true"))
	if _, err := e.svc.Cancel(context.Background(), owner, id2); err != nil {
		t.Fatal(err)
	}
	if status, _ := e.productionStatus(t, p.ID); status != "needs_editing" {
		t.Fatalf("revived status %s", status)
	}
}

func TestCancellingLeasedReprocessKeepsAnEditableProduction(t *testing.T) {
	e := newEnv(t)
	p, _ := e.editedProduction(t)
	e.exec(t, `UPDATE productions SET status='processing' WHERE id=$1::uuid`, p.ID)
	id := e.enqueueScoreWith(t, p, testLyrics("y"), reprocessWith("true"))
	if c := e.claim(t); c.ID != id {
		t.Fatalf("claimed %s", c.ID)
	}
	if _, err := e.svc.Cancel(context.Background(), e.owner(t, p), id); err != nil {
		t.Fatal(err)
	}
	if status, _ := e.productionStatus(t, p.ID); status != "needs_editing" {
		t.Fatalf("status %s", status)
	}
}

func TestCancellingReprocessWithoutRevisionCancels(t *testing.T) {
	e := newEnv(t)
	p := e.production(t, e.user(t, "editor"))
	id := e.enqueueScoreWith(t, p, testLyrics("x"), reprocessWith("true"))
	if _, err := e.svc.Cancel(context.Background(), e.owner(t, p), id); err != nil {
		t.Fatal(err)
	}
	if status, _ := e.productionStatus(t, p.ID); status != "cancelled" {
		t.Fatalf("status %s", status)
	}
}

func TestCancellingPlainPipelineJobStillCancels(t *testing.T) {
	e := newEnv(t)
	p, _ := e.editedProduction(t)
	e.exec(t, `UPDATE productions SET status='processing' WHERE id=$1::uuid`, p.ID)
	id := e.enqueueScore(t, p, testLyrics("x"))
	if _, err := e.svc.Cancel(context.Background(), e.owner(t, p), id); err != nil {
		t.Fatal(err)
	}
	if status, _ := e.productionStatus(t, p.ID); status != "cancelled" {
		t.Fatalf("status %s", status)
	}
}

func TestFailedReprocessKeepsAnEditableProduction(t *testing.T) {
	e := newEnv(t)
	p, _ := e.editedProduction(t)
	e.exec(t, `UPDATE productions SET status='processing' WHERE id=$1::uuid`, p.ID)
	id := e.enqueueScoreWith(t, p, testLyrics("y"), reprocessWith("true"))
	c := e.claim(t)
	if c.ID != id {
		t.Fatalf("claimed %s", c.ID)
	}
	if _, err := e.svc.Fail(context.Background(), id, FailInput{LeaseToken: c.LeaseToken, Code: "boom", Message: "x"}); err != nil {
		t.Fatal(err)
	}
	if status, _ := e.productionStatus(t, p.ID); status != "needs_editing" {
		t.Fatalf("status %s", status)
	}
	if j := e.job(t, id); j.Status != "failed" {
		t.Fatalf("job %+v", j)
	}
}

func TestFailedReprocessWithoutRevisionFailsProduction(t *testing.T) {
	e := newEnv(t)
	p := e.production(t, e.user(t, "editor"))
	id := e.enqueueScoreWith(t, p, testLyrics("y"), reprocessWith("true"))
	c := e.claim(t)
	if _, err := e.svc.Fail(context.Background(), id, FailInput{LeaseToken: c.LeaseToken, Code: "boom", Message: "x"}); err != nil {
		t.Fatal(err)
	}
	if status, _ := e.productionStatus(t, p.ID); status != "failed" {
		t.Fatalf("status %s", status)
	}
}
