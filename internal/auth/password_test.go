package auth

import (
	"errors"
	"strings"
	"testing"
)

func TestPasswordRoundTrip(t *testing.T) {
	hash, err := HashPassword("correct horse battery staple")
	if err != nil {
		t.Fatal(err)
	}
	if !VerifyPassword(hash, "correct horse battery staple") {
		t.Fatal("valid password rejected")
	}
	if VerifyPassword(hash, "wrong") {
		t.Fatal("wrong password accepted")
	}
}

func TestHashPasswordFormatAndSalt(t *testing.T) {
	a, _ := HashPassword("same")
	b, _ := HashPassword("same")
	if a == b {
		t.Fatal("salts must be random")
	}
	if !strings.HasPrefix(a, "$argon2id$v=19$m=65536,t=3,p=1$") {
		t.Fatalf("unexpected format %q", a)
	}
	if strings.HasSuffix(a, "=") {
		t.Fatal("must use raw (unpadded) base64")
	}
}

func TestVerifyPasswordRejectsMalformedHashes(t *testing.T) {
	good, _ := HashPassword("pw")
	parts := strings.Split(good, "$") // "", argon2id, v=19, params, salt, key
	join := func(p []string) string { return strings.Join(p, "$") }
	mod := func(i int, v string) string {
		c := append([]string(nil), parts...)
		c[i] = v
		return join(c)
	}
	cases := map[string]string{
		"empty":          "",
		"garbage":        "not-a-hash",
		"wrong alg":      mod(1, "argon2i"),
		"wrong version":  mod(2, "v=18"),
		"huge memory":    mod(3, "m=4194304,t=3,p=1"),
		"low time":       mod(3, "m=65536,t=1,p=1"),
		"parallelism":    mod(3, "m=65536,t=3,p=8"),
		"bad params":     mod(3, "x"),
		"bad salt b64":   mod(4, "!!!"),
		"short salt":     mod(4, "AAAA"),
		"padded key":     mod(5, parts[5]+"="),
		"short key":      mod(5, "AAAA"),
		"extra field":    good + "$extra",
		"missing field":  join(parts[:5]),
		"plain password": "pw",
	}
	for name, h := range cases {
		t.Run(name, func(t *testing.T) {
			if VerifyPassword(h, "pw") {
				t.Fatal("malformed hash accepted")
			}
		})
	}
}

func TestValidateNewPasswordUsesCharacters(t *testing.T) {
	for _, valid := range []string{
		strings.Repeat("a", 12), strings.Repeat("a", 128),
		strings.Repeat("ё", 12), strings.Repeat("ё", 128),
		strings.Repeat("🔐", 12), strings.Repeat("🔐", 128),
	} {
		if err := ValidateNewPassword(valid); err != nil {
			t.Fatalf("valid password: %v", err)
		}
	}
	for _, invalid := range []string{
		strings.Repeat("a", 11), strings.Repeat("a", 129),
		strings.Repeat("ё", 11), strings.Repeat("ё", 129),
		strings.Repeat("🔐", 11), strings.Repeat("🔐", 129),
	} {
		if !errors.Is(ValidateNewPassword(invalid), ErrPasswordLength) {
			t.Fatalf("expected length error for %q", invalid)
		}
	}
}
