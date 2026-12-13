package productions

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

func lyricsDoc(t *testing.T, lines ...string) []byte {
	t.Helper()
	var ls []map[string]any
	for i, text := range lines {
		ls = append(ls, map[string]any{"id": newUUIDForTest(t), "text": text, "start_ms": i * 1000, "end_ms": i*1000 + 900,
			"confidence": 0.9, "words": []any{}})
	}
	doc, _ := json.Marshal(map[string]any{"schema_version": 1, "duration_ms": 9000, "language": "ru", "lines": ls})
	return doc
}

// lyricsJobSpec describes a succeeded transcribe_lyrics job; zero values give
// a well-formed keep_lyrics reprocess job of the live source.
type lyricsJobSpec struct {
	keep      string
	key       string // object key; default is the worker's layout
	body      []byte // stored object; default is the document of lines
	sum       string // sha256 recorded in the output; default is the real one
	size      int64  // size recorded in the output; default is len(body)
	sourceKey string // input.source_key; default is the live source
	age       time.Duration
	absent    bool   // do not store the object
	rawSize   string // JSON text of size_bytes in the output, instead of the real size
	outJSON   string // whole job output, instead of a lyrics description
}

func (e *env) lyricsJob(t *testing.T, p Production, spec lyricsJobSpec, lines ...string) {
	t.Helper()
	body := spec.body
	if body == nil {
		body = lyricsDoc(t, lines...)
	}
	digest := sha256.Sum256(body)
	real := hex.EncodeToString(digest[:])
	key := spec.key
	if key == "" {
		key = "productions/" + p.ID + "/working/transcribe_lyrics/" + real + "/lyrics.json"
	}
	if !spec.absent && strings.HasPrefix(key, "productions/"+p.ID+"/working/") && !strings.Contains(key, "..") {
		e.overwrite(t, key, "application/json", body)
		e.keys = append(e.keys, key)
	}
	sum, size := spec.sum, spec.size
	if sum == "" {
		sum = real
	}
	if size == 0 {
		size = int64(len(body))
	}
	srcKey := spec.sourceKey
	if srcKey == "" {
		if err := e.pool.QueryRow(context.Background(), `SELECT s.storage_key FROM sources s JOIN productions p ON p.source_id = s.id WHERE p.id=$1::uuid`, p.ID).Scan(&srcKey); err != nil {
			t.Fatal(err)
		}
	}
	keep := spec.keep
	if keep == "" {
		keep = "true"
	}
	out, _ := json.Marshal(map[string]any{"lyrics": map[string]any{"kind": "lyrics", "storage_key": key, "mime": "application/json",
		"size_bytes": size, "sha256": sum}})
	if spec.rawSize != "" {
		out = []byte(fmt.Sprintf(`{"lyrics":{"storage_key":%q,"sha256":%q,"size_bytes":%s}}`, key, sum, spec.rawSize))
	}
	if spec.outJSON != "" {
		out = []byte(spec.outJSON)
	}
	in, _ := json.Marshal(map[string]any{"source_key": srcKey})
	params, _ := json.Marshal(map[string]string{"reprocess": "true", "keep_lyrics": keep})
	if _, err := e.pool.Exec(context.Background(), `
INSERT INTO jobs (production_id, kind, status, input_hash, input, parameters, output, completed_at)
VALUES ($1::uuid, 'transcribe_lyrics', 'succeeded', $2, $3, $4, $5, now() - $6::interval)`,
		p.ID, "h-"+randHex(8), in, params, out, spec.age.String()); err != nil {
		t.Fatal(err)
	}
}

func (e *env) finishedLyricsJob(t *testing.T, p Production, keep string, lines ...string) {
	t.Helper()
	e.lyricsJob(t, p, lyricsJobSpec{keep: keep}, lines...)
}

