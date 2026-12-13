package imagesearch

import (
	"strings"
	"testing"
	"time"
)

func TestTokenRoundTrip(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	s := NewSigner([]byte("0123456789abcdef0123456789abcdef"), func() time.Time { return now })
	in := Pick{Production: "p1", Source: SourceOpenverse, URL: "https://x.example/a.jpg", Title: "t", Credit: "c", License: "by", Landing: "https://x.example/p"}
	tok := s.Sign(in)
	out, err := s.Verify(tok, "p1")
	if err != nil || out != in {
		t.Fatalf("got %+v %v", out, err)
	}
}

func TestTokenRejects(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	clock := func() time.Time { return now }
	s := NewSigner([]byte("0123456789abcdef0123456789abcdef"), clock)
	tok := s.Sign(Pick{Production: "p1", Source: SourceDeezer, URL: "https://x.example/a.jpg"})
	if _, err := s.Verify(tok, "p2"); err == nil {
		t.Error("another production must be refused")
	}
	parts := strings.SplitN(tok, ".", 2)
	if _, err := s.Verify(parts[0]+"x."+parts[1], "p1"); err == nil {
		t.Error("tampered payload must be refused")
	}
	other := NewSigner([]byte("ffffffffffffffffffffffffffffffff"), clock)
	if _, err := other.Verify(tok, "p1"); err == nil {
		t.Error("another key must be refused")
	}
	for _, bad := range []string{"", ".", "a", "a.b.c", "!!.!!"} {
		if _, err := s.Verify(bad, "p1"); err == nil {
			t.Errorf("%q must be refused", bad)
		}
	}
	now = now.Add(TokenTTL + time.Second)
	if _, err := s.Verify(tok, "p1"); err == nil {
		t.Error("expired token must be refused")
	}
}
