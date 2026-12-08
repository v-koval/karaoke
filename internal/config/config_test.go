package config

import (
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"karaoke/internal/auth"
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
	for _, k := range []string{
		"TRUSTED_PROXIES", "REGISTRATION_POW_DIFFICULTY",
		"RATE_LIMIT_LOGIN", "RATE_LIMIT_LOGIN_IP", "RATE_LIMIT_CHALLENGE",
		"RATE_LIMIT_REGISTRATION_IP", "RATE_LIMIT_REGISTRATION_EMAIL",
		"RATE_LIMIT_PASSWORD", "RATE_LIMIT_ADMIN",
	} {
		t.Setenv(k, "")
	}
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

func TestLoadMaxDurationMSParticipantSigningBound(t *testing.T) {
	maxDurationMS := int64((7*24*time.Hour - 5*time.Minute) / time.Millisecond)
	t.Run("seven day signed URL boundary", func(t *testing.T) {
		setValidEnv(t)
		t.Setenv("MAX_DURATION_MS", strconv.FormatInt(maxDurationMS, 10))
		cfg, err := Load()
		if err != nil || cfg.MaxDurationMS != maxDurationMS {
			t.Fatalf("boundary config=%+v err=%v", cfg, err)
		}
		participantTTL := time.Duration(cfg.MaxDurationMS)*time.Millisecond + 5*time.Minute
		if participantTTL != 7*24*time.Hour {
			t.Fatalf("participant TTL=%s, want exactly seven days", participantTTL)
		}
	})
	for _, tc := range []struct {
		name  string
		value string
	}{
		{name: "boundary plus one", value: strconv.FormatInt(maxDurationMS+1, 10)},
		{name: "duration conversion overflow", value: "9223372036854775807"},
		{name: "integer parse overflow", value: "9223372036854775808"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setValidEnv(t)
			t.Setenv("MAX_DURATION_MS", tc.value)
			if _, err := Load(); err == nil || !strings.Contains(err.Error(), "MAX_DURATION_MS") {
				t.Fatalf("MAX_DURATION_MS=%s error=%v", tc.value, err)
			}
		})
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

func TestLoadTrustedProxies(t *testing.T) {
	setValidEnv(t)
	cfg, err := Load()
	if err != nil || len(cfg.TrustedProxies) != 0 {
		t.Fatalf("default trusted proxies %v %v", cfg.TrustedProxies, err)
	}
	t.Setenv("TRUSTED_PROXIES", "10.0.0.1, 2001:db8::1, 192.168.0.0/16,2001:db8:1::/48")
	cfg, err = Load()
	want := []netip.Prefix{
		netip.PrefixFrom(netip.MustParseAddr("10.0.0.1"), 32),
		netip.PrefixFrom(netip.MustParseAddr("2001:db8::1"), 128),
		netip.MustParsePrefix("192.168.0.0/16"),
		netip.MustParsePrefix("2001:db8:1::/48"),
	}
	if err != nil || !slices.Equal(cfg.TrustedProxies, want) {
		t.Fatalf("trusted proxies %v want %v (%v)", cfg.TrustedProxies, want, err)
	}
	for _, bad := range []string{"example.com", "10.0.0.0/33", "10.0.0.1,", "10.0.0.1 192.0.2.1", "10.0.0.1:80"} {
		t.Run(bad, func(t *testing.T) {
			setValidEnv(t)
			t.Setenv("TRUSTED_PROXIES", bad)
			if _, err := Load(); err == nil {
				t.Fatalf("TRUSTED_PROXIES=%q accepted", bad)
			}
		})
	}
}

func TestLoadRegistrationPoWDifficulty(t *testing.T) {
	setValidEnv(t)
	if cfg, err := Load(); err != nil || cfg.RegistrationPoWDifficulty != 20 {
		t.Fatalf("default difficulty %d %v", cfg.RegistrationPoWDifficulty, err)
	}
	for _, valid := range []int{18, 20, 24} {
		t.Run(strconv.Itoa(valid), func(t *testing.T) {
			setValidEnv(t)
			t.Setenv("REGISTRATION_POW_DIFFICULTY", strconv.Itoa(valid))
			if cfg, err := Load(); err != nil || cfg.RegistrationPoWDifficulty != valid {
				t.Fatalf("difficulty %d %v", cfg.RegistrationPoWDifficulty, err)
			}
		})
	}
	for _, bad := range []string{"17", "25", "0", "-1", "abc", "20.0"} {
		t.Run("invalid_"+bad, func(t *testing.T) {
			setValidEnv(t)
			t.Setenv("REGISTRATION_POW_DIFFICULTY", bad)
			if _, err := Load(); err == nil {
				t.Fatalf("REGISTRATION_POW_DIFFICULTY=%q accepted", bad)
			}
		})
	}
}

func TestLoadRateLimitDefaults(t *testing.T) {
	setValidEnv(t)
	cfg, err := Load()
	want := auth.RateLimits{
		Login:             auth.RatePolicy{Limit: 5, Window: time.Minute},
		LoginIP:           auth.RatePolicy{Limit: 30, Window: time.Minute},
		Challenge:         auth.RatePolicy{Limit: 30, Window: time.Hour},
		RegistrationIP:    auth.RatePolicy{Limit: 20, Window: time.Hour},
		RegistrationEmail: auth.RatePolicy{Limit: 5, Window: 24 * time.Hour},
		Password:          auth.RatePolicy{Limit: 10, Window: time.Hour},
		Admin:             auth.RatePolicy{Limit: 120, Window: time.Minute},
	}
	if err != nil || cfg.RateLimits != want {
		t.Fatalf("rate limits %+v want %+v (%v)", cfg.RateLimits, want, err)
	}
}

func TestLoadRateLimitPolicies(t *testing.T) {
	for _, tc := range []struct {
		name  string
		value string
		want  auth.RatePolicy
		get   func(auth.RateLimits) auth.RatePolicy
	}{
		{"RATE_LIMIT_LOGIN", "5/1m", auth.RatePolicy{Limit: 5, Window: time.Minute}, func(l auth.RateLimits) auth.RatePolicy { return l.Login }},
		{"RATE_LIMIT_LOGIN_IP", "30/1m", auth.RatePolicy{Limit: 30, Window: time.Minute}, func(l auth.RateLimits) auth.RatePolicy { return l.LoginIP }},
		{"RATE_LIMIT_CHALLENGE", "30/1h", auth.RatePolicy{Limit: 30, Window: time.Hour}, func(l auth.RateLimits) auth.RatePolicy { return l.Challenge }},
		{"RATE_LIMIT_REGISTRATION_IP", "20/1h", auth.RatePolicy{Limit: 20, Window: time.Hour}, func(l auth.RateLimits) auth.RatePolicy { return l.RegistrationIP }},
		{"RATE_LIMIT_REGISTRATION_EMAIL", "5/24h", auth.RatePolicy{Limit: 5, Window: 24 * time.Hour}, func(l auth.RateLimits) auth.RatePolicy { return l.RegistrationEmail }},
		{"RATE_LIMIT_PASSWORD", "10/1h", auth.RatePolicy{Limit: 10, Window: time.Hour}, func(l auth.RateLimits) auth.RatePolicy { return l.Password }},
		{"RATE_LIMIT_ADMIN", "120/1m", auth.RatePolicy{Limit: 120, Window: time.Minute}, func(l auth.RateLimits) auth.RatePolicy { return l.Admin }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setValidEnv(t)
			t.Setenv(tc.name, tc.value)
			cfg, err := Load()
			if err != nil || tc.get(cfg.RateLimits) != tc.want {
				t.Fatalf("policy %+v want %+v (%v)", tc.get(cfg.RateLimits), tc.want, err)
			}
		})
	}
}

func TestLoadRejectsInvalidRateLimitPolicies(t *testing.T) {
	names := []string{
		"RATE_LIMIT_LOGIN", "RATE_LIMIT_LOGIN_IP", "RATE_LIMIT_CHALLENGE",
		"RATE_LIMIT_REGISTRATION_IP", "RATE_LIMIT_REGISTRATION_EMAIL",
		"RATE_LIMIT_PASSWORD", "RATE_LIMIT_ADMIN",
	}
	for _, name := range names {
		for _, bad := range []string{"malformed", "5", "0/1m", "-1/1m", "5/0s", "5/-1m", "5/1m/extra", " 5/1m"} {
			t.Run(name+"="+bad, func(t *testing.T) {
				setValidEnv(t)
				t.Setenv(name, bad)
				if _, err := Load(); err == nil {
					t.Fatalf("%s=%q accepted", name, bad)
				}
			})
		}
	}
}

// participantDeploymentKeys are the API settings the Internet deployment
// documents; each must reach Go under the same name with the same default.
var participantDeploymentKeys = []string{
	"SECURE_COOKIES", "TRUSTED_PROXIES", "REGISTRATION_POW_DIFFICULTY",
	"RATE_LIMIT_LOGIN", "RATE_LIMIT_LOGIN_IP", "RATE_LIMIT_CHALLENGE",
	"RATE_LIMIT_REGISTRATION_IP", "RATE_LIMIT_REGISTRATION_EMAIL",
	"RATE_LIMIT_PASSWORD", "RATE_LIMIT_ADMIN",
}

func readRepoFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", filepath.FromSlash(path)))
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return strings.ReplaceAll(string(data), "\r\n", "\n")
}

