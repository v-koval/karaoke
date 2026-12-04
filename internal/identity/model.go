package identity

import (
	"context"
	"errors"
	"time"

	"karaoke/internal/auth"
)

var (
	ErrInvalidChallenge        = errors.New("identity: invalid challenge")
	ErrRegistrationUnavailable = errors.New("identity: registration unavailable")
	ErrInvalidEmail            = errors.New("identity: invalid email")
)

type Challenge struct {
	ID            string     `json:"challenge_id"`
	Challenge     string     `json:"challenge"`
	Difficulty    int        `json:"difficulty"`
	ExpiresAt     time.Time  `json:"expires_at"`
	ChallengeHash []byte     `json:"-"`
	ConsumedAt    *time.Time `json:"-"`
	CreatedAt     time.Time  `json:"-"`
}

type RegistrationRequest struct {
	Email       string `json:"email"`
	Password    string `json:"password"`
	ChallengeID string `json:"challenge_id"`
	Challenge   string `json:"challenge"`
	Nonce       string `json:"nonce"`
}

type RegistrationResult struct {
	User    auth.User
	Session auth.LoginResult
}

type API interface {
	IssueChallenge(context.Context, string) (Challenge, error)
	Register(context.Context, string, RegistrationRequest) (RegistrationResult, error)
}
