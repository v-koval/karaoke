package imagesearch

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/jpeg"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

const testProduction = "prod-1"

var (
	testKey   = bytes.Repeat([]byte("k"), 32)
	testClock = func() time.Time { return time.Unix(1_800_000_000, 0) }
)

// tinyJPEG is a real 2x2 JPEG.
func tinyJPEG(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 2, 2)), nil); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// fakeAPI serves all four APIs and the thumbnails from one TLS server.
type fakeAPI struct {
	srv                           *httptest.Server
	jpg                           []byte
	mu                            sync.Mutex
	mbBody, deezerBody, ovBody    string
	mbStatus, dzStatus, ovStatus  int
	mbQueries, dzQueries, ovQuery []string
	hits                          map[string]int
}

func fixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func newFakeAPI(t *testing.T) *fakeAPI {
	t.Helper()
	f := &fakeAPI{jpg: tinyJPEG(t), hits: map[string]int{},
		mbBody: fixture(t, "musicbrainz.json"), deezerBody: fixture(t, "deezer.json"), ovBody: fixture(t, "openverse.json")}
	mux := http.NewServeMux()
	serveJSON := func(w http.ResponseWriter, status int, body string) {
		if status != 0 && status != http.StatusOK {
			http.Error(w, `{"error":"boom"}`, status)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(strings.ReplaceAll(body, "{{BASE}}", f.srv.URL)))
	}
	mux.HandleFunc("/ws/2/recording/", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.mbQueries = append(f.mbQueries, r.URL.Query().Get("query"))
		f.mu.Unlock()
		if r.URL.Query().Get("fmt") != "json" || r.URL.Query().Get("limit") != "10" {
			http.Error(w, "bad params", http.StatusBadRequest)
			return
		}
		serveJSON(w, f.mbStatus, f.mbBody)
	})
	mux.HandleFunc("/search", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.dzQueries = append(f.dzQueries, r.URL.Query().Get("q"))
		f.mu.Unlock()
		serveJSON(w, f.dzStatus, f.deezerBody)
	})
	mux.HandleFunc("/v1/images/", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		f.mu.Lock()
		f.ovQuery = append(f.ovQuery, q.Get("q"))
		f.mu.Unlock()
		if q.Get("license") != "cc0,pdm,by,by-sa,by-nc,by-nc-sa" || q.Get("size") != "medium,large" ||
			q.Get("mature") != "false" || q.Get("page_size") != "10" {
			http.Error(w, "bad params", http.StatusBadRequest)
			return
		}
		serveJSON(w, f.ovStatus, f.ovBody)
	})
	mux.HandleFunc("/release-group/{id}/front-250", func(w http.ResponseWriter, r *http.Request) {
		f.hit(r.URL.Path)
		if r.PathValue("id") == "33333333-3333-3333-3333-333333333333" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "image/jpeg")
		w.Write(f.jpg)
	})
	mux.HandleFunc("/thumb/{n}", func(w http.ResponseWriter, r *http.Request) {
		f.hit(r.URL.Path)
		switch r.PathValue("n") {
		case "424":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusFailedDependency)
			w.Write([]byte(`{"detail":"upstream failed"}`))
		case "html":
			w.Header().Set("Content-Type", "image/jpeg") // lies; sniffing must catch it
			w.Write([]byte("<!DOCTYPE html><html><body>not an image</body></html>"))
		case "big":
			w.Header().Set("Content-Type", "image/jpeg")
			w.Write(append(append([]byte{}, f.jpg...), make([]byte, 65<<10)...))
		default:
			w.Header().Set("Content-Type", "image/jpeg")
			w.Write(f.jpg)
		}
	})
	f.srv = httptest.NewTLSServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeAPI) hit(p string) {
	f.mu.Lock()
	f.hits[p]++
	f.mu.Unlock()
}

func (f *fakeAPI) searcher() *Searcher {
	s := NewSearcher(testFetcher(f.srv), NewSigner(testKey, testClock), Endpoints{f.srv.URL, f.srv.URL, f.srv.URL, f.srv.URL})
	s.mbGate.sleep = func(context.Context, time.Duration) error { return nil }
	return s
}

