# Catalog and Participants Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Add self-registered participant accounts, a secure latest-package catalog, favorites/history, participant playback, and participant administration to the existing single-venue Karaoke monolith.

**Architecture:** Extend the current Go modular monolith with focused `identity`, `catalog`, and `library` modules and the React app with participant/admin screens. Keep every staff authorization check, immutable package format, Python worker path, and existing signed-storage flow intact; participant media is signed only from a server-selected latest package.

**Tech Stack:** Go 1.26, PostgreSQL 16/pgx/Goose, React 19/TypeScript/Vite, MinIO signed GET, Argon2id, SHA-256 proof-of-work in a Web Worker via pinned `hash-wasm`, Vitest, Playwright, Node 22.

---

## Implementation constraints

- Work in a new `feat/catalog-participants` worktree based on commit `50de727`; do not implement on `chore/project-baseline`.
- Every task follows RED → verified failure → minimal GREEN → regression check → commit. Do not weaken an existing assertion to make a test pass.
- Keep `auth.RequireEditor`, all staff service-level authorization, package v1/v2 verification, and worker signing scope unchanged.
- Never return participant-facing storage keys, manifests, revisions, render hashes, SoundFonts, sources, working stems, ZIPs, or another user's library rows.
- Use `KARAOKE_TEST_DATABASE_URL` and `KARAOKE_TEST_S3_ENDPOINT` for integration tests. Tests create and drop only their own uniquely named scratch databases/buckets.
- Frontend verification uses Node 22, never the host Node 24. No external CAPTCHA, email service, AI API, breach-password service, media, email, or song title is contacted.
- Commit trailers for this implementation include `Co-Authored-By: Kimi Code <noreply@anthropic.com>`.

## File structure

- `migrations/000008_participant_role.sql`, `000009_participant_library.sql`: additive role/account/library/challenge schema and indexes.
- `internal/auth`: participant-aware session principal, exact forced-password gate, shared cookies, configurable limiter, trusted client IP.
- `internal/identity/{model,challenge,repository,service,handler,janitor}.go`: registration, PoW, password lifecycle, participant admin.
- `internal/catalog/{model,cursor,repository,service,handler}.go`: safe latest-package projection, search/filter/sort/keyset pagination, player descriptor.
- `internal/library/{model,repository,service,handler}.go`: actor-scoped favorites and history.
- `internal/packages/participant.go`: narrow two-file signer for one already server-resolved package.
- `web/src/auth`: registration/PoW/password-change UI and API; `web/src/catalog`: hybrid catalog; `web/src/participants`: admin management; `web/src/packages`: shared playback and participant wrapper.
- `web/e2e`: mocked participant role/security flows and real-stack registration/catalog/playback/republish acceptance.
- `deploy/docker-compose.yml`, `.env.example`, `docs/operations.md`, `README.md`: trusted-proxy, HTTPS, rate-limit, migration, backup, and participant operations.

## Task map

1. Participant/library migrations and guarded down.
2. Participant-aware sessions, password policy, and forced-change middleware.
3. Trusted client IP and configurable rolling rate limits.
4. One-time persisted PoW challenges.
5. Registration with generic failures and session issuance.
6. Password change/reset and transactional participant administration.
7. Latest-package catalog query and keyset pagination.
8. Favorites/history persistence and routes.
9. Participant player descriptor and exact two-file signing.
10. Frontend identity API, PoW worker, registration, and password gate.
11. Hybrid catalog, favorites, and history UI.
12. Shared participant/staff playback integration.
13. Participant administration UI.
14. Internet deployment configuration and operations documentation.
15. Mocked and real full-stack acceptance plus whole-branch regression.

### Task 1: Participant/library migrations and guarded down

**Files:**

- Create: `migrations/000008_participant_role.sql`
- Create: `migrations/000009_participant_library.sql`
- Create: `internal/database/participant_migration_test.go`

- [ ] **Step 1: Write the failing migration test**

Create `internal/database/participant_migration_test.go`:

```go
package database

import (
    "context"
    "crypto/rand"
    "database/sql"
    "encoding/hex"
    "errors"
    "net/url"
    "os"
    "strings"
    "testing"

    "github.com/jackc/pgx/v5/pgconn"
    _ "github.com/jackc/pgx/v5/stdlib"
    "github.com/pressly/goose/v3"
    "karaoke/migrations"
)

func migrationDB(t *testing.T, version int64) (*sql.DB, string) {
    t.Helper()
    base := os.Getenv("KARAOKE_TEST_DATABASE_URL")
    if base == "" { t.Skip("KARAOKE_TEST_DATABASE_URL is not set") }
    ctx := context.Background()
    admin, err := sql.Open("pgx", base)
    if err != nil { t.Fatal(err) }
    raw := make([]byte, 6)
    if _, err = rand.Read(raw); err != nil { t.Fatal(err) }
    name := "karaoke_migration_" + hex.EncodeToString(raw)
    if _, err = admin.ExecContext(ctx, "CREATE DATABASE "+name); err != nil { t.Fatal(err) }
    u, err := url.Parse(base)
    if err != nil { t.Fatal(err) }
    u.Path = "/" + name
    db, err := sql.Open("pgx", u.String())
    if err != nil { t.Fatal(err) }
    t.Cleanup(func() {
        db.Close()
        _, _ = admin.ExecContext(context.Background(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
        admin.Close()
    })
    goose.SetBaseFS(migrations.FS)
    if err := goose.SetDialect("postgres"); err != nil { t.Fatal(err) }
    if err := goose.UpToContext(ctx, db, ".", version); err != nil { t.Fatal(err) }
    return db, u.String()
}

func TestParticipantMigrationPreservesStaffAndGuardsLibraryData(t *testing.T) {
    db, _ := migrationDB(t, 7)
    ctx := context.Background()
    var staffID string
    err := db.QueryRowContext(ctx, `INSERT INTO users(email,password_hash,role)
        VALUES('staff@migration.test','hash','editor') RETURNING id::text`).Scan(&staffID)
    if err != nil { t.Fatal(err) }
    if _, err := db.ExecContext(ctx, `INSERT INTO sessions(user_id,token_hash,csrf_hash,expires_at)
        VALUES($1::uuid,decode(repeat('01',32),'hex'),decode(repeat('02',32),'hex'),now()+interval '1 hour')`, staffID); err != nil { t.Fatal(err) }
    if err := goose.UpContext(ctx, db, "."); err != nil { t.Fatal(err) }
    var survivingSessions int
    if err := db.QueryRowContext(ctx, `SELECT count(*) FROM sessions WHERE user_id=$1::uuid`, staffID).Scan(&survivingSessions); err != nil || survivingSessions != 1 {
        t.Fatalf("staff sessions=%d err=%v", survivingSessions, err)
    }

    var participantID string
    err = db.QueryRowContext(ctx, `INSERT INTO users(email,password_hash,role)
        VALUES('person@migration.test','hash','participant') RETURNING id::text,must_change_password`).Scan(&participantID, new(bool))
    if err != nil { t.Fatal(err) }
    for _, table := range []string{"registration_challenges", "favorites", "history"} {
        var exists bool
        if err := db.QueryRowContext(ctx, `SELECT to_regclass($1) IS NOT NULL`, table).Scan(&exists); err != nil || !exists {
            t.Fatalf("%s: exists=%v err=%v", table, exists, err)
        }
    }

    err = goose.DownContext(ctx, db, ".")
    var pgErr *pgconn.PgError
    if !errors.As(err, &pgErr) || pgErr.Code != "P0001" || !strings.Contains(pgErr.Message, "participant or library data exists") {
        t.Fatalf("participant down guard: %v", err)
    }
    if _, err := db.ExecContext(ctx, `DELETE FROM users WHERE id=$1::uuid`, participantID); err != nil { t.Fatal(err) }

    var productionID string
    if err := db.QueryRowContext(ctx, `INSERT INTO productions(title,language,created_by)
        VALUES('Guard','en',$1::uuid) RETURNING id::text`, staffID).Scan(&productionID); err != nil { t.Fatal(err) }
    if _, err := db.ExecContext(ctx, `INSERT INTO favorites(user_id,production_id) VALUES($1::uuid,$2::uuid)`, staffID, productionID); err != nil { t.Fatal(err) }
    err = goose.DownContext(ctx, db, ".")
    if !errors.As(err, &pgErr) || pgErr.Code != "P0001" { t.Fatalf("favorite down guard: %v", err) }

    if _, err := db.ExecContext(ctx, `DELETE FROM favorites WHERE user_id=$1::uuid`, staffID); err != nil { t.Fatal(err) }
    if err := goose.DownContext(ctx, db, "."); err != nil { t.Fatal(err) } // migration 9
    if err := goose.DownContext(ctx, db, "."); err != nil { t.Fatal(err) } // migration 8 keeps enum value
    var roleExists bool
    if err := db.QueryRowContext(ctx, `SELECT EXISTS(
        SELECT 1 FROM pg_enum e JOIN pg_type ty ON ty.oid=e.enumtypid
        WHERE ty.typname='user_role' AND e.enumlabel='participant')`).Scan(&roleExists); err != nil || !roleExists {
        t.Fatalf("participant enum must remain: exists=%v err=%v", roleExists, err)
    }
}
```

- [ ] **Step 2: Run the test and verify RED**

Run:

```bash
KARAOKE_TEST_DATABASE_URL='postgres://karaoke:karaoke@127.0.0.1:15433/karaoke?sslmode=disable' go test ./internal/database -run TestParticipantMigrationPreservesStaffAndGuardsLibraryData -v
```

Expected: FAIL inserting role `participant`; migrations 8/9 do not exist.

- [ ] **Step 3: Add the enum-only nontransactional migration**

Create `migrations/000008_participant_role.sql`:

```sql
-- +goose Up
-- +goose NO TRANSACTION
ALTER TYPE user_role ADD VALUE IF NOT EXISTS 'participant';

-- +goose Down
-- +goose StatementBegin
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM users WHERE role = 'participant') THEN
    RAISE EXCEPTION 'cannot downgrade while participant or library data exists';
  END IF;
END $$;
-- +goose StatementEnd
-- PostgreSQL enum values are not removed. This down is intentionally a guarded no-op.
```

- [ ] **Step 4: Add account, challenge, library, and search schema**

Create `migrations/000009_participant_library.sql`:

```sql
-- +goose Up
CREATE EXTENSION IF NOT EXISTS pg_trgm;
ALTER TABLE users ADD COLUMN must_change_password boolean NOT NULL DEFAULT false;

CREATE TABLE registration_challenges (
  id uuid PRIMARY KEY,
  challenge_hash bytea NOT NULL UNIQUE CHECK (octet_length(challenge_hash) = 32),
  difficulty smallint NOT NULL CHECK (difficulty BETWEEN 18 AND 24),
  expires_at timestamptz NOT NULL,
  consumed_at timestamptz,
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX registration_challenges_cleanup_idx
  ON registration_challenges (expires_at, consumed_at);

CREATE TABLE favorites (
  user_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  production_id uuid NOT NULL REFERENCES productions(id) ON DELETE CASCADE,
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (user_id, production_id)
);
CREATE INDEX favorites_user_created_idx
  ON favorites (user_id, created_at DESC, production_id);

CREATE TABLE history (
  user_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  production_id uuid NOT NULL REFERENCES productions(id) ON DELETE CASCADE,
  last_opened_at timestamptz NOT NULL,
  PRIMARY KEY (user_id, production_id)
);
CREATE INDEX history_user_opened_idx
  ON history (user_id, last_opened_at DESC, production_id);

CREATE INDEX packages_latest_idx ON packages (production_id, created_at DESC, id DESC);
CREATE INDEX productions_title_trgm_idx ON productions USING gin (lower(title) gin_trgm_ops);
CREATE INDEX productions_artist_trgm_idx ON productions USING gin (lower(artist) gin_trgm_ops);

-- +goose Down
-- +goose StatementBegin
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM users WHERE role = 'participant')
     OR EXISTS (SELECT 1 FROM favorites)
     OR EXISTS (SELECT 1 FROM history) THEN
    RAISE EXCEPTION 'cannot downgrade while participant or library data exists';
  END IF;
END $$;
-- +goose StatementEnd
DROP INDEX productions_artist_trgm_idx;
DROP INDEX productions_title_trgm_idx;
DROP INDEX packages_latest_idx;
DROP TABLE history;
DROP TABLE favorites;
DROP TABLE registration_challenges;
ALTER TABLE users DROP COLUMN must_change_password;
-- Keep pg_trgm: IF NOT EXISTS does not prove this migration created it.
```

- [ ] **Step 5: Verify GREEN and existing migration compatibility**

Run the Step 2 command, then:

```bash
go test ./internal/packages -run TestMigration -v
```

Expected: the new migration test PASSes; existing package migration tests remain PASS when DB/S3 integration variables are present, or skip explicitly when absent.

- [ ] **Step 6: Commit**

```bash
git add migrations/000008_participant_role.sql migrations/000009_participant_library.sql internal/database/participant_migration_test.go
git commit -m "feat: add participant and library schema" -m "Co-Authored-By: Kimi Code <noreply@anthropic.com>"
```

### Task 2: Participant-aware sessions, password policy, and forced-change middleware

**Files:**

- Modify: `internal/auth/service.go`
- Modify: `internal/auth/repository.go`
- Modify: `internal/auth/middleware.go`
- Modify: `internal/auth/handler.go`
- Modify: `internal/auth/password.go`
- Modify: `internal/auth/service_test.go`
- Modify: `internal/auth/handler_test.go`
- Modify: `internal/auth/password_test.go`
- Modify: `internal/auth/repository_integration_test.go`

- [ ] **Step 1: Add failing participant, disabled-session, and password-gate tests**

Append to `internal/auth/handler_test.go` and register `GET /v1/catalog` with `RequireUser` plus a dummy `POST /v1/auth/password/change` in `newHarness`:

