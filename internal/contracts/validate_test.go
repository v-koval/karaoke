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
	"time"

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
	if len(Names) != 5 {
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

const integralScoreJSON = `{"schema_version":1.0,"duration_ms":4000.0,"ppq":480.0,"tempos":[{"time_ms":0.0,"bpm":120.0}],"tracks":[{"id":"d0f43cf6-fb6c-4f17-b5fd-366084c2a502","name":"Bass","kind":"pitched","channel":1.0,"program":33.0,"volume":100.0,"pan":64.0,"muted":false,"notes":[{"id":"8b2c7048-23ef-45aa-9767-efabf17fbf55","pitch":48.0,"start_ms":0.0,"duration_ms":1.0,"velocity":90.0},{"id":"1b8f7c3e-2f4a-4d61-9a7e-4c2d8b1f6e93","pitch":48.0,"start_ms":1.0,"duration_ms":1.0,"velocity":90.0}]}]}`

func TestIntegralValuedJSONNumbersValidateWithoutCanonicalizingLiterals(t *testing.T) {
	canonical, err := validator(t).Validate("score", []byte(integralScoreJSON))
	if err != nil {
		t.Fatal(err)
	}
	for _, literal := range []string{
		`"schema_version":1.0`, `"ppq":480.0`, `"duration_ms":4000.0`, `"time_ms":0.0`,
		`"channel":1.0`, `"program":33.0`, `"volume":100.0`, `"pan":64.0`,
		`"pitch":48.0`, `"start_ms":0.0`, `"start_ms":1.0`, `"duration_ms":1.0`, `"velocity":90.0`,
	} {
		if !bytes.Contains(canonical, []byte(literal)) {
			t.Errorf("canonical score lost %s: %s", literal, canonical)
		}
	}
}

func TestIntegralValuedJSONNumbersKeepExactTickCollisionParity(t *testing.T) {
	raw := strings.Replace(integralScoreJSON, `"bpm":120.0`, `"bpm":20.7`, 1)
	raw = strings.Replace(raw, `"start_ms":0.0`, `"start_ms":624.0`, 1)
	raw = strings.Replace(raw, `"start_ms":1.0`, `"start_ms":625.0`, 1)
	field := firstField(t, func() error { _, err := validator(t).Validate("score", []byte(raw)); return err }())
	if field.Path != "$.tracks[0].notes[1].start_ms" || field.Message != "Same-pitch overlapping notes cannot be exported unambiguously to MIDI" {
		t.Fatalf("field %+v", field)
	}
}

func TestNonintegralJSONNumbersKeepCanonicalFieldErrors(t *testing.T) {
	for _, tc := range []struct{ old, new, path string }{
		{`"time_ms":0.0`, `"time_ms":0.5`, "$.tempos[0].time_ms"},
		{`"start_ms":0.0`, `"start_ms":1.5`, "$.tracks[0].notes[0].start_ms"},
		{`"duration_ms":1.0`, `"duration_ms":1.5`, "$.tracks[0].notes[0].duration_ms"},
		{`"duration_ms":4000.0`, `"duration_ms":4000.5`, "$.duration_ms"},
		{`"start_ms":0.0`, `"start_ms":true`, "$.tracks[0].notes[0].start_ms"},
		{`"channel":1.0`, `"channel":1.5`, "$.tracks[0].channel"},
		{`"program":33.0`, `"program":true`, "$.tracks[0].program"},
		{`"volume":100.0`, `"volume":100.5`, "$.tracks[0].volume"},
		{`"pan":64.0`, `"pan":true`, "$.tracks[0].pan"},
		{`"pitch":48.0`, `"pitch":48.5`, "$.tracks[0].notes[0].pitch"},
		{`"velocity":90.0`, `"velocity":true`, "$.tracks[0].notes[0].velocity"},
	} {
		raw := strings.Replace(integralScoreJSON, tc.old, tc.new, 1)
		if field := firstField(t, func() error { _, err := validator(t).Validate("score", []byte(raw)); return err }()); field.Path != tc.path {
			t.Errorf("%s -> %s: field %+v, want %s", tc.old, tc.new, field, tc.path)
		}
	}
}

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
	if len(f.Cases) != 34 {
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

func TestMidiInvariantsAllowTouchingDifferentPitchAndMutedTracks(t *testing.T) {
	f := loadCross(t)
	doc := deepCopy(t, f.Bases["score"])
	for _, s := range [][2]any{
		{"/tempos/0/bpm", 20.7},
		{"/tracks/0/notes/0/duration_ms", 500},
		{"/tracks/0/notes/1", map[string]any{"id": "1b8f7c3e-2f4a-4d61-9a7e-4c2d8b1f6e93", "pitch": 48, "start_ms": 500, "duration_ms": 500, "velocity": 90}},
		{"/tracks/0/notes/2", map[string]any{"id": "2b8f7c3e-2f4a-4d61-9a7e-4c2d8b1f6e93", "pitch": 49, "start_ms": 0, "duration_ms": 500, "velocity": 90}},
		{"/tracks/1", map[string]any{
			"id": "0b8f7c3e-2f4a-4d61-9a7e-4c2d8b1f6e93", "name": "Muted duplicate", "kind": "pitched", "channel": 1,
			"program": 53, "volume": 100, "pan": 64, "muted": true,
			"notes": []any{
				map[string]any{"id": "3b8f7c3e-2f4a-4d61-9a7e-4c2d8b1f6e93", "pitch": 60, "start_ms": 624, "duration_ms": 1, "velocity": 90},
				map[string]any{"id": "4b8f7c3e-2f4a-4d61-9a7e-4c2d8b1f6e93", "pitch": 60, "start_ms": 625, "duration_ms": 1, "velocity": 90},
			},
		}},
	} {
		doc = applyPointer(t, doc, s[0].(string), s[1], false)
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := validator(t).Validate("score", raw); err != nil {
		t.Fatal(err)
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

// Number literals beyond float64 (overflow to +/-Inf, or a nonzero literal
// that underflows to zero) are rejected at their exact path before the schema
// library or big.Rat sees them: the library would panic or burn CPU on them
// and PostgreSQL numeric cannot store them.
func TestOutOfRangeNumbersAreRejectedQuicklyAtTheirPath(t *testing.T) {
	v := validator(t)
	score := string(readFixture(t, "score_valid.json"))
	lyrics := string(readFixture(t, "lyrics_valid.json"))
	cases := []struct {
		name, contract, doc, path string
	}{
		{"duration 1e9999999", "score", strings.Replace(score, `"duration_ms": 4000`, `"duration_ms": 1e9999999`, 1), "$.duration_ms"},
		{"note start 1e999999", "score", strings.Replace(score, `"start_ms": 0`, `"start_ms": 1e999999`, 1), "$.tracks[0].notes[0].start_ms"},
		{"bpm 1e200000", "score", strings.Replace(score, `"bpm": 120.0`, `"bpm": 1e200000`, 1), "$.tempos[0].bpm"},
		{"negative velocity -1e100000", "score", strings.Replace(score, `"velocity": 90`, `"velocity": -1e100000`, 1), "$.tracks[0].notes[0].velocity"},
		{"word confidence 1E999", "lyrics", strings.Replace(lyrics, `"end_ms": 500, "confidence": 0.9}`, `"end_ms": 500, "confidence": 1E999}`, 1), "$.lines[0].words[0].confidence"},
		{"underflow 1e-999999", "lyrics", strings.Replace(lyrics, `"confidence": 0.9,`, `"confidence": 1e-999999,`, 1), "$.lines[0].confidence"},
		{"underflow 1e-9999999", "score", strings.Replace(score, `"pitch": 48`, `"pitch": 5e-9999999`, 1), "$.tracks[0].notes[0].pitch"},
		{"nested unknown member", "visualizer", `{"schema_version":1,"theme":"dark","background":"#000000","foreground":"#FFFFFF","show_wave":true,"x":{"b":[0,{"a":1e9999999}]}}`, "$.x.b[1].a"},
		{"first in sorted member order", "visualizer", `{"z":1e999,"schema_version":1e999,"theme":"dark","background":"#000000","foreground":"#FFFFFF","show_wave":true}`, "$.schema_version"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if !strings.Contains(tc.doc, "e9") && !strings.Contains(tc.doc, "e-9") && !strings.Contains(tc.doc, "e1") && !strings.Contains(tc.doc, "e2") && !strings.Contains(tc.doc, "E9") {
				t.Fatal("fixture replacement did not apply")
			}
			start := time.Now()
			var err error
			func() {
				defer func() {
					if r := recover(); r != nil {
						t.Fatalf("panic: %v", r)
					}
				}()
				_, err = v.Validate(tc.contract, []byte(tc.doc))
			}()
			if d := time.Since(start); d > 500*time.Millisecond {
				t.Fatalf("took %v", d)
			}
			f := firstField(t, err)
			if f.Path != tc.path || f.Document != tc.contract || f.Message != "number is out of range" {
				t.Fatalf("field %+v", f)
			}
			if len(err.(*ValidationError).Fields) != 1 {
				t.Fatalf("fields %+v", err)
			}
		})
	}
}

// A zero mantissa does not make an extreme exponent harmless: ParseFloat
// gives 0, but big.Rat.SetString in the schema library fails (nil, panic in
// Cmp) beyond 1e6 and costs time and memory below it. Explicit exponents
// beyond MaxNumberExponent are out of range whatever the mantissa.
func TestZeroWithExtremeExponentIsRejectedQuicklyWithoutPanic(t *testing.T) {
	v := validator(t)
	lyrics := string(readFixture(t, "lyrics_valid.json"))
	for _, lit := range []string{"0e9999999", "0e-999999", "-0.0E+9999999", "0.000e-99999999", "0e401", "0E-401"} {
		t.Run(lit, func(t *testing.T) {
			doc := strings.Replace(lyrics, `"confidence": 0.9,`, `"confidence": `+lit+`,`, 1)
			start := time.Now()
			var err error
			func() {
				defer func() {
					if r := recover(); r != nil {
						t.Fatalf("panic: %v", r)
					}
				}()
				_, err = v.Validate("lyrics", []byte(doc))
			}()
			if d := time.Since(start); d > 500*time.Millisecond {
				t.Fatalf("took %v", d)
			}
			f := firstField(t, err)
			if f.Path != "$.lines[0].confidence" || f.Message != "number is out of range" {
				t.Fatalf("field %+v", f)
			}
		})
	}
}

// Ordinary zero spellings and every exponent Python's json.dumps can emit for
// a float (repr: at most e+308, at least e-324) stay valid numbers.
func TestZeroFormsAndPythonFloatExponentsStayValid(t *testing.T) {
	v := validator(t)
	lyrics := string(readFixture(t, "lyrics_valid.json"))
	for _, lit := range []string{"0", "-0", "0.0", "0e0", "0E+5", "-0.0e-5", "0e400", "0e-400", "5e-324", "2.2250738585072014e-308", "1e-300"} {
		doc := strings.Replace(lyrics, `"confidence": 0.9,`, `"confidence": `+lit+`,`, 1)
		if _, err := v.Validate("lyrics", []byte(doc)); err != nil {
			t.Fatalf("%s: %v", lit, err)
		}
	}
	// Largest float64 as Python writes it: a range check, not an out-of-range literal.
	doc := strings.Replace(lyrics, `"confidence": 0.9,`, `"confidence": 1.7976931348623157e+308,`, 1)
	_, err := v.Validate("lyrics", []byte(doc))
	if f := firstField(t, err); f.Message == "number is out of range" {
		t.Fatalf("max float64 treated as out of range: %+v", f)
	}
}

func TestOrdinaryNumbersStayValid(t *testing.T) {
	v := validator(t)
	score := strings.Replace(string(readFixture(t, "score_valid.json")), `"bpm": 120.0`, `"bpm": 1.2e2`, 1)
	score = strings.Replace(score, `"duration_ms": 4000`, `"duration_ms": 4000.0`, 1)
	if _, err := v.Validate("score", []byte(score)); err != nil {
		t.Fatal(err)
	}
	for _, bpm := range []string{"20", "400", "97.531", "399.99999999999994"} {
		s := strings.Replace(string(readFixture(t, "score_valid.json")), `"bpm": 120.0`, `"bpm": `+bpm, 1)
		if _, err := v.Validate("score", []byte(s)); err != nil {
			t.Fatalf("bpm %s: %v", bpm, err)
		}
	}
	lyrics := strings.Replace(string(readFixture(t, "lyrics_valid.json")), `"confidence": 0.9,`, `"confidence": 0,`, 1)
	if _, err := v.Validate("lyrics", []byte(lyrics)); err != nil {
		t.Fatal(err)
	}
	// Smallest subnormal float64 and a large in-range integer are numbers, not
	// range errors (the schema/semantics judge them).
	lyrics = strings.Replace(string(readFixture(t, "lyrics_valid.json")), `"confidence": 0.9,`, `"confidence": 5e-324,`, 1)
	if _, err := v.Validate("lyrics", []byte(lyrics)); err != nil {
		t.Fatal(err)
	}
	big := strings.Replace(string(readFixture(t, "score_valid.json")), `"duration_ms": 4000`, `"duration_ms": 123456789012345678901234567890`, 1)
	if _, err := v.Validate("score", []byte(big)); err != nil {
		t.Fatal(err)
	}
}

// Number literals longer than MaxNumberLiteral characters are rejected at
// their path before the schema library or big.Rat sees them (a long mantissa
// is in float64 range but costs exact arithmetic time and memory).
func TestLongNumberLiteralsAreRejectedQuickly(t *testing.T) {
	v := validator(t)
	score := string(readFixture(t, "score_valid.json"))
	lyrics := string(readFixture(t, "lyrics_valid.json"))
	zeros := strings.Repeat("0", 1_100_000)
	cases := []struct {
		name, contract, doc, path string
	}{
		{"long bpm mantissa", "score", strings.Replace(score, `"bpm": 120.0`, `"bpm": 120.`+zeros+`1`, 1), "$.tempos[0].bpm"},
		{"long duration mantissa", "score", strings.Replace(score, `"duration_ms": 4000`, `"duration_ms": 4000.`+zeros, 1), "$.duration_ms"},
		{"65 characters", "lyrics", strings.Replace(lyrics, `"confidence": 0.9,`, `"confidence": 0.`+strings.Repeat("9", 63)+`,`, 1), "$.lines[0].confidence"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.doc == score || tc.doc == lyrics {
				t.Fatal("fixture replacement did not apply")
			}
			start := time.Now()
			var err error
			func() {
				defer func() {
					if r := recover(); r != nil {
						t.Fatalf("panic: %v", r)
					}
				}()
				_, err = v.Validate(tc.contract, []byte(tc.doc))
			}()
			d := time.Since(start)
			t.Logf("rejected in %v", d)
			if d > 500*time.Millisecond {
				t.Fatalf("took %v", d)
			}
			f := firstField(t, err)
			if f.Path != tc.path || f.Message != "number is out of range" || len(err.(*ValidationError).Fields) != 1 {
				t.Fatalf("field %+v", f)
			}
		})
	}
}

func TestNumberLiteralsUpTo64CharactersStayValid(t *testing.T) {
	v := validator(t)
	lyrics := string(readFixture(t, "lyrics_valid.json"))
	conf := "0." + strings.Repeat("9", 62) // 64 characters
	if len(conf) != MaxNumberLiteral {
		t.Fatal(len(conf))
	}
	if _, err := v.Validate("lyrics", []byte(strings.Replace(lyrics, `"confidence": 0.9,`, `"confidence": `+conf+`,`, 1))); err != nil {
		t.Fatal(err)
	}
	score := string(readFixture(t, "score_valid.json"))
	dur := "4000." + strings.Repeat("0", 59) // 64 characters
	for _, s := range []string{
		strings.Replace(score, `"duration_ms": 4000`, `"duration_ms": `+dur, 1),
		strings.Replace(score, `"bpm": 120.0`, `"bpm": 1.2E+2`, 1),
		strings.Replace(score, `"bpm": 120.0`, `"bpm": 97.531`, 1),
		strings.Replace(score, `"bpm": 120.0`, `"bpm": 12000e-2`, 1),
	} {
		if _, err := v.Validate("score", []byte(s)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestVisualizerCoverStyle(t *testing.T) {
	v := validator(t)
	base := strings.TrimSuffix(visualizerOK, "}")
	for _, style := range []string{"image", "overlay"} {
		if _, err := v.Validate("visualizer", []byte(base+`,"cover_style":"`+style+`"}`)); err != nil {
			t.Errorf("cover_style %q: %v", style, err)
		}
	}
	for _, bad := range []string{`"blur"`, `""`, `"Overlay"`, `1`, `null`} {
		_, err := v.Validate("visualizer", []byte(base+`,"cover_style":`+bad+`}`))
		if f := firstField(t, err); f.Path != "$.cover_style" {
			t.Errorf("cover_style %s: field %+v", bad, f)
		}
	}
}