func titles(cs []Candidate) []string {
	out := make([]string, len(cs))
	for i, c := range cs {
		out[i] = c.Title
	}
	return out
}

func sameStrings(t *testing.T, what string, got, want []string) {
	t.Helper()
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("%s: got %q, want %q", what, got, want)
	}
}

func TestSearchQueries(t *testing.T) {
	f := newFakeAPI(t)
	s := f.searcher()
	if _, err := s.Search(context.Background(), testProduction, "Город", "Аквариум"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Search(context.Background(), testProduction, "Город", "  "); err != nil {
		t.Fatal(err)
	}
	sameStrings(t, "musicbrainz", f.mbQueries, []string{`recording:"Город" AND artist:"Аквариум"`, `recording:"Город"`})
	sameStrings(t, "deezer", f.dzQueries, []string{`artist:"Аквариум" track:"Город"`, `track:"Город"`})
	sameStrings(t, "openverse", f.ovQuery, []string{"Город", "Город"})
}

func TestSearchAlbumCoverArtThenDeezer(t *testing.T) {
	f := newFakeAPI(t)
	res, err := f.searcher().Search(context.Background(), testProduction, "Город", "Аквариум")
	if err != nil {
		t.Fatal(err)
	}
	// score 79 group never asked for, duplicate group once, 404 group skipped,
	// Deezer "ALBUM B" deduped by title against CAA, one Deezer slot left.
	sameStrings(t, "album", titles(res.Album), []string{"Album A", "Album B", "Album C", "Deezer One"})
	if f.hits["/release-group/55555555-5555-5555-5555-555555555555/front-250"] != 0 {
		t.Error("low-score release group must not be fetched")
	}
	if n := f.hits["/release-group/11111111-1111-1111-1111-111111111111/front-250"]; n != 1 {
		t.Errorf("duplicate release group fetched %d times", n)
	}
	a := res.Album[0]
	if a.Source != SourceCoverArtArchive || a.Width != 1200 || a.Height != 1200 || a.Credit != "" || a.License != "" ||
		a.LandingURL != "https://musicbrainz.org/release-group/11111111-1111-1111-1111-111111111111" {
		t.Errorf("CAA candidate: %+v", a)
	}
	d := res.Album[3]
	if d.Source != SourceDeezer || d.Width != 1000 || d.Height != 1000 || d.LandingURL != "https://www.deezer.com/album/102" {
		t.Errorf("Deezer candidate: %+v", d)
	}
	for _, c := range res.Album {
		raw, ok := strings.CutPrefix(c.Thumbnail, "data:image/jpeg;base64,")
		if !ok {
			t.Fatalf("thumbnail is not a jpeg data URL: %.40s", c.Thumbnail)
		}
		if b, err := base64.StdEncoding.DecodeString(raw); err != nil || !bytes.Equal(b, f.jpg) {
			t.Errorf("thumbnail bytes differ (%v)", err)
		}
	}
}

func TestSearchDeezerDedupesByMD5AndCaps(t *testing.T) {
	f := newFakeAPI(t)
	f.mbBody = `{"count":0,"offset":0,"recordings":[]}`
	res, err := f.searcher().Search(context.Background(), testProduction, "Город", "Аквариум")
	if err != nil {
		t.Fatal(err)
	}
	sameStrings(t, "album", titles(res.Album), []string{"ALBUM B", "Deezer One", "Deezer Two", "Deezer Three"})
}

func TestSearchOpenverse(t *testing.T) {
	f := newFakeAPI(t)
	res, err := f.searcher().Search(context.Background(), testProduction, "Город", "Аквариум")
	if err != nil {
		t.Fatal(err)
	}
	sameStrings(t, "by_title", titles(res.ByTitle), []string{"Город на закате", "Zero", "Old map", "Anonymous"})
	var credits []string
	for _, c := range res.ByTitle {
		credits = append(credits, c.Credit)
	}
	sameStrings(t, "credits", credits, []string{"Ivan · CC BY-SA 3.0", "Anna · CC0", "Mapmaker · Public Domain", "неизвестный автор · CC BY 2.0"})
	o := res.ByTitle[0]
	if o.Source != SourceOpenverse || o.Width != 1621 || o.Height != 960 || o.License != "by-sa" ||
		o.LandingURL != "https://www.flickr.com/photos/1" {
		t.Errorf("Openverse candidate: %+v", o)
	}
	if res.ByTitle[1].LandingURL != "" {
		t.Errorf("non-https landing URL must be dropped, got %q", res.ByTitle[1].LandingURL)
	}
	if f.hits["/thumb/o2"] != 0 || f.hits["/thumb/o3"] != 0 {
		t.Error("disallowed licence or plain-http picture must not be fetched")
	}
}

func TestSearchTokensCarryThePick(t *testing.T) {
	f := newFakeAPI(t)
	signer := NewSigner(testKey, testClock)
	res, err := f.searcher().Search(context.Background(), testProduction, "Город", "Аквариум")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]Pick{
		"Album A": {Production: testProduction, Source: SourceCoverArtArchive, Title: "Album A",
			URL:     f.srv.URL + "/release-group/11111111-1111-1111-1111-111111111111/front-1200",
			Landing: "https://musicbrainz.org/release-group/11111111-1111-1111-1111-111111111111"},
		"Deezer One": {Production: testProduction, Source: SourceDeezer, Title: "Deezer One",
			URL: "https://cdn.example/xl/d1.jpg", Landing: "https://www.deezer.com/album/102"},
		"Город на закате": {Production: testProduction, Source: SourceOpenverse, Title: "Город на закате",
			URL: "https://upload.example/1.jpg", Credit: "Ivan · CC BY-SA 3.0", License: "by-sa",
			Landing: "https://www.flickr.com/photos/1"},
	}
	all := append(append([]Candidate{}, res.Album...), res.ByTitle...)
	checked := 0
	for _, c := range all {
		p, err := signer.Verify(c.Token, testProduction)
		if err != nil {
			t.Fatalf("token of %q: %v", c.Title, err)
		}
		if _, err := signer.Verify(c.Token, "other"); err == nil {
			t.Fatal("token must be bound to the production")
		}
		if w, ok := want[c.Title]; ok {
			checked++
			if p != w {
				t.Errorf("pick of %q:\n got %+v\nwant %+v", c.Title, p, w)
			}
		}
	}
	if checked != len(want) {
		t.Fatalf("checked %d of %d picks", checked, len(want))
	}
}

