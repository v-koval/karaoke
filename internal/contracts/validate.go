// Package contracts validates score, lyrics, visualizer and package manifest documents against
// the embedded JSON Schemas (karaoke/contracts, Draft 2020-12) and the
// semantic invariants of karaoke_worker.domain, in the same order and with the
// same canonical field paths: "$" is the document root, ".key" an object member
// and "[i]" an array item, e.g. "$.tracks[0].notes[0].start_ms".
// contracts/testdata/validation_errors.json pins the paths for both languages.
package contracts

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"golang.org/x/text/language"
	"golang.org/x/text/message"

	schemas "karaoke/contracts"
)

// Names are the contracts this package validates.
var Names = []string{"score", "lyrics", "visualizer", "manifest", "manifest_v2"}

// FieldError is one violation. Document names the contract (score, lyrics or
// visualizer); Path is the canonical field path inside that document.
type FieldError struct {
	Document string `json:"document"`
	Path     string `json:"path"`
	Message  string `json:"message"`
}

// ValidationError lists the violations of one or more documents. Schema
// violations are all reported (sorted by path); semantic checks stop at the
// first violation of a document, like the Python worker.
type ValidationError struct {
	Fields []FieldError
}

func (e *ValidationError) Error() string {
	if len(e.Fields) == 0 {
		return "contract validation failed"
	}
	f := e.Fields[0]
	return fmt.Sprintf("%s contract at %s: %s", f.Document, f.Path, f.Message)
}

// IsValidation reports whether err is (or wraps) a *ValidationError.
func IsValidation(err error) bool {
	var ve *ValidationError
	return errors.As(err, &ve)
}

// Validator holds the compiled schemas; it is safe for concurrent use.
type Validator struct {
	schemas map[string]*jsonschema.Schema
}

// New compiles the embedded schemas.
func New() (*Validator, error) {
	c := jsonschema.NewCompiler()
	c.DefaultDraft(jsonschema.Draft2020)
	c.AssertFormat()
	urls := map[string]string{}
	for _, name := range Names {
		b, err := schemas.FS.ReadFile(name + ".schema.json")
		if err != nil {
			return nil, fmt.Errorf("contracts: read %s schema: %w", name, err)
		}
		doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(b))
		if err != nil {
			return nil, fmt.Errorf("contracts: parse %s schema: %w", name, err)
		}
		id, _ := doc.(map[string]any)["$id"].(string)
		if id == "" {
			return nil, fmt.Errorf("contracts: %s schema has no $id", name)
		}
		if err := c.AddResource(id, doc); err != nil {
			return nil, fmt.Errorf("contracts: add %s schema: %w", name, err)
		}
		urls[name] = id
	}
	v := &Validator{schemas: map[string]*jsonschema.Schema{}}
	for name, id := range urls {
		s, err := c.Compile(id)
		if err != nil {
			return nil, fmt.Errorf("contracts: compile %s schema: %w", name, err)
		}
		v.schemas[name] = s
	}
	return v, nil
}

var (
	defaultOnce sync.Once
	defaultV    *Validator
	defaultErr  error
)

// Default returns a shared Validator. The schemas are embedded and covered by
// tests, so a compile failure is a build defect and panics.
func Default() *Validator {
	defaultOnce.Do(func() { defaultV, defaultErr = New() })
	if defaultErr != nil {
		panic(defaultErr)
	}
	return defaultV
}

// Documents are canonical encodings of validated documents: object keys
// sorted, numbers exactly as sent, no NUL characters. They are safe to store
// as PostgreSQL jsonb.
type Documents struct {
	Score, Lyrics, Visualizer json.RawMessage
}

