package identity

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestNewChallengeDefaultDifficulty(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	c, err := NewChallenge(18, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Challenge) != 32 || c.Challenge != strings.ToLower(c.Challenge) {
		t.Fatalf("challenge is not lowercase 16-byte hex: %q", c.Challenge)
	}
	raw, err := hex.DecodeString(c.Challenge)
	if err != nil || len(raw) != 16 {
		t.Fatalf("decode challenge: %x %v", raw, err)
	}
	hash := sha256.Sum256(raw)
	if !bytes.Equal(c.ChallengeHash, hash[:]) {
		t.Fatal("challenge hash does not bind the raw challenge")
	}
	if c.Difficulty != 18 || !c.CreatedAt.Equal(now) || !c.ExpiresAt.Equal(now.Add(5*time.Minute)) {
		t.Fatalf("unexpected challenge metadata: %+v", c)
	}
	if !regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`).MatchString(c.ID) {
		t.Fatalf("challenge ID is not a canonical UUIDv4: %q", c.ID)
	}
}

func TestNewChallengeRejectsDifficultyOutsideBounds(t *testing.T) {
	for _, difficulty := range []int{-1, 0, 17, 25} {
		if _, err := NewChallenge(difficulty, time.Now()); !errors.Is(err, ErrInvalidChallenge) {
			t.Fatalf("difficulty %d: %v", difficulty, err)
		}
	}
}

func TestVerifySolutionIndependentVector(t *testing.T) {
	challenge := strings.Repeat("00", 16)
	nonce := ""
	for i := 0; i < 5000000; i++ {
		candidate := strconv.Itoa(i)
		sum := sha256.Sum256([]byte(challenge + ":" + candidate))
		if sum[0] == 0 && sum[1] == 0 && sum[2]&0xc0 == 0 {
			nonce = candidate
			break
		}
	}
	if nonce == "" {
		t.Fatal("oracle found no nonce")
	}
	if err := VerifySolution(challenge, nonce, 18); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"01", "+1", "-1", " 1", "1 ", "1.0", "١"} {
		if err := VerifySolution(challenge, bad, 18); !errors.Is(err, ErrInvalidChallenge) {
			t.Fatalf("nonce %q: %v", bad, err)
		}
	}
}

func TestVerifySolutionCountsLeadingZeroBits(t *testing.T) {
	challenge := strings.Repeat("00", 16)
	nonce := ""
	for i := 0; i < 5000000; i++ {
		candidate := strconv.Itoa(i)
		sum := sha256.Sum256([]byte(challenge + ":" + candidate))
		// Exactly 18 leading zero bits: two zero bytes, then 001xxxxx.
		if sum[0] == 0 && sum[1] == 0 && sum[2]&0xe0 == 0x20 {
			nonce = candidate
			break
		}
	}
	if nonce == "" {
		t.Fatal("oracle found no 18-bit nonce")
	}
	if err := VerifySolution(challenge, nonce, 18); err != nil {
		t.Fatalf("18-bit solution rejected: %v", err)
	}
	if err := VerifySolution(challenge, nonce, 19); !errors.Is(err, ErrInvalidChallenge) {
		t.Fatalf("18-bit solution accepted at difficulty 19: %v", err)
	}
}

func TestVerifySolutionRejectsDifficultyMismatch(t *testing.T) {
	challenge := strings.Repeat("00", 16)
	nonce := ""
	for i := 0; i < 5000000; i++ {
		candidate := strconv.Itoa(i)
		sum := sha256.Sum256([]byte(challenge + ":" + candidate))
		// Exactly 19 leading zero bits: two zero bytes, then 0001xxxx.
		if sum[0] == 0 && sum[1] == 0 && sum[2]&0xf0 == 0x10 {
			nonce = candidate
			break
		}
	}
	if nonce == "" {
		t.Fatal("oracle found no 19-bit nonce")
	}
	if err := VerifySolution(challenge, nonce, 19); err != nil {
		t.Fatal(err)
	}
	if err := VerifySolution(challenge, nonce, 20); !errors.Is(err, ErrInvalidChallenge) {
		t.Fatalf("difficulty mismatch: %v", err)
	}
}

func TestVerifySolutionRejectsMalformedChallengeAndNonce(t *testing.T) {
	for _, challenge := range []string{"", "00", "xyz", strings.Repeat("0", 32), strings.Repeat("AA", 16)} {
		if err := VerifySolution(challenge, "1", 18); !errors.Is(err, ErrInvalidChallenge) {
			t.Fatalf("challenge %q: %v", challenge, err)
		}
	}
	challenge := strings.Repeat("00", 16)
	for _, nonce := range []string{"", "00", "01", "0001"} {
		if err := VerifySolution(challenge, nonce, 18); !errors.Is(err, ErrInvalidChallenge) {
			t.Fatalf("nonce %q: %v", nonce, err)
		}
	}
	for _, difficulty := range []int{17, 25} {
		if err := VerifySolution(challenge, "1", difficulty); !errors.Is(err, ErrInvalidChallenge) {
			t.Fatalf("difficulty %d: %v", difficulty, err)
		}
	}
}

func TestVerifySolutionBindsExactChallenge(t *testing.T) {
	challenge := strings.Repeat("00", 16)
	nonce := ""
	for i := 0; i < 5000000; i++ {
		candidate := strconv.Itoa(i)
		sum := sha256.Sum256([]byte(challenge + ":" + candidate))
		if sum[0] == 0 && sum[1] == 0 && sum[2]&0xc0 == 0 {
			nonce = candidate
			break
		}
	}
	if nonce == "" {
		t.Fatal("oracle found no nonce")
	}
	otherChallenge := strings.Repeat("00", 15) + "01"
	if err := VerifySolution(otherChallenge, nonce, 18); !errors.Is(err, ErrInvalidChallenge) {
		t.Fatalf("nonce accepted for a different challenge: %v", err)
	}
}