// parseEnvLines returns the uncommented KEY=VALUE assignments of an env file.
func parseEnvLines(text string) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if k, v, ok := strings.Cut(line, "="); ok {
			out[k] = v
		}
	}
	return out
}

var composeEnvRe = regexp.MustCompile(`^      ([A-Z0-9_]+): \$\{(KARAOKE_[A-Z0-9_]+):-([^}]*)\}$`)

type composeVar struct{ source, def string }

// apiComposeEnv maps each interpolated environment entry of the Compose api
// service to its KARAOKE_* source variable and default.
func apiComposeEnv(t *testing.T) map[string]composeVar {
	t.Helper()
	text := readRepoFile(t, "deploy/docker-compose.yml")
	_, rest, ok := strings.Cut(text, "\n  api:\n")
	if !ok {
		t.Fatal("compose file has no api service")
	}
	api, _, _ := strings.Cut(rest, "\n  worker:\n")
	out := map[string]composeVar{}
	for _, line := range strings.Split(api, "\n") {
		if m := composeEnvRe.FindStringSubmatch(line); m != nil {
			out[m[1]] = composeVar{source: m[2], def: m[3]}
		}
	}
	return out
}

// documentedProductionEnv is the sh block that follows the
// "production-env" marker in docs/operations.md.
func documentedProductionEnv(t *testing.T) map[string]string {
	t.Helper()
	text := readRepoFile(t, "docs/operations.md")
	_, rest, ok := strings.Cut(text, "<!-- production-env -->\n```sh\n")
	if !ok {
		t.Error("docs/operations.md has no production-env block")
		return map[string]string{}
	}
	block, _, ok := strings.Cut(rest, "\n```")
	if !ok {
		t.Fatal("unterminated production-env block")
	}
	return parseEnvLines(block)
}