```go
func TestParticipantRolesAndForcedPasswordGate(t *testing.T) {
    h := newHarness(t)
    participant := h.st.addUser("participant@example.com", RoleParticipant, true)
    temporary := h.st.addUser("temporary@example.com", RoleParticipant, true)
    temporary.MustChangePassword = true
    h.st.users[temporary.Email] = temporary

    p := h.login(participant.Email)
    if w := h.do("GET", "/v1/auth/me", "", nil, p.session); w.Code != 200 ||
        !strings.Contains(w.Body.String(), `"must_change_password":false`) {
        t.Fatalf("participant me: %d %s", w.Code, w.Body)
    }
    if w := h.do("GET", "/v1/catalog", "", nil, p.session); w.Code != 204 { t.Fatalf("catalog: %d", w.Code) }
    if w := h.do("GET", "/v1/productions", "", nil, p.session); w.Code != 403 { t.Fatalf("staff gate: %d", w.Code) }

    temp := h.login(temporary.Email)
    if w := h.do("GET", "/v1/catalog", "", nil, temp.session); w.Code != 403 ||
        !strings.Contains(w.Body.String(), `"password_change_required"`) {
        t.Fatalf("password gate: %d %s", w.Code, w.Body)
    }
    if w := h.do("GET", "/v1/auth/me", "", nil, temp.session); w.Code != 200 { t.Fatalf("me must stay available: %d", w.Code) }
    hdr := map[string]string{"X-CSRF-Token": temp.csrf.Value}
    if w := h.do("POST", "/v1/auth/password/change", `{}`, hdr, temp.session, temp.csrf); w.Code != 204 {
        t.Fatalf("password change must stay available: %d %s", w.Code, w.Body)
    }
    if w := h.do("POST", "/v1/productions", `{}`, hdr, temp.session, temp.csrf); w.Code != 403 ||
        !strings.Contains(w.Body.String(), `"password_change_required"`) {
        t.Fatalf("gate must run before staff role check: %d %s", w.Code, w.Body)
    }
}

func TestExistingSessionForDisabledAccount(t *testing.T) {
    h := newHarness(t)
    u := h.st.addUser("disable-me@example.com", RoleParticipant, true)
    s := h.login(u.Email)
    u.Active = false
    h.st.users[u.Email] = u
    for token, session := range h.st.sessions {
        if session.ID == u.ID { session.Active = false; h.st.sessions[token] = session }
    }
    w := h.do("GET", "/v1/auth/me", "", nil, s.session)
    if w.Code != 403 || !strings.Contains(w.Body.String(), `"account_disabled"`) {
        t.Fatalf("disabled session: %d %s", w.Code, w.Body)
    }
}
```

Append password boundary tests to `internal/auth/password_test.go`:

```go
func TestValidateNewPasswordUsesCharacters(t *testing.T) {
    for _, valid := range []string{strings.Repeat("a", 12), strings.Repeat("ё", 12), strings.Repeat("🔐", 128)} {
        if err := ValidateNewPassword(valid); err != nil { t.Fatalf("valid password: %v", err) }
    }
    for _, invalid := range []string{strings.Repeat("a", 11), strings.Repeat("ё", 11), strings.Repeat("a", 129), strings.Repeat("🔐", 129)} {
        if !errors.Is(ValidateNewPassword(invalid), ErrPasswordLength) { t.Fatalf("expected length error for %q", invalid) }
    }
}
```

- [ ] **Step 2: Verify RED**

Run:

```bash
go test ./internal/auth -run 'TestParticipantRolesAndForcedPasswordGate|TestExistingSessionForDisabledAccount|TestValidateNewPasswordUsesCharacters' -v
```

Expected: compilation fails because `RoleParticipant`, `RequireUser`, `ErrPasswordLength`, and `ValidateNewPassword` are undefined.

- [ ] **Step 3: Add the safe principal fields and shared password policy**

In `internal/auth/service.go`, add exactly:

```go
const RoleParticipant = "participant"

var ErrAccountDisabled = errors.New("auth: account disabled")

type User struct {
    ID                string `json:"id"`
    Email             string `json:"email"`
    Role              string `json:"role"`
    MustChangePassword bool   `json:"must_change_password"`
}
```

Keep `UserRecord` and `SessionRecord` embedding `User`; no identity-administration methods are added to `auth.Store`. In `Authenticate`, after expiry validation, return `ErrAccountDisabled` when `!rec.Active`; keep unknown/expired sessions as `ErrUnauthenticated` and keep disabled login failures as `ErrInvalidCredentials`.

In `internal/auth/password.go`, add:

```go
var ErrPasswordLength = errors.New("auth: password must contain 12-128 characters")

func ValidateNewPassword(password string) error {
    n := utf8.RuneCountInString(password)
    if n < 12 || n > 128 { return ErrPasswordLength }
    return nil
}
```

Import `unicode/utf8`. Replace BootstrapAdmin's byte-length-only check with `ValidateNewPassword`; do not add policy checks to `VerifyPasswordContext` or rehash existing staff passwords.

- [ ] **Step 4: Persist fresh password state and add exact middleware gates**

Add `u.must_change_password` to every user/session SELECT and scan in `internal/auth/repository.go`, including `CreateAdminIfNone` result reads. Add an integration assertion that a user's changed flag is observed through a newly created session without changing `auth.Store`.

In `internal/auth/middleware.go`, add:

```go
func RequireUser(next http.Handler) http.Handler {
    return RequireRole(RoleAdmin, RoleEditor, RoleParticipant)(next)
}

func passwordGateAllowed(method, path string) bool {
    return (method == http.MethodGet && path == "/v1/auth/me") ||
        (method == http.MethodPost && (path == "/v1/auth/logout" || path == "/v1/auth/password/change"))
}
```

In `Service.Middleware`, map `ErrAccountDisabled` to `403 account_disabled`. After authentication and before CSRF/route dispatch, reject a principal with `User.MustChangePassword` unless `passwordGateAllowed(r.Method, r.URL.Path)`; respond `403 password_change_required`. Keep CSRF checks on logout/password change and leave `/internal`, `/healthz`, and anonymous registration/challenge behavior outside this authenticated gate.

In `internal/auth/handler.go`, wrap `me` and `logout` with `RequireUser`, not `RequireEditor`.

- [ ] **Step 5: Verify GREEN and all staff authorization regressions**

Run:

```bash
go test ./internal/auth -count=1
go test ./internal/httpapi ./internal/packages ./internal/productions ./internal/revisions ./internal/jobs -count=1
```

Expected: all PASS. Existing participant-denied staff tests still return 403; existing admin/editor me/login/logout behavior remains intact.

- [ ] **Step 6: Commit**

```bash
git add internal/auth
git commit -m "feat: add participant session boundaries" -m "Co-Authored-By: Kimi Code <noreply@anthropic.com>"
```

### Task 3: Trusted client IP and configurable rolling rate limits

**Files:**

- Create: `internal/auth/client_ip.go`
- Create: `internal/auth/client_ip_test.go`
- Create: `internal/auth/rate_limit.go`
- Create: `internal/auth/rate_limit_test.go`
- Modify: `internal/auth/service.go`
- Modify: `internal/auth/handler.go`
- Modify: `internal/config/config.go`
- Modify: `internal/config/config_test.go`
- Modify: `cmd/api/main.go`

- [ ] **Step 1: Write failing trusted-proxy and limiter tests**

Create `internal/auth/client_ip_test.go`:

```go
package auth

import (
    "net/http/httptest"
    "net/netip"
    "testing"
)

func TestClientIPTrustsOnlyConfiguredProxyHops(t *testing.T) {
    resolver := NewClientIPResolver([]netip.Prefix{
        netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("2001:db8::/32"),
    })
    for _, tc := range []struct{ name, remote, xff, forwarded, want string }{
        {"direct spoof ignored", "192.0.2.10:1234", "203.0.113.99", "", "192.0.2.10"},
        {"one trusted hop", "10.0.0.2:1234", "203.0.113.99", "", "203.0.113.99"},
        {"right to left untrusted boundary", "10.0.0.2:1234", "198.51.100.8, 192.0.2.20", "", "192.0.2.20"},
        {"all trusted", "10.0.0.2:1234", "203.0.113.99, 10.1.2.3", "", "203.0.113.99"},
        {"malformed fails closed", "10.0.0.2:1234", "not-an-ip", "", "10.0.0.2"},
        {"Forwarded ignored", "10.0.0.2:1234", "", "for=203.0.113.99", "10.0.0.2"},
    } {
        t.Run(tc.name, func(t *testing.T) {
            r := httptest.NewRequest("POST", "/v1/auth/login", nil)
            r.RemoteAddr = tc.remote
            r.Header.Set("X-Forwarded-For", tc.xff)
            r.Header.Set("Forwarded", tc.forwarded)
            if got := resolver.ClientIP(r); got != tc.want { t.Fatalf("got %s want %s", got, tc.want) }
        })
    }
}
```

Create `internal/auth/rate_limit_test.go` with a fixed clock and prove atomic reservations, independent IP/email dimensions, computed retry, reset only on complete success, bounded keys, and concurrent sixth-attempt rejection:

```go
func TestRateLimiterRetryAndReset(t *testing.T) {
    now := time.Unix(1000, 0)
    l := NewRateLimiter(2, time.Minute, 10, func() time.Time { return now })
    key := RateLimitKey("192.0.2.1", "person@example.com")
    if !l.Reserve(key) || !l.Reserve(key) { t.Fatal("first two attempts must pass") }
    if l.Reserve(key) { t.Fatal("third concurrent attempt must fail") }
    if got := l.RetryAfter(key); got != time.Minute { t.Fatalf("retry=%s", got) }
    now = now.Add(30 * time.Second)
    if got := l.RetryAfter(key); got != 30*time.Second { t.Fatalf("retry=%s", got) }
    l.Reset(key)
    if !l.Reserve(key) { t.Fatal("successful workflow resets its key") }
}

func TestRateLimiterConcurrentReservation(t *testing.T) {
    l := NewRateLimiter(5, time.Minute, 10, time.Now)
    var admitted atomic.Int32
    var wg sync.WaitGroup
    for i := 0; i < 20; i++ {
        wg.Add(1)
        go func() { defer wg.Done(); if l.Reserve("same") { admitted.Add(1) } }()
    }
    wg.Wait()
    if admitted.Load() != 5 { t.Fatalf("admitted=%d", admitted.Load()) }
}
```

Add config cases for `TRUSTED_PROXIES`, `REGISTRATION_POW_DIFFICULTY` values 18/20/24 and invalid 17/25, plus valid `RATE_LIMIT_LOGIN=5/1m`, `RATE_LIMIT_LOGIN_IP=30/1m`, `RATE_LIMIT_CHALLENGE=30/1h`, `RATE_LIMIT_REGISTRATION_IP=20/1h`, `RATE_LIMIT_REGISTRATION_EMAIL=5/24h`, `RATE_LIMIT_PASSWORD=10/1h`, `RATE_LIMIT_ADMIN=120/1m` and malformed/negative policies.

- [ ] **Step 2: Verify RED**

Run:

```bash
go test ./internal/auth ./internal/config -run 'TestClientIP|TestRateLimiter|TestLoad' -v
```

Expected: compilation fails on the new resolver/limiter/rate configuration API.

- [ ] **Step 3: Implement strict client IP resolution**

Create `internal/auth/client_ip.go`:

```go
package auth

import (
    "net"
    "net/http"
    "net/netip"
    "strings"
)

type ClientIPResolver struct{ trusted []netip.Prefix }

func NewClientIPResolver(trusted []netip.Prefix) *ClientIPResolver {
    return &ClientIPResolver{trusted: append([]netip.Prefix(nil), trusted...)}
}

func (r *ClientIPResolver) isTrusted(ip netip.Addr) bool {
    for _, prefix := range r.trusted { if prefix.Contains(ip) { return true } }
    return false
}

func remoteIP(remote string) (netip.Addr, bool) {
    if host, _, err := net.SplitHostPort(remote); err == nil {
        ip, err := netip.ParseAddr(host); return ip, err == nil
    }
    ip, err := netip.ParseAddr(remote); return ip, err == nil
}

func (r *ClientIPResolver) ClientIP(req *http.Request) string {
    current, ok := remoteIP(req.RemoteAddr)
    if !ok { return "unknown" }
    if !r.isTrusted(current) || req.Header.Get("X-Forwarded-For") == "" { return current.String() }
    parts := strings.Split(req.Header.Get("X-Forwarded-For"), ",")
    hops := make([]netip.Addr, len(parts))
    for i, part := range parts {
        ip, err := netip.ParseAddr(strings.TrimSpace(part))
        if err != nil { return current.String() }
        hops[i] = ip
    }
    for i := len(hops)-1; i >= 0 && r.isTrusted(current); i-- { current = hops[i] }
    return current.String()
}
```

`Forwarded` remains deliberately unsupported. Replace the handler's socket-only `clientIP` call with the injected resolver; default to an empty trust list.

- [ ] **Step 4: Generalize the existing limiter without weakening reservation semantics**

Move the current limiter implementation from `service.go` to `rate_limit.go`, rename it `RateLimiter`, and export this API:

```go
type RatePolicy struct { Limit int; Window time.Duration }

type RateLimits struct {
    Login, LoginIP, Challenge, RegistrationIP, RegistrationEmail, Password, Admin RatePolicy
}

func NewRateLimiter(limit int, window time.Duration, maxKeys int, now func() time.Time) *RateLimiter
func RateLimitKey(parts ...string) string // SHA-256 of parts joined by NUL
func (l *RateLimiter) Reserve(key string) bool
func (l *RateLimiter) Reset(key string)
func (l *RateLimiter) RetryAfter(key string) time.Duration
```

`RetryAfter` rounds up to at least one second from the oldest active reservation. Preserve pre-DB reservation, the rolling window, full sweeps, 10,000-key bound, and reset only after successful session creation. Add a separate login-IP limiter to `auth.Service`; reserve both `RateLimitKey(client)` and `RateLimitKey(client, normalizedEmail)`, and reset both only on successful login. Return the larger applicable retry in HTTP `Retry-After` rather than hardcoded 60.

- [ ] **Step 5: Parse and wire configuration**

Add to `config.Config`:

```go
TrustedProxies []netip.Prefix
RegistrationPoWDifficulty int
RateLimits auth.RateLimits
```

Default difficulty is 20; accept only 18–24. Parse comma-separated literal IPs as single-host prefixes and CIDRs with `netip.ParsePrefix`. Parse each rate variable as exactly `<positive integer>/<positive Go duration>`, using the Step 1 defaults. Wire resolver, auth options, and identity options in `cmd/api/main.go`; do not log raw config secrets or forwarded headers.

- [ ] **Step 6: Verify GREEN and concurrency regression**

Run:

```bash
go test ./internal/auth ./internal/config ./internal/httpapi -count=1
go test ./internal/auth -run TestRateLimiterConcurrentReservation -count=20
```

Expected: all PASS; exactly five admissions in every concurrency run.

- [ ] **Step 7: Commit**

```bash
git add internal/auth internal/config cmd/api/main.go
git commit -m "feat: add trusted proxy rate limits" -m "Co-Authored-By: Kimi Code <noreply@anthropic.com>"
```

### Task 4: One-time persisted PoW challenges

**Files:**

- Create: `internal/identity/model.go`
- Create: `internal/identity/challenge.go`
- Create: `internal/identity/challenge_test.go`
- Create: `internal/identity/repository.go`
- Create: `internal/identity/repository_integration_test.go`
- Create: `internal/identity/main_test.go`
- Create: `internal/identity/janitor.go`
- Create: `internal/identity/janitor_test.go`
- Modify: `cmd/api/main.go`

- [ ] **Step 1: Write failing protocol and atomic-consumption tests**

In `internal/identity/challenge_test.go`, cover lowercase 32-byte hex challenge generation, default difficulty, canonical nonce, exact UTF-8 hashing, leading zero **bits**, malformed hex, leading-zero nonce rejection, wrong challenge hash binding, and difficulty mismatch. Include this independent oracle:

```go
func TestVerifySolutionIndependentVector(t *testing.T) {
    challenge := strings.Repeat("00", 16)
    nonce := ""
    for i := 0; i < 5000000; i++ {
        candidate := strconv.Itoa(i)
        sum := sha256.Sum256([]byte(challenge + ":" + candidate))
        if sum[0] == 0 && sum[1]&0xc0 == 0 { nonce = candidate; break }
    }
    if nonce == "" { t.Fatal("oracle found no nonce") }
    if err := VerifySolution(challenge, nonce, 18); err != nil { t.Fatal(err) }
    for _, bad := range []string{"01", "+1", "-1", " 1", "1 ", "1.0", "١"} {
        if err := VerifySolution(challenge, bad, 8); !errors.Is(err, ErrInvalidChallenge) {
            t.Fatalf("nonce %q: %v", bad, err)
        }
    }
}
```

In `repository_integration_test.go`, create one challenge, then race eight consumers:

```go
func TestConsumeChallengeOnlyOnce(t *testing.T) {
    pool := testPool(t)
    repo := NewRepository(pool)
    ctx := context.Background()
    c, err := repo.CreateChallenge(ctx, Challenge{
        ID: "00000000-0000-4000-8000-000000000001",
        ChallengeHash: make([]byte, 32), Difficulty: 18,
        ExpiresAt: time.Now().Add(5 * time.Minute), CreatedAt: time.Now(),
    })
    if err != nil { t.Fatal(err) }
    var successes atomic.Int32
    var wg sync.WaitGroup
    for i := 0; i < 8; i++ {
        wg.Add(1)
        go func() {
            defer wg.Done()
            if err := repo.ConsumeChallenge(ctx, c.ID, c.ChallengeHash, c.Difficulty, time.Now()); err == nil {
                successes.Add(1)
            }
        }()
    }
    wg.Wait()
    if successes.Load() != 1 { t.Fatalf("successful consumes=%d", successes.Load()) }
}
```

Also test expired, wrong-hash, wrong-difficulty, and already-consumed updates affect zero rows and return `ErrInvalidChallenge`.

- [ ] **Step 2: Verify RED**

Run:

```bash
go test ./internal/identity -run 'TestVerifySolutionIndependentVector|TestConsumeChallengeOnlyOnce' -v
```

Expected: package compilation fails because the identity types/functions do not exist.

- [ ] **Step 3: Implement canonical challenge protocol**

Define in `model.go`:

```go
var ErrInvalidChallenge = errors.New("identity: invalid challenge")

type Challenge struct {
    ID            string    `json:"challenge_id"`
    Challenge     string    `json:"challenge"`
    Difficulty    int       `json:"difficulty"`
    ExpiresAt     time.Time `json:"expires_at"`
    ChallengeHash []byte    `json:"-"`
    ConsumedAt    *time.Time `json:"-"`
    CreatedAt     time.Time `json:"-"`
}
```

Implement `challenge.go` with:

```go
func NewChallenge(difficulty int, now time.Time) (Challenge, error) {
    if difficulty < 18 || difficulty > 24 { return Challenge{}, ErrInvalidChallenge }
    raw := make([]byte, 16)
    if _, err := rand.Read(raw); err != nil { return Challenge{}, err }
    idRaw := make([]byte, 16)
    if _, err := rand.Read(idRaw); err != nil { return Challenge{}, err }
    idRaw[6] = (idRaw[6] & 0x0f) | 0x40
    idRaw[8] = (idRaw[8] & 0x3f) | 0x80
    id := fmt.Sprintf("%x-%x-%x-%x-%x", idRaw[0:4], idRaw[4:6], idRaw[6:8], idRaw[8:10], idRaw[10:16])
    hash := sha256.Sum256(raw)
    return Challenge{ID: id, Challenge: hex.EncodeToString(raw), ChallengeHash: hash[:],
        Difficulty: difficulty, ExpiresAt: now.Add(5*time.Minute), CreatedAt: now}, nil
}

func VerifySolution(challenge, nonce string, difficulty int) error {
    raw, err := hex.DecodeString(challenge)
    if err != nil || len(raw) < 16 || challenge != strings.ToLower(challenge) || difficulty < 18 || difficulty > 24 {
        return ErrInvalidChallenge
    }
    if nonce == "" || (len(nonce) > 1 && nonce[0] == '0') { return ErrInvalidChallenge }
    for _, r := range nonce { if r < '0' || r > '9' { return ErrInvalidChallenge } }
    sum := sha256.Sum256([]byte(challenge + ":" + nonce))
    bits := 0
    for _, b := range sum {
        if b == 0 { bits += 8; continue }
        bits += mathbits.LeadingZeros8(b)
        break
    }
    if bits < difficulty { return ErrInvalidChallenge }
    return nil
}
```

Import `math/bits` as `mathbits`. Do not log challenge, nonce, or hashes.

- [ ] **Step 4: Implement PostgreSQL challenge persistence and cleanup**

`Repository` wraps `*pgxpool.Pool`. Implement `CreateChallenge`, `ChallengeByID`, and this exact atomic consume:

```sql
UPDATE registration_challenges
SET consumed_at = $4
WHERE id = $1::uuid
  AND challenge_hash = $2
  AND difficulty = $3
  AND consumed_at IS NULL
  AND expires_at > $4
RETURNING consumed_at;
```

Map `pgx.ErrNoRows` to `ErrInvalidChallenge`. `ChallengeByID` returns all fields needed to verify the submitted challenge and expiry before solution verification. Every valid solution attempt must subsequently call `ConsumeChallenge`; an invalid solution does not consume.

Implement bounded cleanup:

```sql
DELETE FROM registration_challenges
WHERE (consumed_at IS NOT NULL AND consumed_at < $1)
   OR (consumed_at IS NULL AND expires_at < $2);
```

Use `$1=now-24h`, `$2=now-1h`. `RunChallengeJanitor(ctx, repo, logger)` performs one immediate sweep and then sweeps every five minutes until context cancellation. Add tests proving active challenges and recently consumed challenges survive while old rows are deleted. Wire the janitor into the existing main context/wait group.

- [ ] **Step 5: Verify GREEN and repeat the race**

Run:

```bash
go test ./internal/identity -count=1
go test ./internal/identity -run TestConsumeChallengeOnlyOnce -count=20
```

Expected: all PASS; each race reports exactly one successful consume. Tests skip only when `KARAOKE_TEST_DATABASE_URL` is absent.

- [ ] **Step 6: Commit**

```bash
git add internal/identity cmd/api/main.go
git commit -m "feat: add single use registration challenges" -m "Co-Authored-By: Kimi Code <noreply@anthropic.com>"
```

### Task 5: Registration with generic failures and session issuance

**Files:**

- Create: `internal/auth/cookies.go`
- Modify: `internal/auth/handler.go`
- Modify: `internal/auth/handler_test.go`
- Modify: `internal/identity/model.go`
- Modify: `internal/identity/repository.go`
- Create: `internal/identity/service.go`
- Create: `internal/identity/handler.go`
- Create: `internal/identity/service_test.go`
- Create: `internal/identity/handler_test.go`
- Modify: `internal/httpapi/router.go`
- Modify: `internal/httpapi/router_test.go`
- Modify: `cmd/api/main.go`

- [ ] **Step 1: Write failing registration and cookie tests**

Cover the complete flow against the real PostgreSQL repository and real auth middleware:

```go
func TestRegistrationCreatesParticipantAndSession(t *testing.T) {
    h := newIdentityHarness(t)
    challenge := h.issueChallenge(t)
    nonce := solveForTest(t, challenge.Challenge, challenge.Difficulty)
    rec := h.do("POST", "/v1/auth/register", RegistrationRequest{
        Email: " Person@Example.com ", Password: "correct-horse-12",
        ChallengeID: challenge.ID, Challenge: challenge.Challenge, Nonce: nonce,
    })
    if rec.Code != 201 { t.Fatalf("register: %d %s", rec.Code, rec.Body) }
    var user auth.User
    decodeResponse(t, rec, &user)
    if user.Email != "person@example.com" || user.Role != auth.RoleParticipant || user.MustChangePassword {
        t.Fatalf("user=%+v", user)
    }
    assertSecureSessionCookiePair(t, rec, false)
    if me := h.doWithCookies("GET", "/v1/auth/me", nil, rec.Result().Cookies()); me.Code != 200 {
        t.Fatalf("me: %d %s", me.Code, me.Body)
    }
    if staff := h.doWithCookies("GET", "/v1/productions", nil, rec.Result().Cookies()); staff.Code != 403 {
        t.Fatalf("participant reached staff route: %d", staff.Code)
    }
}

func TestRegistrationDuplicateAndChallengeReuseAreSafe(t *testing.T) {
    h := newIdentityHarness(t)
    h.register(t, "same@example.com", "first-password-12")
    second := h.newRegistration("same@example.com", "second-password-12")
    if rec := h.do("POST", "/v1/auth/register", second); rec.Code != 409 ||
        !strings.Contains(rec.Body.String(), `"registration_unavailable"`) ||
        strings.Contains(rec.Body.String(), "exists") {
        t.Fatalf("duplicate: %d %s", rec.Code, rec.Body)
    }
    if rec := h.do("POST", "/v1/auth/register", second); rec.Code != 400 ||
        !strings.Contains(rec.Body.String(), `"invalid_challenge"`) {
        t.Fatalf("challenge reuse: %d %s", rec.Code, rec.Body)
    }
}
```

Use these test-only helpers in `internal/identity/handler_test.go`; `newIdentityHarness` composes `NewRepository(testPool(t))`, the real auth repository/service, identity handler, and `auth.Middleware` with a one-hour TTL and test rate policies:

```go
type registered struct { User auth.User; Cookies []*http.Cookie; Code int; Body string }
type identityHarness struct { t *testing.T; handler http.Handler }
func newIdentityHarness(t *testing.T) *identityHarness
func (h *identityHarness) issueChallenge(t *testing.T) Challenge
func (h *identityHarness) newRegistration(email, password string) RegistrationRequest
func (h *identityHarness) register(t *testing.T, email, password string) registered
func (h *identityHarness) loginParticipant(email, password string) registered
func (h *identityHarness) loginStaff(t *testing.T, email, password string) registered
func (h *identityHarness) doAs(actor registered, method, path string, body any) *httptest.ResponseRecorder
func (h *identityHarness) do(method, path string, body any) *httptest.ResponseRecorder
func (h *identityHarness) doWithCookies(method, path string, body any, cookies []*http.Cookie) *httptest.ResponseRecorder

func solveForTest(t *testing.T, challenge string, difficulty int) string {
    t.Helper()
    for i := 0; i < 10000000; i++ {
        nonce := strconv.Itoa(i)
        if VerifySolution(challenge, nonce, difficulty) == nil { return nonce }
    }
    t.Fatal("no solution found")
    return ""
}

func decodeResponse(t *testing.T, rec *httptest.ResponseRecorder, dst any) {
    t.Helper()
    if err := json.NewDecoder(rec.Body).Decode(dst); err != nil { t.Fatal(err) }
}
```

`do` JSON-encodes its body argument, `doWithCookies` attaches the supplied cookie pair and sets `X-CSRF-Token` from the CSRF cookie on mutations, `issueChallenge` decodes `Challenge`, `newRegistration` solves a fresh challenge, and `register` requires HTTP 201 and returns the safe user plus issued cookies. `loginParticipant` returns status/body/cookies even for a failed login; `loginStaff` requires a seeded staff account and successful login; `doAs` attaches that actor's cookies. Keep those helpers local to this test file and implement them as direct calls to the routes above; do not add test-only methods to production services.

Add table tests for invalid email, 11/129-character passwords, expired/consumed/wrong-hash/wrong-difficulty challenges, 429 with computed `Retry-After`, malformed/unknown JSON fields, trailing JSON, Argon busy mapped to 503, and no raw password/challenge/nonce in logs. Assert duplicate and unknown registration errors use the same generic `registration_unavailable` body for persistence conflicts, while field validation remains explicit.

- [ ] **Step 2: Verify RED**

Run:

```bash
go test ./internal/identity ./internal/auth -run 'TestRegistration|TestLoginSuccessCookiesAndBody' -v
```

Expected: compilation fails on registration service/handler and shared cookie issuance.

- [ ] **Step 3: Extract the existing cookie pair without changing its flags**

Create `internal/auth/cookies.go` and move the current login/logout cookie implementation into:

```go
func WriteSessionCookies(w http.ResponseWriter, r *http.Request, result LoginResult, secure bool)
func ClearSessionCookies(w http.ResponseWriter, r *http.Request, secure bool)
```

`WriteSessionCookies` sets the existing `karaoke_session` HttpOnly cookie and readable `karaoke_csrf` cookie, both `Path=/`, `SameSite=Lax`, identical `ExpiresAt`/Max-Age, and `Secure = secure || r.TLS != nil`. It never writes tokens into JSON or logs. Make existing login/logout call these helpers; retain the existing cookie tests unchanged.

- [ ] **Step 4: Implement registration service and transactional persistence**

Define strict DTOs and handler API in `identity/model.go`:

```go
type RegistrationRequest struct {
    Email       string `json:"email"`
    Password    string `json:"password"`
    ChallengeID string `json:"challenge_id"`
    Challenge   string `json:"challenge"`
    Nonce       string `json:"nonce"`
}

type RegistrationResult struct { User auth.User; Session auth.LoginResult }

type API interface {
    IssueChallenge(context.Context, string) (Challenge, error)
    Register(context.Context, string, RegistrationRequest) (RegistrationResult, error)
    ChangePassword(context.Context, auth.User, string, ChangePasswordRequest) (RegistrationResult, error)
    ListParticipants(context.Context, auth.User) ([]ParticipantAccount, error)
    SetParticipantActive(context.Context, auth.User, string, bool) error
    ResetParticipantPassword(context.Context, auth.User, string, string) (string, error)
}
```

Define the remaining shared DTOs and constructor in `model.go`/`service.go` now; Task 6 reuses them unchanged:

```go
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

type Options struct {
    TTL        time.Duration
    Now        func() time.Time
    Difficulty int
    Limits     auth.RateLimits
}

func NewService(repo *Repository, opts Options) *Service
```

`Register` performs, in order: reserve IP-only and IP+normalized-email limits; validate normalized email with `mail.ParseAddress` and `ValidateNewPassword`; load/bind the challenge and compare `sha256(decoded challenge)` with `ChallengeHash`; check expiry/consumed state; call `VerifySolution`; atomically consume; Argon2-hash the password; generate fresh session and CSRF tokens; insert participant and session in one transaction; return the safe user and cookie material. Reset both registration keys only after complete success.

`IssueChallenge` reserves the independent Challenge IP-only limit before any random/DB work, creates and persists a fresh challenge with the configured difficulty, and returns it with HTTP 200. It does not reset the limit on issue; `Retry-After` comes from the same rolling policy.

Use this transaction boundary:

```sql
INSERT INTO users(email,password_hash,role,active,must_change_password)
VALUES($1,$2,'participant',true,false)
RETURNING id,email,role,must_change_password;
INSERT INTO sessions(user_id,token_hash,csrf_hash,expires_at)
VALUES($1,$2,$3,$4);
```

