package contracts

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	schemas "karaoke/contracts"
)

func validator(t *testing.T) *Validator {
	t.Helper()
	v, err := New()
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestEmbeddedSchemasExistAndCompile(t *testing.T) {
	for _, name := range Names {
		if _, err := fs.Stat(schemas.FS, name+".schema.json"); err != nil {
			t.Fatalf("embedded schema %s: %v", name, err)
		}
	}
	if len(Names) != 3 {
		t.Fatalf("names %v", Names)
	}
	validator(t)
}

func TestUnknownContractIsRejected(t *testing.T) {
	if _, err := validator(t).Validate("../score", []byte(`{}`)); err == nil || IsValidation(err) {
		t.Fatalf("unknown contract: %v", err)
	}
}

func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "worker", "tests", "fixtures", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

const visualizerOK = `{"schema_version":1,"theme":"dark","background":"#000000","foreground":"#FFFFFF","show_wave":true}`

func TestValidWorkerFixturesPass(t *testing.T) {
	v := validator(t)
	if err := v.ValidateDraft(readFixture(t, "score_valid.json"), readFixture(t, "lyrics_valid.json")); err != nil {
		t.Fatal(err)
	}
	docs, err := v.ValidateRevision(readFixture(t, "score_valid.json"), readFixture(t, "lyrics_valid.json"), []byte(visualizerOK))
	if err != nil {
		t.Fatal(err)
	}
	if !json.Valid(docs.Score) || !json.Valid(docs.Lyrics) || !json.Valid(docs.Visualizer) {
		t.Fatal("canonical documents are not JSON")
	}
	// Numbers are preserved exactly (no float64 round trip).
	if !bytes.Contains(docs.Score, []byte(`"bpm":120.0`)) {
		t.Fatalf("canonical score %s", docs.Score)
	}
}

func firstField(t *testing.T, err error) FieldError {
	t.Helper()
	var ve *ValidationError
	if !errors.As(err, &ve) || len(ve.Fields) == 0 {
		t.Fatalf("want a validation error with fields, got %v", err)
	}
	return ve.Fields[0]
}

func TestDecodeRequiresExactlyOneJSONObject(t *testing.T) {
	v := validator(t)
	for name, raw := range map[string]string{
		"two values":   visualizerOK + ` {}`,
		"array":        `[1]`,
		"string":       `"x"`,
		"empty":        ``,
		"truncated":    `{"schema_version":1`,
		"invalid utf8": "{\"theme\":\"\xff\"}",
		"lone surrogate": `{"schema_version":1,"theme":"dark","background":"#000000","foreground":"#FFFFFF","show_wave":true,` +
			`"x":"\ud800"}`,
	} {
		_, err := v.Validate("visualizer", []byte(raw))
		if f := firstField(t, err); f.Path != "$" || f.Document != "visualizer" {
			t.Errorf("%s: field %+v", name, f)
		}
	}
}

func TestNulTextIsAValidationErrorNotAStorageError(t *testing.T) {
	v := validator(t)
	lyrics := strings.Replace(string(readFixture(t, "lyrics_valid.json")), `"text": "Привет", "start_ms": 0, "end_ms": 500, "confidence": 0.9,`,
		`"text": "При\u0000вет", "start_ms": 0, "end_ms": 500, "confidence": 0.9,`, 1)
	f := firstField(t, v.ValidateDraft(readFixture(t, "score_valid.json"), []byte(lyrics)))
	if f.Document != "lyrics" || f.Path != "$.lines[0].text" || f.Message != "text must not contain NUL characters" {
		t.Fatalf("field %+v", f)
	}
}

type crossCase struct {
	Name     string   `json:"name"`
	Contract string   `json:"contract"`
	Set      [][2]any `json:"set"`
	Delete   []string `json:"delete"`
	Path     string   `json:"path"`
	Message  string   `json:"message"`
}

type crossFile struct {
	Bases map[string]any `json:"bases"`
	Cases []crossCase    `json:"cases"`
}

func loadCross(t *testing.T) crossFile {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "contracts", "testdata", "validation_errors.json"))
	if err != nil {
		t.Fatal(err)
	}
	var f crossFile
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	if err := dec.Decode(&f); err != nil {
		t.Fatal(err)
	}
	return f
}

// deepCopy round-trips v through JSON, keeping json.Number values.
func deepCopy(t *testing.T, v any) any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var out any
	if err := dec.Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