// Validate checks one document and returns its canonical encoding. An unknown
// contract name is a plain error; violations are *ValidationError.
func (v *Validator) Validate(contract string, raw []byte) (json.RawMessage, error) {
	s, ok := v.schemas[contract]
	if !ok {
		return nil, fmt.Errorf("contracts: unknown contract %q", contract)
	}
	fail := func(path, msg string) error {
		return &ValidationError{Fields: []FieldError{{Document: contract, Path: path, Message: msg}}}
	}
	doc, msg := decode(raw)
	if msg != "" {
		return nil, fail("$", msg)
	}
	// Before the schema library (or big.Rat) sees any number: see findHugeNumber.
	if path := findHugeNumber(doc, "$"); path != "" {
		return nil, fail(path, "number is out of range")
	}
	if err := s.Validate(doc); err != nil {
		var se *jsonschema.ValidationError
		if !errors.As(err, &se) {
			return nil, err
		}
		return nil, &ValidationError{Fields: schemaFields(contract, doc, se)}
	}
	if path := findNUL(doc, "$"); path != "" {
		return nil, fail(path, "text must not contain NUL characters")
	}
	var path string
	switch contract {
	case "score":
		path, msg = checkScore(doc.(map[string]any))
	case "lyrics":
		path, msg = checkLyrics(doc.(map[string]any))
	}
	if msg != "" {
		return nil, fail(path, msg)
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(doc); err != nil {
		return nil, err
	}
	return json.RawMessage(bytes.TrimRight(buf.Bytes(), "\n")), nil
}

// ValidateDraft checks the score and lyrics a transcribe_score job produced
// (the jobs.DraftValidator hook).
func (v *Validator) ValidateDraft(score, lyrics json.RawMessage) error {
	_, err := v.ValidateRevision(score, lyrics, nil)
	return err
}

// ValidateRevision checks every given document (a nil visualizer is skipped)
// and returns their canonical encodings. Violations of all documents are
// combined into one *ValidationError.
func (v *Validator) ValidateRevision(score, lyrics, visualizer json.RawMessage) (Documents, error) {
	var out Documents
	var all ValidationError
	for _, d := range []struct {
		name string
		raw  json.RawMessage
		dst  *json.RawMessage
	}{{"score", score, &out.Score}, {"lyrics", lyrics, &out.Lyrics}, {"visualizer", visualizer, &out.Visualizer}} {
		if d.raw == nil && d.name == "visualizer" {
			continue
		}
		canon, err := v.Validate(d.name, d.raw)
		var ve *ValidationError
		switch {
		case errors.As(err, &ve):
			all.Fields = append(all.Fields, ve.Fields...)
		case err != nil:
			return Documents{}, err
		default:
			*d.dst = canon
		}
	}
	if len(all.Fields) > 0 {
		return Documents{}, &all
	}
	return out, nil
}

// decode parses exactly one JSON object with exact numbers. It returns a
// message when raw is not a single UTF-8 JSON object, or holds an unpaired
// UTF-16 surrogate escape (which Go would silently replace and jsonb rejects).
func decode(raw []byte) (any, string) {
	const notObject = "document must be exactly one UTF-8 JSON object"
	if !utf8.Valid(raw) {
		return nil, notObject
	}
	if unpairedSurrogate(raw) {
		return nil, "text must not contain unpaired UTF-16 surrogate escapes"
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, notObject
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, notObject
	}
	if _, ok := v.(map[string]any); !ok {
		return nil, notObject
	}
	return v, ""
}

func hex4(b []byte, i int) (rune, bool) {
	if i+4 > len(b) {
		return 0, false
	}
	n, err := strconv.ParseUint(string(b[i:i+4]), 16, 32)
	return rune(n), err == nil
}

// unpairedSurrogate scans \u escapes (backslashes only occur inside strings
// in JSON) for a high surrogate not followed by a low one, or a lone low one.
func unpairedSurrogate(b []byte) bool {
	for i := 0; i < len(b); i++ {
		if b[i] != '\\' {
			continue
		}
		i++
		if i >= len(b) || b[i] != 'u' {
			continue
		}
		r, ok := hex4(b, i+1)
		if !ok {
			return false // malformed: the decoder rejects it
		}
		i += 4
		switch {
		case r >= 0xDC00 && r <= 0xDFFF:
			return true
		case r >= 0xD800 && r <= 0xDBFF:
			if i+6 < len(b) && b[i+1] == '\\' && b[i+2] == 'u' {
				if r2, ok := hex4(b, i+3); ok && r2 >= 0xDC00 && r2 <= 0xDFFF {
					i += 6
					continue
				}
			}
			return true
		}
	}
	return false
}

var printer = message.NewPrinter(language.English)

// schemaFields flattens the schema error tree into its leaves, with
// canonical paths, sorted by path (array indexes numerically).
func schemaFields(contract string, doc any, root *jsonschema.ValidationError) []FieldError {
	type leaf struct {
		key  []pathPart
		path string
		msg  string
	}
	var leaves []leaf
	var walk func(e *jsonschema.ValidationError)
	walk = func(e *jsonschema.ValidationError) {
		if len(e.Causes) > 0 {
			for _, c := range e.Causes {
				walk(c)
			}
			return
		}
		key := resolvePath(doc, e.InstanceLocation)
		leaves = append(leaves, leaf{key: key, path: renderPath(key), msg: e.ErrorKind.LocalizedString(printer)})
	}
	walk(root)
	sort.SliceStable(leaves, func(i, j int) bool {
		if c := comparePath(leaves[i].key, leaves[j].key); c != 0 {
			return c < 0
		}
		return leaves[i].msg < leaves[j].msg
	})
	out := make([]FieldError, 0, len(leaves))
	for _, l := range leaves {
		out = append(out, FieldError{Document: contract, Path: l.path, Message: l.msg})
	}
	return out
}

// pathPart is an object member (index < 0) or an array index.
type pathPart struct {
	key   string
	index int
}

// resolvePath walks the instance to tell array indexes from member names.
func resolvePath(doc any, loc []string) []pathPart {
	parts := make([]pathPart, 0, len(loc))
	cur := doc
	for _, seg := range loc {
		switch c := cur.(type) {
		case []any:
			i, err := strconv.Atoi(seg)
			if err == nil && i >= 0 && i < len(c) {
				parts = append(parts, pathPart{index: i})
				cur = c[i]
				continue
			}
		case map[string]any:
			cur = c[seg]
		default:
			cur = nil
		}
		parts = append(parts, pathPart{key: seg, index: -1})
	}
	return parts
}

func renderPath(parts []pathPart) string {
	var sb strings.Builder
	sb.WriteString("$")
	for _, p := range parts {
		if p.index >= 0 {
			sb.WriteString("[" + strconv.Itoa(p.index) + "]")
		} else {
			sb.WriteString("." + p.key)
		}
	}
	return sb.String()
}

// comparePath orders like the worker: element by element, indexes before
// member names, indexes numerically, names lexically; a prefix sorts first.
func comparePath(a, b []pathPart) int {
	for i := 0; i < len(a) && i < len(b); i++ {
		x, y := a[i], b[i]
		switch {
		case x.index >= 0 && y.index >= 0:
			if x.index != y.index {
				return x.index - y.index
			}
		case x.index >= 0:
			return -1
		case y.index >= 0:
			return 1
		default:
			if c := strings.Compare(x.key, y.key); c != 0 {
				return c
			}
		}
	}
	return len(a) - len(b)
}

// findNUL returns the path of the first string (in document order, object
// members sorted by name) that contains U+0000, or "".
func findNUL(v any, path string) string {
	switch x := v.(type) {
	case string:
		if strings.ContainsRune(x, 0) {
			return path
		}
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if p := findNUL(x[k], path+"."+k); p != "" {
				return p
			}
		}
	case []any:
		for i, item := range x {
			if p := findNUL(item, path+"["+strconv.Itoa(i)+"]"); p != "" {
				return p
			}
		}
	}
	return ""
}

