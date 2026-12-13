package productions

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"testing"

	"karaoke/internal/auth"
)

func TestPipelineOptionsListsDefaultsAndAllowed(t *testing.T) {
	s := NewService(nil, nil, Options{WhisperModel: "medium", DemucsModel: "htdemucs", ScoreTranscriber: "basic_pitch",
		AllowedDemucsModels: []string{"htdemucs", "htdemucs_6s"}, AllowedScoreTranscribers: []string{"basic_pitch", "stem_ensemble"}})
	got, err := s.PipelineOptions(context.Background(), auth.User{ID: "u", Role: auth.RoleEditor})
	if err != nil {
		t.Fatal(err)
	}
	want := PipelineOptions{
		WhisperModel:     ModelChoice{Default: "medium", Allowed: []string{"medium"}},
		DemucsModel:      ModelChoice{Default: "htdemucs", Allowed: []string{"htdemucs", "htdemucs_6s"}},
		ScoreTranscriber: ModelChoice{Default: "basic_pitch", Allowed: []string{"basic_pitch", "stem_ensemble"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v", got)
	}
	if _, err := s.PipelineOptions(context.Background(), auth.User{ID: "p", Role: auth.RoleParticipant}); err != ErrForbidden {
		t.Fatalf("participant: %v", err)
	}
}

func TestPipelineOptionsRoute(t *testing.T) {
	hs := newHarness(t)
	rec := hs.do("editor", "GET", "/v1/pipeline/options", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("editor: %d %s", rec.Code, rec.Body)
	}
	var body map[string]map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"whisper_model", "demucs_model", "score_transcriber"} {
		if _, ok := body[k]["default"]; !ok {
			t.Fatalf("%s: %v", k, body)
		}
		if _, ok := body[k]["allowed"]; !ok {
			t.Fatalf("%s: %v", k, body)
		}
	}
	if rec := hs.do("participant", "GET", "/v1/pipeline/options", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("participant: %d", rec.Code)
	}
}
