package jobs

import (
	"encoding/json"
	"testing"
)

func TestNextJobHashIncludesModelParameters(t *testing.T) {
	out := json.RawMessage(`{"duration_ms":1000}`)
	mk := func(params string) leased {
		return leased{Kind: "ingest", Input: json.RawMessage(`{"source_key":"sources/p/abc"}`), Parameters: json.RawMessage(params)}
	}
	a, err := nextJob(mk(`{"demucs_model":"htdemucs","whisper_model":"medium","score_transcriber":"basic_pitch","language":"ru"}`), out)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := nextJob(mk(`{"demucs_model":"htdemucs_6s","whisper_model":"medium","score_transcriber":"stem_ensemble","language":"ru"}`), out)
	// keep_lyrics and reprocess only steer revision attachment, never artifacts.
	c, _ := nextJob(mk(`{"language":"ru","score_transcriber":"basic_pitch","whisper_model":"medium","demucs_model":"htdemucs","keep_lyrics":"true","reprocess":"true"}`), out)
	if a.InputHash == b.InputHash {
		t.Fatal("different model parameters must give different stage hashes")
	}
	if a.InputHash != c.InputHash {
		t.Fatal("keep_lyrics/reprocess and key order must not change the stage hash")
	}
	if string(a.Input) != string(b.Input) {
		t.Fatalf("the stage input itself must not change: %s vs %s", a.Input, b.Input)
	}
	legacy, _ := nextJob(mk(`{}`), out)
	empty, _ := nextJob(leased{Kind: "ingest", Input: json.RawMessage(`{"source_key":"sources/p/abc"}`)}, out)
	if legacy.InputHash != empty.InputHash {
		t.Fatal("empty and absent parameters must hash alike")
	}
}
