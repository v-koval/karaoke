package identity

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/url"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"

	"karaoke/internal/database"
)

// Integration tests use a uniquely named, fully migrated scratch database.
// They skip only when KARAOKE_TEST_DATABASE_URL is unset.
var testDatabaseURL string

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func TestMain(m *testing.M) {
	base := os.Getenv("KARAOKE_TEST_DATABASE_URL")
	if base == "" {
		os.Exit(m.Run())
	}
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, base)
	if err != nil {
		fmt.Fprintln(os.Stderr, "identity tests:", err)
		os.Exit(1)
	}
	name := "karaoke_identity_test_" + randHex(6)
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		fmt.Fprintln(os.Stderr, "identity tests: create scratch database:", err)
		os.Exit(1)
	}
	u, _ := url.Parse(base)
	u.Path = "/" + name
	drop := func() {
		_, _ = admin.Exec(context.Background(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
		admin.Close(context.Background())
	}
	if err := database.Up(ctx, u.String()); err != nil {
		drop()
		fmt.Fprintln(os.Stderr, "identity tests: migrate:", err)
		os.Exit(1)
	}
	testDatabaseURL = u.String()
	code := m.Run()
	drop()
	os.Exit(code)
}
