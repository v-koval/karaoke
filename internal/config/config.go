// Package config loads API process configuration from the environment.
package config

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	rendererVersionRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	// Same grammar the worker enforces for the job parameters.
	whisperModelRe = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{0,47}$`)
	demucsModelRe  = regexp.MustCompile(`^[a-z0-9][a-z0-9_]{0,31}$`)
)

type Config struct {
	DatabaseURL      string
	S3Endpoint       string
	S3PublicEndpoint string
	S3Region         string
	S3Bucket         string
	S3AccessKey      string
	S3SecretKey      string
	WorkerToken      string
	SessionTTL       time.Duration
	MaxSourceBytes   int64
	MaxDurationMS    int64
	ListenAddress    string
	// MaxSoundFontBytes caps SoundFont uploads (MAX_SOUNDFONT_BYTES, default 2 GiB).
	MaxSoundFontBytes int64
	// RendererVersion is part of every render configuration hash
	// (RENDERER_VERSION, default karaoke-render-1); change it to re-render.
	RendererVersion string
	// WebDist is the built SPA directory the API serves (WEB_DIST, default
	// ./web/dist; "off" disables it). WebDistRequired is true when WEB_DIST
	// was set explicitly: startup then fails without index.html, whereas the
	// default directory is served only if it has been built.
	WebDist         string
	WebDistRequired bool
	// WhisperModel, DemucsModel and ScoreTranscriber are copied into every new
	// ingest job's parameters (ASR_WHISPER_MODEL, default small; DEMUCS_MODEL,
	// default htdemucs; SCORE_TRANSCRIBER, default basic_pitch). Existing jobs
	// keep the values they were created with.
	WhisperModel     string
	DemucsModel      string
	ScoreTranscriber string
	// SecureCookies forces Secure session/CSRF cookies (SECURE_COOKIES=true)
	// when TLS terminates at a proxy in front of the API.
	SecureCookies bool
	// DeletionJanitorInterval is how often the API retries outstanding
	// storage deletion tasks in the background (DELETION_JANITOR_INTERVAL,
	// default 5m, between 1s and 24h).
	DeletionJanitorInterval time.Duration
}

func required(name string) (string, error) {
	v := os.Getenv(name)
	if v == "" {
		return "", fmt.Errorf("%s is required", name)
	}
	return v, nil
}

func withDefault(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

func positiveInt(name string, def int64) (int64, error) {
	v := os.Getenv(name)
	if v == "" {
		return def, nil
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%s must be an integer", name)
	}
	if n <= 0 {
		return 0, fmt.Errorf("%s must be positive", name)
	}
	return n, nil
}

// databaseURL is DATABASE_URL when set; otherwise it is built from DB_HOST,
// DB_PORT (5432), DB_USER, DB_PASSWORD, DB_NAME and DB_SSLMODE (disable) with
// net/url, so credentials containing URL-significant characters (@ : / # ? %
// and so on) are percent-encoded and PostgreSQL receives them unchanged.
func databaseURL() (string, error) {
	if v := os.Getenv("DATABASE_URL"); v != "" {
		return v, nil
	}
	host, user, name := os.Getenv("DB_HOST"), os.Getenv("DB_USER"), os.Getenv("DB_NAME")
	if host == "" && user == "" && name == "" {
		return "", fmt.Errorf("DATABASE_URL is required (or DB_HOST, DB_USER, DB_PASSWORD and DB_NAME)")
	}
	for _, f := range []struct{ name, value string }{{"DB_HOST", host}, {"DB_USER", user}, {"DB_NAME", name}} {
		if f.value == "" {
			return "", fmt.Errorf("%s is required when DATABASE_URL is not set", f.name)
		}
	}
	port := withDefault("DB_PORT", "5432")
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return "", fmt.Errorf("DB_PORT must be a TCP port number")
	}
	u := url.URL{Scheme: "postgres", Host: net.JoinHostPort(host, port), Path: "/" + name}
	if pw, ok := os.LookupEnv("DB_PASSWORD"); ok && pw != "" {
		u.User = url.UserPassword(user, pw)
	} else {
		u.User = url.User(user)
	}
	u.RawQuery = url.Values{"sslmode": {withDefault("DB_SSLMODE", "disable")}}.Encode()
	return u.String(), nil
}

// Load reads and validates configuration. Errors never include secret values.
func Load() (Config, error) {
	var c Config
	var err error
	for _, f := range []struct {
		dst  *string
		name string
	}{
		{&c.WorkerToken, "WORKER_TOKEN"},
		{&c.S3Endpoint, "S3_ENDPOINT"},
		{&c.S3Region, "S3_REGION"},
		{&c.S3Bucket, "S3_BUCKET"},
		{&c.S3AccessKey, "S3_ACCESS_KEY"},
		{&c.S3SecretKey, "S3_SECRET_KEY"},
	} {
		if *f.dst, err = required(f.name); err != nil {
			return Config{}, err
		}
	}
	if c.DatabaseURL, err = databaseURL(); err != nil {
		return Config{}, err
	}
	if len(c.WorkerToken) < 32 {
		return Config{}, fmt.Errorf("WORKER_TOKEN must be at least 32 characters")
	}
	c.S3PublicEndpoint = withDefault("S3_PUBLIC_ENDPOINT", c.S3Endpoint)
	c.ListenAddress = withDefault("LISTEN_ADDRESS", ":8080")

	c.SessionTTL = 24 * time.Hour
	if v := os.Getenv("SESSION_TTL"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			return Config{}, fmt.Errorf("SESSION_TTL is not a valid duration")
		}
		if d <= 0 {
			return Config{}, fmt.Errorf("SESSION_TTL must be positive")
		}
		c.SessionTTL = d
	}
	if c.MaxSourceBytes, err = positiveInt("MAX_SOURCE_BYTES", 1073741824); err != nil {
		return Config{}, err
	}
	if c.MaxDurationMS, err = positiveInt("MAX_DURATION_MS", 1200000); err != nil {
		return Config{}, err
	}
	if c.MaxSoundFontBytes, err = positiveInt("MAX_SOUNDFONT_BYTES", 2147483648); err != nil {
		return Config{}, err
	}
	c.RendererVersion = withDefault("RENDERER_VERSION", "karaoke-render-1")
	if !rendererVersionRe.MatchString(c.RendererVersion) {
		return Config{}, fmt.Errorf("RENDERER_VERSION must be 1-64 letters, digits, dots, underscores or hyphens")
	}
	c.WhisperModel = withDefault("ASR_WHISPER_MODEL", "small")
	if !whisperModelRe.MatchString(c.WhisperModel) || strings.Contains(c.WhisperModel, "..") {
		return Config{}, fmt.Errorf("ASR_WHISPER_MODEL must be a faster-whisper model size name such as small or tiny")
	}
	c.DemucsModel = withDefault("DEMUCS_MODEL", "htdemucs")
	if !demucsModelRe.MatchString(c.DemucsModel) {
		return Config{}, fmt.Errorf("DEMUCS_MODEL must be a short lowercase model name such as htdemucs")
	}
	c.ScoreTranscriber = withDefault("SCORE_TRANSCRIBER", "basic_pitch")
	if c.ScoreTranscriber != "basic_pitch" && c.ScoreTranscriber != "mr_mt3" {
		return Config{}, fmt.Errorf("SCORE_TRANSCRIBER must be basic_pitch or mr_mt3")
	}
	switch os.Getenv("SECURE_COOKIES") {
	case "", "false":
	case "true":
		c.SecureCookies = true
	default:
		return Config{}, fmt.Errorf("SECURE_COOKIES must be true or false")
	}
	c.DeletionJanitorInterval = 5 * time.Minute
	if v := os.Getenv("DELETION_JANITOR_INTERVAL"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d < time.Second || d > 24*time.Hour {
			return Config{}, fmt.Errorf("DELETION_JANITOR_INTERVAL must be a duration between 1s and 24h")
		}
		c.DeletionJanitorInterval = d
	}
	switch v := os.Getenv("WEB_DIST"); v {
	case "":
		c.WebDist = "./web/dist"
	case "off":
		c.WebDist = ""
	default:
		c.WebDist, c.WebDistRequired = v, true
	}
	return c, nil
}
