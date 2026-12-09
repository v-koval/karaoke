package identity

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"karaoke/internal/auth"
)

func serviceRegistration(t *testing.T, svc *Service, email, client string) RegistrationRequest {
	t.Helper()
	challenge, err := svc.IssueChallenge(context.Background(), client)
	if err != nil {
		t.Fatal(err)
	}
	return RegistrationRequest{
		Email: email, Password: "service-password-12", ChallengeID: challenge.ID,
		Challenge: challenge.Challenge, Nonce: solveForTest(t, challenge.Challenge, challenge.Difficulty),
	}
}

func TestServiceRegistrationReturnsSafeUserAndSessionMetadata(t *testing.T) {
	svc := NewService(NewRepository(testPool(t)), Options{TTL: 90 * time.Minute, Difficulty: 18})
	req := serviceRegistration(t, svc, " Service@Example.com ", "192.0.2.20")
	result, err := svc.Register(context.Background(), "192.0.2.20", req)
	if err != nil {
		t.Fatal(err)
	}
	if result.User.ID == "" || result.User.Email != "service@example.com" || result.User.Role != auth.RoleParticipant || result.User.MustChangePassword {
		t.Fatalf("user: %+v", result.User)
	}
	if result.Session.User != result.User || result.Session.SessionToken == "" || result.Session.CSRFToken == "" ||
		result.Session.SessionToken == result.Session.CSRFToken || result.Session.MaxAge != 5400 {
		t.Fatalf("session: %+v", result.Session)
	}
	if got := time.Until(result.Session.ExpiresAt); got < 89*time.Minute || got > 91*time.Minute {
		t.Fatalf("session expiry: %v", got)
	}
}

func TestServiceRegistrationConflictIsGeneric(t *testing.T) {
	svc := NewService(NewRepository(testPool(t)), Options{TTL: time.Hour, Difficulty: 18})
	first := serviceRegistration(t, svc, "service-duplicate@example.com", "192.0.2.21")
	if _, err := svc.Register(context.Background(), "192.0.2.21", first); err != nil {
		t.Fatal(err)
	}
	second := serviceRegistration(t, svc, " Service-Duplicate@Example.com ", "192.0.2.21")
	if _, err := svc.Register(context.Background(), "192.0.2.21", second); !errors.Is(err, ErrRegistrationUnavailable) {
		t.Fatalf("duplicate error: %v", err)
	}
	if _, err := svc.Register(context.Background(), "192.0.2.21", second); !errors.Is(err, ErrInvalidChallenge) {
		t.Fatalf("consumed challenge error: %v", err)
	}
}

func TestRegistrationSuccessDoesNotClearIPFailures(t *testing.T) {
	limits := auth.RateLimits{
		Challenge:         auth.RatePolicy{Limit: 10, Window: time.Hour},
		RegistrationIP:    auth.RatePolicy{Limit: 3, Window: time.Hour},
		RegistrationEmail: auth.RatePolicy{Limit: 5, Window: time.Hour},
	}
	svc := NewService(NewRepository(testPool(t)), Options{TTL: time.Hour, Difficulty: 18, Limits: limits})
	const client = "192.0.2.23"
	fail := func(email string) error {
		_, err := svc.Register(context.Background(), client, RegistrationRequest{Email: email, Password: "service-password-12"})
		return err
	}
	for _, email := range []string{"not-an-email-1", "not-an-email-2"} {
		if err := fail(email); !errors.Is(err, ErrInvalidEmail) {
			t.Fatalf("failure %s: %v", email, err)
		}
	}
	req := serviceRegistration(t, svc, "ip-success@example.com", client)
	if _, err := svc.Register(context.Background(), client, req); err != nil {
		t.Fatalf("successful registration: %v", err)
	}
	// The success refunds only its own attempt: two earlier failures still
	// count, so one more failure reaches the limit of three.
	if err := fail("not-an-email-3"); !errors.Is(err, ErrInvalidEmail) {
		t.Fatalf("third failure: %v", err)
	}
	if err := fail("not-an-email-4"); !errors.Is(err, auth.ErrRateLimited) {
		t.Fatalf("after success plus failures the IP must be limited, got %v", err)
	}
	if retry := svc.RegistrationRetryAfter(client, "not-an-email-4"); retry <= 0 {
		t.Fatalf("retry-after: %v", retry)
	}
}

