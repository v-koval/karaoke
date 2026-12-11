package lyricsref

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func fakeLRCLIB(t *testing.T, h http.HandlerFunc) (*LRCLIB, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	l, err := NewLRCLIB(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	return l, srv
}

func reply(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}
}

func TestSearchSendsOnlyTitleAndArtist(t *testing.T) {
	var got *http.Request
	l, _ := fakeLRCLIB(t, func(w http.ResponseWriter, r *http.Request) {
		got = r.Clone(context.Background())
		reply(`[]`)(w, r)
	})
	if _, err := l.Search(context.Background(), "Желтый лист", "Группа", 0); err != nil {
		t.Fatal(err)
	}
	if got.Method != http.MethodGet || got.URL.Path != "/api/search" {
		t.Fatalf("request %s %s", got.Method, got.URL.Path)
	}
	q := got.URL.Query()
	if len(q) != 2 || q.Get("track_name") != "Желтый лист" || q.Get("artist_name") != "Группа" {
		t.Fatalf("query %v", q)
	}
	allowed := map[string]bool{"User-Agent": true, "Accept": true, "Accept-Encoding": true}
	for k := range got.Header {
		if !allowed[k] {
			t.Fatalf("unexpected header %s", k)
		}
	}
	if got.Header.Get("User-Agent") != UserAgent {
		t.Fatalf("User-Agent %q", got.Header.Get("User-Agent"))
	}
}

func TestSearchWithoutArtistSendsOnlyTitle(t *testing.T) {
	var query map[string][]string
	l, _ := fakeLRCLIB(t, func(w http.ResponseWriter, r *http.Request) {
		query = r.URL.Query()
		reply(`[]`)(w, r)
	})
	if _, err := l.Search(context.Background(), "Song", "  ", 0); err != nil {
		t.Fatal(err)
	}
	if len(query) != 1 || query["track_name"][0] != "Song" {
		t.Fatalf("query %v", query)
	}
}

const sample = `[
 {"id":1,"trackName":"Song","artistName":"Band","albumName":"A","duration":200.4,"instrumental":false,"plainLyrics":"line one\r\nline\u0007 two","syncedLyrics":"[00:01.00] line one"},
 {"id":2,"trackName":"Inst","artistName":"Band","albumName":"A","duration":200,"instrumental":true,"plainLyrics":null},
 {"id":3,"trackName":"Empty","artistName":"Band","albumName":"A","duration":190,"instrumental":false,"plainLyrics":"   "},
 {"id":4,"trackName":"Close","artistName":"Band\u0000","albumName":"B","duration":181,"instrumental":false,"plainLyrics":"close text"},
 {"id":5,"trackName":"NoDuration","artistName":"Band","albumName":"","duration":null,"instrumental":false,"plainLyrics":"x"}
]`

func TestSearchFiltersCleansAndRanksByDuration(t *testing.T) {
	l, _ := fakeLRCLIB(t, reply(sample))
	got, err := l.Search(context.Background(), "Song", "Band", 180000)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[0].Track != "Close" || got[1].Track != "Song" || got[2].Track != "NoDuration" {
		t.Fatalf("order %+v", got)
	}
	if got[0].Artist != "Band" || *got[0].DurationMS != 181000 {
		t.Fatalf("close %+v", got[0])
	}
	if got[1].PlainLyrics != "line one\nline two" || *got[1].DurationMS != 200400 {
		t.Fatalf("song %+v", got[1])
	}
	if got[2].DurationMS != nil {
		t.Fatalf("no duration %+v", got[2])
	}
}

func TestSearchKeepsLRCLIBOrderWithoutDuration(t *testing.T) {
	l, _ := fakeLRCLIB(t, reply(sample))
	got, err := l.Search(context.Background(), "Song", "Band", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[0].Track != "Song" || got[1].Track != "Close" {
		t.Fatalf("order %+v", got)
	}
}

func TestSearchDropsTooLongLyricsAndCapsCandidates(t *testing.T) {
	var b strings.Builder
	b.WriteString(`[{"trackName":"Long","artistName":"B","albumName":"","duration":1,"instrumental":false,"plainLyrics":"` + strings.Repeat("a", MaxLyricsRunes+1) + `"}`)
	for i := range 7 {
		fmt.Fprintf(&b, `,{"trackName":"T%d","artistName":"B","albumName":"","duration":1,"instrumental":false,"plainLyrics":"x"}`, i)
	}
	b.WriteString(`]`)
	l, _ := fakeLRCLIB(t, reply(b.String()))
	got, err := l.Search(context.Background(), "Song", "B", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != MaxCandidates || got[0].Track != "T0" {
		t.Fatalf("got %d first %q", len(got), got[0].Track)
	}
}

func TestSearchTruncatesLongFields(t *testing.T) {
	long := strings.Repeat("я", MaxFieldRunes+10)
	l, _ := fakeLRCLIB(t, reply(`[{"trackName":"`+long+`","artistName":"B","albumName":"","duration":1,"instrumental":false,"plainLyrics":"x"}]`))
	got, err := l.Search(context.Background(), "Song", "B", 0)
	if err != nil {
		t.Fatal(err)
	}
	if n := len([]rune(got[0].Track)); n != MaxFieldRunes {
		t.Fatalf("track runes %d", n)
	}
}

func TestSearchUnavailable(t *testing.T) {
	cases := map[string]http.HandlerFunc{
		"500":       func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) },
		"429":       func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTooManyRequests) },
		"bad json":  reply(`{"not":"a list"`),
		"too large": reply("[" + strings.Repeat(" ", MaxResponseBytes) + "]"),
	}
	for name, h := range cases {
		t.Run(name, func(t *testing.T) {
			l, _ := fakeLRCLIB(t, h)
			if _, err := l.Search(context.Background(), "Song", "B", 0); !errors.Is(err, ErrUnavailable) {
				t.Fatalf("err %v", err)
			}
		})
	}
}

