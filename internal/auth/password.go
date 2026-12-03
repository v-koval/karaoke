// Package auth implements staff authentication, sessions, CSRF and role authorization.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
)

const (
	argonVersion = argon2.Version // 19
	argonMemory  = 64 * 1024      // KiB
	argonTime    = 3
	argonThreads = 1
	argonSaltLen = 16
	argonKeyLen  = 32
)

// ErrPasswordServiceBusy means no Argon2 slot became available in time.
var ErrPasswordServiceBusy = errors.New("auth: password service busy")

var ErrPasswordLength = errors.New("auth: password must contain 12-128 characters")

func ValidateNewPassword(password string) error {
	n := utf8.RuneCountInString(password)
	if n < 12 || n > 128 {
		return ErrPasswordLength
	}
	return nil
}

const (
	argonConcurrency = 2 // at most 2 x 64 MiB of Argon2 memory, process-wide
	argonMaxWait     = 2 * time.Second
)

// workGate is a counting semaphore with a bounded wait; there is no queue
// beyond the callers' own goroutines.
type workGate struct {
	slots chan struct{}
	wait  time.Duration
}

func newWorkGate(capacity int, wait time.Duration) *workGate {
	return &workGate{slots: make(chan struct{}, capacity), wait: wait}
}

// Do runs fn while holding a slot, or returns ErrPasswordServiceBusy if no slot
// frees up within the wait or ctx ends first.
func (g *workGate) Do(ctx context.Context, fn func()) error {
	t := time.NewTimer(g.wait)
	defer t.Stop()
	select {
	case g.slots <- struct{}{}:
	case <-t.C:
		return ErrPasswordServiceBusy
	case <-ctx.Done():
		return ErrPasswordServiceBusy
	}
	defer func() { <-g.slots }()
	fn()
	return nil
}

// argonGate bounds every Argon2 computation in the process.
var argonGate = newWorkGate(argonConcurrency, argonMaxWait)

var b64 = base64.RawStdEncoding.Strict()

// HashPassword returns an Argon2id hash in standard modular-crypt encoding.
func HashPassword(password string) (string, error) {
	return HashPasswordContext(context.Background(), password)
}

// HashPasswordContext is HashPassword bounded by the global Argon2 gate.
func HashPasswordContext(ctx context.Context, password string) (string, error) {
	salt := make([]byte, argonSaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("generate salt: %w", err)
	}
	var key []byte
	if err := argonGate.Do(ctx, func() {
		key = argon2.IDKey([]byte(password), salt, argonTime, argonMemory, argonThreads, argonKeyLen)
	}); err != nil {
		return "", err
	}
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argonVersion, argonMemory, argonTime, argonThreads, b64.EncodeToString(salt), b64.EncodeToString(key)), nil
}

var errMalformedHash = errors.New("malformed password hash")

func decodeHash(encoded string) (salt, key []byte, err error) {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[0] != "" || parts[1] != "argon2id" {
		return nil, nil, errMalformedHash
	}
	if parts[2] != fmt.Sprintf("v=%d", argonVersion) {
		return nil, nil, errMalformedHash
	}
	// Parameters must match exactly; this also prevents attacker-chosen costs.
	if parts[3] != fmt.Sprintf("m=%d,t=%d,p=%d", argonMemory, argonTime, argonThreads) {
		return nil, nil, errMalformedHash
	}
	if salt, err = b64.DecodeString(parts[4]); err != nil || len(salt) != argonSaltLen {
		return nil, nil, errMalformedHash
	}
	if key, err = b64.DecodeString(parts[5]); err != nil || len(key) != argonKeyLen {
		return nil, nil, errMalformedHash
	}
	return salt, key, nil
}

// VerifyPassword reports whether password matches the encoded hash. Malformed
// hashes and a busy password service simply fail verification.
func VerifyPassword(encoded, password string) bool {
	ok, _ := VerifyPasswordContext(context.Background(), encoded, password)
	return ok
}

// VerifyPasswordContext is VerifyPassword bounded by the global Argon2 gate. It
// returns ErrPasswordServiceBusy when no slot is available in time. Malformed
// hashes return (false, nil) without consuming a slot.
func VerifyPasswordContext(ctx context.Context, encoded, password string) (bool, error) {
	salt, key, err := decodeHash(encoded)
	if err != nil {
		return false, nil
	}
	var got []byte
	if err := argonGate.Do(ctx, func() {
		got = argon2.IDKey([]byte(password), salt, argonTime, argonMemory, argonThreads, argonKeyLen)
	}); err != nil {
		return false, err
	}
	return subtle.ConstantTimeCompare(got, key) == 1, nil
}