func TestSuccessfulRegistrationReleasesIPAndResetsEmailLimit(t *testing.T) {
	limits := auth.RateLimits{
		Challenge:         auth.RatePolicy{Limit: 10, Window: time.Hour},
		RegistrationIP:    auth.RatePolicy{Limit: 1, Window: time.Hour},
		RegistrationEmail: auth.RatePolicy{Limit: 1, Window: time.Hour},
	}
	svc := NewService(NewRepository(testPool(t)), Options{TTL: time.Hour, Difficulty: 18, Limits: limits})
	for _, email := range []string{"reset-one@example.com", "reset-two@example.com"} {
		req := serviceRegistration(t, svc, email, "192.0.2.22")
		if _, err := svc.Register(context.Background(), "192.0.2.22", req); err != nil {
			t.Fatalf("register %s: %v", email, err)
		}
	}
}

func TestRegistrationSessionExpiryUsesFreshIssuanceTime(t *testing.T) {
	pool := testPool(t)
	repo := NewRepository(pool)
	start := time.Now().UTC().Truncate(time.Microsecond)
	current := start
	var reads []time.Time
	now := func() time.Time {
		current = current.Add(2 * time.Second)
		reads = append(reads, current)
		return current
	}
	svc := NewService(repo, Options{TTL: time.Second, Now: now, Difficulty: 18})
	req := serviceRegistration(t, svc, "fresh-session-expiry@example.com", "192.0.2.23")
	result, err := svc.Register(context.Background(), "192.0.2.23", req)
	if err != nil {
		t.Fatal(err)
	}
	// The final read issues the session after Argon2/token work; the preceding
	// read is the last pre-issuance read (including limiter clock reads). Their
	// separation exceeds the TTL, so reusing the earlier read expires the session.
	if len(reads) < 2 {
		t.Fatalf("clock reads=%v, want at least pre-issuance and issuance reads", reads)
	}
	issuedAt := reads[len(reads)-1]
	preIssuanceAt := reads[len(reads)-2]
	if issuedAt.Sub(preIssuanceAt) <= time.Second {
		t.Fatalf("issuance reads %v then %v are not separated beyond TTL", preIssuanceAt, issuedAt)
	}
	wantExpiry := issuedAt.Add(time.Second)
	if !result.Session.ExpiresAt.Equal(wantExpiry) || !result.Session.ExpiresAt.After(issuedAt) {
		t.Fatalf("returned expiry=%v, issuance=%v, want=%v", result.Session.ExpiresAt, issuedAt, wantExpiry)
	}
	authRepo := auth.NewRepository(pool)
	stored, err := authRepo.SessionByTokenHash(context.Background(), auth.HashToken(result.Session.SessionToken))
	if err != nil {
		t.Fatal(err)
	}
	if !stored.ExpiresAt.Equal(result.Session.ExpiresAt) || !stored.ExpiresAt.After(issuedAt) {
		t.Fatalf("persisted expiry=%v, returned=%v, issuance=%v", stored.ExpiresAt, result.Session.ExpiresAt, issuedAt)
	}
	authSvc := auth.NewService(authRepo, auth.Options{TTL: time.Second, Now: func() time.Time { return issuedAt }})
	principal, err := authSvc.Authenticate(context.Background(), result.Session.SessionToken)
	if err != nil || principal.User.Email != "fresh-session-expiry@example.com" {
		t.Fatalf("session invalid at issuance: principal=%+v err=%v", principal, err)
	}
}

func TestCreateParticipantSessionRollsBackUserOnSessionFailure(t *testing.T) {
	pool := testPool(t)
	repo := NewRepository(pool)
	email := "rollback-registration@example.com"
	_, err := repo.CreateParticipantSession(context.Background(), email, "unused-password-hash",
		[]byte("short"), make([]byte, 32), time.Now().Add(time.Hour))
	if err == nil {
		t.Fatal("invalid session token hash unexpectedly succeeded")
	}
	var ignored string
	err = pool.QueryRow(context.Background(), `SELECT email FROM users WHERE lower(email) = lower($1)`, email).Scan(&ignored)
	if !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("user insert was not rolled back: %v", err)
	}
}
