package imagesearch

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

const TokenTTL = 30 * time.Minute

const (
	SourceCoverArtArchive = "coverartarchive"
	SourceDeezer          = "deezer"
	SourceOpenverse       = "openverse"
)

// Pick is what a candidate token carries to background-pick.
type Pick struct {
	Production string `json:"p"`
	Source     string `json:"s"`
	URL        string `json:"u"`
	Title      string `json:"t"`
	Credit     string `json:"c"`
	License    string `json:"l"`
	Landing    string `json:"g"`
}

type tokenPayload struct {
	V int `json:"v"`
	Pick
	E int64 `json:"e"`
}

var ErrInvalidToken = errors.New("invalid token")

type Signer struct {
	key []byte
	now func() time.Time
}

// NewSigner panics when the key is shorter than 32 bytes.
func NewSigner(key []byte, now func() time.Time) *Signer {
	if len(key) < 32 {
		panic("imagesearch: signing key must be at least 32 bytes")
	}
	if now == nil {
		now = time.Now
	}
	return &Signer{key: key, now: now}
}

// RandomKey is a fresh per-process signing key; tokens die with the process.
func RandomKey() []byte {
	k := make([]byte, 32)
	if _, err := rand.Read(k); err != nil {
		panic(err)
	}
	return k
}

func (s *Signer) mac(b []byte) []byte {
	m := hmac.New(sha256.New, s.key)
	m.Write(b)
	return m.Sum(nil)
}

func (s *Signer) Sign(p Pick) string {
	b, _ := json.Marshal(tokenPayload{V: 1, Pick: p, E: s.now().Add(TokenTTL).Unix()})
	enc := base64.RawURLEncoding
	return enc.EncodeToString(b) + "." + enc.EncodeToString(s.mac(b))
}

func (s *Signer) Verify(token, production string) (Pick, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 2 {
		return Pick{}, ErrInvalidToken
	}
	enc := base64.RawURLEncoding
	b, err1 := enc.DecodeString(parts[0])
	sig, err2 := enc.DecodeString(parts[1])
	if err1 != nil || err2 != nil || !hmac.Equal(sig, s.mac(b)) {
		return Pick{}, ErrInvalidToken
	}
	var p tokenPayload
	if json.Unmarshal(b, &p) != nil || p.V != 1 || p.Production != production || s.now().Unix() > p.E {
		return Pick{}, ErrInvalidToken
	}
	return p.Pick, nil
}
