package imagesearch

import (
	"encoding/base64"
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

func TestTokenTamperedPayloadKeepsOldSignature(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	s := NewSigner([]byte("0123456789abcdef0123456789abcdef"), func() time.Time { return now })
	tok := s.Sign(Pick{Production: "p1", Source: SourceDeezer, URL: "https://x.example/a.jpg"})
	parts := strings.Split(tok, ".")
	raw, _ := base64.RawURLEncoding.DecodeString(parts[0])
	for _, repl := range [][2]string{{`"p":"p1"`, `"p":"p2"`}, {`a.jpg`, `b.jpg`}} {
		forged := strings.Replace(string(raw), repl[0], repl[1], 1)
		if forged == string(raw) {
			t.Fatalf("payload has no %s: %s", repl[0], raw)
		}
		bad := base64.RawURLEncoding.EncodeToString([]byte(forged)) + "." + parts[1]
		p := "p1"
		if repl[1] == `"p":"p2"` {
			p = "p2"
		}
		if _, err := s.Verify(bad, p); err == nil {
			t.Errorf("forged payload %s must be refused", repl[1])
		}
	}
}

func TestTokenExpiryBoundary(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	s := NewSigner([]byte("0123456789abcdef0123456789abcdef"), func() time.Time { return now })
	tok := s.Sign(Pick{Production: "p1", Source: SourceDeezer, URL: "u"})
	now = now.Add(TokenTTL)
	if _, err := s.Verify(tok, "p1"); err != nil {
		t.Fatalf("accepted exactly at the expiry second: %v", err)
	}
	now = now.Add(time.Second)
	if _, err := s.Verify(tok, "p1"); err == nil {
		t.Fatal("refused one second later")
	}
}

func TestNewSignerRejectsShortKey(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("short key must panic")
		}
	}()
	NewSigner([]byte("short"), nil)
}
