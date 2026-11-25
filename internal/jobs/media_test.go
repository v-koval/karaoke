package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

var mediaKinds = []string{"ingest", "separate"}

func TestClaimFiltersBySupportedKinds(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	p := e.production(t, e.user(t, "editor"))
	lyrics := e.enqueue(t, p, "transcribe_lyrics")

	if c, ok, err := e.svc.Claim(ctx, "cpu-media", mediaKinds); ok || err != nil {
		t.Fatalf("media worker leased %+v ok=%v err=%v", c, ok, err)
	}
	if r := e.job(t, lyrics); r.Status != "queued" || r.Attempts != 0 || r.Error != nil {
		t.Fatalf("unsupported job was touched: %+v", r)
	}
	ingest := e.enqueue(t, p, "ingest")
	c, ok, err := e.svc.Claim(ctx, "cpu-media", mediaKinds)
	if err != nil || !ok || c.ID != ingest {
		t.Fatalf("media worker must skip the older lyrics job and lease ingest: %+v ok=%v err=%v", c, ok, err)
	}
	c, ok, err = e.svc.Claim(ctx, "cpu-lyrics", []string{"transcribe_lyrics"})
	if err != nil || !ok || c.ID != lyrics || c.Kind != "transcribe_lyrics" {
		t.Fatalf("lyrics worker claim %+v ok=%v err=%v", c, ok, err)
	}
}

func TestClaimValidatesKinds(t *testing.T) {
	e := newEnv(t)
	for _, kinds := range [][]string{nil, {}, {"bogus"}, {"ingest", "Ingest"}, {"ingest", ""}} {
		if _, _, err := e.svc.Claim(context.Background(), "w", kinds); !errors.Is(err, ErrInvalid) || codeOf(err) != "invalid_kinds" {
			t.Errorf("kinds %q: want invalid_kinds, got %v", kinds, err)
		}
	}
	if _, _, err := e.svc.Claim(context.Background(), "w", []string{"ingest", "ingest", "render_package"}); err != nil {
		t.Fatalf("duplicate known kinds: %v", err)
	}
}

func TestClaimReturnsInputHash(t *testing.T) {
	e := newEnv(t)
	p := e.production(t, e.user(t, "editor"))
	id := e.enqueue(t, p, "ingest")
	c := e.claim(t)
	var h string
	if err := e.pool.QueryRow(context.Background(), `SELECT input_hash FROM jobs WHERE id=$1::uuid`, id).Scan(&h); err != nil {
		t.Fatal(err)
	}
	if c.InputHash != h || len(h) != 64 {
		t.Fatalf("claim input_hash %q, row %q", c.InputHash, h)
	}
}

type sourceMeta struct {
	ProductionDuration *int64
	Duration           *int64
	MediaKind          *string
	Technical          map[string]any
}

func (e *env) sourceMeta(t *testing.T, productionID string) sourceMeta {
	t.Helper()
	var m sourceMeta
	var tech []byte
	if err := e.pool.QueryRow(context.Background(), `
SELECT p.duration_ms, s.duration_ms, s.media_kind, s.technical FROM productions p JOIN sources s ON s.id = p.source_id
WHERE p.id = $1::uuid`, productionID).Scan(&m.ProductionDuration, &m.Duration, &m.MediaKind, &tech); err != nil {
		t.Fatal(err)
	}
	_ = json.Unmarshal(tech, &m.Technical)
	return m
}

func TestIngestCompletionPersistsDurationAndTechnicalMetadata(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	p := e.production(t, e.user(t, "editor"))
	id := e.enqueue(t, p, "ingest")
	c := e.claim(t)
	if err := e.svc.Complete(ctx, id, CompleteInput{LeaseToken: c.LeaseToken, Output: ingestOutput(p.ID, p.SHA, 183456)}); err != nil {
		t.Fatal(err)
	}
	m := e.sourceMeta(t, p.ID)
	if m.ProductionDuration == nil || *m.ProductionDuration != 183456 || m.Duration == nil || *m.Duration != 183456 ||
		m.MediaKind == nil || *m.MediaKind != "audio" || m.Technical["format_name"] != "mp3" {
		t.Fatalf("source metadata %+v", m)
	}
	if n := e.count(t, `SELECT count(*) FROM jobs WHERE production_id=$1::uuid AND kind='separate' AND status='queued'`, p.ID); n != 1 {
		t.Fatalf("separate jobs %d", n)
	}
}

