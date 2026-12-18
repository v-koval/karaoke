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
	if base == "" {
		t.Skip("KARAOKE_TEST_DATABASE_URL is not set")
	}
	ctx := context.Background()
	admin, err := sql.Open("pgx", base)
	if err != nil {
		t.Fatal(err)
	}
	raw := make([]byte, 6)
	if _, err = rand.Read(raw); err != nil {
		t.Fatal(err)
	}
	name := "karaoke_migration_" + hex.EncodeToString(raw)
	if _, err = admin.ExecContext(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	db, err := sql.Open("pgx", u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		db.Close()
		_, _ = admin.ExecContext(context.Background(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
		admin.Close()
	})
	goose.SetBaseFS(migrations.FS)
	if err := goose.SetDialect("postgres"); err != nil {
		t.Fatal(err)
	}
	if err := goose.UpToContext(ctx, db, ".", version); err != nil {
		t.Fatal(err)
	}
	return db, u.String()
}

func TestCatalogTraversalMigration(t *testing.T) {
	db, _ := migrationDB(t, 9)
	ctx := context.Background()
	if err := goose.UpToContext(ctx, db, ".", 10); err != nil {
		t.Fatal(err)
	}
	var exists bool
	if err := db.QueryRowContext(ctx, `SELECT to_regclass('catalog_traversals') IS NOT NULL`).Scan(&exists); err != nil || !exists {
		t.Fatalf("catalog_traversals exists=%v err=%v", exists, err)
	}
	for _, index := range []string{"catalog_traversals_lookup_idx", "catalog_traversals_expiry_idx"} {
		if err := db.QueryRowContext(ctx, `SELECT to_regclass($1) IS NOT NULL`, index).Scan(&exists); err != nil || !exists {
			t.Fatalf("%s exists=%v err=%v", index, exists, err)
		}
	}
	var userID, traversalID string
	if err := db.QueryRowContext(ctx, `INSERT INTO users(email,password_hash,role)
		VALUES('traversal@migration.test','hash','editor') RETURNING id::text`).Scan(&userID); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, `INSERT INTO catalog_traversals(user_id,filter_fingerprint,items,expires_at)
		VALUES($1::uuid,$2,'[]',now()+interval '1 hour') RETURNING id::text`, userID, strings.Repeat("ab", 32)).Scan(&traversalID); err != nil {
		t.Fatal(err)
	}
	if traversalID == "" {
		t.Fatal("traversal UUID was not generated")
	}
	if err := goose.DownContext(ctx, db, "."); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, `SELECT to_regclass('catalog_traversals') IS NULL`).Scan(&exists); err != nil || !exists {
		t.Fatalf("catalog_traversals down exists=%v err=%v", exists, err)
	}
}

func TestParticipantMigrationPreservesStaffAndGuardsLibraryData(t *testing.T) {
	db, _ := migrationDB(t, 7)
	ctx := context.Background()
	var staffID string
	err := db.QueryRowContext(ctx, `INSERT INTO users(email,password_hash,role)
        VALUES('staff@migration.test','hash','editor') RETURNING id::text`).Scan(&staffID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO sessions(user_id,token_hash,csrf_hash,expires_at)
        VALUES($1::uuid,decode(repeat('01',32),'hex'),decode(repeat('02',32),'hex'),now()+interval '1 hour')`, staffID); err != nil {
		t.Fatal(err)
	}
	if err := goose.UpToContext(ctx, db, ".", 10); err != nil {
		t.Fatal(err)
	}
	if err := goose.DownContext(ctx, db, "."); err != nil {
		t.Fatal(err)
	} // migration 10 does not affect participant/library compatibility checks
	var survivingSessions int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM sessions WHERE user_id=$1::uuid`, staffID).Scan(&survivingSessions); err != nil || survivingSessions != 1 {
		t.Fatalf("staff sessions=%d err=%v", survivingSessions, err)
	}

	var participantID string
	err = db.QueryRowContext(ctx, `INSERT INTO users(email,password_hash,role)
        VALUES('person@migration.test','hash','participant') RETURNING id::text,must_change_password`).Scan(&participantID, new(bool))
	if err != nil {
		t.Fatal(err)
	}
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
	if _, err := db.ExecContext(ctx, `DELETE FROM users WHERE id=$1::uuid`, participantID); err != nil {
		t.Fatal(err)
	}

	var productionID string
	if err := db.QueryRowContext(ctx, `INSERT INTO productions(title,language,created_by)
        VALUES('Guard','en',$1::uuid) RETURNING id::text`, staffID).Scan(&productionID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO favorites(user_id,production_id) VALUES($1::uuid,$2::uuid)`, staffID, productionID); err != nil {
		t.Fatal(err)
	}
	err = goose.DownContext(ctx, db, ".")
	if !errors.As(err, &pgErr) || pgErr.Code != "P0001" {
		t.Fatalf("favorite down guard: %v", err)
	}

	if _, err := db.ExecContext(ctx, `DELETE FROM favorites WHERE user_id=$1::uuid`, staffID); err != nil {
		t.Fatal(err)
	}
	if err := goose.DownContext(ctx, db, "."); err != nil {
		t.Fatal(err)
	} // migration 9
	if err := goose.DownContext(ctx, db, "."); err != nil {
		t.Fatal(err)
	} // migration 8 keeps enum value
	var roleExists bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(
        SELECT 1 FROM pg_enum e JOIN pg_type ty ON ty.oid=e.enumtypid
        WHERE ty.typname='user_role' AND e.enumlabel='participant')`).Scan(&roleExists); err != nil || !roleExists {
		t.Fatalf("participant enum must remain: exists=%v err=%v", roleExists, err)
	}
}