// applyPointer sets (or deletes) the JSON Pointer target of doc and returns
// the updated document. An array index equal to the length appends.
func applyPointer(t *testing.T, doc any, pointer string, value any, del bool) any {
	t.Helper()
	var apply func(node any, parts []string) any
	apply = func(node any, parts []string) any {
		if len(parts) == 0 {
			return value
		}
		switch c := node.(type) {
		case map[string]any:
			if len(parts) == 1 && del {
				delete(c, parts[0])
				return c
			}
			c[parts[0]] = apply(c[parts[0]], parts[1:])
			return c
		case []any:
			i, err := strconv.Atoi(parts[0])
			if err != nil || i > len(c) {
				t.Fatalf("pointer %s", pointer)
			}
			if i == len(c) {
				c = append(c, nil)
			}
			c[i] = apply(c[i], parts[1:])
			return c
		}
		t.Fatalf("pointer %s", pointer)
		return nil
	}
	return apply(doc, strings.Split(strings.TrimPrefix(pointer, "/"), "/"))
}

// TestCrossLanguageFieldPaths runs the shared fixture also used by
// worker/tests/test_domain.py: both languages report the same first path.
func TestCrossLanguageFieldPaths(t *testing.T) {
	v := validator(t)
	f := loadCross(t)
	if len(f.Cases) < 20 {
		t.Fatalf("only %d cases", len(f.Cases))
	}
	for _, c := range f.Cases {
		t.Run(c.Name, func(t *testing.T) {
			doc := deepCopy(t, f.Bases[c.Contract])
			for _, s := range c.Set {
				doc = applyPointer(t, doc, s[0].(string), s[1], false)
			}
			for _, d := range c.Delete {
				doc = applyPointer(t, doc, d, nil, true)
			}
			raw, err := json.Marshal(doc)
			if err != nil {
				t.Fatal(err)
			}
			got := firstField(t, func() error { _, err := v.Validate(c.Contract, raw); return err }())
			if got.Path != c.Path || got.Document != c.Contract {
				t.Fatalf("field %+v, want path %s", got, c.Path)
			}
			if c.Message != "" && got.Message != c.Message {
				t.Fatalf("message %q, want %q", got.Message, c.Message)
			}
			if got.Message == "" {
				t.Fatal("empty message")
			}
		})
	}
}

func TestBasesOfCrossFixtureAreValid(t *testing.T) {
	v := validator(t)
	f := loadCross(t)
	for name, doc := range f.Bases {
		raw, _ := json.Marshal(doc)
		if _, err := v.Validate(name, raw); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
}

func TestSchemaErrorsAreAllReportedSortedByPath(t *testing.T) {
	v := validator(t)
	raw := []byte(`{"schema_version":1,"duration_ms":4000,"ppq":480,"tempos":[{"time_ms":0,"bpm":120}],"tracks":[
{"id":"d0f43cf6-fb6c-4f17-b5fd-366084c2a502","name":"","kind":"pitched","channel":1,"program":33,"volume":100,"pan":64,"muted":false,"notes":[]},
{"id":"x","name":"B","kind":"pitched","channel":2,"program":33,"volume":100,"pan":64,"muted":false,"notes":[],"extra":1}]}`)
	_, err := v.Validate("score", raw)
	var ve *ValidationError
	if !errors.As(err, &ve) {
		t.Fatal(err)
	}
	var paths []string
	for _, f := range ve.Fields {
		paths = append(paths, f.Path)
	}
	joined := strings.Join(paths, " ")
	if paths[0] != "$.tracks[0].name" || !strings.Contains(joined, "$.tracks[1].id") || !strings.Contains(joined, "$.tracks[1]") {
		t.Fatalf("paths %v", paths)
	}
	if !strings.HasPrefix(err.Error(), "score contract at $.tracks[0].name: ") {
		t.Fatalf("error %q", err)
	}
}

func TestArrayIndexesSortNumerically(t *testing.T) {
	v := validator(t)
	var notes []string
	for i := 0; i < 11; i++ {
		id := "00000000-0000-4000-8000-0000000000" + strconv.Itoa(10+i)
		pitch := "48"
		if i == 10 || i == 2 {
			pitch = "200"
		}
		notes = append(notes, `{"id":"`+id+`","pitch":`+pitch+`,"start_ms":0,"duration_ms":1,"velocity":1}`)
	}
	raw := `{"schema_version":1,"duration_ms":4000,"ppq":480,"tempos":[{"time_ms":0,"bpm":120}],"tracks":[{"id":"d0f43cf6-fb6c-4f17-b5fd-366084c2a502","name":"B","kind":"pitched","channel":1,"program":33,"volume":100,"pan":64,"muted":false,"notes":[` +
		strings.Join(notes, ",") + `]}]}`
	_, err := v.Validate("score", []byte(raw))
	if f := firstField(t, err); f.Path != "$.tracks[0].notes[2].pitch" {
		t.Fatalf("first %+v", f)
	}
}

func TestValidateRevisionReportsEachDocument(t *testing.T) {
	v := validator(t)
	_, err := v.ValidateRevision(readFixture(t, "score_valid.json"), readFixture(t, "lyrics_valid.json"), []byte(`{"schema_version":1}`))
	if f := firstField(t, err); f.Document != "visualizer" || f.Path != "$" {
		t.Fatalf("field %+v", f)
	}
}
