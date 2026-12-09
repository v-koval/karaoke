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
	passwordLimiter  *auth.RateLimiter
	adminLimiter     *auth.RateLimiter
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
	password := opts.Limits.Password
	if password.Limit <= 0 {
		password.Limit = 10
	}
	if password.Window <= 0 {
		password.Window = time.Hour
	}
	admin := opts.Limits.Admin
	if admin.Limit <= 0 {
		admin.Limit = 120
	}
	if admin.Window <= 0 {
		admin.Window = time.Minute
	}
	return &Service{
		repo: repo, ttl: ttl, now: now, difficulty: difficulty,
		challengeLimiter: auth.NewRateLimiter(challenge.Limit, challenge.Window, identityLimiterMaxKeys, now),
		ipLimiter:        auth.NewRateLimiter(registrationIP.Limit, registrationIP.Window, identityLimiterMaxKeys, now),
		emailLimiter:     auth.NewRateLimiter(registrationEmail.Limit, registrationEmail.Window, identityLimiterMaxKeys, now),
		passwordLimiter:  auth.NewRateLimiter(password.Limit, password.Window, identityLimiterMaxKeys, now),
		adminLimiter:     auth.NewRateLimiter(admin.Limit, admin.Window, identityLimiterMaxKeys, now),
	}
}

var _ API = (*Service)(nil)
var _ AccountAPI = (*Service)(nil)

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

	// Refund only this attempt's IP reservation: earlier failures from the
	// same client keep counting until their window passes, so a successful
	// registration cannot wipe the per-IP history (venues behind one NAT still
	// register freely, since each success costs nothing net).
	s.ipLimiter.Release(ipKey)
	s.emailLimiter.Reset(emailKey)
	session := auth.LoginResult{
		User: user, SessionToken: sessionToken, CSRFToken: csrfToken,
		ExpiresAt: expiresAt, MaxAge: int(s.ttl.Seconds()),
	}
	return RegistrationResult{User: user, Session: session}, nil
}

func (s *Service) PasswordRetryAfter(actorID, client string) time.Duration {
	return s.passwordLimiter.RetryAfter(auth.RateLimitKey(actorID, client))
}

func (s *Service) AdminRetryAfter(actorID string) time.Duration {
	return s.adminLimiter.RetryAfter(auth.RateLimitKey(actorID))
}

func (s *Service) ChangePassword(ctx context.Context, actor auth.User, client string, req ChangePasswordRequest) (RegistrationResult, error) {
	key := auth.RateLimitKey(actor.ID, client)
	if !s.passwordLimiter.Reserve(key) {
		return RegistrationResult{}, auth.ErrRateLimited
	}
	stored, err := s.repo.activeAccountByID(ctx, actor.ID)
	if errors.Is(err, ErrNotFound) {
		return RegistrationResult{}, auth.ErrInvalidCredentials
	}
	if err != nil {
		return RegistrationResult{}, err
	}
	if !stored.Active {
		return RegistrationResult{}, auth.ErrInvalidCredentials
	}
	verified, err := auth.VerifyPasswordContext(ctx, stored.PasswordHash, req.CurrentPassword)
	if err != nil {
		return RegistrationResult{}, err
	}
	if !verified {
		return RegistrationResult{}, auth.ErrInvalidCredentials
	}
	if err := auth.ValidateNewPassword(req.NewPassword); err != nil {
		return RegistrationResult{}, err
	}
	passwordHash, err := auth.HashPasswordContext(ctx, req.NewPassword)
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
	// Compute expiry only after password verification, hashing, and token
	// generation so a fresh session receives its full configured lifetime.
	expiresAt := s.now().Add(s.ttl)
	user, err := s.repo.RotatePasswordAndSession(ctx, actor.ID, passwordHash, stored.PasswordHash, stored.MustChangePassword, sessionHash, csrfHash, expiresAt)
	if err != nil {
		return RegistrationResult{}, err
	}
	s.passwordLimiter.Reset(key)
	session := auth.LoginResult{
		User: user, SessionToken: sessionToken, CSRFToken: csrfToken,
		ExpiresAt: expiresAt, MaxAge: int(s.ttl.Seconds()),
	}
	return RegistrationResult{User: user, Session: session}, nil
}

func (s *Service) ListParticipants(ctx context.Context, actor auth.User) ([]ParticipantAccount, error) {
	if actor.Role != auth.RoleAdmin {
		return nil, ErrForbidden
	}
	key := auth.RateLimitKey(actor.ID)
	if !s.adminLimiter.Reserve(key) {
		return nil, auth.ErrRateLimited
	}
	accounts, err := s.repo.ListParticipants(ctx)
	if err != nil {
		return nil, err
	}
	s.adminLimiter.Reset(key)
	return accounts, nil
}

func (s *Service) SetParticipantActive(ctx context.Context, actor auth.User, id string, active bool) error {
	if actor.Role != auth.RoleAdmin || (!active && actor.ID == id) {
		return ErrForbidden
	}
	if !validChallengeID(id) {
		return ErrNotFound
	}
	key := auth.RateLimitKey(actor.ID)
	if !s.adminLimiter.Reserve(key) {
		return auth.ErrRateLimited
	}
	if err := s.repo.SetParticipantActiveAndRevoke(ctx, id, active); err != nil {
		return err
	}
	s.adminLimiter.Reset(key)
	return nil
}

func (s *Service) ResetParticipantPassword(ctx context.Context, actor auth.User, id, temporaryPassword string) (string, error) {
	if actor.Role != auth.RoleAdmin {
		return "", ErrForbidden
	}
	if !validChallengeID(id) {
		return "", ErrNotFound
	}
	if err := auth.ValidateNewPassword(temporaryPassword); err != nil {
		return "", err
	}
	key := auth.RateLimitKey(actor.ID)
	if !s.adminLimiter.Reserve(key) {
		return "", auth.ErrRateLimited
	}
	passwordHash, err := auth.HashPasswordContext(ctx, temporaryPassword)
	if err != nil {
		return "", err
	}
	if err := s.repo.ResetParticipantAndRevoke(ctx, id, passwordHash); err != nil {
		return "", err
	}
	s.adminLimiter.Reset(key)
	return temporaryPassword, nil
}
