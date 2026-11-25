package contracts

import (
	"encoding/json"
	"strings"
	"testing"
)

func validManifest() map[string]any {
	sha := strings.Repeat("ab", 32)
	files := []any{}
	for _, f := range [][2]string{{"cover.jpg", "image/jpeg"}, {"audio/accompaniment.flac", "audio/flac"},
		{"audio/accompaniment.m4a", "audio/mp4"}, {"video/final.mp4", "video/mp4"}, {"score/score.mid", "audio/midi"},
		{"score/score.musicxml", "application/vnd.recordare.musicxml+xml"}, {"lyrics/cues.vtt", "text/vtt"},
		{"lyrics/words.json", "application/json"}, {"visualizer.json", "application/json"}} {
		files = append(files, map[string]any{"path": f[0], "mime": f[1], "size_bytes": 0, "sha256": sha})
	}
	return map[string]any{"format_version": 1, "package_id": "7d8fd0e4-86ca-46c2-92db-1a3708b1e99d",
		"revision_id": "8b2c7048-23ef-45aa-9767-efabf17fbf55", "title": "T", "artist": "", "language": "ru", "duration_ms": 5000,
		"soundfont":         map[string]any{"id": "e0af75c1-b57f-4a24-b2ff-a0f775aaf37f", "version": "1", "sha256": sha},
		"renderer_versions": map[string]any{"fluidsynth": "2.3", "ffmpeg": "6", "worker_format": "1"}, "files": files}
}

func TestManifestContractNamed(t *testing.T) {
	found := false
	for _, n := range Names {
		found = found || n == "manifest"
	}
	if !found {
		t.Fatalf("manifest is not a contract: %v", Names)
	}
}

func TestManifestContract(t *testing.T) {
	v := validator(t)
	ok, _ := json.Marshal(validManifest())
	if _, err := v.Validate("manifest", ok); err != nil {
		t.Fatalf("valid manifest: %v", err)
	}
	for _, path := range []string{"../cover.jpg", "audio/../x", "/abs", `audio\x`, "audio//x", "", "./c", "a/./b", "audio/", "a/\x01"} {
		m := validManifest()
		m["files"].([]any)[0].(map[string]any)["path"] = path
		b, _ := json.Marshal(m)
		if _, err := v.Validate("manifest", b); !IsValidation(err) {
			t.Errorf("path %q accepted: %v", path, err)
		}
	}
	for _, path := range []string{"a/.hidden", "a/..b", "cover.jpg", "лирика/слова.json"} {
		m := validManifest()
		m["files"].([]any)[0].(map[string]any)["path"] = path
		b, _ := json.Marshal(m)
		if _, err := v.Validate("manifest", b); err != nil {
			t.Errorf("path %q rejected: %v", path, err)
		}
	}
	for name, mutate := range map[string]func(m map[string]any){
		"extra":         func(m map[string]any) { m["x"] = 1 },
		"upper uuid":    func(m map[string]any) { m["package_id"] = "7D8FD0E4-86CA-46C2-92DB-1A3708B1E99D" },
		"upper sha":     func(m map[string]any) { m["soundfont"].(map[string]any)["sha256"] = strings.Repeat("AB", 32) },
		"no ffmpeg":     func(m map[string]any) { delete(m["renderer_versions"].(map[string]any), "ffmpeg") },
		"number value":  func(m map[string]any) { m["renderer_versions"].(map[string]any)["ffmpeg"] = 6 },
		"eight files":   func(m map[string]any) { m["files"] = m["files"].([]any)[:8] },
		"negative":      func(m map[string]any) { m["files"].([]any)[0].(map[string]any)["size_bytes"] = -1 },
		"file extra":    func(m map[string]any) { m["files"].([]any)[0].(map[string]any)["x"] = 1 },
		"version 2":     func(m map[string]any) { m["format_version"] = 2 },
		"language":      func(m map[string]any) { m["language"] = "de" },
		"zero duration": func(m map[string]any) { m["duration_ms"] = 0 },
		"empty title":   func(m map[string]any) { m["title"] = "" },
	} {
		m := validManifest()
		mutate(m)
		b, _ := json.Marshal(m)
		if _, err := v.Validate("manifest", b); !IsValidation(err) {
			t.Errorf("%s accepted: %v", name, err)
		}
	}
}