func TestIngestCompletionRejectsInvalidMetadataAtomically(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	p := e.production(t, e.user(t, "editor"))
	id := e.enqueue(t, p, "ingest")
	c := e.claim(t)
	var valid map[string]any
	_ = json.Unmarshal(ingestOutput(p.ID, p.SHA, 2000), &valid)
	with := func(k string, v any) json.RawMessage {
		m := map[string]any{}
		for kk, vv := range valid {
			m[kk] = vv
		}
		if v == nil {
			delete(m, k)
		} else {
			m[k] = v
		}
		b, _ := json.Marshal(m)
		return b
	}
	otherKey := map[string]any{"kind": "normalized_audio", "storage_key": "productions/" + strings.Repeat("0", 8) + "-0000-0000-0000-000000000000/working/ingest/x/working.wav",
		"mime": "audio/wav", "size_bytes": 1, "sha256": strings.Repeat("0f", 32)}
	for name, out := range map[string]json.RawMessage{
		"zero duration":     with("duration_ms", 0),
		"negative duration": with("duration_ms", -5),
		"fraction duration": with("duration_ms", 1.5),
		"string duration":   with("duration_ms", "2000"),
		"missing duration":  with("duration_ms", nil),
		"over limit":        with("duration_ms", 1_200_001),
		"bad media kind":    with("media_kind", "image"),
		"missing media":     with("media_kind", nil),
		"technical array":   with("technical", []int{1}),
		"missing technical": with("technical", nil),
		"missing wav":       with("working_wav", nil),
		"foreign wav":       with("working_wav", otherKey),
		"wav bad sha":       with("working_wav", map[string]any{"kind": "normalized_audio", "storage_key": WorkingPrefix(p.ID) + "ingest/x/working.wav", "mime": "audio/wav", "size_bytes": 1, "sha256": "x"}),
	} {
		err := e.svc.Complete(ctx, id, CompleteInput{LeaseToken: c.LeaseToken, Output: out})
		if !errors.Is(err, ErrInvalid) || codeOf(err) != "invalid_output" {
			t.Errorf("%s: want invalid_output, got %v", name, err)
		}
	}
	if r := e.job(t, id); r.Status != "leased" {
		t.Fatalf("rejected completion changed the job: %+v", r)
	}
	if m := e.sourceMeta(t, p.ID); m.ProductionDuration != nil || m.Duration != nil || m.MediaKind != nil {
		t.Fatalf("rejected completion persisted metadata %+v", m)
	}
	if n := e.count(t, `SELECT count(*) FROM jobs WHERE production_id=$1::uuid AND kind='separate'`, p.ID); n != 0 {
		t.Fatal("rejected completion enqueued separate")
	}
}

// The full CPU media chain as the Task 7 worker drives it: an ingest/separate
// worker runs ingest and separate, after which transcribe_lyrics waits for a
// worker that supports it instead of being leased (and failed) by this one.
func TestMediaWorkerChainLeavesLyricsQueued(t *testing.T) {
	f := newFlow(t)
	ctx := context.Background()
	ed := f.user(t, "editor")
	body := []byte("full media chain source")
	p, res := f.attach(t, ed, body)
	src := sha(string(body))

	c, ok, err := f.svc.Claim(ctx, "cpu-media", mediaKinds)
	if err != nil || !ok || c.ID != res.Job.ID || c.Kind != "ingest" || c.InputHash != src {
		t.Fatalf("ingest claim %+v ok=%v err=%v", c, ok, err)
	}
	if err := f.svc.Complete(ctx, c.ID, CompleteInput{LeaseToken: c.LeaseToken, Output: ingestOutput(p.ID, src, 2000)}); err != nil {
		t.Fatal(err)
	}
	if m := f.sourceMeta(t, p.ID); m.ProductionDuration == nil || *m.ProductionDuration != 2000 || *m.MediaKind != "audio" {
		t.Fatalf("metadata %+v", m)
	}
	sep, ok, err := f.svc.Claim(ctx, "cpu-media", mediaKinds)
	if err != nil || !ok || sep.Kind != "separate" || len(sep.InputHash) != 64 || sep.InputHash == src {
		t.Fatalf("separate claim %+v ok=%v err=%v", sep, ok, err)
	}
	var in struct {
		Ingest struct {
			WorkingWAV AssetInput `json:"working_wav"`
		} `json:"ingest"`
	}
	if err := json.Unmarshal(sep.Input, &in); err != nil || in.Ingest.WorkingWAV.StorageKey != WorkingPrefix(p.ID)+"ingest/"+src+"/working.wav" {
		t.Fatalf("separate input %s", sep.Input)
	}
	stems := map[string]any{"model": "htdemucs"}
	var assets []AssetInput
	for _, name := range []string{"vocals", "drums", "bass", "other"} {
		a := AssetInput{Kind: "stem_" + name, StorageKey: WorkingPrefix(p.ID) + "separate/" + sep.InputHash + "/" + name + ".wav", MIME: "audio/wav", SizeBytes: 10, SHA256: sha(name)}
		assets = append(assets, a)
		stems[name] = a
	}
	out, _ := json.Marshal(stems)
	if err := f.svc.Complete(ctx, sep.ID, CompleteInput{LeaseToken: sep.LeaseToken, Output: out, Assets: assets}); err != nil {
		t.Fatal(err)
	}
	if c, ok, err := f.svc.Claim(ctx, "cpu-media", mediaKinds); ok || err != nil {
		t.Fatalf("media worker leased %+v ok=%v err=%v", c, ok, err)
	}
	if n := f.count(t, `SELECT count(*) FROM jobs WHERE production_id=$1::uuid AND kind='transcribe_lyrics' AND status='queued' AND attempts=0
AND input->'separate'->'vocals'->>'storage_key' = $2`, p.ID, assets[0].StorageKey); n != 1 {
		t.Fatalf("transcribe_lyrics queued jobs %d", n)
	}
	if n := f.count(t, `SELECT count(*) FROM assets WHERE production_id=$1::uuid AND kind LIKE 'stem_%'`, p.ID); n != 4 {
		t.Fatalf("stem assets %d", n)
	}
	got, _ := f.prods.Get(ctx, ed, p.ID)
	if got.Status != "processing" {
		t.Fatalf("production %s", got.Status)
	}
	lyr, ok, err := f.svc.Claim(ctx, "cpu-lyrics", []string{"transcribe_lyrics"})
	if err != nil || !ok || lyr.Kind != "transcribe_lyrics" {
		t.Fatalf("lyrics claim %+v ok=%v err=%v", lyr, ok, err)
	}
}