// TestParticipantDeploymentEnvironment is the deployment contract: the
// documented production env, interpolated through the Compose api service,
// must load as the Internet configuration, and .env.example must document the
// same defaults under the direct Go names.
func TestParticipantDeploymentEnvironment(t *testing.T) {
	compose := apiComposeEnv(t)
	example := parseEnvLines(readRepoFile(t, ".env.example"))
	prod := documentedProductionEnv(t)

	wantDefaults := map[string]string{
		"SECURE_COOKIES": "false", "TRUSTED_PROXIES": "", "REGISTRATION_POW_DIFFICULTY": "20",
		"RATE_LIMIT_LOGIN": "5/1m", "RATE_LIMIT_LOGIN_IP": "30/1m", "RATE_LIMIT_CHALLENGE": "30/1h",
		"RATE_LIMIT_REGISTRATION_IP": "20/1h", "RATE_LIMIT_REGISTRATION_EMAIL": "5/24h",
		"RATE_LIMIT_PASSWORD": "10/1h", "RATE_LIMIT_ADMIN": "120/1m",
	}
	for _, key := range participantDeploymentKeys {
		cv, ok := compose[key]
		if !ok {
			t.Errorf("compose api service does not pass %s", key)
			continue
		}
		if cv.source != "KARAOKE_"+key || cv.def != wantDefaults[key] {
			t.Errorf("compose %s = ${%s:-%s}, want ${KARAOKE_%s:-%s}", key, cv.source, cv.def, key, wantDefaults[key])
		}
		if v, ok := example[key]; !ok || v != wantDefaults[key] {
			t.Errorf(".env.example %s=%q (present %v), want %q", key, v, ok, wantDefaults[key])
		}
	}
	for _, k := range []string{"KARAOKE_API_BIND", "KARAOKE_MINIO_BIND"} {
		if prod[k] != "127.0.0.1" {
			t.Errorf("documented production %s=%q, want 127.0.0.1", k, prod[k])
		}
	}
	for k, want := range map[string]string{
		"KARAOKE_S3_PUBLIC_ENDPOINT": "https://s3.karaoke.example.com",
		"KARAOKE_CORS_ORIGINS":       "https://karaoke.example.com",
	} {
		if prod[k] != want {
			t.Errorf("documented production %s=%q, want %q", k, prod[k], want)
		}
	}
	if t.Failed() {
		return
	}

	// Compose interpolation of the documented production env.
	load := func(t *testing.T, override map[string]string) (Config, error) {
		t.Helper()
		setValidEnv(t)
		t.Setenv("WORKER_TOKEN", "deploy-secret-worker-token-0123456789abcdef")
		t.Setenv("S3_SECRET_KEY", "deploy-secret-s3-key")
		t.Setenv("DATABASE_URL", "postgres://karaoke:deploy-secret-db-password@postgres:5432/karaoke")
		for _, key := range participantDeploymentKeys {
			cv := compose[key]
			value := cv.def
			if v := prod[cv.source]; v != "" {
				value = v
			}
			if v, ok := override[key]; ok {
				value = v
			}
			t.Setenv(key, value)
		}
		return Load()
	}

	cfg, err := load(t, nil)
	if err != nil {
		t.Fatalf("documented production env rejected: %v", err)
	}
	if !cfg.SecureCookies {
		t.Error("documented production env does not set SECURE_COOKIES=true")
	}
	wantProxies := []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32"), netip.MustParsePrefix("::1/128")}
	if !slices.Equal(cfg.TrustedProxies, wantProxies) {
		t.Errorf("trusted proxies %v, want exactly %v", cfg.TrustedProxies, wantProxies)
	}
	if cfg.RegistrationPoWDifficulty != 20 {
		t.Errorf("difficulty %d, want 20", cfg.RegistrationPoWDifficulty)
	}
	want := auth.RateLimits{
		Login:             auth.RatePolicy{Limit: 5, Window: time.Minute},
		LoginIP:           auth.RatePolicy{Limit: 30, Window: time.Minute},
		Challenge:         auth.RatePolicy{Limit: 30, Window: time.Hour},
		RegistrationIP:    auth.RatePolicy{Limit: 20, Window: time.Hour},
		RegistrationEmail: auth.RatePolicy{Limit: 5, Window: 24 * time.Hour},
		Password:          auth.RatePolicy{Limit: 10, Window: time.Hour},
		Admin:             auth.RatePolicy{Limit: 120, Window: time.Minute},
	}
	if cfg.RateLimits != want {
		t.Errorf("rate limits %+v, want %+v", cfg.RateLimits, want)
	}
	if cfg.RateLimits.Challenge.Window != time.Hour || cfg.RateLimits.RegistrationIP.Window != time.Hour {
		t.Errorf("challenge/registration windows %v/%v, want one hour",
			cfg.RateLimits.Challenge.Window, cfg.RateLimits.RegistrationIP.Window)
	}

	secrets := []string{"deploy-secret-worker-token", "deploy-secret-s3-key", "deploy-secret-db-password"}
	for _, key := range participantDeploymentKeys {
		bad := "deploy-secret-invalid-value"
		t.Run("invalid_"+key, func(t *testing.T) {
			_, err := load(t, map[string]string{key: bad})
			if err == nil {
				t.Fatalf("%s=%q accepted", key, bad)
			}
			if !strings.Contains(err.Error(), key) {
				t.Errorf("error %q does not name %s", err, key)
			}
			for _, s := range append(secrets, bad) {
				if strings.Contains(err.Error(), s) {
					t.Errorf("error %q leaks %q", err, s)
				}
			}
		})
	}
}