// MaxNumberLiteral is the longest accepted number literal, in characters:
// stricter than JSON, ample for every contract value (Python's json.dumps
// writes at most about 25), and it keeps exact arithmetic cheap.
const MaxNumberLiteral = 64

// MaxNumberExponent bounds an explicit decimal exponent (e/E part) of a number
// literal, whatever its mantissa: float64 needs at most about ±324 and
// Python's json.dumps never writes more, so ±400 keeps every real value
// while "0e9999999" (zero for ParseFloat, but an unbounded big.Rat for the
// schema library) is out of range.
const MaxNumberExponent = 400

// findHugeNumber returns the path of the first number literal (in document
// order, object members sorted by name) longer than MaxNumberLiteral
// characters or outside the float64 range: one that
// overflows to +/-Inf, or a nonzero literal that underflows to zero. Such
// literals (e.g. 1e9999999, 1e-999999, or a mantissa with a million digits)
// are rejected before validation. The schema library parses numbers with
// big.Rat.SetString and ignores its ok result: SetString returns nil for a
// decimal exponent (fraction digits included) beyond 1e6, and the next
// minimum/maximum Cmp dereferences that nil (a panic). Below that limit, exact
// arithmetic on them (big.Rat, in the schema library and in the
// semantic checks) costs CPU and memory proportional to the exponent, and
// PostgreSQL numeric cannot store them (SQLSTATE 22003). Python's json module
// turns overflowing literals into inf, which its schema checks reject at the
// same path; it reads underflowing literals as 0.0, which the worker never
// writes (json.dumps never emits them), so only Go sees that case.
func findHugeNumber(v any, path string) string {
	switch x := v.(type) {
	case json.Number:
		if len(x) > MaxNumberLiteral {
			return path
		}
		if !exponentInRange(x.String()) {
			return path
		}
		f, err := strconv.ParseFloat(x.String(), 64)
		if err != nil || math.IsInf(f, 0) || (f == 0 && nonzeroDigits(x.String())) {
			return path
		}
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if p := findHugeNumber(x[k], path+"."+k); p != "" {
				return p
			}
		}
	case []any:
		for i, item := range x {
			if p := findHugeNumber(item, path+"["+strconv.Itoa(i)+"]"); p != "" {
				return p
			}
		}
	}
	return ""
}

