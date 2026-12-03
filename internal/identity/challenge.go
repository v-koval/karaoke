package identity

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	mathbits "math/bits"
	"strings"
	"time"
)

func NewChallenge(difficulty int, now time.Time) (Challenge, error) {
	if difficulty < 18 || difficulty > 24 {
		return Challenge{}, ErrInvalidChallenge
	}
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return Challenge{}, err
	}
	idRaw := make([]byte, 16)
	if _, err := rand.Read(idRaw); err != nil {
		return Challenge{}, err
	}
	idRaw[6] = (idRaw[6] & 0x0f) | 0x40
	idRaw[8] = (idRaw[8] & 0x3f) | 0x80
	id := fmt.Sprintf("%x-%x-%x-%x-%x", idRaw[0:4], idRaw[4:6], idRaw[6:8], idRaw[8:10], idRaw[10:16])
	hash := sha256.Sum256(raw)
	return Challenge{ID: id, Challenge: hex.EncodeToString(raw), ChallengeHash: hash[:],
		Difficulty: difficulty, ExpiresAt: now.Add(5 * time.Minute), CreatedAt: now}, nil
}

func VerifySolution(challenge, nonce string, difficulty int) error {
	raw, err := hex.DecodeString(challenge)
	if err != nil || len(raw) < 16 || challenge != strings.ToLower(challenge) || difficulty < 18 || difficulty > 24 {
		return ErrInvalidChallenge
	}
	if nonce == "" || (len(nonce) > 1 && nonce[0] == '0') {
		return ErrInvalidChallenge
	}
	for _, r := range nonce {
		if r < '0' || r > '9' {
			return ErrInvalidChallenge
		}
	}
	sum := sha256.Sum256([]byte(challenge + ":" + nonce))
	bits := 0
	for _, b := range sum {
		if b == 0 {
			bits += 8
			continue
		}
		bits += mathbits.LeadingZeros8(b)
		break
	}
	if bits < difficulty {
		return ErrInvalidChallenge
	}
	return nil
}