Rollback both inserts on any error. Map unique-email SQLSTATE 23505 and a dedicated account-creation conflict to `ErrRegistrationUnavailable`; all other persistence failures remain sanitized 500s. Never expose whether the email already exists.

- [ ] **Step 5: Add HTTP routes and central wiring**

`identity.Handler` uses strict single-value JSON decoding, a 4 KiB body cap for auth requests, and local problem mapping: 200 challenge, 201 registration, 400 `invalid_challenge`, 409 `registration_unavailable`, 422 field validation, 429 `rate_limited`, 503 `password_service_busy`, sanitized 500. Set `Cache-Control: no-store` on all identity responses.

Register:

```go
mux.Handle("POST /v1/auth/register/challenge", http.HandlerFunc(h.issueChallenge))
mux.Handle("POST /v1/auth/register", http.HandlerFunc(h.register))
```

Add `Identity identity.API` to `httpapi.Dependencies` and mount in the same `Auth.Middleware` chain. Anonymous requests need no CSRF token because there is no session; do not add these routes behind `RequireUser` or `RequireEditor`. Pass the shared package of auth/session config and trusted resolver from `cmd/api/main.go`.

- [ ] **Step 6: Verify GREEN and all auth/router regressions**

Run:

```bash
go test ./internal/identity ./internal/auth ./internal/httpapi -count=1
go test ./internal/identity -run TestRegistrationDuplicateAndChallengeReuseAreSafe -count=20
```

Expected: all PASS; repeated runs never permit challenge reuse and duplicate errors never include account existence details.

- [ ] **Step 7: Commit**

```bash
git add internal/auth internal/identity internal/httpapi cmd/api/main.go
git commit -m "feat: add participant self registration" -m "Co-Authored-By: Kimi Code <noreply@anthropic.com>"
```

### Task 6: Password change/reset and transactional participant administration

**Files:**

- Modify: `internal/identity/model.go`
- Modify: `internal/identity/repository.go`
- Modify: `internal/identity/service.go`
- Modify: `internal/identity/handler.go`
- Create: `internal/identity/admin_test.go`
- Create: `internal/identity/password_test.go`
- Modify: `internal/auth/handler_test.go`

- [ ] **Step 1: Write failing lifecycle, authorization, and rollback tests**

```go
func TestDisableResetAndPasswordChangeRotateSessions(t *testing.T) {
    h := newIdentityHarness(t)
    participant := h.register(t, "lifecycle@example.com", "initial-password-12")
    admin := h.loginStaff(t, "admin@example.com", "admin-password-12")

    rec := h.doAs(admin, "PATCH", "/v1/admin/participants/"+participant.User.ID, map[string]bool{"active": false})
    if rec.Code != 204 { t.Fatalf("disable: %d %s", rec.Code, rec.Body) }
    if old := h.doWithCookies("GET", "/v1/auth/me", nil, participant.Cookies); old.Code != 401 {
        t.Fatalf("revoked session: %d", old.Code)
    }
    if login := h.loginParticipant("lifecycle@example.com", "initial-password-12"); login.Code != 401 {
        t.Fatalf("disabled login: %d", login.Code)
    }
    if enable := h.doAs(admin, "PATCH", "/v1/admin/participants/"+participant.User.ID, map[string]bool{"active": true}); enable.Code != 204 {
        t.Fatalf("enable: %d", enable.Code)
    }

    reset := h.doAs(admin, "POST", "/v1/admin/participants/"+participant.User.ID+"/password-reset",
        map[string]string{"new_temporary_password": "temporary-pass-12"})
    if reset.Code != 200 || !strings.Contains(reset.Body.String(), `"temporary_password"`) { t.Fatalf("reset: %d %s", reset.Code, reset.Body) }
    temporary := h.loginParticipant("lifecycle@example.com", "temporary-pass-12")
    if catalog := h.doWithCookies("GET", "/v1/catalog", nil, temporary.Cookies); catalog.Code != 403 ||
        !strings.Contains(catalog.Body.String(), `"password_change_required"`) { t.Fatalf("forced gate: %d", catalog.Code) }

    changed := h.doWithCookies("POST", "/v1/auth/password/change", map[string]string{
        "current_password": "temporary-pass-12", "new_password": "new-final-pass-12",
    }, temporary.Cookies)
    if changed.Code != 200 { t.Fatalf("change: %d %s", changed.Code, changed.Body) }
    if old := h.doWithCookies("GET", "/v1/auth/me", nil, temporary.Cookies); old.Code != 401 { t.Fatalf("old session survived: %d", old.Code) }
    me := h.doWithCookies("GET", "/v1/auth/me", nil, changed.Result().Cookies())
    if me.Code != 200 || !strings.Contains(me.Body.String(), `"must_change_password":false`) { t.Fatalf("new session: %d %s", me.Code, me.Body) }
}
```

Add tests proving editor/participant admin calls return 403, admin cannot disable itself, nonparticipant targets return 404, enable does not restore sessions, wrong current password returns generic 401 without rotation, favorites/history survive disable, and neither list nor error responses contain password hashes or library rows.

For SQL rollback, install a scratch-DB trigger on `sessions` that raises `P0001` on DELETE, attempt disable/reset, and assert the account active flag/password hash/`must_change_password` are unchanged. Drop the trigger after each case. Prove the same rollback for new-session insertion failure during password change: old sessions and old password remain usable.

- [ ] **Step 2: Verify RED**

Run:

```bash
go test ./internal/identity -run 'TestDisableResetAndPasswordChangeRotateSessions|Test.*Rollback' -v
```

Expected: routes and service methods are absent, so the tests fail.

- [ ] **Step 3: Implement transactional account persistence**

Add repository methods with these exact boundaries:

```go
func (r *Repository) ListParticipants(ctx context.Context) ([]ParticipantAccount, error)
func (r *Repository) SetParticipantActiveAndRevoke(ctx context.Context, id string, active bool) error
func (r *Repository) ResetParticipantAndRevoke(ctx context.Context, id, passwordHash string) error
func (r *Repository) RotatePasswordAndSession(ctx context.Context, id, passwordHash string, tokenHash, csrfHash []byte, expiresAt time.Time) (auth.User, error)
```

Each mutating method opens one pgx transaction, selects the target `FOR UPDATE`, requires `role='participant'` (except rotation, which also requires `active=true`), performs the account update and `DELETE FROM sessions WHERE user_id=$1`, and only then commits. Reset additionally sets `must_change_password=true`; rotation sets the new hash, `must_change_password=false`, deletes every old session, and inserts the newly generated session before commit. Map missing/wrong-role targets to `ErrNotFound` and do not partially commit on any error.

List uses `WHERE role='participant' ORDER BY created_at DESC,id` and selects only `id,email,active,must_change_password,created_at`.

- [ ] **Step 4: Implement service authorization and password rotation**

`ChangePassword` reserves the password policy by actor ID/IP, loads the fresh active account, verifies `current_password` with Argon2id, validates the new password, hashes it, generates a new independent session/CSRF pair, and calls `RotatePasswordAndSession`. Wrong current passwords return `ErrInvalidCredentials`; no state changes occur before successful verification.

`SetParticipantActive` requires admin actor, rejects self-disable, validates UUID, and calls the transactional method. `ResetParticipantPassword` requires admin actor and participant target, validates the 12–128-character temporary password, hashes it, and returns the supplied value only after successful commit. `ListParticipants` requires admin and never queries favorites/history.

No role-change route or service method is added. Thus the last-active-admin role cannot be removed through this subproject; self-disable remains explicitly rejected.

- [ ] **Step 5: Add exact HTTP routes and responses**

```go
user := auth.RequireUser
admin := auth.RequireRole(auth.RoleAdmin)
mux.Handle("POST /v1/auth/password/change", user(http.HandlerFunc(h.changePassword)))
mux.Handle("GET /v1/admin/participants", admin(http.HandlerFunc(h.listParticipants)))
mux.Handle("PATCH /v1/admin/participants/{id}", admin(http.HandlerFunc(h.setParticipantActive)))
mux.Handle("POST /v1/admin/participants/{id}/password-reset", admin(http.HandlerFunc(h.resetParticipantPassword)))
```

PATCH accepts only `{"active": bool}`. Reset accepts only `{"new_temporary_password": string}` and returns `{"temporary_password": string}` once. List returns `{"items": [...]}`. Change returns the safe `auth.User` and replaces both cookies using `auth.WriteSessionCookies`. Disable/enable returns 204. Use 404 `not_found`, 401 `invalid_credentials`, 403 `forbidden`, 422 validation, 429, 503 Argon busy, and sanitized 500; every response is `no-store`.

- [ ] **Step 6: Verify GREEN and transaction regressions**

Run:

```bash
go test ./internal/identity ./internal/auth ./internal/httpapi -count=1
go test ./internal/identity -run 'Rollback|RotateSessions' -count=20
```

Expected: all PASS; forced failures never leave partial account/session changes.

- [ ] **Step 7: Commit**

```bash
git add internal/identity internal/auth internal/httpapi
git commit -m "feat: add participant account administration" -m "Co-Authored-By: Kimi Code <noreply@anthropic.com>"
```

### Task 7: Latest-package catalog query and keyset pagination

**Files:**

- Create: `internal/catalog/model.go`
- Create: `internal/catalog/cursor.go`
- Create: `internal/catalog/cursor_test.go`
- Create: `internal/catalog/repository.go`
- Create: `internal/catalog/main_test.go`
- Create: `internal/catalog/repository_integration_test.go`
- Create: `internal/catalog/service.go`
- Create: `internal/catalog/handler.go`
- Create: `internal/catalog/handler_test.go`
- Modify: `internal/httpapi/router.go`
- Modify: `internal/httpapi/router_test.go`
- Modify: `cmd/api/main.go`

- [ ] **Step 1: Write failing latest-projection and cursor tests**

Use the scratch-DB pattern from `internal/packages/main_test.go`. Insert minimal published package rows directly; no AI render is needed for query tests. Include one production with no package, one being re-edited with `status='needs_editing'`, two packages on one revision, and tied publication timestamps resolved by package ID.

```go
func TestCatalogLatestSearchFiltersAndCursor(t *testing.T) {
    repo := NewRepository(testPool(t))
    ctx := context.Background()
    f := newCatalogFixture(t)
    f.production("unpublished", "Nothing", "en", nil)
    first := f.production("editing", "Nебо", "ru", strptr("demucs_no_vocals"))
    second := f.production("other", "Northern Wind", "en", strptr("synth"))
    f.production("special", `100%_\ Special`, "en", strptr("synth"))
    f.republish(first, "synth", time.Unix(200, 0))
    f.republish(second, "demucs_no_vocals", time.Unix(300, 0))

    page, err := repo.List(ctx, f.userID, ListFilter{Sort: "newest", Limit: 1})
    if err != nil || len(page.Items) != 1 || page.Items[0].ProductionID != second || page.NextCursor == nil {
        t.Fatalf("first page=%+v err=%v", page, err)
    }
    page2, err := repo.List(ctx, f.userID, ListFilter{Sort: "newest", Limit: 1, Cursor: *page.NextCursor})
    if err != nil || len(page2.Items) != 1 || page2.Items[0].ProductionID != first {
        t.Fatalf("second page=%+v err=%v", page2, err)
    }
    if page2.Items[0].AccompanimentMode != "synth" { t.Fatal("latest mode was not selected") }

    escaped, err := repo.List(ctx, f.userID, ListFilter{Query: `100%_\`, Sort: "title", Limit: 24})
    if err != nil { t.Fatal(err) }
    if len(escaped.Items) != 1 || escaped.Items[0].Title != `100%_\ Special` { t.Fatalf("escaped search=%+v", escaped.Items) }

    for _, bad := range []string{"title", "artist", "newest"} {
        cursor := *page.NextCursor
        if bad != "newest" {
            if _, err := repo.List(ctx, f.userID, ListFilter{Sort: bad, Cursor: cursor, Limit: 1}); err == nil {
                t.Fatalf("cursor crossed sort %s", bad)
            }
        }
    }
}
```

Define the test fixture contract in `internal/catalog/repository_integration_test.go` and implement it with direct SQL against the scratch DB:

```go
func strptr(s string) *string { return &s }

type catalogFixture struct { t *testing.T; pool *pgxpool.Pool; userID string }
func newCatalogFixture(t *testing.T) *catalogFixture
func (f *catalogFixture) production(key, title, language string, initialMode *string) string
func (f *catalogFixture) republish(productionID, mode string, publishedAt time.Time) packages.Package
```

`newCatalogFixture` inserts one editor. `production` inserts the named production and revision 1, plus a manifest asset and version-1 package at `time.Unix(100,0)` when `initialMode` is nonnil; nil means no package. It creates a SoundFont for synth and uses NULL for separated. `republish` inserts the next package version with a new UUID, unique 64-hex render hash/manifest key, requested mode/time, and returns its `packages.Package`. The special `%_\\` production stays at Unix 100, the explicit republishes at 200/300, so the two-page assertion is deterministic.

Add cases for `ru`/`en`, both accompaniment modes, case-insensitive Russian/English substring search, title/artist tie-breakers, default/max limits, malformed cursor, filter fingerprint mismatch, and republishing between pages without duplicate/skipped old items. Assert `duration_ms` comes from the selected package, not a mutable production field.

In `cursor_test.go`, verify strict round-trip, unknown field rejection, invalid base64, wrong sort, wrong fingerprint, and RFC3339Nano timestamp preservation.

- [ ] **Step 2: Verify RED**

Run:

```bash
go test ./internal/catalog -run 'TestCatalogLatestSearchFiltersAndCursor|TestCursor' -v
```

Expected: package compilation fails because catalog types/repository do not exist.

- [ ] **Step 3: Define the safe API and strict cursor**

In `model.go`:

```go
type Item struct {
    ProductionID      string    `json:"production_id"`
    Title             string    `json:"title"`
    Artist            string    `json:"artist"`
    Language          string    `json:"language"`
    DurationMS        int64     `json:"duration_ms"`
    AccompanimentMode string    `json:"accompaniment_mode"`
    PublishedAt       time.Time `json:"published_at"`
    IsFavorite        bool      `json:"is_favorite"`
}

type ListFilter struct { Query, Language, AccompanimentMode, Sort, Cursor string; Limit int }
type ListResult struct { Items []Item `json:"items"`; NextCursor *string `json:"next_cursor"`; TraversalID string `json:"-"` }

type PlayerDescriptor struct {
    ProductionID string             `json:"production_id"`
    PackageID    string             `json:"package_id"`
    Title        string             `json:"title"`
    Artist       string             `json:"artist"`
    Language     string             `json:"language"`
    DurationMS   int64              `json:"duration_ms"`
    AccompanimentMode string        `json:"accompaniment_mode"`
    Video        packages.SignedURL `json:"video"`
    Words        packages.SignedURL `json:"words"`
}
```

