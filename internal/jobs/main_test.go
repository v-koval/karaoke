package jobs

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

// The job queue tests need exclusive ownership of the queue: Claim takes the
// oldest available job in the whole database, so sharing the developer
// database with concurrently running packages (productions creates ingest
// jobs) would make claims nondeterministic. TestMain therefore creates a
// scratch database next to KARAOKE_TEST_DATABASE_URL, migrates it to the
// latest version and drops it afterwards. The role needs CREATEDB (the compose
// superuser has it). Without KARAOKE_TEST_DATABASE_URL these tests skip.
var testDatabaseURL string

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// scratchDatabase creates an empty database and returns its URL and a drop func.
func scratchDatabase(ctx context.Context, baseURL, prefix string) (string, func(), error) {
	admin, err := pgx.Connect(ctx, baseURL)
	if err != nil {
		return "", nil, err
	}
	name := prefix + randHex(6)
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		admin.Close(ctx)
		return "", nil, fmt.Errorf("create scratch database: %w", err)
	}
	u, err := url.Parse(baseURL)
	if err != nil {
		admin.Close(ctx)
		return "", nil, err
	}
	u.Path = "/" + name
	drop := func() {
		_, _ = admin.Exec(context.Background(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
		admin.Close(context.Background())
	}
	return u.String(), drop, nil
}

func TestMain(m *testing.M) {
	base := os.Getenv("KARAOKE_TEST_DATABASE_URL")
	if base == "" {
		os.Exit(m.Run())
	}
	ctx := context.Background()
	dbURL, drop, err := scratchDatabase(ctx, base, "karaoke_jobs_test_")
	if err != nil {
		fmt.Fprintln(os.Stderr, "jobs tests:", err)
		os.Exit(1)
	}
	if err := database.Up(ctx, dbURL); err != nil {
		drop()
		fmt.Fprintln(os.Stderr, "jobs tests: migrate:", err)
		os.Exit(1)
	}
	testDatabaseURL = dbURL
	code := m.Run()
	drop()
	os.Exit(code)
}