func TestCoverSourcesMigrationUpDownUp(t *testing.T) {
	db, _ := migrationDB(t, 10)
	ctx := context.Background()
	exists := func() bool {
		var ok bool
		if err := db.QueryRowContext(ctx, `SELECT to_regclass('cover_sources') IS NOT NULL`).Scan(&ok); err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if exists() {
		t.Fatal("cover_sources must not exist before the migration")
	}
	if err := goose.UpToContext(ctx, db, ".", 11); err != nil {
		t.Fatal(err)
	}
	if !exists() {
		t.Fatal("cover_sources missing after up to 11")
	}
	if err := goose.DownToContext(ctx, db, ".", 10); err != nil {
		t.Fatal(err)
	}
	if exists() {
		t.Fatal("cover_sources still exists after down")
	}
	if err := goose.UpToContext(ctx, db, ".", 11); err != nil {
		t.Fatal(err)
	}
	if !exists() {
		t.Fatal("cover_sources missing after second up")
	}
}

func TestProductionRemovalMigrationUpDownUp(t *testing.T) {
	db, _ := migrationDB(t, 11)
	ctx := context.Background()
	state := func() (column, table bool) {
		if err := db.QueryRowContext(ctx, `SELECT
  EXISTS (SELECT 1 FROM information_schema.columns WHERE table_name = 'productions' AND column_name = 'unpublished_at'),
  to_regclass('production_purges') IS NOT NULL`).Scan(&column, &table); err != nil {
			t.Fatal(err)
		}
		return
	}
	allowsScopedDelete := func() bool {
		var src string
		if err := db.QueryRowContext(ctx, `SELECT prosrc FROM pg_proc WHERE proname = 'reject_published_package_change'`).Scan(&src); err != nil {
			t.Fatal(err)
		}
		return strings.Contains(src, "karaoke.deleting_production")
	}
	if c, tb := state(); c || tb || allowsScopedDelete() {
		t.Fatal("removal schema must not exist before the migration")
	}
	if err := goose.UpToContext(ctx, db, ".", 12); err != nil {
		t.Fatal(err)
	}
	if c, tb := state(); !c || !tb || !allowsScopedDelete() {
		t.Fatalf("after up: column=%v table=%v", c, tb)
	}
	if err := goose.DownToContext(ctx, db, ".", 11); err != nil {
		t.Fatal(err)
	}
	if c, tb := state(); c || tb || allowsScopedDelete() {
		t.Fatalf("after down: column=%v table=%v", c, tb)
	}
	if err := goose.UpToContext(ctx, db, ".", 12); err != nil {
		t.Fatal(err)
	}
	if c, tb := state(); !c || !tb || !allowsScopedDelete() {
		t.Fatal("after second up")
	}
}