Cursor payload contains `sort`, `values`, `production_id`, `fingerprint`, and required `traversal_id` (UUID). Encode strict JSON with base64.RawURLEncoding. Fingerprint is SHA-256 of normalized query/language/mode/sort. Decode with `DisallowUnknownFields`, reject trailing data, validate value count and UUID/timestamp formats, reject NUL-containing sort values before PostgreSQL, and never treat cursor possession as authorization. `ListResult.TraversalID` is internal traversal state and is never serialized. Missing, expired, actor-mismatched, or fingerprint-mismatched traversals return `ErrInvalidCursor`.

- [ ] **Step 4: Persist latest-package traversal membership for catalog pages**

Use this projection in `Repository.List`, `ListByProductions`, and the player lookup:

```sql
FROM productions p
JOIN LATERAL (
  SELECT pk.id, pk.duration_ms, pk.accompaniment_mode, pk.created_at
  FROM packages pk
  WHERE pk.production_id = p.id
  ORDER BY pk.created_at DESC, pk.id DESC
  LIMIT 1
) latest ON true
LEFT JOIN favorites fav
  ON fav.production_id = p.id AND fav.user_id = $1::uuid
```

Select only the safe `Item` fields plus `latest.id` when resolving a player. Do **not** filter `p.status='published'`.

The first page runs in one transaction: an `INSERT ... SELECT` into migration 10 `catalog_traversals` stores a `jsonb_agg` of every matching safe latest-package item visible to that statement, then the requested page is read from that persisted array before commit. A unique traversal UUID and one-hour expiry are stored with actor and filter fingerprint. This is an MVCC membership snapshot, not a `created_at`/`statement_timestamp` cutoff: a late-committing package is excluded even when its timestamp predates page 1. Subsequent pages preserve `traversal_id` and read only `catalog_traversals.items` via `jsonb_to_recordset`, applying actor/fingerprint/expiry checks and the existing keyset ordering. They never requery latest packages. Republishes and new productions cannot alter membership or item content on any sort. A bounded cleanup janitor deletes expired traversals in batches of 100 without touching favorites or history.

Normalize query with trim/lowercase, then escape backslash first and `%`/`_` second; pass the escaped value as a parameter and use `LIKE '%' || $n || '%' ESCAPE '\'` on `lower(title)`/`lower(artist)`. Add only whitelisted filter/sort fragments; all values remain parameters.

Keyset predicates:

```text
newest: (entry.published_at, entry.production_id) <  ($time::timestamptz, $id::uuid)
title:  (lower(entry.title), entry.production_id) >  ($title, $id::uuid)
artist: (lower(entry.artist), lower(entry.title), entry.production_id) > ($artist, $title, $id::uuid)
```

Order with the same columns/directions and `LIMIT limit+1`; emit a cursor only from the last returned row. Defaults: `sort=newest`, `limit=24`, maximum 100. `ListByProductions(ctx, actorID string, ids []string)` returns `map[string]Item` using the same projection and is reserved for library composition in Task 8.

- [ ] **Step 5: Add read-only service and HTTP route**

`Service.List` requires one of admin/editor/participant via `auth.RequireUser` at the route and validates filter/cursor values. `GET /v1/catalog` reads `q`, `language`, `accompaniment_mode`, `sort`, `cursor`, and `limit` from URL query parameters and returns 200 `ListResult`, 400 `invalid_cursor`/`invalid_filter`, 401 anonymous, and never exposes package/revision/storage fields. Set `Cache-Control: no-store`.

Wire `Catalog` into `httpapi.Dependencies` and `cmd/api/main.go`; player registration is added in Task 9. Add router mount tests and explicit participant denial against existing `/v1/productions` and `/v1/packages/{id}` routes.

- [ ] **Step 6: Verify GREEN and race cases**

Run:

```bash
go test ./internal/catalog ./internal/httpapi -count=1
go test ./internal/catalog -run 'Cursor|Republish' -count=20
```

Expected: all PASS; repeated publication/cursor cases return each old catalog item exactly once.

- [ ] **Step 7: Commit**

```bash
git add internal/catalog internal/httpapi cmd/api/main.go
git commit -m "feat: add latest package catalog" -m "Co-Authored-By: Kimi Code <noreply@anthropic.com>"
```

### Task 8: Favorites/history persistence and routes

**Files:**

- Modify: `internal/catalog/model.go`
- Modify: `internal/catalog/cursor.go`
- Create: `internal/library/model.go`
- Create: `internal/library/repository.go`
- Create: `internal/library/main_test.go`
- Create: `internal/library/service.go`
- Create: `internal/library/handler.go`
- Create: `internal/library/service_test.go`
- Create: `internal/library/handler_test.go`
- Modify: `internal/httpapi/router.go`
- Modify: `internal/httpapi/router_test.go`
- Modify: `cmd/api/main.go`

- [ ] **Step 1: Write failing isolation, idempotency, and republish tests**

```go
func TestLibraryIsolationAndLatestFollowing(t *testing.T) {
    h := newLibraryHarness(t)
    first := h.user("first@example.com")
    second := h.user("second@example.com")
    song := h.publishedProduction("Shared song")
    h.addFavorite(first, song, 201)
    h.addFavorite(first, song, 200) // idempotent, still one row
    h.recordOpen(first, song, 200)
    h.recordOpen(first, song, 200) // UPSERT, still one row

    if got := h.favorites(second); len(got.Items) != 0 { t.Fatalf("other favorites=%+v", got.Items) }
    if got := h.history(second); len(got.Items) != 0 { t.Fatalf("other history=%+v", got.Items) }
    if got := h.favorites(first); len(got.Items) != 1 { t.Fatalf("favorites=%+v", got.Items) }

    latest := h.republish(song)
    got := h.favorites(first)
    if got.Items[0].PublishedAt != latest.CreatedAt || got.Items[0].AccompanimentMode != latest.AccompanimentMode {
        t.Fatalf("favorite did not follow latest: %+v", got.Items[0])
    }
    if h.history(first).Items[0].LastOpenedAt.IsZero() { t.Fatal("history timestamp missing") }

    h.deleteHistory(first, song, 204)
    h.deleteHistory(first, song, 204)
    if len(h.history(first).Items) != 0 || len(h.favorites(first).Items) != 1 { t.Fatal("delete affected favorites") }
    h.recordOpen(first, song, 200)
    h.clearHistory(first, 204)
    if len(h.history(first).Items) != 0 || len(h.favorites(first).Items) != 1 { t.Fatal("clear affected favorites") }
}
```

Define the library harness contract in `internal/library/handler_test.go`; it composes real repositories/services, real auth middleware, and scratch-DB package rows:

```go
type libraryHarness struct { t *testing.T; handler http.Handler; now time.Time }
func newLibraryHarness(t *testing.T) *libraryHarness
func (h *libraryHarness) user(email string) auth.User
func (h *libraryHarness) publishedProduction(title string) string
func (h *libraryHarness) republish(productionID string) packages.Package
func (h *libraryHarness) addFavorite(user auth.User, productionID string, wantStatus int)
func (h *libraryHarness) recordOpen(user auth.User, productionID string, wantStatus int)
func (h *libraryHarness) favorites(user auth.User) FavoriteList
func (h *libraryHarness) history(user auth.User) HistoryList
func (h *libraryHarness) deleteHistory(user auth.User, productionID string, wantStatus int)
func (h *libraryHarness) clearHistory(user auth.User, wantStatus int)
```

`user` creates a participant and independent session/CSRF pair; `publishedProduction` creates a v1 package; each `republish` alternates v1/v2 and advances `publishedAt` by one second. HTTP helpers attach the named user's cookies and fail on any unexpected status. No helper bypasses the route under test.

Add two-user concurrent UPSERT tests, favorites idempotent DELETE, 404 for favorite/open on unknown or unpublished production, stable favorite/history cursors under concurrent inserts, `limit=24` default/100 maximum, invalid cursor/fingerprint, anonymous 401, forced-password 403, and participant 403 on staff routes. Assert no response contains `package_id`, revision, manifest, storage key, or another user's timestamps.

- [ ] **Step 2: Verify RED**

Run:

```bash
go test ./internal/library -run 'TestLibraryIsolationAndLatestFollowing|Test.*Isolation|Test.*Cursor' -v
```

Expected: package compilation fails because the library module does not exist.

- [ ] **Step 3: Define safe library DTOs and reusable cursor helpers**

Export strict cursor helpers from `internal/catalog/cursor.go` rather than duplicating encoding:

```go
type KeysetCursor struct {
    Kind        string   `json:"kind"`
    Values      []string `json:"values"`
    ProductionID string  `json:"production_id"`
    Fingerprint string   `json:"fingerprint"`
}
func EncodeKeyset(c KeysetCursor) (string, error)
func DecodeKeyset(raw, kind, fingerprint string, valueCount int) (KeysetCursor, error)
```

In `library/model.go`:

```go
type FavoriteList struct { Items []catalog.Item `json:"items"`; NextCursor *string `json:"next_cursor"` }
type HistoryItem struct { catalog.Item; LastOpenedAt time.Time `json:"last_opened_at"` }
type HistoryList struct { Items []HistoryItem `json:"items"`; NextCursor *string `json:"next_cursor"` }
type OpenResult struct { ProductionID string `json:"production_id"`; LastOpenedAt time.Time `json:"last_opened_at"` }
```

- [ ] **Step 4: Implement actor-scoped SQL and cursor lists**

Writes:

```sql
-- favorite PUT; preceding SELECT confirms a committed package exists
INSERT INTO favorites(user_id,production_id) VALUES($1::uuid,$2::uuid)
ON CONFLICT (user_id,production_id) DO NOTHING;

-- history open; preceding SELECT confirms a committed package exists
INSERT INTO history(user_id,production_id,last_opened_at) VALUES($1::uuid,$2::uuid,$3)
ON CONFLICT (user_id,production_id)
DO UPDATE SET last_opened_at = CASE
  WHEN EXCLUDED.last_opened_at > history.last_opened_at THEN EXCLUDED.last_opened_at
  ELSE history.last_opened_at + interval '1 microsecond'
END
RETURNING last_opened_at;
```

Use a monotonically increasing UTC timestamp from the service for repeated opens. DELETE one/all always includes `user_id=$1`; idempotent DELETE returns success even when no row exists. List queries select ordered production IDs/cursors from only the current actor's table, then call `catalog.Repository.ListByProductions` and restore favorite/history ordering. Never join another user's library rows.

Favorite cursor values are `(created_at RFC3339Nano, production_id)` with predicate `(created_at,production_id) < (...)`; history uses `(last_opened_at,production_id)` with the same DESC keyset. Fingerprint is SHA-256 of `actor.ID + NUL + kind`, so cursors cannot be replayed across users or library kinds (authorization still comes from the session). Fetch `limit+1`, default 24/max 100, and return strict `next_cursor`.

- [ ] **Step 5: Add routes with no staff authorization changes**

```go
mux.Handle("GET /v1/favorites", auth.RequireUser(http.HandlerFunc(h.listFavorites)))
mux.Handle("PUT /v1/favorites/{productionID}", auth.RequireUser(http.HandlerFunc(h.addFavorite)))
mux.Handle("DELETE /v1/favorites/{productionID}", auth.RequireUser(http.HandlerFunc(h.removeFavorite)))
mux.Handle("GET /v1/history", auth.RequireUser(http.HandlerFunc(h.listHistory)))
mux.Handle("POST /v1/history/{productionID}", auth.RequireUser(http.HandlerFunc(h.recordOpen)))
mux.Handle("DELETE /v1/history/{productionID}", auth.RequireUser(http.HandlerFunc(h.deleteHistoryEntry)))
mux.Handle("DELETE /v1/history", auth.RequireUser(http.HandlerFunc(h.clearHistory)))
```

Use 200 list/open, 201 newly added favorite and 200 already-present favorite, 204 deletes/clear, 400 invalid cursor, 404 unknown/unpublished target, and sanitized 500. Set `no-store`. Wire `Library` into dependencies/main without importing `library` from `catalog`; only `library` imports `catalog`.

- [ ] **Step 6: Verify GREEN and concurrency**

Run:

```bash
go test ./internal/library ./internal/catalog ./internal/httpapi -count=1
go test ./internal/library -run 'Isolation|Concurrent|Cursor' -count=20
```

Expected: all PASS; every actor sees exactly their own single favorite/history row per production.

- [ ] **Step 7: Commit**

```bash
git add internal/catalog internal/library internal/httpapi cmd/api/main.go
git commit -m "feat: add participant favorites and history" -m "Co-Authored-By: Kimi Code <noreply@anthropic.com>"
```

### Task 9: Participant player descriptor and exact two-file signing

**Files:**

- Create: `internal/packages/participant.go`
- Create: `internal/packages/participant_test.go`
- Modify: `internal/catalog/model.go`
- Modify: `internal/catalog/repository.go`
- Modify: `internal/catalog/service.go`
- Modify: `internal/catalog/handler.go`
- Create: `internal/catalog/player_test.go`
- Modify: `cmd/api/main.go`

- [ ] **Step 1: Write failing exact-scope and version-consistency tests**

Use existing `renderPackage` and `renderSeparatedPackage` helpers in `internal/packages/participant_test.go` to publish real v1/v2 fixtures without AI:

```go
func TestParticipantMediaSignsOnlyVideoAndWords(t *testing.T) {
    e := newEnv(t)
    participant := e.user(t, auth.RoleParticipant)
    admin, owner := e.user(t, auth.RoleAdmin), e.user(t, auth.RoleEditor)
    sf := e.soundfont(t, admin, sf2("participant-"+randHex(8)))
    production := e.production(t, owner, 3)
    _, render := e.requestRender(t, owner, production.Revision, renderBody(sf))
    lease := e.lease(t, render.Job.ID)
    staged := e.renderPackage(t, render.Job.ID, nil)
    if err := e.jobs.Complete(context.Background(), render.Job.ID, jobs.CompleteInput{LeaseToken: lease, Output: staged.output}); err != nil { t.Fatal(err) }
    selected := Package{ID: render.Job.ID, ProductionID: production.ID}
    got, err := e.svc.ParticipantMedia(context.Background(), participant, selected, 25*time.Minute)
    if err != nil { t.Fatal(err) }
    prefix := "packages/" + selected.ProductionID + "/" + selected.ID + "/"
    for _, signed := range []struct{ url, suffix string }{
        {got.Video.URL, prefix + "video/final.mp4"}, {got.Words.URL, prefix + "lyrics/words.json"},
    } {
        if !strings.Contains(signed.url, signed.suffix) { t.Fatalf("signed URL %q does not contain exact %q", signed.url, signed.suffix) }
        if !strings.Contains(signed.url, "X-Amz-Expires=1500") { t.Fatalf("wrong TTL: %q", signed.url) }
    }
}
```

Add cases for both v1/v2, missing exact file, malformed manifest, participant denied by every existing staff `load/FileURL/Download` path, admin/editor allowed through the new safe catalog route, and no final PUT signing.

In `internal/catalog/player_test.go`, publish old v1 then new v2 and assert `GET /v1/catalog/{production}/player` returns the new `package_id`, safe metadata, and two URLs from the same new prefix. Add `?package_id={old}` and unknown query cases: the participant cannot select an old version. Unknown/unpublished production returns 404. Assert response JSON does not contain `revision`, `manifest`, `render_config`, `soundfont`, `storage_key`, `source`, `stems`, `download`, or another production's data.

