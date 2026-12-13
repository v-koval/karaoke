package jobs

import (
	"encoding/json"
	"strings"
	"testing"
)

func mustNext(t *testing.T, l leased, out json.RawMessage) *next {
	t.Helper()
	n, err := nextJob(l, out)
	if err != nil {
		t.Fatal(err)
	}
	if n == nil {
		t.Fatalf("no next stage after %s", l.Kind)
	}
	return n
}

func TestNextJobHashIncludesModelParameters(t *testing.T) {
	out := json.RawMessage(`{"duration_ms":1000}`)
	mk := func(params string) leased {
		return leased{Kind: "ingest", Input: json.RawMessage(`{"source_key":"sources/p/abc"}`), Parameters: json.RawMessage(params)}
	}
	a := mustNext(t, mk(`{"demucs_model":"htdemucs","whisper_model":"medium","score_transcriber":"basic_pitch","language":"ru"}`), out)
	b := mustNext(t, mk(`{"demucs_model":"htdemucs_6s","whisper_model":"medium","score_transcriber":"stem_ensemble","language":"ru"}`), out)
	// keep_lyrics and reprocess only steer revision attachment, never artifacts.
	c := mustNext(t, mk(`{"language":"ru","score_transcriber":"basic_pitch","whisper_model":"medium","demucs_model":"htdemucs","keep_lyrics":"true","reprocess":"true"}`), out)
	if a.InputHash == b.InputHash {
		t.Fatal("different model parameters must give different stage hashes")
	}
	if a.InputHash != c.InputHash {
		t.Fatal("keep_lyrics/reprocess and key order must not change the stage hash")
	}
	if string(a.Input) != string(b.Input) {
		t.Fatalf("the stage input itself must not change: %s vs %s", a.Input, b.Input)
	}
	legacy := mustNext(t, mk(`{}`), out)
	empty := mustNext(t, leased{Kind: "ingest", Input: json.RawMessage(`{"source_key":"sources/p/abc"}`)}, out)
	blank := mustNext(t, mk(`{"language":""}`), out)
	if legacy.InputHash != empty.InputHash || legacy.InputHash != blank.InputHash {
		t.Fatal("empty, blank and absent parameters must hash alike")
	}
	// Numbers keep their exact value, as in the stage input itself.
	n1 := mustNext(t, mk(`{"language":12345678901234567891}`), out)
	n2 := mustNext(t, mk(`{"language":12345678901234567892}`), out)
	if n1.InputHash == n2.InputHash {
		t.Fatal("large numeric parameters must not round together")
	}
}

func TestNextJobLaterStagesCarryTheFingerprint(t *testing.T) {
	out := json.RawMessage(`{"model":"x"}`)
	mk := func(params string) leased {
		return leased{Kind: "separate", Input: json.RawMessage(`{"source_key":"sources/p/abc"}`), Parameters: json.RawMessage(params)}
	}
	a := mustNext(t, mk(`{"whisper_model":"medium"}`), out)
	b := mustNext(t, mk(`{"whisper_model":"large-v3"}`), out)
	if a.InputHash == b.InputHash {
		t.Fatal("later stages must carry the model fingerprint too")
	}
}

func TestNextJobRejectsNonObjectParameters(t *testing.T) {
	l := leased{Kind: "ingest", Input: json.RawMessage(`{"source_key":"sources/p/abc"}`), Parameters: json.RawMessage(`["x"]`)}
	_, err := nextJob(l, json.RawMessage(`{}`))
	if err == nil || !strings.Contains(err.Error(), "job parameters") {
		t.Fatalf("want a job parameters error, got %v", err)
	}
}