// exponentInRange reports whether a JSON number literal's explicit exponent
// (if any) is within ±MaxNumberExponent.
func exponentInRange(lit string) bool {
	i := strings.IndexAny(lit, "eE")
	if i < 0 {
		return true
	}
	e, err := strconv.Atoi(strings.TrimPrefix(lit[i+1:], "+"))
	return err == nil && e >= -MaxNumberExponent && e <= MaxNumberExponent
}

// nonzeroDigits reports whether the mantissa of a JSON number literal has a
// nonzero digit.
func nonzeroDigits(lit string) bool {
	for _, c := range lit {
		if c == 'e' || c == 'E' {
			return false
		}
		if c >= '1' && c <= '9' {
			return true
		}
	}
	return false
}

// NumberEqualInt compares a decoded JSON number exactly with a small integer.
// It applies the contract's literal-length and exponent bounds before exact
// arithmetic, so version dispatch cannot allocate an unbounded big.Rat or route
// a near-integer through lossy floating-point comparison.
func NumberEqualInt(n json.Number, want int) bool {
	lit := n.String()
	if len(lit) > MaxNumberLiteral || !exponentInRange(lit) {
		return false
	}
	r, ok := new(big.Rat).SetString(lit)
	return ok && r.IsInt() && r.Num().IsInt64() && r.Num().Int64() == int64(want)
}

// num reads a schema-validated JSON number exactly.
func num(v any) *big.Rat {
	r := new(big.Rat)
	if n, ok := v.(json.Number); ok {
		if _, ok := r.SetString(n.String()); ok {
			return r
		}
	}
	return r
}

func obj(v any) map[string]any { m, _ := v.(map[string]any); return m }
func arr(v any) []any          { a, _ := v.([]any); return a }

const midiPPQ = 480

