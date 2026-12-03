package identity

import (
	"errors"
	"time"
)

var ErrInvalidChallenge = errors.New("identity: invalid challenge")

type Challenge struct {
	ID            string     `json:"challenge_id"`
	Challenge     string     `json:"challenge"`
	Difficulty    int        `json:"difficulty"`
	ExpiresAt     time.Time  `json:"expires_at"`
	ChallengeHash []byte     `json:"-"`
	ConsumedAt    *time.Time `json:"-"`
	CreatedAt     time.Time  `json:"-"`
}
