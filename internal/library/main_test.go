package library

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"flag"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"karaoke/internal/database"
)

type libraryTestDatabase struct {
	mu   sync.Mutex
	name string
	pool *pgxpool.Pool
}

var (
	libraryTestBaseURL *url.URL
	libraryTestAdmin   *pgx.Conn
	libraryTestDBs     map[string]*libraryTestDatabase
)

var libraryIntegrationTests = []string{
	"TestLibraryIsolationAndLatestFollowing",
	"TestLibraryConcurrentUpsertsAreActorScoped",
	"TestLibraryFavoriteDeleteIdempotentAndNotFoundTargets",
	"TestLibraryFavoriteCursorStableUnderConcurrentInserts",
	"TestLibraryHistoryCursorStableUnderConcurrentInserts",
	"TestLibraryCursorRejectsInvalidFingerprintAndKind",
	"TestLibraryRepositoryRejectsYearZeroCursor",
	"TestLibraryDefaultAndMaximumLimits",
	"TestLibraryAuthenticationAndStaffAuthorization",
}

func libraryRandHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

func libraryTestUUID() string {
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
	flag.Parse()
	u, err := url.Parse(base)
	if err != nil {
		fmt.Fprintln(os.Stderr, "library tests: parse database URL:", err)
		os.Exit(1)
	}
	admin, err := pgx.Connect(context.Background(), base)
	if err != nil {
		fmt.Fprintln(os.Stderr, "library tests:", err)
		os.Exit(1)
	}
	libraryTestBaseURL = u
	libraryTestAdmin = admin
	libraryTestDBs = map[string]*libraryTestDatabase{}
	if err := prepareLibraryTestDatabases(); err != nil {
		fmt.Fprintln(os.Stderr, "library tests: setup:", err)
		cleanupLibraryTestDatabases()
		_ = admin.Close(context.Background())
		os.Exit(1)
	}
	code := m.Run()
	cleanupLibraryTestDatabases()
	_ = admin.Close(context.Background())
	os.Exit(code)
}

// Every selected integration test gets a unique, fully migrated database before
// m.Run. Repetitions share only their own database and serialize through its mutex.
func prepareLibraryTestDatabases() error {
	var selected *regexp.Regexp
	if pattern := flag.Lookup("test.run").Value.String(); pattern != "" {
		var err error
		selected, err = regexp.Compile(pattern)
		if err != nil {
			return err
		}
	}
	ctx := context.Background()
	for _, testName := range libraryIntegrationTests {
		if selected != nil && !selected.MatchString(testName) {
			continue
		}
		state := &libraryTestDatabase{name: "karaoke_library_" + libraryRandHex(8)}
		libraryTestDBs[testName] = state
		if _, err := libraryTestAdmin.Exec(ctx, "CREATE DATABASE "+state.name); err != nil {
			return err
		}
		u := *libraryTestBaseURL
		u.Path = "/" + state.name
		if err := database.Up(ctx, u.String()); err != nil {
			return err
		}
		if _, err := libraryTestAdmin.Exec(ctx, "ALTER DATABASE "+state.name+" SET synchronous_commit = OFF"); err != nil {
			return err
		}
		config, err := pgxpool.ParseConfig(u.String())
		if err != nil {
			return err
		}
		config.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
		pool, err := pgxpool.NewWithConfig(ctx, config)
		if err != nil {
			return err
		}
		state.pool = pool
	}
	return nil
}

func cleanupLibraryTestDatabases() {
	for _, db := range libraryTestDBs {
		if db.pool != nil {
			db.pool.Close()
		}
	}
	for _, db := range libraryTestDBs {
		_, _ = libraryTestAdmin.Exec(context.Background(), "DROP DATABASE IF EXISTS "+db.name+" WITH (FORCE)")
	}
}

func libraryTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	if libraryTestBaseURL == nil {
		t.Skip("KARAOKE_TEST_DATABASE_URL not set; skipping library integration test")
	}
	state := libraryTestDBs[t.Name()]
	if state == nil || state.pool == nil {
		t.Fatalf("library scratch database was not prepared for %s", t.Name())
	}
	state.mu.Lock()
	t.Cleanup(state.mu.Unlock)
	return state.pool
}
