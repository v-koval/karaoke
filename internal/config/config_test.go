package config

import (
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func setValidEnv(t *testing.T) {
	t.Helper()
	t.Setenv("DATABASE_URL", "postgres://test")
	t.Setenv("WORKER_TOKEN", "0123456789abcdef0123456789abcdef")
	t.Setenv("S3_ENDPOINT", "http://localhost:9100")
	t.Setenv("S3_PUBLIC_ENDPOINT", "")
	t.Setenv("S3_REGION", "us-east-1")
	t.Setenv("S3_BUCKET", "karaoke")
	t.Setenv("S3_ACCESS_KEY", "karaoke")
	t.Setenv("S3_SECRET_KEY", "karaoke-local-only")
	t.Setenv("SESSION_TTL", "")
	t.Setenv("MAX_SOURCE_BYTES", "")
	t.Setenv("MAX_DURATION_MS", "")
	t.Setenv("LISTEN_ADDRESS", "")
	t.Setenv("MAX_SOUNDFONT_BYTES", "")
	t.Setenv("RENDERER_VERSION", "")
	t.Setenv("WEB_DIST", "")
	t.Setenv("ASR_WHISPER_MODEL", "")
	t.Setenv("DEMUCS_MODEL", "")
	t.Setenv("SCORE_TRANSCRIBER", "")
	t.Setenv("SECURE_COOKIES", "")
	t.Setenv("DELETION_JANITOR_INTERVAL", "")
	for _, k := range []string{"DB_HOST", "DB_PORT", "DB_USER", "DB_PASSWORD", "DB_NAME", "DB_SSLMODE"} {
		t.Setenv(k, "")
	}
}

// Compose passes the raw database credentials separately; the API builds the
// DSN with net/url so URL-significant characters reach PostgreSQL unchanged.
func TestLoadBuildsDatabaseURLFromSeparateVariables(t *testing.T) {
	setValidEnv(t)
	t.Setenv("DATABASE_URL", "")
	password := `p@ss:w/rd#?%&=+ $'"x`
	t.Setenv("DB_HOST", "postgres")
	t.Setenv("DB_USER", "kara oke@venue")
	t.Setenv("DB_PASSWORD", password)
	t.Setenv("DB_NAME", "karaoke/prod")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	pc, err := pgx.ParseConfig(cfg.DatabaseURL)
	if err != nil {
		t.Fatalf("DSN does not parse: %v", err)
	}
	if pc.Host != "postgres" || pc.Port != 5432 || pc.User != "kara oke@venue" || pc.Password != password || pc.Database != "karaoke/prod" {
		t.Fatalf("parsed %s@%s:%d/%s password ok=%v", pc.User, pc.Host, pc.Port, pc.Database, pc.Password == password)
	}
	if !strings.Contains(cfg.DatabaseURL, "sslmode=disable") {
		t.Fatal("sslmode default")
	}
	t.Setenv("DB_PORT", "6543")
	t.Setenv("DB_SSLMODE", "require")
	cfg, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	if pc, err = pgx.ParseConfig(cfg.DatabaseURL); err != nil || pc.Port != 6543 || !strings.Contains(cfg.DatabaseURL, "sslmode=require") {
		t.Fatalf("port/sslmode %v", err)
	}
}

func TestLoadDatabaseConfigurationRules(t *testing.T) {
	// An explicit DATABASE_URL wins (existing deployments keep working).
	setValidEnv(t)
	t.Setenv("DB_HOST", "ignored")
	t.Setenv("DB_USER", "u")
	t.Setenv("DB_PASSWORD", "p")
	t.Setenv("DB_NAME", "d")
	if cfg, err := Load(); err != nil || cfg.DatabaseURL != "postgres://test" {
		t.Fatalf("explicit DATABASE_URL %q %v", cfg.DatabaseURL, err)
	}
	// Without DATABASE_URL, host, user and name are required; errors never contain the password.
	for _, missing := range []string{"DB_HOST", "DB_USER", "DB_NAME"} {
		setValidEnv(t)
		t.Setenv("DATABASE_URL", "")
		t.Setenv("DB_HOST", "postgres")
		t.Setenv("DB_USER", "u")
		t.Setenv("DB_PASSWORD", "very-secret-password")
		t.Setenv("DB_NAME", "d")
		t.Setenv(missing, "")
		_, err := Load()
		if err == nil || strings.Contains(err.Error(), "very-secret-password") {
			t.Fatalf("missing %s: %v", missing, err)
		}
	}
	setValidEnv(t)
	t.Setenv("DATABASE_URL", "")
	t.Setenv("DB_HOST", "postgres")
	t.Setenv("DB_USER", "u")
	t.Setenv("DB_PASSWORD", "very-secret-password")
	t.Setenv("DB_NAME", "d")
	for _, bad := range []string{"0", "70000", "abc"} {
		t.Setenv("DB_PORT", bad)
		if _, err := Load(); err == nil || strings.Contains(err.Error(), "very-secret-password") {
			t.Fatalf("DB_PORT %q: %v", bad, err)
		}
	}
}

// The pipeline model defaults are copied into every new ingest job's
// parameters; production uses small/htdemucs, acceptance overrides to tiny.
func TestLoadPipelineModelDefaultsAndOverrides(t *testing.T) {
	setValidEnv(t)
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.WhisperModel != "small" || cfg.DemucsModel != "htdemucs" {
		t.Fatalf("model defaults whisper=%q demucs=%q", cfg.WhisperModel, cfg.DemucsModel)
	}
	t.Setenv("ASR_WHISPER_MODEL", "tiny")
	t.Setenv("DEMUCS_MODEL", "htdemucs_ft")
	if cfg, err = Load(); err != nil || cfg.WhisperModel != "tiny" || cfg.DemucsModel != "htdemucs_ft" {
		t.Fatalf("model overrides %q %q %v", cfg.WhisperModel, cfg.DemucsModel, err)
	}
	t.Setenv("ASR_WHISPER_MODEL", "large-v3")
	if cfg, err = Load(); err != nil || cfg.WhisperModel != "large-v3" {
		t.Fatalf("large-v3 %q %v", cfg.WhisperModel, err)
	}
	// Same grammar as the worker: model size names, never paths or repo ids.
	for _, bad := range []string{"../tiny", "Systran/faster-whisper-tiny", "Tiny", "a..b", "-tiny", strings.Repeat("t", 49)} {
		t.Setenv("ASR_WHISPER_MODEL", bad)
		if _, err := Load(); err == nil {
			t.Fatalf("ASR_WHISPER_MODEL %q accepted", bad)
		}
	}
	t.Setenv("ASR_WHISPER_MODEL", "")
	for _, bad := range []string{"HTDemucs", "ht-demucs", "/models/x", strings.Repeat("d", 33)} {
		t.Setenv("DEMUCS_MODEL", bad)
		if _, err := Load(); err == nil {
			t.Fatalf("DEMUCS_MODEL %q accepted", bad)
		}
	}
}

func TestLoadScoreTranscriber(t *testing.T) {
	setValidEnv(t)
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ScoreTranscriber != "basic_pitch" {
		t.Fatalf("score transcriber default %q", cfg.ScoreTranscriber)
	}
	t.Setenv("SCORE_TRANSCRIBER", "mr_mt3")
	if cfg, err = Load(); err != nil || cfg.ScoreTranscriber != "mr_mt3" {
		t.Fatalf("score transcriber override %q %v", cfg.ScoreTranscriber, err)
	}
	for _, bad := range []string{"MT3", "auto", "../mr_mt3"} {
		t.Setenv("SCORE_TRANSCRIBER", bad)
		if _, err := Load(); err == nil {
			t.Fatalf("SCORE_TRANSCRIBER %q accepted", bad)
		}
	}
}

func TestLoadWebDist(t *testing.T) {
	setValidEnv(t)
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.WebDist != "./web/dist" || cfg.WebDistRequired {
		t.Fatalf("web dist default %q required=%v", cfg.WebDist, cfg.WebDistRequired)
	}
	t.Setenv("WEB_DIST", "/srv/karaoke/web")
	if cfg, err = Load(); err != nil || cfg.WebDist != "/srv/karaoke/web" || !cfg.WebDistRequired {
		t.Fatalf("explicit web dist %q required=%v %v", cfg.WebDist, cfg.WebDistRequired, err)
	}
	t.Setenv("WEB_DIST", "off")
	if cfg, err = Load(); err != nil || cfg.WebDist != "" || cfg.WebDistRequired {
		t.Fatalf("disabled web dist %q required=%v %v", cfg.WebDist, cfg.WebDistRequired, err)
	}
}

func TestLoadRenderDefaultsAndOverrides(t *testing.T) {
	setValidEnv(t)
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MaxSoundFontBytes != 2147483648 || cfg.RendererVersion != "karaoke-render-1" {
		t.Fatalf("render defaults %+v", cfg)
	}
	t.Setenv("MAX_SOUNDFONT_BYTES", "1000")
	t.Setenv("RENDERER_VERSION", "venue-2")
	if cfg, err = Load(); err != nil || cfg.MaxSoundFontBytes != 1000 || cfg.RendererVersion != "venue-2" {
		t.Fatalf("render overrides %+v %v", cfg, err)
	}
	for _, bad := range []string{"has space", "ctl\x01", strings.Repeat("v", 65)} {
		t.Setenv("RENDERER_VERSION", bad)
		if _, err := Load(); err == nil {
			t.Fatalf("RENDERER_VERSION %q accepted", bad)
		}
	}
}

func TestLoadRejectsShortWorkerToken(t *testing.T) {
	setValidEnv(t)
	t.Setenv("WORKER_TOKEN", "short")
	if _, err := Load(); err == nil {
		t.Fatal("expected invalid worker token error")
	}
}

func TestLoadDefaults(t *testing.T) {
	setValidEnv(t)
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MaxSourceBytes != 1073741824 || cfg.MaxDurationMS != 1200000 {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}
	if cfg.S3PublicEndpoint != cfg.S3Endpoint {
		t.Fatalf("public endpoint default mismatch: %+v", cfg)
	}
	if cfg.SessionTTL.String() != "24h0m0s" || cfg.ListenAddress != ":8080" {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}
}

func TestLoadRejectsInvalidValues(t *testing.T) {
	cases := map[string][2]string{
		"malformed max source": {"MAX_SOURCE_BYTES", "abc"},
		"zero max source":      {"MAX_SOURCE_BYTES", "0"},
		"zero duration":        {"MAX_DURATION_MS", "0"},
		"negative duration":    {"MAX_DURATION_MS", "-5"},
		"bad session ttl":      {"SESSION_TTL", "tomorrow"},
		"nonpositive ttl":      {"SESSION_TTL", "-1h"},
		"missing bucket":       {"S3_BUCKET", ""},
		"missing database":     {"DATABASE_URL", ""},
		"zero soundfont cap":   {"MAX_SOUNDFONT_BYTES", "0"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			setValidEnv(t)
			t.Setenv(c[0], c[1])
			if _, err := Load(); err == nil {
				t.Fatalf("expected error for %s", c[0])
			}
		})
	}
}