Simulate a new publication between the catalog snapshot and signer call: the already selected snapshot may finish signing, but video, words, and metadata must all remain from that one snapshot; the next player request resolves the newer package.

- [ ] **Step 2: Verify RED**

Run:

```bash
go test ./internal/packages ./internal/catalog -run 'TestParticipantMedia|TestCatalogPlayer' -v
```

Expected: compilation fails because `ParticipantMedia` and player resolution are absent.

- [ ] **Step 3: Add the narrow package signer**

In `internal/packages/participant.go`:

```go
type ParticipantMedia struct {
    Video SignedURL `json:"video"`
    Words SignedURL `json:"words"`
}

func (s *Service) ParticipantMedia(ctx context.Context, actor auth.User, selected Package, ttl time.Duration) (ParticipantMedia, error)
```

The method accepts only a package resolved by the catalog service, never an HTTP path/key. Require an authenticated admin/editor/participant actor, positive TTL, load the selected package's stored manifest directly without calling staff `load`, verify its production matches, parse it using the existing package manifest structures, and require exactly the two paths below to be manifest-listed:

```go
const participantVideoPath = "video/final.mp4"
const participantWordsPath = "lyrics/words.json"
```

Sign only `jobs.PackagePrefix(selected.ProductionID, selected.ID)+path` with `s.store.PresignGet(ctx, storage.Public, key, ttl)`. Reuse the existing `files(p Package)` helper, which only derives final keys and performs no staff authorization. Do not sign `manifest.json`, cover, accompaniment, score, visualizer, source, or working objects. Return both URLs without manifest/storage metadata.

- [ ] **Step 4: Resolve one latest snapshot and add the player route**

In `catalog/service.go` define:

```go
type PlayerSigner interface {
    ParticipantMedia(context.Context, auth.User, packages.Package, time.Duration) (packages.ParticipantMedia, error)
}

func (s *Service) Player(ctx context.Context, actor auth.User, productionID string, mediaTTL time.Duration) (PlayerDescriptor, error)
```

The repository returns one server-selected latest snapshot containing safe production/package fields. Construct `packages.Package{ID: snapshot.PackageID, ProductionID: snapshot.ProductionID}` internally and pass it to `PlayerSigner`; the browser never supplies either value. Map missing production/package to `ErrNotFound`.

Register `GET /v1/catalog/{productionID}/player` with `auth.RequireUser`, reject any nonempty query string with `400 invalid_request`, and set `Cache-Control: no-store`. In `cmd/api/main.go`, reuse the same named `packages.Service` for staff and catalog and pass:

```go
participantMediaTTL := time.Duration(cfg.MaxDurationMS)*time.Millisecond + 5*time.Minute
```

With the default 20-minute cap, both participant URLs live 25 minutes; staff `SignedURLTTL` remains 10 minutes. This avoids a mandatory mid-song participant refresh and prevents an expiring URL from forcing a silent version switch during normal playback.

- [ ] **Step 5: Verify GREEN and the complete role matrix**

Run:

```bash
go test ./internal/packages ./internal/catalog ./internal/httpapi -count=1
go test ./internal/packages -run 'TestParticipantMedia|TestPackage|TestDownload' -count=1
```

Expected: all PASS; participant gets exactly two latest-package URLs and remains denied on all staff package/source/revision routes.

- [ ] **Step 6: Commit**

```bash
git add internal/packages internal/catalog internal/httpapi cmd/api/main.go
git commit -m "feat: add participant package playback" -m "Co-Authored-By: Kimi Code <noreply@anthropic.com>"
```

### Task 10: Frontend identity API, PoW worker, registration, and password gate

**Files:**

- Modify: `web/package.json`
- Modify: `web/package-lock.json`
- Modify: `web/src/api/client.ts`
- Modify: `web/src/api/client.test.ts`
- Create: `web/src/api/identity.ts`
- Create: `web/src/api/identity.test.ts`
- Modify: `web/src/auth/AuthProvider.tsx`
- Create: `web/src/auth/RequireUser.tsx`
- Create: `web/src/auth/PasswordGate.tsx`
- Create: `web/src/auth/PasswordChangePage.tsx`
- Create: `web/src/auth/RegisterPage.tsx`
- Create: `web/src/auth/registrationPow.ts`
- Create: `web/src/auth/registrationPow.worker.ts`
- Create: `web/src/auth/registrationPowClient.ts`
- Create: `web/src/test/fakeWorker.ts`
- Create: `web/src/auth/registrationPow.test.ts`
- Create: `web/src/auth/registrationPowClient.test.ts`
- Create: `web/src/auth/RegisterPage.test.tsx`
- Create: `web/src/auth/PasswordGate.test.tsx`
- Modify: `web/src/App.tsx`

- [ ] **Step 1: Add the pinned runtime dependency under Node 22**

Run with Node 22:

```bash
cd web
npm install --save-exact hash-wasm@4.12.0
```

Expected: `web/package.json` pins exactly `4.12.0`; only the lockfile and package manifest change. No runtime CDN or external service is introduced.

- [ ] **Step 2: Write failing API, protocol, and auth-gate tests**

In `api/client.test.ts`, assert `ApiError.retryAfterSeconds` is 30 for `Retry-After: 30`, undefined for absent/invalid values, and existing status/code/fields/CSRF behavior is unchanged.

In `api/identity.test.ts`, assert challenge and registration use `csrf:false`, registration sends exactly `email,password,challenge_id,challenge,nonce`, password change sends exactly `current_password,new_password`, and no token/password is written to local/session storage.

In `registrationPow.test.ts`:

```ts
import { sha256 } from 'hash-wasm'
import { hasLeadingZeroBits, solveRegistrationChallenge } from './registrationPow'

test('solves exact UTF8 protocol with leading zero bits', async () => {
  const challenge = '00'.repeat(16)
  const nonce = await solveRegistrationChallenge(challenge, 18)
  expect(nonce).toMatch(/^(0|[1-9][0-9]*)$/)
  const digest = await sha256(`${challenge}:${nonce}`)
  expect(hasLeadingZeroBits(digest, 18)).toBe(true)
  expect(hasLeadingZeroBits(digest, 19)).toBe(false)
})
```

Add bit-boundary vectors (`0x00`, `0x01`, `0x80`, multi-byte zeros), cancellation, malformed difficulty, stale worker response, worker error, no main-thread fallback, and termination on unmount.

In `PasswordGate.test.tsx`, prove `must_change_password=true` redirects to `/account/password` without mounting protected children or issuing their API calls; me/logout/password remain available. In `RegisterPage.test.tsx`, cover success, field errors, generic duplicate response, fresh challenge after every attempt, 429 countdown from `retryAfterSeconds`, and Worker unavailable without blocking the main thread.

- [ ] **Step 3: Verify RED**

Run:

```bash
cd web
npm test -- src/api/client.test.ts src/api/identity.test.ts src/auth/registrationPow.test.ts src/auth/RegisterPage.test.tsx src/auth/PasswordGate.test.tsx
```

Expected: FAIL because identity modules, retry metadata, and guards do not exist.

- [ ] **Step 4: Implement strict identity API and PoW worker**

`api/identity.ts` exports:

```ts
export type User = { id: string; email: string; role: 'admin' | 'editor' | 'participant'; must_change_password: boolean }
export type RegistrationChallenge = { challenge_id: string; challenge: string; difficulty: number; expires_at: string }
export const issueRegistrationChallenge = (signal?: AbortSignal) =>
  apiFetch<RegistrationChallenge>('/v1/auth/register/challenge', { method: 'POST', csrf: false, signal })
export const changePassword = (current_password: string, new_password: string, signal?: AbortSignal) =>
  apiFetch<User>('/v1/auth/password/change', { method: 'POST', body: JSON.stringify({ current_password, new_password }), signal })
```

Add `registerParticipant(input)` with the exact request fields above and `csrf:false`. Extend `ApiError` compatibly with `retryAfterSeconds?: number`, parsing only a nonnegative integer header.

`registrationPow.ts` exports `hasLeadingZeroBits(hex,bits)` and `solveRegistrationChallenge(challenge,difficulty)` using canonical decimal nonce and worker-local `sha256`. `registrationPow.worker.ts` uses request IDs and a current-request cancellation guard. `registrationPowClient.ts` owns:

```ts
new Worker(new URL('./registrationPow.worker.ts', import.meta.url), { type: 'module' })
```

It returns a cancellable Promise, terminates on completion/cancel/error, ignores stale request IDs, and never falls back to main-thread hashing. Use worker-local `/// <reference lib="webworker" />`; do not add WebWorker to global DOM libs.

- [ ] **Step 5: Implement registration/password pages and authenticated guards**

`RegisterPage` contains only email/password, obtains a fresh challenge per attempt, shows progress while the worker solves, and uses generic Russian errors. It never displays whether an account exists. On success it calls `AuthProvider.register` and stores nothing in browser storage. Route navigation is connected in Task 11 when `/catalog` exists.

`PasswordChangePage` accepts current/new password, validates 12–128 characters, calls change, updates the authenticated user to `must_change_password=false`, and leaves logout available.

`RequireUser` handles loading/anonymous/error states without changing `RequireStaff`; `RequireAdmin` permits only admin. `PasswordGate` redirects any authenticated user with `must_change_password=true` to `/account/password` and does not mount protected children. `AuthProvider` imports and re-exports `User` from `api/identity` for compatibility, treats `403 account_disabled` from the initial `me` probe as session termination, and exposes `register`/`changePassword` methods using the safe returned user. Export its existing `AuthContext` solely so the typed test fixture from Task 11 can provide auth state without a network probe.

Mount `/account/password` and the password gate around the existing authenticated staff subtree in `App.tsx`; preserve `RequireStaff` and its editor-expiry behavior. Do not mount `/catalog` or `/register` until Task 11 supplies the complete destination flow.

- [ ] **Step 6: Verify GREEN, production Worker bundling, and staff regression**

Run:

```bash
cd web
npm test -- src/api/client.test.ts src/api/identity.test.ts src/auth
npm test
npm run build
```

Expected: all PASS; Vite build emits local worker/WASM assets with no third-party runtime URLs. Existing staff auth/player tests remain PASS.

- [ ] **Step 7: Commit**

```bash
git add web/package.json web/package-lock.json web/src/api web/src/auth web/src/test/fakeWorker.ts web/src/App.tsx
git commit -m "feat: add participant registration interface" -m "Co-Authored-By: Kimi Code <noreply@anthropic.com>"
```

### Task 11: Hybrid catalog, favorites, and history UI

**Files:**

- Create: `web/src/api/catalog.ts`
- Create: `web/src/api/catalog.test.ts`
- Create: `web/src/api/library.ts`
- Create: `web/src/api/library.test.ts`
- Create: `web/src/test/participantFixtures.tsx`
- Create: `web/src/catalog/CatalogRow.tsx`
- Create: `web/src/catalog/CatalogRow.test.tsx`
- Create: `web/src/catalog/CatalogPage.tsx`
- Create: `web/src/catalog/CatalogPage.test.tsx`
- Create: `web/src/library/LibrarySections.tsx`
- Create: `web/src/library/LibrarySections.test.tsx`
- Create: `web/src/catalog/catalog.css`
- Create: `web/src/format.ts`
- Modify: `web/src/packages/PackagesPage.tsx`
- Modify: `web/src/auth/LoginPage.tsx`
- Modify: `web/src/auth/RegisterPage.tsx`
- Modify: `web/src/App.tsx`

- [ ] **Step 1: Write failing API and hybrid-catalog tests**

`api/catalog.test.ts` verifies exact DTOs and URL encoding for query/language/mode/sort/cursor/limit, `next_cursor:null`, abort propagation, and player route path encoding. `api/library.test.ts` verifies PUT/DELETE/POST bodies and that list/history types contain no package/storage fields.

In `CatalogPage.test.tsx`, use `stubFetch` and cover:

```tsx
it('loads independent library sections and appends stable pages', async () => {
  stubFetch({
    'GET /v1/catalog?q=&language=&accompaniment_mode=&sort=newest&limit=24': json(200, { items: [catalogItem('p1')], next_cursor: 'cursor-1' }),
    'GET /v1/catalog?q=&language=&accompaniment_mode=&sort=newest&limit=24&cursor=cursor-1': json(200, { items: [catalogItem('p2')], next_cursor: null }),
    'GET /v1/favorites': json(200, { items: [catalogItem('p1')], next_cursor: null }),
    'GET /v1/history': json(200, { items: [{ ...catalogItem('p1'), last_opened_at: '2026-12-03T10:00:00Z' }], next_cursor: null }),
  })
  renderWithAuth(<CatalogPage />, participantUser())
  expect(await screen.findByRole('link', { name: /Song One/ })).toHaveAttribute('href', '/catalog/p1')
  fireEvent.click(screen.getByRole('button', { name: 'Показать ещё' }))
  expect(await screen.findByText('Song Two')).toBeInTheDocument()
  expect(screen.getAllByText('Song One').length).toBeGreaterThanOrEqual(1)
})
```

Add search `%`/`_`, both filters, all sorts, cursor reset, late-response suppression, append failure retaining rows, main failure showing retry rather than empty catalog, independent section errors, favorite double-click/out-of-order protection, history single delete/clear confirmation, 401 expiry, and 403 disabled logout. Assert passwords/challenges/signed URLs/library/playback position never enter local/session storage.

- [ ] **Step 2: Verify RED**

Run:

```bash
cd web
npm test -- src/api/catalog.test.ts src/api/library.test.ts src/catalog src/library
```

Expected: FAIL because catalog/library modules do not exist.

- [ ] **Step 3: Implement handwritten safe API DTOs and shared test fixtures**

Create `web/src/test/participantFixtures.tsx`:

```tsx
import { render } from '@testing-library/react'
import { MemoryRouter, Route, Routes } from 'react-router'
import { AuthContext, type AuthContextValue, type User } from '../auth/AuthProvider'
import type { CatalogItem, PlayerDescriptor } from '../api/catalog'
import type { Lyrics } from '../editor/types'

export const participantUser = (): User => ({ id: 'participant-1', email: 'person@example.com', role: 'participant', must_change_password: false })
export const adminUser = (): User => ({ id: 'admin-1', email: 'admin@example.com', role: 'admin', must_change_password: false })

export function renderWithAuth(ui: React.ReactNode, user: User, path = '/') {
  const value: AuthContextValue = {
    state: { status: 'authenticated', user },
    login: vi.fn(async () => user), logout: vi.fn(async () => {}), expire: vi.fn(), refresh: vi.fn(),
    register: vi.fn(async () => user), changePassword: vi.fn(async () => user),
  }
  return render(<AuthContext.Provider value={value}><MemoryRouter initialEntries={[path]}>
    <Routes><Route path="/catalog/:productionId" element={ui} /><Route path="*" element={ui} /></Routes>
  </MemoryRouter></AuthContext.Provider>)
}

export const catalogItem = (id: string, over: Partial<CatalogItem> = {}): CatalogItem => ({
  production_id: id, title: id === 'p1' ? 'Song One' : 'Song Two', artist: 'Artist', language: 'ru',
  duration_ms: 5000, accompaniment_mode: 'synth', published_at: '2026-12-03T10:00:00Z', is_favorite: false, ...over,
})

export const playerDescriptor = (over: Partial<PlayerDescriptor> = {}): PlayerDescriptor => ({
  production_id: 'production-1', package_id: 'package-v1', title: 'Song One', artist: 'Artist', language: 'ru',
  duration_ms: 5000, accompaniment_mode: 'synth',
  video: { url: 'http://storage.example/package-v1/final.mp4?signature=test', expires_at: '2026-12-03T10:25:00Z' },
  words: { url: 'http://storage.example/package-v1/words.json?signature=test', expires_at: '2026-12-03T10:25:00Z' }, ...over,
})

export const wordsFixture = (): Lyrics => ({ schema_version: 1, duration_ms: 5000, language: 'ru', lines: [{
  id: '219f3c3b-99b0-4970-a1ed-315f1630bb6b', text: 'Раз', start_ms: 0, end_ms: 1000, confidence: 1,
  words: [{ text: 'Раз', start_ms: 0, end_ms: 1000, confidence: 1 }],
}] })

export const videoElement = () => document.querySelector('video') as HTMLVideoElement
```

Task 10 exports the existing `AuthContext` (not a new auth mechanism) so this helper can supply a fully typed context without a network probe. No test-only method is added to production services.

`api/catalog.ts` exports exactly:

```ts
export type CatalogItem = {
  production_id: string; title: string; artist: string; language: Language
  duration_ms: number; accompaniment_mode: AccompanimentMode
  published_at: string; is_favorite: boolean
}
export type CatalogResponse = { items: CatalogItem[]; next_cursor: string | null }
export type CatalogSort = 'newest' | 'title' | 'artist'
export type CatalogQuery = { q?: string; language?: '' | Language; accompaniment_mode?: '' | AccompanimentMode; sort?: CatalogSort; cursor?: string; limit?: number }
export type PlayerDescriptor = Omit<CatalogItem, 'is_favorite' | 'published_at'> & {
  package_id: string; video: SignedUrl; words: SignedUrl
}
```

`listCatalog(query,signal)` uses `URLSearchParams` and always includes normalized `q`, `language`, `accompaniment_mode`, `sort=newest`, `limit=24`; adds cursor only when nonempty. `getCatalogPlayer(productionID,signal)` calls `/v1/catalog/${encodeURIComponent(productionID)}/player`.

`api/library.ts` exports `listFavorites`, `addFavorite`, `removeFavorite`, `listHistory`, `recordHistoryOpen`, `deleteHistoryEntry`, `clearHistory`; history item is `CatalogItem & {last_opened_at:string}` and open response is `{production_id,last_opened_at}`. All IDs are path-encoded and mutations use the shared CSRF client.

Move `formatDuration` to `web/src/format.ts` and re-import it in `PackagesPage` without changing staff rendering.

- [ ] **Step 4: Implement compact rows and independent library sections**

`CatalogRow` props:

```tsx
type Props = { item: CatalogItem; favoritePending: boolean; onToggleFavorite: (item: CatalogItem) => void }
```

Render a production link, title/artist, language and accompaniment badges, duration, and a keyboard-accessible `aria-pressed` favorite button. No package ID/version/ZIP/staff link.

`LibrarySections` receives separate `favorites`, `history`, `loading/error` states and callbacks. It renders recent first, favorites second, then the general catalog below it. Empty sections show concise hints, not errors. Delete one and clear-all require confirmation and never invoke favorite deletion.

- [ ] **Step 5: Implement request lifecycle and role-aware routing**

`CatalogPage` uses URL search params for `q,language,accompaniment_mode,sort`, in-memory `cursor`, `items`, `pendingFavorites:Set<string>`, and monotonically increasing request IDs plus `AbortController`. Filter changes abort old catalog requests and reset cursor/items. Only the latest request may set state. “Load more” appends and retains old rows on failure.

Favorite toggles disable the clicked row, await the server, update every visible representation by `production_id`, and refresh favorites. A failed later page does not clear prior items. Favorites/history load independently with `Promise.allSettled`; catalog errors remain distinguishable from empty results.

Add `catalog.css` with compact full-width rows, recent/favorites above the list, visible focus states, and a single-column mobile layout at 360px without horizontal page scrolling.

In `App.tsx`, mount `/register` and authenticated `/catalog` under `RequireUser` + `PasswordGate`. Make `/` and post-login/post-registration defaults `/catalog` for participant and `/productions` for staff. Preserve safe role-appropriate `from` redirects. Shell shows catalog to all roles, staff links only to admin/editor, admin links only to admin, and participant identity as the part of email before `@`. Do not modify `RequireStaff` or staff package routes. The player route is connected in Task 12.

- [ ] **Step 6: Verify GREEN, mobile unit coverage, and staff regression**

Run:

```bash
cd web
npm test -- src/api/catalog.test.ts src/api/library.test.ts src/catalog src/library src/auth/LoginPage.test.tsx
npm test
npm run build
```

Expected: all PASS; existing staff package list uses the moved formatter without visual or behavioral changes.

- [ ] **Step 7: Commit**

```bash
git add web/src/api web/src/catalog web/src/library web/src/format.ts web/src/packages/PackagesPage.tsx web/src/auth web/src/App.tsx web/src/test/participantFixtures.tsx
git commit -m "feat: add participant catalog interface" -m "Co-Authored-By: Kimi Code <noreply@anthropic.com>"
```

### Task 12: Shared participant/staff playback integration

**Files:**

- Create: `web/src/packages/KaraokePlayerCore.tsx`
- Modify: `web/src/packages/KaraokePlayer.tsx`
- Modify: `web/src/packages/KaraokePlayer.test.tsx`
- Create: `web/src/catalog/ParticipantPlayerPage.tsx`
- Create: `web/src/catalog/ParticipantPlayerPage.test.tsx`
- Modify: `web/src/App.tsx`

- [ ] **Step 1: Write failing participant adapter and version-boundary tests**

Keep all existing `KaraokePlayer` staff tests unchanged and add `ParticipantPlayerPage.test.tsx`:

```tsx
it('plays latest package and tolerates history failure without staff requests', async () => {
  const descriptor = playerDescriptor({ package_id: 'package-v2', accompaniment_mode: 'demucs_no_vocals' })
  const fetchMock = stubFetch({
    'GET /v1/catalog/production-1/player': json(200, descriptor),
    'POST /v1/history/production-1': json(500, { code: 'internal_error', message: 'Internal error' }),
    [descriptor.words.url]: json(200, wordsFixture()),
  })
  renderWithAuth(<ParticipantPlayerPage />, participantUser(), '/catalog/production-1')
  expect(await screen.findByText('Оригинал без вокала')).toBeInTheDocument()
  expect(screen.getByRole('button', { name: 'Воспроизвести' })).toBeInTheDocument()
  expect(await screen.findByText(/историю обновить не удалось/i)).toBeInTheDocument()
  expect(screen.queryByText(/SoundFont|ZIP|manifest|renderer/i)).not.toBeInTheDocument()
  expect(fetchMock.mock.calls.filter(([url]) => String(url).startsWith('/v1/packages'))).toHaveLength(0)
  expect(videoElement().currentTime).toBe(0)
})
```

Add v1/v2 descriptors, initial playback at zero, direct signed words fetch with `credentials:'omit'` and no CSRF header, invalid words retry, history UPSERT once per opening, latest package after explicit reload, and no resume data in storage. Prove a same-package media refresh preserves position/play intent. When refresh returns a different `package_id`, assert old video and old words stay together, no automatic source swap occurs, and an explicit “Загрузить новую версию” action resets playback to zero.

- [ ] **Step 2: Verify RED**

Run:

```bash
cd web
npm test -- src/packages/KaraokePlayer.test.tsx src/catalog/ParticipantPlayerPage.test.tsx
```

Expected: participant test fails because the core adapter/page do not exist; staff tests establish the unchanged baseline.

- [ ] **Step 3: Extract the existing playback component without changing staff behavior**

Create `KaraokePlayerCore.tsx` by moving only the playback layer from `KaraokePlayer.tsx`, including `parseWords`, active line/word logic, HTML captions, native controls, visibility pause, fullscreen, URL refresh, media errors, and CSS imports. Export:

```ts
export type KaraokePlayerCoreProps = {
  sourceId: string
  resolveVideo: (signal?: AbortSignal) => Promise<SignedUrl>
  loadWords: (signal?: AbortSignal) => Promise<unknown>
}
export function KaraokePlayerCore(props: KaraokePlayerCoreProps): ReactElement
```

`sourceId` resets source/caption/playback state when changed. Refreshing within the same `sourceId` retains position/play intent exactly as the current player does. Memoized callbacks are required so unrelated parent renders do not restart effects. Import `ReactElement` as a type from `react`.

Retain `KaraokePlayer({packageId})` as a thin staff adapter calling existing `getPackageFileURL(packageId,VIDEO_PATH)` and `getPackageFile(packageId,WORDS_PATH)`. Keep `PackagePlayerPage`, metadata, SoundFont/renderer details, production link, and ZIP in the original staff file. Re-export parser/timing helpers compatibly.

- [ ] **Step 4: Implement the participant page and version-change barrier**

`ParticipantPlayerPage` reads `productionId` with `useParams`, aborts on unmount, loads `getCatalogPlayer`, and independently calls `recordHistoryOpen`. History failure sets a nonintrusive warning only. Render title/artist/language/duration/accompaniment plus the core; never render staff details.

Load words directly from the descriptor:

```ts
const loadWords = useCallback(async (signal?: AbortSignal) => {
  const response = await fetch(descriptor.words.url, { credentials: 'omit', signal })
  if (!response.ok) throw new Error('words_unavailable')
  return response.json()
}, [descriptor.words.url])
```

For video resolution, return the descriptor's initial URL once. On subsequent core refreshes, call `getCatalogPlayer(productionId)`. If its `package_id` equals the current descriptor, return only its new video URL and preserve playback. If it differs, leave current video/words untouched, set `updateAvailable=true`, and reject with `Error('package_version_changed')`. The page shows “Доступна новая версия” and an explicit reload button. Explicit reload fetches a fresh descriptor, changes core `sourceId`, clears the warning, and starts at zero.

Mount `/catalog/:productionId` under the same `RequireUser` + `PasswordGate` subtree as `/catalog`. No playback position is persisted.

- [ ] **Step 5: Verify GREEN and complete staff playback regression**

Run:

```bash
cd web
npm test -- src/catalog/ParticipantPlayerPage.test.tsx src/packages/KaraokePlayer.test.tsx
npm test
npm run build
```

Expected: all PASS, including existing signed-URL expiry, same-position refresh, captions, visibility, fullscreen, and WebKit-compatible staff adapter tests.

- [ ] **Step 6: Commit**

```bash
git add web/src/packages web/src/catalog web/src/App.tsx
git commit -m "feat: add participant package player" -m "Co-Authored-By: Kimi Code <noreply@anthropic.com>"
```

### Task 13: Participant administration UI

**Files:**

- Create: `web/src/api/participants.ts`
- Create: `web/src/api/participants.test.ts`
- Create: `web/src/test/adminFixtures.ts`
- Create: `web/src/admin/AdminParticipantsPage.tsx`
- Create: `web/src/admin/AdminParticipantsPage.test.tsx`
- Create: `web/src/admin/ParticipantResetDialog.tsx`
- Create: `web/src/admin/ParticipantResetDialog.test.tsx`
- Create: `web/src/admin/admin.css`
- Modify: `web/src/App.tsx`

- [ ] **Step 1: Write failing admin API, authorization, and one-time-secret tests**

```tsx
it('updates active state only after server confirmation', async () => {
  const fetchMock = stubFetch({
    'GET /v1/admin/participants': json(200, { items: [participantAccount({ active: true })] }),
    'PATCH /v1/admin/participants/user-1': json(204),
  })
  renderWithAuth(<AdminParticipantsPage />, adminUser())
  fireEvent.click(await screen.findByRole('button', { name: 'Отключить' }))
  expect(await screen.findByText('Отключён')).toBeInTheDocument()
  expect(JSON.parse(String(fetchMock.mock.calls.at(-1)?.[1]?.body))).toEqual({ active: false })
})

it('shows reset password only until dialog closes', async () => {
  stubFetch({ 'POST /v1/admin/participants/user-1/password-reset': json(200, { temporary_password: 'temporary-pass-12' }) })
  renderWithAuth(<ParticipantResetDialog account={participantAccount({})} onClose={vi.fn()} />, adminUser())
  fireEvent.change(screen.getByLabelText('Временный пароль'), { target: { value: 'temporary-pass-12' } })
  fireEvent.click(screen.getByRole('button', { name: 'Сбросить пароль' }))
  expect(await screen.findByText('temporary-pass-12')).toBeInTheDocument()
  fireEvent.click(screen.getByRole('button', { name: 'Закрыть' }))
  expect(screen.queryByText('temporary-pass-12')).not.toBeInTheDocument()
})
```

Add list loading/error/retry, enable/disable pending states, validation 11/129 characters, generic reset errors, 401/403 handling, and route tests proving editor/participant cannot mount admin API calls. Assert responses contain no favorites/history and temporary passwords never enter storage or logs.

- [ ] **Step 2: Verify RED**

Run:

```bash
cd web
npm test -- src/api/participants.test.ts src/admin
```

Expected: FAIL because admin modules do not exist.

- [ ] **Step 3: Implement technical-account API, list, and fixtures**

Create `web/src/test/adminFixtures.ts`:

```ts
import type { ParticipantAccount } from '../api/participants'

export const participantAccount = (over: Partial<ParticipantAccount> = {}): ParticipantAccount => ({
  id: 'user-1', email: 'person@example.com', active: true,
  must_change_password: false, created_at: '2026-12-03T10:00:00Z', ...over,
})
```

`api/participants.ts` exports:

```ts
export type ParticipantAccount = { id: string; email: string; active: boolean; must_change_password: boolean; created_at: string }
export type ParticipantList = { items: ParticipantAccount[] }
export const listParticipants = (signal?: AbortSignal) => apiFetch<ParticipantList>('/v1/admin/participants', { signal })
export const setParticipantActive = (id: string, active: boolean) =>
  apiFetch<void>(`/v1/admin/participants/${encodeURIComponent(id)}`, { method: 'PATCH', body: JSON.stringify({ active }) })
export const resetParticipantPassword = (id: string, new_temporary_password: string) =>
  apiFetch<{ temporary_password: string }>(`/v1/admin/participants/${encodeURIComponent(id)}/password-reset`, {
    method: 'POST', body: JSON.stringify({ new_temporary_password }),
  })
```

`AdminParticipantsPage` renders email, active state, forced-change state, and created date only. Disable/enable waits for 204 before changing a row and prevents duplicate pending operations. Errors are generic and retryable; no favorites/history requests exist.

