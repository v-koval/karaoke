package imagesearch

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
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
	"unicode/utf8"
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
	thumbQuery                    map[string]string
	caaHang, caa404               bool
	mbBusy                        int // first N MusicBrainz requests answer 503
	release                       chan struct{}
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
	f := &fakeAPI{jpg: tinyJPEG(t), hits: map[string]int{}, thumbQuery: map[string]string{}, release: make(chan struct{}),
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
		busy := f.mbBusy > 0
		if busy {
			f.mbBusy--
		}
		f.mu.Unlock()
		if busy {
			w.Header().Set("Retry-After", "1")
			http.Error(w, `{"error": "The MusicBrainz web server is currently busy."}`, http.StatusServiceUnavailable)
			return
		}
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
		if f.caaHang {
			select {
			case <-f.release:
			case <-r.Context().Done():
			}
			return
		}
		if f.caa404 || r.PathValue("id") == "33333333-3333-3333-3333-333333333333" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "image/jpeg")
		w.Write(f.jpg)
	})
	mux.HandleFunc("/thumb/{n}", func(w http.ResponseWriter, r *http.Request) {
		f.hit(r.URL.Path)
		f.mu.Lock()
		f.thumbQuery[r.URL.Path] = r.URL.RawQuery
		f.mu.Unlock()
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
			w.Write(append(append([]byte{}, f.jpg...), make([]byte, 257<<10)...))
		case "mid":
			w.Header().Set("Content-Type", "image/jpeg")
			w.Write(append(append([]byte{}, f.jpg...), make([]byte, 200<<10)...))
		case "webp":
			w.Header().Set("Content-Type", "image/webp")
			w.Write(append([]byte("RIFF\x24\x00\x00\x00WEBPVP8 "), make([]byte, 32)...))
		case "gif":
			w.Header().Set("Content-Type", "image/gif")
			w.Write([]byte("GIF89a\x01\x00\x01\x00"))
		default:
			w.Header().Set("Content-Type", "image/jpeg")
			w.Write(f.jpg)
		}
	})
	f.srv = httptest.NewTLSServer(mux)
	t.Cleanup(f.srv.Close)
	t.Cleanup(func() { close(f.release) }) // runs first: unblocks hanging handlers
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
	if f.hits["/thumb/o2"] != 0 || f.hits["/thumb/o3"] != 0 || f.hits["/thumb/o1g"] != 0 {
		t.Error("disallowed licence, plain-http or gif picture must not be fetched")
	}
	if f.hits["/thumb/o8"] != 0 {
		t.Error("thumbnails beyond the 4th result must not be fetched")
	}
	if q := f.thumbQuery["/thumb/o1"]; q != "compressed=true" {
		t.Errorf("openverse thumbnail query = %q, want compressed=true", q)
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

const deezerQuotaBody = `{"error":{"type":"Exception","message":"Quota limit exceeded","code":4}}`

func TestSearchDeezerErrorBodyIsAFailure(t *testing.T) {
	logs := captureLog(t)
	f := newFakeAPI(t)
	f.deezerBody = deezerQuotaBody
	res, err := f.searcher().Search(context.Background(), testProduction, "Город", "Аквариум")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.ByTitle) == 0 || len(res.Album) == 0 {
		t.Fatalf("other sources must still deliver: album=%q by_title=%q", titles(res.Album), titles(res.ByTitle))
	}
	for _, c := range res.Album {
		if c.Source == SourceDeezer {
			t.Errorf("deezer candidate %q from an error body", c.Title)
		}
	}
	if !strings.Contains(logs.String(), "imagesearch: deezer failed:") {
		t.Errorf("missing failure log: %q", logs.String())
	}
}