// MIDI tempo conversion deliberately starts from the float64 BPM, not the
// decimal JSON literal: Python's timing helpers use Fraction(float(bpm)).
type midiTempo struct {
	timeMS    *big.Rat
	rate      *big.Rat
	startTick *big.Int
}

type midiInterval struct {
	start, end *big.Int
	index      int
}

func floatRat(v any) *big.Rat {
	n, ok := v.(json.Number)
	if !ok {
		return new(big.Rat)
	}
	f, err := strconv.ParseFloat(n.String(), 64)
	if err != nil {
		return new(big.Rat)
	}
	return new(big.Rat).SetFloat64(f)
}

// roundMidiTick is half-up rounding for the non-negative tempo positions.
func roundMidiTick(v *big.Rat) *big.Int {
	q, rem := new(big.Int), new(big.Int)
	q.QuoRem(v.Num(), v.Denom(), rem)
	if new(big.Int).Lsh(rem, 1).Cmp(v.Denom()) >= 0 {
		q.Add(q, big.NewInt(1))
	}
	return q
}

func newMidiTempos(values []any) []midiTempo {
	out := make([]midiTempo, 0, len(values))
	for i, value := range values {
		tempo := obj(value)
		timeMS := num(tempo["time_ms"])
		rate := new(big.Rat).Mul(floatRat(tempo["bpm"]), big.NewRat(midiPPQ, 60000))
		startTick := big.NewInt(0)
		if i > 0 {
			previous := out[i-1]
			elapsed := new(big.Rat).Sub(timeMS, previous.timeMS)
			position := new(big.Rat).Add(new(big.Rat).SetInt(previous.startTick), new(big.Rat).Mul(elapsed, previous.rate))
			startTick = roundMidiTick(position)
		}
		out = append(out, midiTempo{timeMS: timeMS, rate: rate, startTick: startTick})
	}
	return out
}

func msToMidiTick(ms *big.Rat, tempos []midiTempo) *big.Int {
	index := 0
	for i := 1; i < len(tempos) && tempos[i].timeMS.Cmp(ms) <= 0; i++ {
		index = i
	}
	tempo := tempos[index]
	elapsed := new(big.Rat).Sub(ms, tempo.timeMS)
	position := new(big.Rat).Add(new(big.Rat).SetInt(tempo.startTick), new(big.Rat).Mul(elapsed, tempo.rate))
	return roundMidiTick(position)
}

func noteMidiInterval(note map[string]any, index int, tempos []midiTempo) midiInterval {
	startMS := num(note["start_ms"])
	endMS := new(big.Rat).Add(startMS, num(note["duration_ms"]))
	start := msToMidiTick(startMS, tempos)
	end := msToMidiTick(endMS, tempos)
	minimumEnd := new(big.Int).Add(start, big.NewInt(1))
	if end.Cmp(minimumEnd) < 0 {
		end = minimumEnd
	}
	return midiInterval{start: start, end: end, index: index}
}

