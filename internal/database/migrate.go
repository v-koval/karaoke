// Package database runs schema migrations.
package database

import (
	"context"
	"database/sql"
	"fmt"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"karaoke/migrations"
)

func run(ctx context.Context, databaseURL string, fn func(context.Context, *sql.DB, string) error) error {
	db, err := sql.Open("pgx", databaseURL)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer db.Close()
	if err := db.PingContext(ctx); err != nil {
		return fmt.Errorf("ping database: %w", err)
	}
	goose.SetBaseFS(migrations.FS)
	if err := goose.SetDialect("postgres"); err != nil {
		return err
	}
	return fn(ctx, db, ".")
}

func Up(ctx context.Context, databaseURL string) error {
	return run(ctx, databaseURL, func(ctx context.Context, db *sql.DB, dir string) error {
		return goose.UpContext(ctx, db, dir)
	})
}

// Down rolls back every migration.
func Down(ctx context.Context, databaseURL string) error {
	return run(ctx, databaseURL, func(ctx context.Context, db *sql.DB, dir string) error {
		return goose.DownToContext(ctx, db, dir, 0)
	})
}
