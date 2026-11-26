// Package config loads API process configuration from the environment.
package config

import (
	"fmt"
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
	// WhisperModel and DemucsModel are copied into every new ingest job's
	// parameters (ASR_WHISPER_MODEL, default small; DEMUCS_MODEL, default
	// htdemucs). Existing jobs keep the values they were created with.
	WhisperModel string
	DemucsModel  string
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

// Load reads and validates configuration. Errors never include secret values.
func Load() (Config, error) {
	var c Config
	var err error
	for _, f := range []struct {
		dst  *string
		name string
	}{
		{&c.DatabaseURL, "DATABASE_URL"},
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
