package catalog

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/url"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"karaoke/internal/database"
)

var testDatabaseURL string

func randHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

func testUUID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func TestMain(m *testing.M) {
	base := os.Getenv("KARAOKE_TEST_DATABASE_URL")
	if base == "" {
		os.Exit(m.Run())
	}
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, base)
	if err != nil {
		fmt.Fprintln(os.Stderr, "catalog tests:", err)
		os.Exit(1)
	}
	name := "karaoke_catalog_test_" + randHex(6)
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		fmt.Fprintln(os.Stderr, "catalog tests: create scratch database:", err)
		_ = admin.Close(context.Background())
		os.Exit(1)
	}
	u, err := url.Parse(base)
	if err != nil {
		fmt.Fprintln(os.Stderr, "catalog tests: parse database URL:", err)
		_, _ = admin.Exec(context.Background(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
		_ = admin.Close(context.Background())
		os.Exit(1)
	}
	u.Path = "/" + name
	drop := func() {
		_, _ = admin.Exec(context.Background(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
		_ = admin.Close(context.Background())
	}
	if err := database.Up(ctx, u.String()); err != nil {
		drop()
		fmt.Fprintln(os.Stderr, "catalog tests: migrate:", err)
		os.Exit(1)
	}
	// Durability is irrelevant in this unique, disposable database. Avoid WAL
	// flush latency dominating the mandated repeated cursor/republish gate.
	if _, err := admin.Exec(ctx, "ALTER DATABASE "+name+" SET synchronous_commit = OFF"); err != nil {
		drop()
		fmt.Fprintln(os.Stderr, "catalog tests: configure scratch database:", err)
		os.Exit(1)
	}
	testDatabaseURL = u.String()
	code := m.Run()
	drop()
	os.Exit(code)
}

func testPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	if testDatabaseURL == "" {
		t.Skip("KARAOKE_TEST_DATABASE_URL not set; skipping catalog integration test")
	}
	config, err := pgxpool.ParseConfig(testDatabaseURL)
	if err != nil {
		t.Fatal(err)
	}
	// Multi-statement fixture transactions use one simple-protocol round trip.
	// Repository values remain quoted and escaped by pgx.
	config.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}