func TestSearchDeezerErrorBodyAllFailing(t *testing.T) {
	captureLog(t)
	f := newFakeAPI(t)
	f.deezerBody = deezerQuotaBody
	f.mbStatus, f.ovStatus = 500, 500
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

func mbGroups(titles ...string) string {
	var recs []string
	for i, title := range titles {
		recs = append(recs, fmt.Sprintf(`{"id":"%08d-0000-0000-0000-000000000000","title":%q,"primary-type":"Album"}`, i+1, title))
	}
	return `{"recordings":[{"score":100,"title":"x","releases":[{"release-group":` +
		strings.Join(recs, `},{"release-group":`) + `}]}]}`
}

func TestSearchSlowThumbnailsDoNotStarveLaterSources(t *testing.T) {
	f := newFakeAPI(t)
	f.caaHang = true
	s := f.searcher()
	s.thumbTimeout = 100 * time.Millisecond
	start := time.Now()
	res, err := s.Search(context.Background(), testProduction, "Город", "Аквариум")
	if err != nil {
		t.Fatal(err)
	}
	if el := time.Since(start); el > 3*time.Second {
		t.Fatalf("search took %s", el)
	}
	sameStrings(t, "album", titles(res.Album), []string{"ALBUM B", "Deezer One", "Deezer Two", "Deezer Three"})
	if len(res.ByTitle) != 4 {
		t.Fatalf("by_title: %q", titles(res.ByTitle))
	}
}

func TestSearchThumbnailAttemptsPerSourceCapped(t *testing.T) {
	f := newFakeAPI(t)
	f.caa404 = true
	f.mbBody = mbGroups("a", "b", "c", "d", "e", "f", "g", "h", "i", "j")
	if _, err := f.searcher().Search(context.Background(), testProduction, "Город", "Аквариум"); err != nil {
		t.Fatal(err)
	}
	n := 0
	for p, c := range f.hits {
		if strings.HasPrefix(p, "/release-group/") {
			n += c
		}
	}
	if n != 8 {
		t.Fatalf("CAA thumbnail attempts = %d, want 8", n)
	}
}

func TestSearchCreditKeepsLicence(t *testing.T) {
	f := newFakeAPI(t)
	f.ovBody = `{"results":[{"title":"t","url":"https://u.example/1.jpg","thumbnail":"{{BASE}}/thumb/ok","license":"by-sa","license_version":"4.0","creator":"` +
		strings.Repeat("ж", 250) + `"}]}`
	res, err := f.searcher().Search(context.Background(), testProduction, "Город", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.ByTitle) != 1 {
		t.Fatalf("by_title: %q", titles(res.ByTitle))
	}
	c := res.ByTitle[0].Credit
	if !strings.HasSuffix(c, " · CC BY-SA 4.0") || utf8.RuneCountInString(c) > MaxTitleRunes {
		t.Fatalf("credit (%d runes) = %q", utf8.RuneCountInString(c), c)
	}
}

func TestSearchThumbnailFormats(t *testing.T) {
	f := newFakeAPI(t)
	f.ovBody = `{"results":[
	 {"title":"webp","url":"https://u.example/1.jpg","thumbnail":"{{BASE}}/thumb/webp","license":"by","license_version":"2.0","creator":"a"},
	 {"title":"gif","url":"https://u.example/2.jpg","thumbnail":"{{BASE}}/thumb/gif","license":"by","license_version":"2.0","creator":"a"},
	 {"title":"mid","url":"https://u.example/3.jpg","thumbnail":"{{BASE}}/thumb/mid","license":"by","license_version":"2.0","creator":"a"}]}`
	res, err := f.searcher().Search(context.Background(), testProduction, "Город", "")
	if err != nil {
		t.Fatal(err)
	}
	sameStrings(t, "by_title", titles(res.ByTitle), []string{"webp", "mid"})
	if !strings.HasPrefix(res.ByTitle[0].Thumbnail, "data:image/webp;base64,") ||
		!strings.HasPrefix(res.ByTitle[1].Thumbnail, "data:image/jpeg;base64,") {
		t.Fatal("unexpected thumbnail MIME")
	}
}

func TestSearchTitleDedupeOnlyDeezerAgainstChosen(t *testing.T) {
	f := newFakeAPI(t)
	f.mbBody = mbGroups("Same", "Same", "")
	f.deezerBody = `{"data":[
	 {"album":{"id":1,"title":"same","cover_medium":"{{BASE}}/thumb/x1","cover_xl":"https://cdn.example/1.jpg","md5_image":"a"}},
	 {"album":{"id":2,"title":"","cover_medium":"{{BASE}}/thumb/x2","cover_xl":"https://cdn.example/2.jpg","md5_image":"b"}}]}`
	res, err := f.searcher().Search(context.Background(), testProduction, "Город", "Аквариум")
	if err != nil {
		t.Fatal(err)
	}
	sameStrings(t, "album", titles(res.Album), []string{"Same", "Same", "", ""})
	if res.Album[3].Source != SourceDeezer {
		t.Fatalf("4th album: %+v", res.Album[3])
	}
}

func TestSearchCancelledParentContext(t *testing.T) {
	captureLog(t)
	f := newFakeAPI(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := f.searcher().Search(ctx, testProduction, "Город", "Аквариум"); !errors.Is(err, context.Canceled) {
		t.Fatalf("want context.Canceled, got %v", err)
	}
}

func TestSearchDeezerSkippedWhenCoverArtFills(t *testing.T) {
	f := newFakeAPI(t)
	f.mbBody = mbGroups("a", "b", "c", "d", "e")
	res, err := f.searcher().Search(context.Background(), testProduction, "Город", "Аквариум")
	if err != nil {
		t.Fatal(err)
	}
	sameStrings(t, "album", titles(res.Album), []string{"a", "b", "c", "d"})
	if len(f.dzQueries) != 0 {
		t.Fatalf("deezer called %d times", len(f.dzQueries))
	}
}

func TestSearchSpecialCharactersEndToEnd(t *testing.T) {
	f := newFakeAPI(t)
	title := `AC/DC & "x" + y`
	if _, err := f.searcher().Search(context.Background(), testProduction, title, "AC/DC"); err != nil {
		t.Fatal(err)
	}
	sameStrings(t, "musicbrainz", f.mbQueries, []string{`recording:"AC\/DC \& \"x\" \+ y" AND artist:"AC\/DC"`})
	sameStrings(t, "deezer", f.dzQueries, []string{`artist:"AC/DC" track:"AC/DC & x + y"`})
	sameStrings(t, "openverse", f.ovQuery, []string{title})
}

func TestSearchHangingThumbnailHostCostsOneTimeout(t *testing.T) {
	f := newFakeAPI(t)
	f.caaHang = true
	f.mbBody = mbGroups("a", "b", "c", "d", "e", "f", "g", "h", "i", "j")
	s := f.searcher()
	s.thumbTimeout = 100 * time.Millisecond
	start := time.Now()
	res, err := s.Search(context.Background(), testProduction, "Город", "Аквариум")
	elapsed := time.Since(start)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	f.mu.Lock()
	for p, c := range f.hits {
		if strings.HasPrefix(p, "/release-group/") {
			n += c
		}
	}
	f.mu.Unlock()
	if n != 1 {
		t.Errorf("CAA thumbnail requests = %d, want 1", n)
	}
	if limit := 2*s.thumbTimeout + 3*time.Second; elapsed > limit {
		t.Errorf("search took %s, want < %s", elapsed, limit)
	}
	sameStrings(t, "album", titles(res.Album), []string{"ALBUM B", "Deezer One", "Deezer Two", "Deezer Three"})
	if len(res.ByTitle) != 4 {
		t.Fatalf("by_title: %q", titles(res.ByTitle))
	}
}

func TestSearchRetriesBusyMusicBrainz(t *testing.T) {
	f := newFakeAPI(t)
	f.mbBusy = MBAttempts - 1
	s := f.searcher()
	var slept []time.Duration
	s.mbGate.sleep = func(_ context.Context, d time.Duration) error { slept = append(slept, d); return nil }
	res, err := s.Search(context.Background(), testProduction, "Город", "Аквариум")
	if err != nil {
		t.Fatal(err)
	}
	if len(f.mbQueries) != MBAttempts {
		t.Fatalf("musicbrainz requests = %d, want %d", len(f.mbQueries), MBAttempts)
	}
	if len(slept) != MBAttempts-1 {
		t.Fatalf("retries must go through the gate: slept %v", slept)
	}
	got := 0
	for _, c := range res.Album {
		if c.Source == SourceCoverArtArchive {
			got++
		}
	}
	if got == 0 {
		t.Fatalf("a busy MusicBrainz answered on retry must give album covers, got %q", titles(res.Album))
	}
}

func TestSearchGivesUpOnPersistentlyBusyMusicBrainz(t *testing.T) {
	f := newFakeAPI(t)
	f.mbBusy = MBAttempts + 5
	res, err := f.searcher().Search(context.Background(), testProduction, "Город", "Аквариум")
	if err != nil {
		t.Fatal(err)
	}
	if len(f.mbQueries) != MBAttempts {
		t.Fatalf("musicbrainz requests = %d, want %d", len(f.mbQueries), MBAttempts)
	}
	for _, c := range res.Album {
		if c.Source == SourceCoverArtArchive {
			t.Fatalf("no CAA candidates expected, got %q", titles(res.Album))
		}
	}
}

func TestSearchDoesNotRetryOtherMusicBrainzErrors(t *testing.T) {
	f := newFakeAPI(t)
	f.mbStatus = http.StatusInternalServerError
	if _, err := f.searcher().Search(context.Background(), testProduction, "Город", "Аквариум"); err != nil {
		t.Fatal(err)
	}
	if len(f.mbQueries) != 1 {
		t.Fatalf("musicbrainz requests = %d, want 1", len(f.mbQueries))
	}
}