- [ ] **Step 4: Implement accessible one-time reset dialog and route**

`ParticipantResetDialog` uses `role=dialog`, `aria-modal`, labelled input, initial focus, Tab/Shift+Tab trap, Escape close, and focus restoration, following `PublishDialog` accessibility behavior without importing publication logic. Admin supplies a 12–128-character password. After success, replace the form with the returned password and a warning that old sessions were revoked and a change will be required. On close, clear all password state; provide no later “show again” action and no persistence.

Mount `/admin/participants` under `RequireUser` + `PasswordGate` + `RequireAdmin`. Keep the link admin-only in Shell; direct editor/participant navigation must not issue list requests.

- [ ] **Step 5: Verify GREEN and route/auth regression**

Run:

```bash
cd web
npm test -- src/api/participants.test.ts src/admin src/auth src/App.test.tsx
npm test
npm run build
```

Expected: all PASS; admin flow works, staff route guards and participant denials remain intact.

- [ ] **Step 6: Commit**

```bash
git add web/src/api/participants.ts web/src/api/participants.test.ts web/src/admin web/src/App.tsx web/src/test/adminFixtures.ts
git commit -m "feat: add participant administration interface" -m "Co-Authored-By: Kimi Code <noreply@anthropic.com>"
```

### Task 14: Internet deployment configuration and operations documentation

**Files:**

- Modify: `deploy/docker-compose.yml`
- Create: `deploy/Caddyfile.example`
- Modify: `.env.example`
- Modify: `docs/operations.md`
- Modify: `README.md`
- Modify: `.github/workflows/ci.yml`

- [ ] **Step 1: Add a failing deployment-contract check**

Add `TestParticipantDeploymentEnvironment` to `internal/config/config_test.go`: with the documented environment, assert `SECURE_COOKIES=true`, trusted proxies exactly `127.0.0.1/32` and `::1/128`, difficulty 20, all seven rate policies, one-hour challenge/registration windows where documented, and no secrets in validation errors. Also run:

```bash
docker compose -f deploy/docker-compose.yml config --quiet
```

Before implementation, the config test fails because the new documented environment is not parsed.

- [ ] **Step 2: Pass participant configuration through Compose and env example**

Add to the API environment in `deploy/docker-compose.yml`:

```yaml
TRUSTED_PROXIES: ${KARAOKE_TRUSTED_PROXIES:-}
REGISTRATION_POW_DIFFICULTY: ${KARAOKE_REGISTRATION_POW_DIFFICULTY:-20}
RATE_LIMIT_LOGIN: ${KARAOKE_RATE_LIMIT_LOGIN:-5/1m}
RATE_LIMIT_LOGIN_IP: ${KARAOKE_RATE_LIMIT_LOGIN_IP:-30/1m}
RATE_LIMIT_CHALLENGE: ${KARAOKE_RATE_LIMIT_CHALLENGE:-30/1h}
RATE_LIMIT_REGISTRATION_IP: ${KARAOKE_RATE_LIMIT_REGISTRATION_IP:-20/1h}
RATE_LIMIT_REGISTRATION_EMAIL: ${KARAOKE_RATE_LIMIT_REGISTRATION_EMAIL:-5/24h}
RATE_LIMIT_PASSWORD: ${KARAOKE_RATE_LIMIT_PASSWORD:-10/1h}
RATE_LIMIT_ADMIN: ${KARAOKE_RATE_LIMIT_ADMIN:-120/1m}
```

Document the same defaults in `.env.example` using the direct-Go names `TRUSTED_PROXIES`, `REGISTRATION_POW_DIFFICULTY`, and `RATE_LIMIT_*` (without the Compose-only `KARAOKE_` prefix), including the empty trusted-proxy default, difficulty range 18–24, and the warning that multiple API replicas require a shared limiter. Keep local defaults local-only and do not add real credentials.

- [ ] **Step 3: Add a concrete loopback HTTPS reverse-proxy example**

Create `deploy/Caddyfile.example` using the reserved documentation domain:

```caddyfile
karaoke.example.com {
    encode zstd gzip
    reverse_proxy 127.0.0.1:8080
    header Strict-Transport-Security "max-age=31536000; includeSubDomains"
}

s3.karaoke.example.com {
    reverse_proxy 127.0.0.1:9100
    header Strict-Transport-Security "max-age=31536000; includeSubDomains"
}
```

Document replacing both names with venue-controlled DNS names. Caddy terminates TLS and redirects HTTP automatically. Production env must include:

```sh
KARAOKE_API_BIND=127.0.0.1
KARAOKE_MINIO_BIND=127.0.0.1
KARAOKE_S3_PUBLIC_ENDPOINT=https://s3.karaoke.example.com
KARAOKE_CORS_ORIGINS=https://karaoke.example.com
KARAOKE_SECURE_COOKIES=true
KARAOKE_TRUSTED_PROXIES=127.0.0.1/32,::1/128
```

Do not publish PostgreSQL or MinIO console. Only host ports 80/443 need public access; API and MinIO remain loopback. `X-Forwarded-Proto` remains untrusted by Go, and forwarding headers are accepted only from the configured loopback proxy.

- [ ] **Step 4: Document migration, backup, rollback, and participant operations**

Add an operations section with this exact order:

1. Create and verify the existing PostgreSQL + bucket backup from `docs/operations.md`.
2. Ensure the DB role can create `pg_trgm`; migration 8 is nontransactional, migration 9 transactional.
3. Deploy migrations before the new API/frontend and verify `goose_db_version=9`.
4. Recreate API/worker without deleting volumes; worker behavior itself is unchanged.
5. Verify health, admin login, participant registration, v1/v2 playback, and signed S3 HTTPS URLs.
6. For application rollback, restore the previous API/frontend images while keeping additive schema. Do not run SQL down after participant/favorite/history data exists; restore the paired backup only as a separate disaster-recovery decision.

Document default rate policies, single-API-replica limitation, trusted CIDR syntax, challenge cleanup, disable/enable, temporary-password reset/forced change, participant media TTL of `MAX_DURATION_MS+5m`, log redaction, and the prohibition on production demo credentials. Update README's former “No public catalog” statement to “authenticated participant catalog; no anonymous access,” with search/filter/sort/favorites/history and admin management.

- [ ] **Step 5: Verify configuration and documentation gates**

Run:

```bash
go test ./internal/config -count=1
docker compose -f deploy/docker-compose.yml config --quiet
caddy validate --config deploy/Caddyfile.example
```

Expected: Go tests PASS, Compose exits 0, and Caddy reports valid configuration when its CLI is installed. If Caddy is unavailable, record that validation as not run rather than claiming it passed; the other two gates remain mandatory.

Add the existing `docker compose ... config --quiet` gate unchanged to CI if it has been accidentally removed; do not add a production deployment job.

- [ ] **Step 6: Commit**

```bash
git add deploy .env.example docs/operations.md README.md .github/workflows/ci.yml internal/config/config_test.go
git commit -m "docs: add participant internet deployment" -m "Co-Authored-By: Kimi Code <noreply@anthropic.com>"
```

### Task 15: Mocked and real full-stack acceptance plus whole-branch regression

**Files:**

- Create: `web/e2e/support/fakeParticipantApi.ts`
- Create: `web/e2e/participant-catalog.spec.ts`
- Create: `web/e2e/admin-participants.spec.ts`
- Create: `web/e2e/real-participant.spec.ts`
- Modify: `web/e2e/real-pipeline.spec.ts`
- Modify: `web/e2e/support/realStack.ts`
- Modify: `web/playwright.real.config.ts`
- Modify: `.github/workflows/acceptance.yml`
- Modify: `docs/operations.md`
- Modify: `README.md`

- [ ] **Step 1: Add failing mocked participant browser acceptance**

`fakeParticipantApi.ts` is a separate stateful fake; do not alter the editor-specific `FakeApi`. It owns users, challenges, latest package snapshots, favorites/history, active/must-change state, and admin operations. It serves difficulty-18 challenges, checks that a canonical nonce is returned, and records every request. Use the existing real range-served H.264/AAC fixture and add cross-origin JSON words responses with test CORS headers.

`participant-catalog.spec.ts` must run this path with the actual bundled Worker/WASM:

1. Register a new participant and land on `/catalog`.
2. Search/filter/sort and load a second cursor page.
3. Open the stable production URL, play real video past 0.3 seconds, and verify captions.
4. Add favorite and record history; simulate history failure on another open and prove playback still works.
5. Republish the fake production from v1 to v2; reopen and assert a different latest `package_id` while favorite/history retain the production ID.
6. Test invalid challenge retry, 429 Retry-After UI, history single delete/clear, and forced password change.
7. Assert no request to `/v1/packages`, source, revisions, manifest, stems, SoundFont, or ZIP and no third-party requests.
8. Check keyboard navigation and 360/768/1440px layouts for horizontal overflow and video aspect ratio.

`admin-participants.spec.ts` covers admin list/disable/enable/reset, temporary-password gate, session revocation, one-time password visibility, and editor/participant denial. Run the new specs first and verify they fail because the backend-driven fake routes/features are not yet connected end to end.

- [ ] **Step 2: Run mocked acceptance GREEN on all engines**

Run:

```bash
cd web
npx playwright test e2e/participant-catalog.spec.ts e2e/admin-participants.spec.ts --project=chromium
npm run test:e2e
```

Expected: focused Chromium tests PASS, then the entire existing + new mocked matrix PASSes on Chromium, Firefox, and WebKit. Real video continues through the network/range server, not request interception.

- [ ] **Step 3: Add real-stack latest-version acceptance helpers**

Extend `PublishedResult` with `revisionId: string` and `soundfontId: string | null`, but never serialize passwords, temporary passwords, signed URLs, challenges, or nonces. In `real-pipeline.spec.ts`, fetch the staff package after publication and populate these fields from its `revision_id` and `soundfont_id` before `saveResult`. Import `Revision` from `../../src/api/revisions` and `RenderResult` from `../../src/api/packages` in `realStack.ts`.

Define these helpers explicitly:

```ts
async function staffApi<T>(request: APIRequestContext, method: 'GET' | 'POST', path: string, body?: unknown): Promise<T> {
  const response = method === 'GET'
    ? await request.get(path)
    : await request.post(path, { headers: await csrf(request), data: body })
  expect(response.status(), await response.text()).toBeGreaterThanOrEqual(200)
  expect(response.status()).toBeLessThan(300)
  return response.status() === 204 ? undefined as T : await response.json() as T
}

async function waitForPublishedPackage(request: APIRequestContext, render: RenderResult): Promise<string>
```

`waitForPublishedPackage` returns `render.package.id` immediately when present; otherwise it polls `render.job.id` through the existing staff jobs API until `output.published_package_id` appears, and throws on failed/cancelled jobs or timeout.

Use the helper with an explicit request context:

```ts
async function republishWithChangedVisualizer(request: APIRequestContext, result: PublishedResult): Promise<PublishedResult> {
  const revision = await staffApi<Revision>(request, 'GET', `/v1/revisions/${result.revisionId}`)
  const child = await staffApi<Revision>(request, 'POST', `/v1/revisions/${revision.id}/children`, {
    base_version: revision.version,
    score: revision.score,
    lyrics: revision.lyrics,
    visualizer: { ...revision.visualizer, show_wave: !revision.visualizer.show_wave },
    change_summary: 'Participant acceptance: changed visualizer',
  })
  const body = result.mode === 'synth'
    ? { reviewed: true, allow_empty_score: true, accompaniment_mode: 'synth', soundfont_id: result.soundfontId }
    : { reviewed: true, allow_empty_score: true, accompaniment_mode: 'demucs_no_vocals' }
  const render = await staffApi<RenderResult>(request, 'POST', `/v1/revisions/${child.id}/render`, body)
  const packageId = await waitForPublishedPackage(request, render)
  await verifyPackage(request, packageId, join(OUTPUT, packageId), {
    formatVersion: result.mode === 'synth' ? 1 : 2,
    mode: result.mode,
    picture: result.fixture.includes('video') ? 'source' : 'visualizer',
  })
  return { ...result, revisionId: child.id, packageId }
}
```

Before the synth render, require `result.soundfontId` to be a nonempty UUID; separated render must not send it. `staffApi` uses the existing real login/CSRF-cookie extraction and strict status checking.

- [ ] **Step 4: Write and run real participant acceptance**

`real-participant.spec.ts` uses independent staff and participant browser contexts. Generate unique participant credentials in memory. For each already published v1/v2 result:

1. Register through the real PoW endpoint and open the real catalog.
2. Assert production visibility and real participant playback with words.
3. Add favorite and open history.
4. Staff republishes using Step 3's actual changed revision.
5. Reopen `/catalog/{productionId}` and assert the new `package_id`, new signed video/words prefix, playback, and same favorite/history production ID.
6. Attempt staff package/download/revision/source routes with participant request context and assert 403.
7. Admin disables the account: existing session is revoked and login is generic 401. Enable, reset to a temporary password, verify forced change, then set a final password. Favorites/history remain.

Add `real-participant` to `playwright.real.config.ts` after `real-chromium`, and make later real playback projects depend on it so ordering is explicit. Update `.github/workflows/acceptance.yml` to include this project in setup+Chromium before the `--no-deps` Firefox/WebKit command.

Run against a fresh isolated acceptance Compose project, not the default stand:

```bash
cd web
npm run test:e2e:real
```

Expected: setup, both fixture/mode pipelines, real participant flows, and existing Firefox/WebKit playback all PASS. Stop the isolated project with `down` only, never `down -v`.

- [ ] **Step 5: Run the complete regression and build gates**

Use Node 22 for frontend commands:

```bash
go test ./... -count=1
go test ./... -tags=integration -count=1
uv run --locked --directory worker pytest -m 'not slow' --strict-markers
cd web && npm ci && npm test && npm run build && npm run test:e2e
cd ..
docker build -f deploy/api.Dockerfile -t karaoke-api:catalog-test .
docker build -f deploy/worker.Dockerfile -t karaoke-worker:catalog-test .
docker compose -f deploy/docker-compose.yml config --quiet
```

Expected: every command exits 0. Do not claim race-detector or Caddy verification unless those tools were actually available and run. Existing worker results must remain unchanged; no model/checkpoint/download is needed for this subproject.

- [ ] **Step 6: Verify every spec requirement and commit acceptance**

Check the spec line by line: roles/registration, hybrid catalog, latest-only participant projection, search/filter/sort/cursor, favorites/history deletion, password lifecycle, PoW single use, trusted proxies/rate limits, private library data, exact two-file signing, version-consistent playback, migrations, HTTPS documentation, and regression coverage. Record actual counts/results in the final handoff, not estimates.

```bash
git add web/e2e web/playwright.real.config.ts .github/workflows/acceptance.yml docs/operations.md README.md
git commit -m "test: add participant platform acceptance" -m "Co-Authored-By: Kimi Code <noreply@anthropic.com>"
```

After this task, run the required independent whole-branch spec and quality reviews before presenting merge/PR/keep/discard choices.
