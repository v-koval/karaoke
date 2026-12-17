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
	ErrRegistrationDisabled    = errors.New("identity: registration disabled")
	ErrParticipantExists       = errors.New("identity: account with this email exists")
	ErrInvalidEmail            = errors.New("identity: invalid email")
	ErrForbidden               = errors.New("identity: forbidden")
	ErrNotFound                = auth.ErrNotFound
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

type ChangePasswordRequest struct {
	CurrentPassword string `json:"current_password"`
	NewPassword     string `json:"new_password"`
}

type ParticipantAccount struct {
	ID                 string    `json:"id"`
	Email              string    `json:"email"`
	Active             bool      `json:"active"`
	MustChangePassword bool      `json:"must_change_password"`
	CreatedAt          time.Time `json:"created_at"`
}

type API interface {
	IssueChallenge(context.Context, string) (Challenge, error)
	Register(context.Context, string, RegistrationRequest) (RegistrationResult, error)
}

// AccountAPI is implemented by identity services that support password and
// participant administration. It is separate from API so registration-only
// test doubles and embedders retain their existing narrow dependency.
type AccountAPI interface {
	ChangePassword(context.Context, auth.User, string, ChangePasswordRequest) (RegistrationResult, error)
	ListParticipants(context.Context, auth.User) ([]ParticipantAccount, error)
	SetParticipantActive(context.Context, auth.User, string, bool) error
	ResetParticipantPassword(context.Context, auth.User, string, string) (string, error)
	CreateParticipant(context.Context, auth.User, string) (CreatedParticipant, error)
}

// CreatedParticipant is an admin-created participant with the generated
// temporary password, returned once and never stored in plain text.
type CreatedParticipant struct {
	Participant       ParticipantAccount `json:"participant"`
	TemporaryPassword string             `json:"temporary_password"`
}