// checkScore mirrors karaoke_worker.domain.validate_score. Non-finite BPM
// cannot occur in JSON, so that Python check has no Go counterpart.
func checkScore(score map[string]any) (string, string) {
	tempos := arr(score["tempos"])
	if num(obj(tempos[0])["time_ms"]).Sign() != 0 {
		return "$.tempos[0].time_ms", "first tempo must start at zero"
	}
	for i := 1; i < len(tempos); i++ {
		if num(obj(tempos[i-1])["time_ms"]).Cmp(num(obj(tempos[i])["time_ms"])) >= 0 {
			return fmt.Sprintf("$.tempos[%d].time_ms", i), "tempo times must be strictly increasing"
		}
	}
	midiTempos := newMidiTempos(tempos)
	duration := num(score["duration_ms"])
	trackIDs := map[string]bool{}
	noteIDs := map[string]bool{}
	channels := map[string]bool{}
	for t, tv := range arr(score["tracks"]) {
		track := obj(tv)
		at := fmt.Sprintf("$.tracks[%d]", t)
		id, _ := track["id"].(string)
		if trackIDs[id] {
			return at + ".id", "duplicate track id"
		}
		trackIDs[id] = true
		channel := num(track["channel"])
		if (track["kind"] == "drums") != (channel.Cmp(big.NewRat(9, 1)) == 0) {
			return at + ".channel", "drums require channel 9 and pitched tracks reject it"
		}
		muted, _ := track["muted"].(bool)
		if !muted {
			key := channel.RatString()
			if channels[key] {
				return at + ".channel", "Unmuted tracks with duplicate MIDI channels cannot be exported safely"
			}
			channels[key] = true
		}
		pitches := map[string][]midiInterval{}
		pitchOrder := []string{}
		for n, nv := range arr(track["notes"]) {
			note := obj(nv)
			nat := fmt.Sprintf("%s.notes[%d]", at, n)
			nid, _ := note["id"].(string)
			if noteIDs[nid] {
				return nat + ".id", "duplicate note id"
			}
			noteIDs[nid] = true
			start := num(note["start_ms"])
			end := new(big.Rat).Add(start, num(note["duration_ms"]))
			if end.Cmp(duration) > 0 {
				if start.Cmp(duration) >= 0 {
					return nat + ".start_ms", "note outside duration"
				}
				return nat + ".duration_ms", "note outside duration"
			}
			if !muted {
				pitch := num(note["pitch"]).RatString()
				if _, exists := pitches[pitch]; !exists {
					pitchOrder = append(pitchOrder, pitch)
				}
				pitches[pitch] = append(pitches[pitch], noteMidiInterval(note, n, midiTempos))
			}
		}
		for _, pitch := range pitchOrder {
			intervals := pitches[pitch]
			sort.SliceStable(intervals, func(i, j int) bool {
				if c := intervals[i].start.Cmp(intervals[j].start); c != 0 {
					return c < 0
				}
				return intervals[i].end.Cmp(intervals[j].end) < 0
			})
			previousEnd := big.NewInt(-1)
			for _, interval := range intervals {
				if interval.start.Cmp(previousEnd) < 0 {
					return fmt.Sprintf("%s.notes[%d].start_ms", at, interval.index), "Same-pitch overlapping notes cannot be exported unambiguously to MIDI"
				}
				if interval.end.Cmp(previousEnd) > 0 {
					previousEnd = interval.end
				}
			}
		}
	}
	return "", ""
}

// checkLyrics mirrors karaoke_worker.domain.validate_lyrics. Confidence values
// are always finite in JSON.
func checkLyrics(lyrics map[string]any) (string, string) {
	duration := num(lyrics["duration_ms"])
	previousEnd := new(big.Rat)
	lineIDs := map[string]bool{}
	for l, lv := range arr(lyrics["lines"]) {
		line := obj(lv)
		at := fmt.Sprintf("$.lines[%d]", l)
		id, _ := line["id"].(string)
		if lineIDs[id] {
			return at + ".id", "duplicate line id"
		}
		lineIDs[id] = true
		start, end := num(line["start_ms"]), num(line["end_ms"])
		if start.Cmp(end) >= 0 || end.Cmp(duration) > 0 {
			return at + ".end_ms", "invalid line timing"
		}
		if start.Cmp(previousEnd) < 0 {
			return at + ".start_ms", "overlapping lines"
		}
		previousEnd = end
		previousWordEnd := start
		for w, wv := range arr(line["words"]) {
			word := obj(wv)
			wat := fmt.Sprintf("%s.words[%d]", at, w)
			ws, we := num(word["start_ms"]), num(word["end_ms"])
			if ws.Cmp(we) >= 0 {
				return wat + ".end_ms", "invalid word timing"
			}
			if ws.Cmp(start) < 0 {
				return wat + ".start_ms", "word outside line"
			}
			if we.Cmp(end) > 0 {
				return wat + ".end_ms", "word outside line"
			}
			if ws.Cmp(previousWordEnd) < 0 {
				return wat + ".start_ms", "overlapping words"
			}
			previousWordEnd = we
		}
	}
	return "", ""
}
