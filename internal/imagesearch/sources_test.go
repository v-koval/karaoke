package imagesearch

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestLuceneQuote(t *testing.T) {
	if got, want := luceneQuote(`AC/DC: "Back"`), `"AC\/DC\: \"Back\""`; got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
	if got, want := luceneQuote(`a\b+c-d!e(f)g{h}i[j]k^l~m*n?o&p|q`), `"a\\b\+c\-d\!e\(f\)g\{h\}i\[j\]k\^l\~m\*n\?o\&p\|q"`; got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
}

func TestClean(t *testing.T) {
	for in, want := range map[string]string{
		"  a \t\n b  ":         "a b",
		"x\u0000\u0007y":       "xy",
		"a\u200b\u202eb\ufeff": "ab",
		"":                     "",
	} {
		if got := clean(in, 10); got != want {
			t.Errorf("clean(%q) = %q, want %q", in, got, want)
		}
	}
	if got := clean("абвгд ежз", 6); got != "абвгд" {
		t.Errorf("truncation: %q", got)
	}
}

func TestLicenseLabel(t *testing.T) {
	for _, c := range [][3]string{
		{"cc0", "1.0", "CC0"}, {"pdm", "", "Public Domain"}, {"by", "2.0", "CC BY 2.0"},
		{"by-nc-sa", "4.0", "CC BY-NC-SA 4.0"}, {"by", "", "CC BY"},
	} {
		if got := licenseLabel(c[0], c[1]); got != c[2] {
			t.Errorf("licenseLabel(%q, %q) = %q, want %q", c[0], c[1], got, c[2])
		}
	}
}

func TestHTTPSOnly(t *testing.T) {
	allowAnyPort = false
	defer func() { allowAnyPort = true }()
	for in, want := range map[string]string{
		"https://example.org/a":      "https://example.org/a",
		"http://example.org/a":       "",
		"javascript:alert(1)":        "",
		"https:///nohost":            "",
		"https://u:p@example.org":    "",
		"":                           "",
		"https://example.org:443/a":  "https://example.org:443/a",
		"https://example.org:8443/a": "",
	} {
		if got := httpsOnly(in); got != want {
			t.Errorf("httpsOnly(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestGateSpacing(t *testing.T) {
	now := time.Unix(0, 0)
	var slept []time.Duration
	g := newGate(MBInterval)
	g.now = func() time.Time { return now }
	g.sleep = func(_ context.Context, d time.Duration) error { slept = append(slept, d); now = now.Add(d); return nil }
	ctx := context.Background()
	for range 2 {
		if err := g.wait(ctx); err != nil {
			t.Fatal(err)
		}
	}
	now = now.Add(400 * time.Millisecond)
	if err := g.wait(ctx); err != nil {
		t.Fatal(err)
	}
	now = now.Add(5 * time.Second)
	if err := g.wait(ctx); err != nil {
		t.Fatal(err)
	}
	if len(slept) != 2 || slept[0] != MBInterval || slept[1] != MBInterval-400*time.Millisecond {
		t.Fatalf("slept %v", slept)
	}
}

func TestGateSleepHonoursContext(t *testing.T) {
	g := newGate(time.Hour)
	ctx := context.Background()
	if err := g.wait(ctx); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
	defer cancel()
	if err := g.wait(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("want DeadlineExceeded, got %v", err)
	}
}