func TestSearchTimesOut(t *testing.T) {
	l, _ := fakeLRCLIB(t, func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(3 * time.Second):
		}
	})
	l.http.Timeout = 100 * time.Millisecond
	start := time.Now()
	if _, err := l.Search(context.Background(), "Song", "B", 0); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("err %v", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("timeout not applied")
	}
}

func TestSearchRefusesRedirectToAnotherHost(t *testing.T) {
	other := false
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		other = true
		reply(`[]`)(w, r)
	}))
	t.Cleanup(target.Close)
	l, _ := fakeLRCLIB(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/api/search", http.StatusFound)
	})
	if _, err := l.Search(context.Background(), "Song", "B", 0); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("err %v", err)
	}
	if other {
		t.Fatal("followed a redirect to another host")
	}
}

func TestSearchFollowsSameHostRedirect(t *testing.T) {
	l, _ := fakeLRCLIB(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/search" {
			http.Redirect(w, r, "/v2/search", http.StatusFound)
			return
		}
		reply(`[{"trackName":"T","artistName":"B","albumName":"","duration":1,"instrumental":false,"plainLyrics":"x"}]`)(w, r)
	})
	got, err := l.Search(context.Background(), "Song", "B", 0)
	if err != nil || len(got) != 1 {
		t.Fatalf("got %v err %v", got, err)
	}
}

func TestSearchErrorDoesNotLeakTheTitle(t *testing.T) {
	l, srv := fakeLRCLIB(t, reply(`[]`))
	srv.Close()
	_, err := l.Search(context.Background(), "Секретное название", "Группа", 0)
	if !errors.Is(err, ErrUnavailable) || strings.Contains(err.Error(), "Секретное") || strings.Contains(err.Error(), "%D0") {
		t.Fatalf("err %v", err)
	}
}

func TestNewLRCLIBRejectsBadURLs(t *testing.T) {
	for _, bad := range []string{"", "lrclib.net", "ftp://x", "https://u:p@lrclib.net", "https://lrclib.net/?a=1"} {
		if _, err := NewLRCLIB(bad); err == nil {
			t.Fatalf("%q accepted", bad)
		}
	}
}

func TestSearchAcceptsBodyOfExactlyMaxSize(t *testing.T) {
	body := "[" + strings.Repeat(" ", MaxResponseBytes-2) + "]"
	if len(body) != MaxResponseBytes {
		t.Fatalf("len %d", len(body))
	}
	l, _ := fakeLRCLIB(t, reply(body))
	if _, err := l.Search(context.Background(), "Song", "B", 0); err != nil {
		t.Fatal(err)
	}
}

func TestSearchFollowsAtMostThreeRedirects(t *testing.T) {
	var n atomic.Int32
	l, _ := fakeLRCLIB(t, func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		http.Redirect(w, r, "/loop", http.StatusFound)
	})
	if _, err := l.Search(context.Background(), "Song", "B", 0); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("err %v", err)
	}
	if n.Load() != 4 {
		t.Fatalf("requests %d, want 4", n.Load())
	}
}

func TestSearchRefusesRedirectWithCredentials(t *testing.T) {
	var n atomic.Int32
	var l *LRCLIB
	l, srv := fakeLRCLIB(t, func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		http.Redirect(w, r, "http://u:p@"+r.Host+"/x", http.StatusFound)
	})
	_ = srv
	if _, err := l.Search(context.Background(), "Song", "B", 0); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("err %v", err)
	}
	if n.Load() != 1 {
		t.Fatalf("requests %d", n.Load())
	}
}

func TestSearchDoesNotSendCookiesOnRedirect(t *testing.T) {
	var second *http.Request
	l, _ := fakeLRCLIB(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/search" {
			http.SetCookie(w, &http.Cookie{Name: "s", Value: "1", Path: "/"})
			http.Redirect(w, r, "/v2/search?"+r.URL.RawQuery, http.StatusFound)
			return
		}
		second = r.Clone(context.Background())
		reply(`[]`)(w, r)
	})
	if _, err := l.Search(context.Background(), "Song", "Band", 0); err != nil {
		t.Fatal(err)
	}
	if second == nil {
		t.Fatal("redirect not followed")
	}
	if c := second.Header.Get("Cookie"); c != "" {
		t.Fatalf("cookie %q", c)
	}
	q := second.URL.Query()
	if q.Get("track_name") != "Song" || q.Get("artist_name") != "Band" {
		t.Fatalf("query %v", q)
	}
}

func TestCleaningDropsFormatAndSeparatorChars(t *testing.T) {
	in := "a\u202Eb\u200Bc\u2028d\u2029e"
	if got := cleanField(in); got != "abc d e" {
		t.Fatalf("field %q", got)
	}
	if got := cleanLyrics(in); got != "abc\nd\ne" {
		t.Fatalf("lyrics %q", got)
	}
	cut := strings.Repeat("a", MaxFieldRunes-1) + " bbb"
	if got := cleanField(cut); got != strings.Repeat("a", MaxFieldRunes-1) {
		t.Fatalf("cut %d", len(got))
	}
}
