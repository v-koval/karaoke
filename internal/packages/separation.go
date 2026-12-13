package packages

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// stemDescriptor is the immutable identity of one separated WAV. Only these
// fields may cross from a persisted separation output into render input.
type stemDescriptor struct {
	Kind       string `json:"kind"`
	StorageKey string `json:"storage_key"`
	MIME       string `json:"mime"`
	SizeBytes  int64  `json:"size_bytes"`
	SHA256     string `json:"sha256"`
}

// separationSnapshot binds the accompaniment to the revision's current source
// and to exact objects produced by one succeeded separation job.
type separationSnapshot struct {
	SourceSHA256 string                    `json:"source_sha256"`
	DemucsModel  string                    `json:"demucs_model"`
	MixVersion   string                    `json:"mix_version"`
	Stems        map[string]stemDescriptor `json:"stems"`
}

func parseStemDescriptor(name, productionID, inputHash string, value any) (stemDescriptor, error) {
	var d stemDescriptor
	raw, err := json.Marshal(value)
	if err != nil {
		return d, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return d, fmt.Errorf("%s is not an object", name)
	}
	required := []string{"kind", "storage_key", "mime", "size_bytes", "sha256"}
	if len(fields) != len(required) {
		return d, fmt.Errorf("%s has unexpected or missing fields", name)
	}
	for _, field := range required {
		raw, ok := fields[field]
		if !ok {
			return d, fmt.Errorf("%s is missing %s", name, field)
		}
		var dst any
		switch field {
		case "kind":
			dst = &d.Kind
		case "storage_key":
			dst = &d.StorageKey
		case "mime":
			dst = &d.MIME
		case "size_bytes":
			dst = &d.SizeBytes
		case "sha256":
			dst = &d.SHA256
		}
		if err := json.Unmarshal(raw, dst); err != nil {
			return d, fmt.Errorf("%s %s is malformed: %w", name, field, err)
		}
	}
	wantKey := "productions/" + productionID + "/working/separate/" + inputHash + "/" + name + ".wav"
	if d.Kind != "stem_"+name || d.StorageKey != wantKey || d.MIME != "audio/wav" || d.SizeBytes <= 0 || !hex64.MatchString(d.SHA256) {
		return stemDescriptor{}, fmt.Errorf("%s descriptor does not match the separated source stem", name)
	}
	return d, nil
}

// parseSeparationSnapshot copies drums, bass and other, plus piano and guitar
// when the model produced both. Persisted vocals are deliberately ignored;
// every other unexpected output is rejected.
func parseSeparationSnapshot(productionID, inputHash, sourceSHA, expectedModel string, output map[string]any) (separationSnapshot, error) {
	snapshot := separationSnapshot{SourceSHA256: sourceSHA, DemucsModel: expectedModel, MixVersion: DemucsNoVocalsMixVersion,
		Stems: map[string]stemDescriptor{}}
	model, ok := output["model"].(string)
	if !ok || expectedModel == "" || model == "" || model != expectedModel {
		return separationSnapshot{}, fmt.Errorf("separation model does not match its persisted parameters")
	}
	for key := range output {
		switch key {
		case "model", "vocals", "drums", "bass", "other", "piano", "guitar":
		default:
			return separationSnapshot{}, fmt.Errorf("unexpected separation output %q", key)
		}
	}
	names, ok := separatedStemNames(func(name string) bool { _, ok := output[name]; return ok })
	if !ok {
		return separationSnapshot{}, fmt.Errorf("separation output has only one of piano and guitar")
	}
	// Only the six-stem model writes piano and guitar, and it always does.
	// Keep in step with _MODEL_STEMS in worker/karaoke_worker/adapters/demucs.py.
	if (expectedModel == "htdemucs_6s") != (len(names) == 5) {
		return separationSnapshot{}, fmt.Errorf("separation stems do not match model %q", expectedModel)
	}
	for _, name := range names {
		value, ok := output[name]
		if !ok {
			return separationSnapshot{}, fmt.Errorf("separation output is missing %s", name)
		}
		stem, err := parseStemDescriptor(name, productionID, inputHash, value)
		if err != nil {
			return separationSnapshot{}, err
		}
		snapshot.Stems[name] = stem
	}
	return snapshot, nil
}

const separationQuery = `
SELECT j.output, j.parameters, j.input_hash, r.source_sha256
FROM revisions r
JOIN productions p ON p.id=r.production_id
JOIN sources s ON s.id=p.source_id AND s.deleted_at IS NULL
JOIN jobs j ON j.production_id=p.id AND j.kind='separate' AND j.status='succeeded'
 AND j.input->>'source_key'=s.storage_key
WHERE r.id=$1::uuid AND r.source_sha256=s.sha256
ORDER BY j.completed_at DESC NULLS LAST, j.created_at DESC, j.id DESC
LIMIT 1`

type separationQueryer interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func decodeSeparationJSON(raw []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	return dec.Decode(dst)
}

func separationUnavailable() (separationSnapshot, error) {
	return separationSnapshot{}, conflict("separation_unavailable", "No valid separation is bound to this revision's current source")
}

// resolveSeparation runs on the caller's transaction. Both request paths call
// it only while holding the production lock, so source attachment cannot change
// between selection and job insertion.
func resolveSeparation(ctx context.Context, q separationQueryer, revisionID, productionID string) (separationSnapshot, error) {
	var outputRaw, parametersRaw []byte
	var inputHash, sourceSHA string
	err := q.QueryRow(ctx, separationQuery, revisionID).Scan(&outputRaw, &parametersRaw, &inputHash, &sourceSHA)
	if errors.Is(err, pgx.ErrNoRows) {
		return separationUnavailable()
	}
	if err != nil {
		return separationSnapshot{}, err
	}
	var parameters map[string]any
	var output map[string]any
	if err := decodeSeparationJSON(parametersRaw, &parameters); err != nil {
		return separationUnavailable()
	}
	if err := decodeSeparationJSON(outputRaw, &output); err != nil {
		return separationUnavailable()
	}
	model, ok := parameters["demucs_model"].(string)
	if !ok {
		return separationUnavailable()
	}
	snapshot, err := parseSeparationSnapshot(productionID, inputHash, sourceSHA, model, output)
	if err != nil {
		return separationUnavailable()
	}
	return snapshot, nil
}