func TestLoadErrorDoesNotLeakSecrets(t *testing.T) {
	setValidEnv(t)
	t.Setenv("WORKER_TOKEN", "short-secret")
	_, err := Load()
	if err == nil || contains(err.Error(), "short-secret") {
		t.Fatalf("error missing or leaks secret: %v", err)
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

func TestLoadDeletionJanitorInterval(t *testing.T) {
	setValidEnv(t)
	if cfg, err := Load(); err != nil || cfg.DeletionJanitorInterval != 5*time.Minute {
		t.Fatalf("default %v %v", cfg.DeletionJanitorInterval, err)
	}
	t.Setenv("DELETION_JANITOR_INTERVAL", "90s")
	if cfg, err := Load(); err != nil || cfg.DeletionJanitorInterval != 90*time.Second {
		t.Fatalf("90s %v %v", cfg.DeletionJanitorInterval, err)
	}
	for _, bad := range []string{"soon", "0s", "-1m", "500ms", "25h"} {
		t.Setenv("DELETION_JANITOR_INTERVAL", bad)
		if _, err := Load(); err == nil {
			t.Fatalf("DELETION_JANITOR_INTERVAL=%s accepted", bad)
		}
	}
}

func TestLoadSecureCookies(t *testing.T) {
	setValidEnv(t)
	if cfg, err := Load(); err != nil || cfg.SecureCookies {
		t.Fatalf("default %v %v", cfg.SecureCookies, err)
	}
	t.Setenv("SECURE_COOKIES", "true")
	if cfg, err := Load(); err != nil || !cfg.SecureCookies {
		t.Fatalf("true %v %v", cfg.SecureCookies, err)
	}
	t.Setenv("SECURE_COOKIES", "false")
	if cfg, err := Load(); err != nil || cfg.SecureCookies {
		t.Fatalf("false %v %v", cfg.SecureCookies, err)
	}
	t.Setenv("SECURE_COOKIES", "sometimes")
	if _, err := Load(); err == nil {
		t.Fatal("invalid SECURE_COOKIES accepted")
	}
}
