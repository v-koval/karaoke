package packages

import (
	"strings"
	"testing"
)

func separationOutput(productionID, inputHash, sha string) map[string]any {
	out := map[string]any{"model": "htdemucs"}
	for _, name := range []string{"vocals", "drums", "bass", "other"} {
		out[name] = map[string]any{
			"kind":        "stem_" + name,
			"mime":        "audio/wav",
			"size_bytes":  int64(1),
			"sha256":      sha,
			"storage_key": "productions/" + productionID + "/working/separate/" + inputHash + "/" + name + ".wav",
		}
	}
	return out
}

func TestParseSeparationSnapshotRequiresExactSourceStems(t *testing.T) {
	production, inputHash, sha := "85ed175b-2677-4093-8b61-700fd0c975eb", strings.Repeat("a", 64), strings.Repeat("b", 64)
	out := separationOutput(production, inputHash, sha)
	// Vocals belong to the separation output, but are deliberately opaque to
	// the accompaniment snapshot.
	out["vocals"] = "ignored"
	got, err := parseSeparationSnapshot(production, inputHash, sha, "htdemucs", out)
	if err != nil {
		t.Fatal(err)
	}
	if got.SourceSHA256 != sha || got.DemucsModel != "htdemucs" || got.MixVersion != DemucsNoVocalsMixVersion {
		t.Fatalf("snapshot %#v", got)
	}
	if len(got.Stems) != 3 {
		t.Fatalf("stems %#v", got.Stems)
	}
	for _, name := range []string{"drums", "bass", "other"} {
		stem, ok := got.Stems[name]
		if !ok || stem.Kind != "stem_"+name || stem.MIME != "audio/wav" || stem.SizeBytes != 1 || stem.SHA256 != sha ||
			stem.StorageKey != "productions/"+production+"/working/separate/"+inputHash+"/"+name+".wav" {
			t.Errorf("%s: %#v", name, stem)
		}
	}
	if _, ok := got.Stems["vocals"]; ok {
		t.Fatal("persisted vocals leaked into immutable accompaniment input")
	}
}

func TestParseSeparationSnapshotRejectsForeignOrIncompleteOutput(t *testing.T) {
	production, inputHash, sha := "85ed175b-2677-4093-8b61-700fd0c975eb", strings.Repeat("a", 64), strings.Repeat("b", 64)
	tests := map[string]struct {
		expectedModel string
		mutate        func(map[string]any)
	}{
		"missing bass":         {"htdemucs", func(v map[string]any) { delete(v, "bass") }},
		"unexpected output":    {"htdemucs", func(v map[string]any) { v["unexpected"] = v["other"] }},
		"wrong model":          {"htdemucs", func(v map[string]any) { v["model"] = "other-model" }},
		"empty output model":   {"htdemucs", func(v map[string]any) { v["model"] = "" }},
		"empty expected model": {"", func(v map[string]any) {}},
		"foreign key": {"htdemucs", func(v map[string]any) {
			v["drums"].(map[string]any)["storage_key"] = "productions/other/key.wav"
		}},
		"extra descriptor field": {"htdemucs", func(v map[string]any) {
			v["drums"].(map[string]any)["etag"] = "not immutable identity"
		}},
		"missing descriptor field": {"htdemucs", func(v map[string]any) {
			delete(v["drums"].(map[string]any), "sha256")
		}},
		"wrong kind":      {"htdemucs", func(v map[string]any) { v["drums"].(map[string]any)["kind"] = "stem" }},
		"wrong mime":      {"htdemucs", func(v map[string]any) { v["drums"].(map[string]any)["mime"] = "audio/flac" }},
		"zero size":       {"htdemucs", func(v map[string]any) { v["drums"].(map[string]any)["size_bytes"] = 0 }},
		"boolean size":    {"htdemucs", func(v map[string]any) { v["drums"].(map[string]any)["size_bytes"] = true }},
		"fractional size": {"htdemucs", func(v map[string]any) { v["drums"].(map[string]any)["size_bytes"] = 1.5 }},
		"uppercase sha": {"htdemucs", func(v map[string]any) {
			v["drums"].(map[string]any)["sha256"] = strings.Repeat("B", 64)
		}},
		"short sha":            {"htdemucs", func(v map[string]any) { v["drums"].(map[string]any)["sha256"] = "abc" }},
		"descriptor is scalar": {"htdemucs", func(v map[string]any) { v["drums"] = "drums.wav" }},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			in := separationOutput(production, inputHash, sha)
			tc.mutate(in)
			if _, err := parseSeparationSnapshot(production, inputHash, sha, tc.expectedModel, in); err == nil {
				t.Fatal("expected rejection")
			}
		})
	}
}

func sixStemOutput(productionID, inputHash, sha string) map[string]any {
	out := separationOutput(productionID, inputHash, sha)
	out["model"] = "htdemucs_6s"
	for _, name := range []string{"piano", "guitar"} {
		out[name] = map[string]any{
			"kind": "stem_" + name, "mime": "audio/wav", "size_bytes": int64(1), "sha256": sha,
			"storage_key": "productions/" + productionID + "/working/separate/" + inputHash + "/" + name + ".wav",
		}
	}
	return out
}

func TestParseSeparationSnapshotAcceptsSixStemModel(t *testing.T) {
	production, inputHash, sha := "85ed175b-2677-4093-8b61-700fd0c975eb", strings.Repeat("a", 64), strings.Repeat("b", 64)
	got, err := parseSeparationSnapshot(production, inputHash, sha, "htdemucs_6s", sixStemOutput(production, inputHash, sha))
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Stems) != 5 {
		t.Fatalf("stems %#v", got.Stems)
	}
	for _, name := range []string{"drums", "bass", "other", "piano", "guitar"} {
		if got.Stems[name].Kind != "stem_"+name {
			t.Errorf("%s missing: %#v", name, got.Stems[name])
		}
	}
}

func TestParseSeparationSnapshotRejectsHalfOfTheExtraStems(t *testing.T) {
	production, inputHash, sha := "85ed175b-2677-4093-8b61-700fd0c975eb", strings.Repeat("a", 64), strings.Repeat("b", 64)
	for _, drop := range []string{"piano", "guitar"} {
		out := sixStemOutput(production, inputHash, sha)
		delete(out, drop)
		if _, err := parseSeparationSnapshot(production, inputHash, sha, "htdemucs_6s", out); err == nil {
			t.Fatalf("snapshot without %s accepted", drop)
		}
	}
}

func TestParseSeparationSnapshotBindsExtraStemsToTheSixStemModel(t *testing.T) {
	production, inputHash, sha := "85ed175b-2677-4093-8b61-700fd0c975eb", strings.Repeat("a", 64), strings.Repeat("b", 64)
	// A legacy four-stem output recorded under htdemucs_6s must not become a
	// silent three-stem accompaniment.
	legacy := separationOutput(production, inputHash, sha)
	legacy["model"] = "htdemucs_6s"
	if _, err := parseSeparationSnapshot(production, inputHash, sha, "htdemucs_6s", legacy); err == nil {
		t.Fatal("htdemucs_6s output without piano and guitar accepted")
	}
	// Four-stem models never produce piano or guitar.
	foreign := sixStemOutput(production, inputHash, sha)
	foreign["model"] = "htdemucs"
	if _, err := parseSeparationSnapshot(production, inputHash, sha, "htdemucs", foreign); err == nil {
		t.Fatal("htdemucs output with piano and guitar accepted")
	}
}
