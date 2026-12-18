package catalog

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
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"karaoke/internal/database"
)

type catalogTestDatabase struct {
	mu   sync.Mutex
	name string
	dsn  string
	pool *pgxpool.Pool
}

var (
	testBaseURL     *url.URL
	testAdmin       *pgx.Conn
	testAdminMu     sync.Mutex
	testMigrationMu sync.Mutex
	testDatabasesMu sync.Mutex
	testDatabases   map[string]*catalogTestDatabase
)

var catalogIntegrationTests = []string{
	"TestCatalogLatestSearchFiltersAndCursor",
	"TestCatalogFiltersCaseInsensitiveSearchAndFavorites",
	"TestCatalogTitleAndArtistCursorTieBreakers",
	"TestCatalogNewestCursorProductionIDTieBreaker",
	"TestCatalogLatestPackageIDBreaksPublicationTie",
	"TestCatalogCursorRejectsMalformedAndFingerprintChanges",
	"TestCatalogRepublishBetweenCursorPagesDoesNotDuplicateOrSkipOldItems",
	"TestCatalogSnapshotKeepsTitleAndArtistContent",
	"TestCatalogLateCommitKeepsTraversalItems",
	"TestCatalogTraversalExpiryAndCleanup",
	"TestCatalogDefaultAndMaximumLimits",
	"TestCatalogListByProductionsUsesLatestProjection",
	"TestCatalogHidesUnpublishedProductions",
	"TestCatalogTraversalsCappedPerUser",
	"TestCatalogSinglePageResultIsNotPersisted",
	"TestCatalogTraversalJanitorDrainsAllBatches",
	"TestCatalogSweepAllTraversalsStopsOnCancel",
}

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
	flag.Parse()
	u, err := url.Parse(base)
	if err != nil {
		fmt.Fprintln(os.Stderr, "catalog tests: parse database URL:", err)
		os.Exit(1)
	}
	admin, err := pgx.Connect(context.Background(), base)
	if err != nil {
		fmt.Fprintln(os.Stderr, "catalog tests:", err)
		os.Exit(1)
	}
	testBaseURL = u
	testAdmin = admin
	testDatabases = map[string]*catalogTestDatabase{}
	setupStarted := time.Now()
	if err := prepareCatalogTestDatabases(); err != nil {
		fmt.Fprintln(os.Stderr, "catalog tests: setup:", err)
		cleanupCatalogTestDatabases()
		_ = testAdmin.Close(context.Background())
		os.Exit(1)
	}
	setupElapsed := time.Since(setupStarted)
	runStarted := time.Now()
	code := m.Run()
	runElapsed := time.Since(runStarted)
	cleanupStarted := time.Now()
	cleanupCatalogTestDatabases()
	cleanupElapsed := time.Since(cleanupStarted)
	_ = testAdmin.Close(context.Background())
	fmt.Fprintf(os.Stderr, "catalog tests: setup=%s m_run=%s cleanup=%s\n", setupElapsed, runElapsed, cleanupElapsed)
	os.Exit(code)
}

// prepareCatalogTestDatabases performs every selected migration sequentially
// before m.Run, so parallel test execution never includes scratch setup work.
func prepareCatalogTestDatabases() error {
	var selected *regexp.Regexp
	if pattern := flag.Lookup("test.run").Value.String(); pattern != "" {
		var err error
		selected, err = regexp.Compile(pattern)
		if err != nil {
			return err
		}
	}
	ctx := context.Background()
	for _, testName := range catalogIntegrationTests {
		if selected != nil && !selected.MatchString(testName) {
			continue
		}
		state := &catalogTestDatabase{name: "karaoke_catalog_" + randHex(8)}
		u := *testBaseURL
		u.Path = "/" + state.name
		state.dsn = u.String()
		testDatabases[testName] = state
		testAdminMu.Lock()
		_, err := testAdmin.Exec(ctx, "CREATE DATABASE "+state.name)
		testAdminMu.Unlock()
		if err != nil {
			return err
		}
		testMigrationMu.Lock()
		err = database.Up(ctx, state.dsn)
		testMigrationMu.Unlock()
		if err != nil {
			return err
		}
		testAdminMu.Lock()
		_, err = testAdmin.Exec(ctx, "ALTER DATABASE "+state.name+" SET synchronous_commit = OFF")
		testAdminMu.Unlock()
		if err != nil {
			return err
		}
		config, err := pgxpool.ParseConfig(state.dsn)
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

func cleanupCatalogTestDatabases() {
	testDatabasesMu.Lock()
	databases := make([]*catalogTestDatabase, 0, len(testDatabases))
	for _, db := range testDatabases {
		databases = append(databases, db)
	}
	testDatabasesMu.Unlock()
	for _, db := range databases {
		if db.pool != nil {
			db.pool.Close()
		}
	}
	for _, db := range databases {
		if db.name == "" {
			continue
		}
		testAdminMu.Lock()
		_, _ = testAdmin.Exec(context.Background(), "DROP DATABASE IF EXISTS "+db.name+" WITH (FORCE)")
		testAdminMu.Unlock()
	}
}

func testPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	if testBaseURL == nil {
		t.Skip("KARAOKE_TEST_DATABASE_URL not set; skipping catalog integration test")
	}
	testDatabasesMu.Lock()
	state := testDatabases[t.Name()]
	testDatabasesMu.Unlock()
	if state == nil || state.pool == nil {
		t.Fatalf("catalog scratch database was not prepared for %s", t.Name())
	}
	// -count repetitions of one test share its prepared DB/pool but cannot
	// overlap. Different top-level tests run against independent DBs in parallel.
	state.mu.Lock()
	t.Cleanup(state.mu.Unlock)
	return state.pool
}