func TestSearchDropsBadThumbnails(t *testing.T) {
	f := newFakeAPI(t)
	f.ovBody = `{"results":[
	 {"title":"html","url":"https://u.example/1.jpg","thumbnail":"{{BASE}}/thumb/html","license":"by","license_version":"2.0","creator":"a"},
	 {"title":"big","url":"https://u.example/2.jpg","thumbnail":"{{BASE}}/thumb/big","license":"by","license_version":"2.0","creator":"a"},
	 {"title":"good","url":"https://u.example/3.jpg","thumbnail":"{{BASE}}/thumb/ok","license":"by","license_version":"2.0","creator":"a"}]}`
	res, err := f.searcher().Search(context.Background(), testProduction, "Город", "")
	if err != nil {
		t.Fatal(err)
	}
	sameStrings(t, "by_title", titles(res.ByTitle), []string{"good"})
	if f.hits["/thumb/html"] != 1 || f.hits["/thumb/big"] != 1 {
		t.Error("bad thumbnails must have been tried")
	}
}

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prev) })
	return &buf
}

func TestSearchOneSourceFailing(t *testing.T) {
	logs := captureLog(t)
	f := newFakeAPI(t)
	f.mbStatus = http.StatusInternalServerError
	res, err := f.searcher().Search(context.Background(), testProduction, "Город", "Аквариум")
	if err != nil {
		t.Fatal(err)
	}
	sameStrings(t, "album", titles(res.Album), []string{"ALBUM B", "Deezer One", "Deezer Two", "Deezer Three"})
	if len(res.ByTitle) != 4 {
		t.Fatalf("by_title: %q", titles(res.ByTitle))
	}
	out := logs.String()
	if !strings.Contains(out, "imagesearch: musicbrainz failed:") {
		t.Errorf("missing failure log: %q", out)
	}
	for _, secret := range []string{"Город", "Аквариум", f.srv.URL, "127.0.0.1"} {
		if strings.Contains(out, secret) {
			t.Errorf("log leaks %q: %q", secret, out)
		}
	}
}

