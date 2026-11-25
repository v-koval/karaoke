package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"karaoke/internal/auth"
	"karaoke/internal/config"
	"karaoke/internal/database"
	"karaoke/internal/httpapi"
)

func main() {
	if err := run(); err != nil {
		log.Fatalf("api: %v", err)
	}
}

func run() error {
	migrateOnly := flag.Bool("migrate-only", false, "run migrations up and exit")
	migrateDown := flag.Bool("migrate-down", false, "roll back all migrations and exit (requires ALLOW_MIGRATION_DOWN=true)")
	flag.Parse()

	cfg, err := config.Load()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if *migrateDown {
		if os.Getenv("ALLOW_MIGRATION_DOWN") != "true" {
			return errors.New("-migrate-down requires ALLOW_MIGRATION_DOWN=true")
		}
		if err := database.Down(ctx, cfg.DatabaseURL); err != nil {
			return fmt.Errorf("migrate down: %w", err)
		}
		return nil
	}

	pool, err := pgxpool.New(ctx, cfg.DatabaseURL)
	if err != nil {
		return fmt.Errorf("open pool: %w", err)
	}
	defer pool.Close()
	if err := pool.Ping(ctx); err != nil {
		return fmt.Errorf("ping database: %w", err)
	}
	if err := database.Up(ctx, cfg.DatabaseURL); err != nil {
		return fmt.Errorf("migrate up: %w", err)
	}
	if *migrateOnly {
		return nil
	}

	authSvc := auth.NewService(auth.NewRepository(pool), auth.Options{TTL: cfg.SessionTTL})
	created, err := authSvc.BootstrapAdmin(ctx, os.Getenv("ADMIN_EMAIL"), os.Getenv("ADMIN_PASSWORD"))
	if err != nil {
		return fmt.Errorf("bootstrap admin: %w", err)
	}
	if created {
		log.Printf("api: bootstrap admin account created")
	}

	srv := &http.Server{Addr: cfg.ListenAddress, Handler: httpapi.NewRouter(httpapi.Dependencies{Auth: authSvc}), ReadHeaderTimeout: 10 * time.Second}
	errCh := make(chan error, 1)
	go func() { errCh <- srv.ListenAndServe() }()
	select {
	case err := <-errCh:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	case <-ctx.Done():
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("shutdown: %w", err)
	}
	return nil
}