func TestRecognizedLyricsReturnsTheLatestKeptReprocessText(t *testing.T) {
	e := reprocessEnv(t)
	p, uid := e.attached(t)
	actor := e.userByID(t, uid)
	if _, err := e.svc.RecognizedLyrics(context.Background(), actor, p.ID); codeOf(err) != "recognized_lyrics_not_found" {
		t.Fatalf("before any reprocess: %v", err)
	}
	e.lyricsJob(t, p, lyricsJobSpec{keep: "false", age: time.Hour}, "Не тот")
	e.lyricsJob(t, p, lyricsJobSpec{keep: "true", age: 2 * time.Hour}, "Совсем старая")
	e.lyricsJob(t, p, lyricsJobSpec{keep: "true", age: time.Minute}, "Первая строка", "Вторая строка")
	got, err := e.svc.RecognizedLyrics(context.Background(), actor, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Text != "Первая строка\nВторая строка" {
		t.Fatalf("text %q", got.Text)
	}
}

func TestRecognizedLyricsNewerDiscardRunSupersedesOlderKeepRun(t *testing.T) {
	e := reprocessEnv(t)
	p, uid := e.attached(t)
	actor := e.userByID(t, uid)
	e.lyricsJob(t, p, lyricsJobSpec{keep: "true", age: time.Hour}, "Старая строка")
	e.lyricsJob(t, p, lyricsJobSpec{keep: "false", age: time.Minute}, "Новая, но не сохранена")
	if _, err := e.svc.RecognizedLyrics(context.Background(), actor, p.ID); codeOf(err) != "recognized_lyrics_not_found" {
		t.Fatalf("got %v", err)
	}
}

func TestRecognizedLyricsKeepRunAfterDiscardRun(t *testing.T) {
	e := reprocessEnv(t)
	p, uid := e.attached(t)
	e.lyricsJob(t, p, lyricsJobSpec{keep: "false", age: time.Hour}, "Не тот")
	e.lyricsJob(t, p, lyricsJobSpec{keep: "true", age: time.Minute}, "Нужный")
	got, err := e.svc.RecognizedLyrics(context.Background(), e.userByID(t, uid), p.ID)
	if err != nil || got.Text != "Нужный" {
		t.Fatalf("%q %v", got.Text, err)
	}
}

func TestRecognizedLyricsEmptyAndNormalizedLines(t *testing.T) {
	e := reprocessEnv(t)
	p, uid := e.attached(t)
	actor := e.userByID(t, uid)
	e.lyricsJob(t, p, lyricsJobSpec{age: time.Hour})
	got, err := e.svc.RecognizedLyrics(context.Background(), actor, p.ID)
	if err != nil || got.Text != "" {
		t.Fatalf("empty doc: %q %v", got.Text, err)
	}
	e.lyricsJob(t, p, lyricsJobSpec{age: time.Minute}, "  первая  ", "вто"+"\n"+"рая")
	got, err = e.svc.RecognizedLyrics(context.Background(), actor, p.ID)
	if err != nil || got.Text != "первая\nвто рая" {
		t.Fatalf("normalized: %q %v", got.Text, err)
	}
}

func TestRecognizedLyricsRejectsUntrustworthyAssets(t *testing.T) {
	long := strings.Repeat("a", 64)
	cases := []struct {
		name string
		spec func(p Production) lyricsJobSpec
	}{
		{"sha mismatch", func(Production) lyricsJobSpec { return lyricsJobSpec{sum: long} }},
		{"size mismatch", func(Production) lyricsJobSpec { return lyricsJobSpec{size: 5} }},
		{"foreign prefix", func(p Production) lyricsJobSpec {
			return lyricsJobSpec{key: "productions/" + newUUIDForTest(t) + "/working/transcribe_lyrics/" + long + "/lyrics.json"}
		}},
		{"dotdot", func(p Production) lyricsJobSpec {
			return lyricsJobSpec{key: "productions/" + p.ID + "/working/transcribe_lyrics/../separate/" + long + "/lyrics.json"}
		}},
		{"previous source", func(Production) lyricsJobSpec { return lyricsJobSpec{sourceKey: "sources/old/" + long} }},
		{"size abc", func(Production) lyricsJobSpec { return lyricsJobSpec{rawSize: `"abc"`} }},
		{"size negative", func(Production) lyricsJobSpec { return lyricsJobSpec{rawSize: `-5`} }},
		{"size float", func(Production) lyricsJobSpec { return lyricsJobSpec{rawSize: `12.0`} }},
		{"size 16 digits", func(Production) lyricsJobSpec { return lyricsJobSpec{rawSize: `1234567890123456`} }},
		{"size null", func(Production) lyricsJobSpec { return lyricsJobSpec{rawSize: `null`} }},
		{"size over limit", func(Production) lyricsJobSpec { return lyricsJobSpec{rawSize: `16777217`} }},
		{"output without lyrics", func(Production) lyricsJobSpec { return lyricsJobSpec{outJSON: `{}`} }},
		{"output lyrics scalar", func(Production) lyricsJobSpec { return lyricsJobSpec{outJSON: `{"lyrics":"x"}`} }},
		{"output scalar", func(Production) lyricsJobSpec { return lyricsJobSpec{outJSON: `"x"`} }},
		{"output null", func(Production) lyricsJobSpec { return lyricsJobSpec{outJSON: `null`} }},
		{"not json", func(Production) lyricsJobSpec { return lyricsJobSpec{body: []byte("not json")} }},
		{"missing object", func(p Production) lyricsJobSpec {
			return lyricsJobSpec{key: "productions/" + p.ID + "/working/transcribe_lyrics/" + long + "/lyrics.json", body: []byte("{}"), size: 2, sum: hexSum([]byte("{}")), absent: true}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := reprocessEnv(t)
			p, uid := e.attached(t)
			e.lyricsJob(t, p, c.spec(p), "Строка")
			_, err := e.svc.RecognizedLyrics(context.Background(), e.userByID(t, uid), p.ID)
			if codeOf(err) != "recognized_lyrics_not_found" {
				t.Fatalf("got %v", err)
			}
		})
	}
}

func TestRecognizedLyricsAccess(t *testing.T) {
	e := reprocessEnv(t)
	p, _ := e.attached(t)
	e.finishedLyricsJob(t, p, "true", "Строка")
	if _, err := e.svc.RecognizedLyrics(context.Background(), e.user(t, "participant"), p.ID); err != ErrForbidden {
		t.Fatalf("participant: %v", err)
	}
	if _, err := e.svc.RecognizedLyrics(context.Background(), e.user(t, "editor"), p.ID); err != ErrNotFound {
		t.Fatalf("foreign editor: %v", err)
	}
}

func TestHandlerRecognizedLyrics(t *testing.T) {
	hs := newHarness(t)
	rec := hs.do("editor", "GET", "/v1/productions/"+pid+"/recognized-lyrics", "")
	if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%d %q", rec.Code, rec.Header().Get("Cache-Control"))
	}
	if hs.api.lastID != pid || hs.api.lastUser.Role != "editor" {
		t.Fatalf("api saw %q %+v", hs.api.lastID, hs.api.lastUser)
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body["text"] != "a\nb" {
		t.Fatalf("body %q", rec.Body)
	}
	hs.api.err = errNoRecognizedLyrics
	rec = hs.do("editor", "GET", "/v1/productions/"+pid+"/recognized-lyrics", "")
	if rec.Code != 404 || errCode(t, rec) != "recognized_lyrics_not_found" {
		t.Fatalf("%d %q", rec.Code, rec.Body)
	}
}