func TestSearchAllSourcesFailing(t *testing.T) {
	captureLog(t)
	f := newFakeAPI(t)
	f.mbStatus, f.dzStatus, f.ovStatus = 500, 500, 500
	_, err := f.searcher().Search(context.Background(), testProduction, "Город", "Аквариум")
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("want ErrUnavailable, got %v", err)
	}
	if strings.Contains(err.Error(), "Город") {
		t.Fatal("error leaks the title")
	}
}

func TestSearchUnparsableIsAFailure(t *testing.T) {
	captureLog(t)
	f := newFakeAPI(t)
	f.mbBody, f.deezerBody, f.ovBody = "<html>", "not json", `{"results":`
	if _, err := f.searcher().Search(context.Background(), testProduction, "Город", "Аквариум"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("want ErrUnavailable, got %v", err)
	}
}

func TestSearchAllEmpty(t *testing.T) {
	f := newFakeAPI(t)
	f.mbBody, f.deezerBody, f.ovBody = `{"recordings":[]}`, `{"data":[],"total":0}`, `{"result_count":0,"results":[]}`
	res, err := f.searcher().Search(context.Background(), testProduction, "Город", "Аквариум")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(res)
	if string(b) != `{"album":[],"by_title":[]}` {
		t.Fatalf("got %s", b)
	}
}

func TestSearchCleansTitles(t *testing.T) {
	f := newFakeAPI(t)
	long := strings.Repeat("я", 250)
	f.ovBody = `{"results":[
	 {"title":"Bad\u0007 \u200btitle\n\twith   spaces","url":"https://u.example/1.jpg","thumbnail":"{{BASE}}/thumb/ok","license":"cc0","creator":"x\u0000y"},
	 {"title":"` + long + `","url":"https://u.example/2.jpg","thumbnail":"{{BASE}}/thumb/ok2","license":"pdm","creator":""}]}`
	res, err := f.searcher().Search(context.Background(), testProduction, "Город", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.ByTitle) != 2 {
		t.Fatalf("by_title: %q", titles(res.ByTitle))
	}
	if got := res.ByTitle[0].Title; got != "Bad title with spaces" {
		t.Errorf("cleaned title: %q", got)
	}
	if got := res.ByTitle[0].Credit; got != "xy · CC0" {
		t.Errorf("cleaned credit: %q", got)
	}
	if got := res.ByTitle[1].Title; got != strings.Repeat("я", MaxTitleRunes) {
		t.Errorf("title not truncated to %d runes: %d", MaxTitleRunes, len([]rune(got)))
	}
}

func TestSearchSpacesMusicBrainzCalls(t *testing.T) {
	f := newFakeAPI(t)
	s := f.searcher()
	var slept []time.Duration
	s.mbGate.now = testClock // time stands still between the calls
	s.mbGate.sleep = func(_ context.Context, d time.Duration) error { slept = append(slept, d); return nil }
	for range 2 {
		if _, err := s.Search(context.Background(), testProduction, "Город", "Аквариум"); err != nil {
			t.Fatal(err)
		}
	}
	if len(f.mbQueries) != 2 || len(slept) != 1 || slept[0] != MBInterval {
		t.Fatalf("queries %d, slept %v", len(f.mbQueries), slept)
	}
}
