package identity

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"net/mail"
	"time"

	"karaoke/internal/auth"
)

const identityLimiterMaxKeys = 10000

type Options struct {
	TTL        time.Duration
	Now        func() time.Time
	Difficulty int
	Limits     auth.RateLimits
}

type Service struct {
	repo       *Repository
	ttl        time.Duration
	now        func() time.Time
	difficulty int

	challengeLimiter *auth.RateLimiter
	ipLimiter        *auth.RateLimiter
	emailLimiter     *auth.RateLimiter
}

func NewService(repo *Repository, opts Options) *Service {
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	ttl := opts.TTL
	if ttl <= 0 {
		ttl = 24 * time.Hour
	}
	difficulty := opts.Difficulty
	if difficulty == 0 {
		difficulty = 20
	}
	challenge := opts.Limits.Challenge
	if challenge.Limit <= 0 {
		challenge.Limit = 30
	}
	if challenge.Window <= 0 {
		challenge.Window = time.Hour
	}
	registrationIP := opts.Limits.RegistrationIP
	if registrationIP.Limit <= 0 {
		registrationIP.Limit = 20
	}
	if registrationIP.Window <= 0 {
		registrationIP.Window = time.Hour
	}
	registrationEmail := opts.Limits.RegistrationEmail
	if registrationEmail.Limit <= 0 {
		registrationEmail.Limit = 5
	}
	if registrationEmail.Window <= 0 {
		registrationEmail.Window = 24 * time.Hour
	}
	return &Service{
		repo: repo, ttl: ttl, now: now, difficulty: difficulty,
		challengeLimiter: auth.NewRateLimiter(challenge.Limit, challenge.Window, identityLimiterMaxKeys, now),
		ipLimiter:        auth.NewRateLimiter(registrationIP.Limit, registrationIP.Window, identityLimiterMaxKeys, now),
		emailLimiter:     auth.NewRateLimiter(registrationEmail.Limit, registrationEmail.Window, identityLimiterMaxKeys, now),
	}
}

var _ API = (*Service)(nil)

func (s *Service) IssueChallenge(ctx context.Context, client string) (Challenge, error) {
	if !s.challengeLimiter.Reserve(auth.RateLimitKey(client)) {
		return Challenge{}, auth.ErrRateLimited
	}
	challenge, err := NewChallenge(s.difficulty, s.now())
	if err != nil {
		return Challenge{}, err
	}
	return s.repo.CreateChallenge(ctx, challenge)
}

func (s *Service) ChallengeRetryAfter(client string) time.Duration {
	return s.challengeLimiter.RetryAfter(auth.RateLimitKey(client))
}

func (s *Service) RegistrationRetryAfter(client, email string) time.Duration {
	retry := s.ipLimiter.RetryAfter(auth.RateLimitKey(client))
	if emailRetry := s.emailLimiter.RetryAfter(auth.RateLimitKey(client, auth.NormalizeEmail(email))); emailRetry > retry {
		retry = emailRetry
	}
	return retry
}

func (s *Service) Register(ctx context.Context, client string, req RegistrationRequest) (RegistrationResult, error) {
	email := auth.NormalizeEmail(req.Email)
	ipKey := auth.RateLimitKey(client)
	emailKey := auth.RateLimitKey(client, email)
	ipReserved := s.ipLimiter.Reserve(ipKey)
	emailReserved := s.emailLimiter.Reserve(emailKey)
	if !ipReserved || !emailReserved {
		return RegistrationResult{}, auth.ErrRateLimited
	}

	address, err := mail.ParseAddress(email)
	if err != nil || address.Address != email {
		return RegistrationResult{}, ErrInvalidEmail
	}
	if err := auth.ValidateNewPassword(req.Password); err != nil {
		return RegistrationResult{}, err
	}

	stored, err := s.repo.ChallengeByID(ctx, req.ChallengeID)
	if err != nil {
		return RegistrationResult{}, err
	}
	rawChallenge, err := hex.DecodeString(req.Challenge)
	if err != nil {
		return RegistrationResult{}, ErrInvalidChallenge
	}
	challengeHash := sha256.Sum256(rawChallenge)
	if subtle.ConstantTimeCompare(challengeHash[:], stored.ChallengeHash) != 1 {
		return RegistrationResult{}, ErrInvalidChallenge
	}
	now := s.now()
	if stored.ConsumedAt != nil || !stored.ExpiresAt.After(now) {
		return RegistrationResult{}, ErrInvalidChallenge
	}
	if err := VerifySolution(req.Challenge, req.Nonce, stored.Difficulty); err != nil {
		return RegistrationResult{}, err
	}
	if err := s.repo.ConsumeChallenge(ctx, stored.ID, stored.ChallengeHash, stored.Difficulty, now); err != nil {
		return RegistrationResult{}, err
	}

	passwordHash, err := auth.HashPasswordContext(ctx, req.Password)
	if err != nil {
		return RegistrationResult{}, err
	}
	sessionToken, sessionHash, err := auth.NewToken()
	if err != nil {
		return RegistrationResult{}, err
	}
	csrfToken, csrfHash, err := auth.NewToken()
	if err != nil {
		return RegistrationResult{}, err
	}
	expiresAt := s.now().Add(s.ttl)
	user, err := s.repo.CreateParticipantSession(ctx, email, passwordHash, sessionHash, csrfHash, expiresAt)
	if errors.Is(err, errAccountCreationConflict) {
		return RegistrationResult{}, ErrRegistrationUnavailable
	}
	if err != nil {
		return RegistrationResult{}, err
	}

	s.ipLimiter.Reset(ipKey)
	s.emailLimiter.Reset(emailKey)
	session := auth.LoginResult{
		User: user, SessionToken: sessionToken, CSRFToken: csrfToken,
		ExpiresAt: expiresAt, MaxAge: int(s.ttl.Seconds()),
	}
	return RegistrationResult{User: user, Session: session}, nil
}
