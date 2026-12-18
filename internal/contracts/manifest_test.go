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

func validManifestV2() map[string]any {
	m := validManifest()
	delete(m, "soundfont")
	m["format_version"] = 2
	sha := strings.Repeat("ab", 32)
	stems := map[string]any{}
	for _, name := range []string{"drums", "bass", "other"} {
		stems[name] = map[string]any{"sha256": sha, "size_bytes": 1}
	}
	m["accompaniment"] = map[string]any{"mode": "demucs_no_vocals", "demucs_model": "htdemucs",
		"mix_version": "demucs-no-vocals-f32sum-alimiter-1db-v1", "stems": stems}
	m["renderer_versions"] = map[string]any{"ffmpeg": "6", "worker": "1", "worker_format": "2",
		"mix": "demucs-no-vocals-f32sum-alimiter-1db-v1"}
	return m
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

func TestManifestV2ContractNamed(t *testing.T) {
	found := false
	for _, n := range Names {
		found = found || n == "manifest_v2"
	}
	if !found {
		t.Fatalf("manifest_v2 is not a contract: %v", Names)
	}
}

func TestManifestV2Contract(t *testing.T) {
	v := validator(t)
	valid, _ := json.Marshal(validManifestV2())
	if _, err := v.Validate("manifest_v2", valid); err != nil {
		t.Fatalf("valid v2 manifest: %v", err)
	}
	if _, err := v.Validate("manifest", valid); !IsValidation(err) {
		t.Fatalf("v1 accepted a v2 manifest: %v", err)
	}
	v1, _ := json.Marshal(validManifest())
	if _, err := v.Validate("manifest_v2", v1); !IsValidation(err) {
		t.Fatalf("v2 accepted a v1 manifest: %v", err)
	}

	for name, mutate := range map[string]func(m map[string]any){
		"missing accompaniment": func(m map[string]any) { delete(m, "accompaniment") },
		"soundfont": func(m map[string]any) {
			m["soundfont"] = validManifest()["soundfont"]
		},
		"extra top-level field": func(m map[string]any) { m["extra"] = true },
		"extra accompaniment field": func(m map[string]any) {
			m["accompaniment"].(map[string]any)["storage_key"] = "internal"
		},
		"wrong mode": func(m map[string]any) {
			m["accompaniment"].(map[string]any)["mode"] = "synth"
		},
		"empty model": func(m map[string]any) {
			m["accompaniment"].(map[string]any)["demucs_model"] = ""
		},
		"wrong mix": func(m map[string]any) {
			m["accompaniment"].(map[string]any)["mix_version"] = "other"
		},
		"vocals": func(m map[string]any) {
			stems := m["accompaniment"].(map[string]any)["stems"].(map[string]any)
			stems["vocals"] = map[string]any{"sha256": strings.Repeat("ab", 32), "size_bytes": 1}
		},
		"extra stem": func(m map[string]any) {
			stems := m["accompaniment"].(map[string]any)["stems"].(map[string]any)
			stems["guitar"] = map[string]any{"sha256": strings.Repeat("ab", 32), "size_bytes": 1}
		},
		"stem storage key": func(m map[string]any) {
			stem := m["accompaniment"].(map[string]any)["stems"].(map[string]any)["drums"].(map[string]any)
			stem["storage_key"] = "productions/internal/drums.wav"
		},
		"stem kind": func(m map[string]any) {
			stem := m["accompaniment"].(map[string]any)["stems"].(map[string]any)["drums"].(map[string]any)
			stem["kind"] = "stem_drums"
		},
		"stem mime": func(m map[string]any) {
			stem := m["accompaniment"].(map[string]any)["stems"].(map[string]any)["drums"].(map[string]any)
			stem["mime"] = "audio/wav"
		},
		"stem extra": func(m map[string]any) {
			stem := m["accompaniment"].(map[string]any)["stems"].(map[string]any)["drums"].(map[string]any)
			stem["extra"] = true
		},
		"stem uppercase hash": func(m map[string]any) {
			stem := m["accompaniment"].(map[string]any)["stems"].(map[string]any)["drums"].(map[string]any)
			stem["sha256"] = strings.Repeat("AB", 32)
		},
		"stem zero size": func(m map[string]any) {
			stem := m["accompaniment"].(map[string]any)["stems"].(map[string]any)["drums"].(map[string]any)
			stem["size_bytes"] = 0
		},
		"missing ffmpeg": func(m map[string]any) {
			delete(m["renderer_versions"].(map[string]any), "ffmpeg")
		},
		"missing worker format": func(m map[string]any) {
			delete(m["renderer_versions"].(map[string]any), "worker_format")
		},
		"missing mix": func(m map[string]any) {
			delete(m["renderer_versions"].(map[string]any), "mix")
		},
		"empty renderer version": func(m map[string]any) {
			m["renderer_versions"].(map[string]any)["worker"] = ""
		},
		"eight files": func(m map[string]any) { m["files"] = m["files"].([]any)[:8] },
		"twelve files": func(m map[string]any) {
			f := m["files"].([]any)
			m["files"] = append(f, f[0], f[0], f[0])
		},
		"file extra": func(m map[string]any) {
			m["files"].([]any)[0].(map[string]any)["storage_key"] = "internal"
		},
		"uppercase package uuid": func(m map[string]any) {
			m["package_id"] = "7D8FD0E4-86CA-46C2-92DB-1A3708B1E99D"
		},
	} {
		t.Run(name, func(t *testing.T) {
			m := validManifestV2()
			mutate(m)
			raw, _ := json.Marshal(m)
			if _, err := v.Validate("manifest_v2", raw); !IsValidation(err) {
				t.Fatalf("invalid v2 manifest accepted: %v", err)
			}
		})
	}
}

func TestManifestV2UsesV1SafePathPattern(t *testing.T) {
	v := validator(t)
	for _, path := range []string{"../cover.jpg", "audio/../x", "/abs", `audio\x`, "audio//x", "", "./c", "a/./b", "audio/", "a/\x01"} {
		m := validManifestV2()
		m["files"].([]any)[0].(map[string]any)["path"] = path
		raw, _ := json.Marshal(m)
		if _, err := v.Validate("manifest_v2", raw); !IsValidation(err) {
			t.Errorf("path %q accepted: %v", path, err)
		}
	}
}

func TestManifestV2AcceptsFiveStemsAndRejectsOneExtra(t *testing.T) {
	v := validator(t)
	stem := map[string]any{"sha256": strings.Repeat("c", 64), "size_bytes": 10}
	stemsOf := func(m map[string]any) map[string]any {
		return m["accompaniment"].(map[string]any)["stems"].(map[string]any)
	}
	five := validManifestV2()
	stemsOf(five)["piano"] = stem
	stemsOf(five)["guitar"] = stem
	raw, _ := json.Marshal(five)
	if _, err := v.Validate("manifest_v2", raw); err != nil {
		t.Fatalf("five stems rejected: %v", err)
	}
	for _, only := range []string{"piano", "guitar"} {
		one := validManifestV2()
		stemsOf(one)[only] = stem
		raw, _ := json.Marshal(one)
		if _, err := v.Validate("manifest_v2", raw); !IsValidation(err) {
			t.Fatalf("%s without its pair accepted: %v", only, err)
		}
	}
}
