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
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"karaoke/internal/auth"
	"karaoke/internal/catalog"
	"karaoke/internal/config"
	"karaoke/internal/contracts"
	"karaoke/internal/database"
	"karaoke/internal/httpapi"
	"karaoke/internal/identity"
	"karaoke/internal/imagesearch"
	"karaoke/internal/jobs"
	"karaoke/internal/library"
	"karaoke/internal/lyricsref"
	"karaoke/internal/packages"
	"karaoke/internal/productions"
	"karaoke/internal/revisions"
	"karaoke/internal/storage"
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

	store, err := storage.New(storage.Config{
		Endpoint:       cfg.S3Endpoint,
		PublicEndpoint: cfg.S3PublicEndpoint,
		Region:         cfg.S3Region,
		Bucket:         cfg.S3Bucket,
		AccessKey:      cfg.S3AccessKey,
		SecretKey:      cfg.S3SecretKey,
	})
	if err != nil {
		return fmt.Errorf("configure object storage: %w", err)
	}
	storageCtx, cancelStorage := context.WithTimeout(ctx, 30*time.Second)
	err = store.EnsureBucket(storageCtx)
	cancelStorage()
	if err != nil {
		return fmt.Errorf("object storage unavailable at %s: %w", cfg.S3Endpoint, err)
	}

	resolver := auth.NewClientIPResolver(cfg.TrustedProxies)
	authSvc := auth.NewService(auth.NewRepository(pool), auth.Options{
		TTL:        cfg.SessionTTL,
		ClientIP:   resolver,
		RateLimits: cfg.RateLimits,
	})
	identityRepo := identity.NewRepository(pool)
	identitySvc := identity.NewService(identityRepo, identity.Options{
		TTL: cfg.SessionTTL, Difficulty: cfg.RegistrationPoWDifficulty, Limits: cfg.RateLimits,
		RegistrationDisabled: !cfg.RegistrationEnabled,
	})
	if !cfg.RegistrationEnabled {
		log.Printf("api: self-registration disabled; participants are added by an admin")
	}
	created, err := authSvc.BootstrapAdmin(ctx, os.Getenv("ADMIN_EMAIL"), os.Getenv("ADMIN_PASSWORD"))
	if err != nil {
		return fmt.Errorf("bootstrap admin: %w", err)
	}
	if created {
		log.Printf("api: bootstrap admin account created")
	}

	// One validator (compiled embedded schemas) checks worker drafts and
	// editor saves alike.
	validator, err := contracts.New()
	if err != nil {
		return fmt.Errorf("compile contracts: %w", err)
	}
	// render_package completions are published only after the verifier has
	// re-read every package object from storage.
	webDist, err := resolveWebDist(cfg)
	if err != nil {
		return err
	}
	productionSvc := productions.NewService(productions.NewRepository(pool), store, productions.Options{MaxSourceBytes: cfg.MaxSourceBytes,
		WhisperModel: cfg.WhisperModel, DemucsModel: cfg.DemucsModel, ScoreTranscriber: cfg.ScoreTranscriber,
		AllowedWhisperModels: cfg.PipelineWhisperModels, AllowedDemucsModels: cfg.PipelineDemucsModels, AllowedScoreTranscribers: cfg.PipelineScoreTranscribers})
	jobSvc := jobs.NewService(jobs.NewRepository(pool), store, jobs.Options{MaxDurationMS: cfg.MaxDurationMS, Objects: store,
		ValidateDraft: validator.ValidateDraft, VerifyPackage: packages.NewVerifier(store, validator).Verify})
	catalogRepo := catalog.NewRepository(pool)
	packageSvc := packages.NewService(packages.NewRepository(pool), store, packages.Options{
		MaxSoundFontBytes: cfg.MaxSoundFontBytes, RendererVersion: cfg.RendererVersion})
	participantMediaTTL := time.Duration(cfg.MaxDurationMS)*time.Millisecond + 5*time.Minute
	catalogSvc := catalog.NewService(catalogRepo, catalog.Options{PlayerSigner: packageSvc, PlayerMediaTTL: participantMediaTTL})
	librarySvc := library.NewService(library.NewRepository(pool, catalogRepo), library.Options{})
	var lyricsSearcher lyricsref.Searcher
	if cfg.LyricsSearchEnabled {
		s, err := lyricsref.NewLRCLIB(cfg.LyricsSearchURL)
		if err != nil {
			return fmt.Errorf("lyrics search: %w", err)
		}
		lyricsSearcher = s
		log.Printf("api: reference lyrics search enabled (%s)", cfg.LyricsSearchURL)
	}
	lyricsSearch := lyricsref.NewHandler(lyricsref.Options{
		Enabled: cfg.LyricsSearchEnabled, Searcher: lyricsSearcher, Productions: productionSvc,
	})
	imageFetcher := imagesearch.NewFetcher()
	imageSigner := imagesearch.NewSigner(imagesearch.RandomKey(), nil)
	var imageFinder imagesearch.Finder
	if cfg.ImageSearchEnabled {
		// Exactly one Searcher per process: its MusicBrainz gate (one request
		// per second, as MusicBrainz requires) is per Searcher, so a second one
		// would double the request rate.
		imageFinder = imagesearch.NewSearcher(imageFetcher, imageSigner, imagesearch.DefaultEndpoints)
		log.Printf("api: background image search enabled")
	}
	imageSearch := imagesearch.NewHandler(imagesearch.Options{
		Enabled: cfg.ImageSearchEnabled, Finder: imageFinder, Signer: imageSigner, Fetcher: imageFetcher,
		Productions: productionSvc, Covers: productionSvc,
	})
	srv := &http.Server{Addr: cfg.ListenAddress, Handler: httpapi.NewRouter(httpapi.Dependencies{
		Auth: authSvc, SecureCookies: cfg.SecureCookies, ClientIP: resolver, Identity: identitySvc,
		Productions:   productionSvc,
		Jobs:          jobSvc,
		WorkerToken:   cfg.WorkerToken,
		Revisions:     revisions.NewService(revisions.NewRepository(pool), revisions.Options{Validator: validator}),
		Packages:      packageSvc,
		Catalog:       catalogSvc,
		CatalogPlayer: catalogSvc,
		Library:       librarySvc,
		LyricsSearch:  lyricsSearch,
		ImageSearch:   imageSearch,
		WebDist:       webDist,
	}), ReadHeaderTimeout: 10 * time.Second}

	// The lease reaper requeues expired leases every 30s (claims also reap);
	// the deletion janitor retries outstanding storage deletion tasks of
	// every kind every DELETION_JANITOR_INTERVAL; the challenge janitor
	// removes expired registration challenges; the catalog janitor removes
	// expired traversals in bounded batches. All stop with the server
	// and are awaited before run returns.
	reaperCtx, stopReaper := context.WithCancel(ctx)
	var background sync.WaitGroup
	background.Add(4)
	go func() {
		defer background.Done()
		jobSvc.RunReaper(reaperCtx, jobs.ReaperInterval)
	}()
	go func() {
		defer background.Done()
		productionSvc.RunDeletionJanitor(reaperCtx, productions.JanitorOptions{Interval: cfg.DeletionJanitorInterval})
	}()
	go func() {
		defer background.Done()
		identity.RunChallengeJanitor(reaperCtx, identityRepo, log.Default())
	}()
	go func() {
		defer background.Done()
		catalog.RunTraversalJanitor(reaperCtx, catalogRepo, log.Default())
	}()
	defer func() {
		stopReaper()
		background.Wait()
	}()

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

// resolveWebDist returns the SPA directory to serve. An explicit WEB_DIST must
// contain index.html (run `npm run build` in web/); the default ./web/dist is
// served only when it has been built, so API-only development keeps working
// (use the Vite dev server for the UI then).
func resolveWebDist(cfg config.Config) (string, error) {
	if cfg.WebDist == "" {
		return "", nil
	}
	info, err := os.Stat(filepath.Join(cfg.WebDist, "index.html"))
	if err == nil && info.Mode().IsRegular() {
		log.Printf("api: serving web UI from %s", cfg.WebDist)
		return cfg.WebDist, nil
	}
	if cfg.WebDistRequired {
		return "", fmt.Errorf("WEB_DIST=%s has no index.html; build the web UI with `npm run build` in web/", cfg.WebDist)
	}
	log.Printf("api: web UI not built at %s; serving the API only", cfg.WebDist)
	return "", nil
}
