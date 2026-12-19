// Package config loads API process configuration from the environment.
package config

import (
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"karaoke/internal/auth"
)

var (
	rendererVersionRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	// Same grammar the worker enforces for the job parameters.
	whisperModelRe = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{0,47}$`)
	demucsModelRe  = regexp.MustCompile(`^[a-z0-9][a-z0-9_]{0,31}$`)
)

var scoreTranscribers = map[string]bool{"basic_pitch": true, "mr_mt3": true, "stem_ensemble": true}

func modelList(name, def string, valid func(string) bool) ([]string, error) {
	raw := os.Getenv(name)
	if strings.TrimSpace(raw) == "" {
		return []string{def}, nil
	}
	var out []string
	seen := map[string]bool{}
	for _, part := range strings.Split(raw, ",") {
		v := strings.TrimSpace(part)
		if v == "" || !valid(v) {
			return nil, fmt.Errorf("%s has an invalid entry %q", name, v)
		}
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	if !seen[def] {
		return nil, fmt.Errorf("%s must contain the default %q", name, def)
	}
	return out, nil
}

// MAX_DURATION_MS is converted to a participant media TTL by adding five
// minutes. Keep that conversion positive and the resulting SigV4 URL within
// its seven-day maximum.
const maximumDurationMS = int64((7*24*time.Hour - 5*time.Minute) / time.Millisecond)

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
	// (RENDERER_VERSION, default karaoke-render-4); change it to re-render.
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
	// PipelineWhisperModels, PipelineDemucsModels and PipelineScoreTranscribers
	// are what an editor may choose for a manual reprocess
	// (PIPELINE_WHISPER_MODELS, PIPELINE_DEMUCS_MODELS,
	// PIPELINE_SCORE_TRANSCRIBERS; comma-separated, default: just the
	// configured default). Each list contains its default; list only models
	// installed on the worker.
	PipelineWhisperModels     []string
	PipelineDemucsModels      []string
	PipelineScoreTranscribers []string
	// SecureCookies forces Secure session/CSRF cookies (SECURE_COOKIES=true)
	// when TLS terminates at a proxy in front of the API.
	SecureCookies bool
	// TrustedProxies is the set of proxy hops allowed to supply X-Forwarded-For.
	TrustedProxies            []netip.Prefix
	RegistrationPoWDifficulty int
	// RegistrationEnabled allows participants to register themselves at
	// /register (REGISTRATION_ENABLED, default true). When false only an admin
	// adds participants (/admin/participants).
	RegistrationEnabled bool
	RateLimits          auth.RateLimits
	// DeletionJanitorInterval is how often the API retries outstanding
	// storage deletion tasks in the background (DELETION_JANITOR_INTERVAL,
	// default 5m, between 1s and 24h).
	DeletionJanitorInterval time.Duration
	// LyricsSearchEnabled turns on the editor's reference lyrics search
	// (LYRICS_SEARCH_ENABLED, default false). When on, the API sends the
	// production title and artist, and nothing else, to LyricsSearchURL, and
	// only when an editor presses the search button.
	LyricsSearchEnabled bool
	// LyricsSearchURL is the LRCLIB-compatible base URL (LYRICS_SEARCH_URL,
	// default https://lrclib.net; http is accepted only on loopback, for tests).
	LyricsSearchURL string
	// ImageSearchEnabled turns on the editor's background image search
	// (IMAGE_SEARCH_ENABLED, default false). When on, the API sends the
	// production title and artist to MusicBrainz, Deezer and Openverse, and
	// only when an editor presses the search button.
	ImageSearchEnabled bool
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

func trustedProxies() ([]netip.Prefix, error) {
	value := os.Getenv("TRUSTED_PROXIES")
	if value == "" {
		return nil, nil
	}
	parts := strings.Split(value, ",")
	prefixes := make([]netip.Prefix, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if strings.Contains(part, "/") {
			prefix, err := netip.ParsePrefix(part)
			if err != nil {
				return nil, fmt.Errorf("TRUSTED_PROXIES must contain only IP addresses or CIDR prefixes")
			}
			prefixes = append(prefixes, prefix)
			continue
		}
		ip, err := netip.ParseAddr(part)
		if err != nil {
			return nil, fmt.Errorf("TRUSTED_PROXIES must contain only IP addresses or CIDR prefixes")
		}
		prefixes = append(prefixes, netip.PrefixFrom(ip, ip.BitLen()))
	}
	return prefixes, nil
}

func parseRatePolicy(name string, def auth.RatePolicy) (auth.RatePolicy, error) {
	value := os.Getenv(name)
	if value == "" {
		return def, nil
	}
	if strings.Count(value, "/") != 1 {
		return auth.RatePolicy{}, fmt.Errorf("%s must be a positive integer/positive duration", name)
	}
	limitText, durationText, _ := strings.Cut(value, "/")
	limit, err := strconv.Atoi(limitText)
	if err != nil || limit <= 0 {
		return auth.RatePolicy{}, fmt.Errorf("%s must be a positive integer/positive duration", name)
	}
	window, err := time.ParseDuration(durationText)
	if err != nil || window <= 0 {
		return auth.RatePolicy{}, fmt.Errorf("%s must be a positive integer/positive duration", name)
	}
	return auth.RatePolicy{Limit: limit, Window: window}, nil
}

func rateLimits() (auth.RateLimits, error) {
	var limits auth.RateLimits
	var err error
	for _, field := range []struct {
		dst  *auth.RatePolicy
		name string
		def  auth.RatePolicy
	}{
		{&limits.Login, "RATE_LIMIT_LOGIN", auth.RatePolicy{Limit: 5, Window: time.Minute}},
		{&limits.LoginIP, "RATE_LIMIT_LOGIN_IP", auth.RatePolicy{Limit: 30, Window: time.Minute}},
		{&limits.Challenge, "RATE_LIMIT_CHALLENGE", auth.RatePolicy{Limit: 30, Window: time.Hour}},
		{&limits.RegistrationIP, "RATE_LIMIT_REGISTRATION_IP", auth.RatePolicy{Limit: 20, Window: time.Hour}},
		{&limits.RegistrationEmail, "RATE_LIMIT_REGISTRATION_EMAIL", auth.RatePolicy{Limit: 5, Window: 24 * time.Hour}},
		{&limits.Password, "RATE_LIMIT_PASSWORD", auth.RatePolicy{Limit: 10, Window: time.Hour}},
		{&limits.Admin, "RATE_LIMIT_ADMIN", auth.RatePolicy{Limit: 120, Window: time.Minute}},
	} {
		if *field.dst, err = parseRatePolicy(field.name, field.def); err != nil {
			return auth.RateLimits{}, err
		}
	}
	return limits, nil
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
	if c.TrustedProxies, err = trustedProxies(); err != nil {
		return Config{}, err
	}
	difficulty, err := positiveInt("REGISTRATION_POW_DIFFICULTY", 20)
	if err != nil {
		return Config{}, err
	}
	if difficulty < 18 || difficulty > 24 {
		return Config{}, fmt.Errorf("REGISTRATION_POW_DIFFICULTY must be between 18 and 24")
	}
	c.RegistrationPoWDifficulty = int(difficulty)
	if c.RateLimits, err = rateLimits(); err != nil {
		return Config{}, err
	}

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
	if c.MaxDurationMS > maximumDurationMS {
		return Config{}, fmt.Errorf("MAX_DURATION_MS must be at most %d to keep participant signed URLs within seven days", maximumDurationMS)
	}
	if c.MaxSoundFontBytes, err = positiveInt("MAX_SOUNDFONT_BYTES", 2147483648); err != nil {
		return Config{}, err
	}
	c.RendererVersion = withDefault("RENDERER_VERSION", "karaoke-render-4")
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
	if !scoreTranscribers[c.ScoreTranscriber] {
		return Config{}, fmt.Errorf("SCORE_TRANSCRIBER must be basic_pitch, mr_mt3 or stem_ensemble")
	}
	if c.ScoreTranscriber == "stem_ensemble" && c.DemucsModel != "htdemucs_6s" {
		return Config{}, fmt.Errorf("SCORE_TRANSCRIBER=stem_ensemble requires DEMUCS_MODEL=htdemucs_6s")
	}
	var listErr error
	if c.PipelineWhisperModels, listErr = modelList("PIPELINE_WHISPER_MODELS", c.WhisperModel, func(v string) bool {
		return whisperModelRe.MatchString(v) && !strings.Contains(v, "..")
	}); listErr != nil {
		return Config{}, listErr
	}
	if c.PipelineDemucsModels, listErr = modelList("PIPELINE_DEMUCS_MODELS", c.DemucsModel, demucsModelRe.MatchString); listErr != nil {
		return Config{}, listErr
	}
	if c.PipelineScoreTranscribers, listErr = modelList("PIPELINE_SCORE_TRANSCRIBERS", c.ScoreTranscriber, func(v string) bool { return scoreTranscribers[v] }); listErr != nil {
		return Config{}, listErr
	}
	if slices.Contains(c.PipelineScoreTranscribers, "stem_ensemble") && !slices.Contains(c.PipelineDemucsModels, "htdemucs_6s") {
		return Config{}, fmt.Errorf("PIPELINE_SCORE_TRANSCRIBERS with stem_ensemble requires htdemucs_6s in PIPELINE_DEMUCS_MODELS")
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
	switch os.Getenv("REGISTRATION_ENABLED") {
	case "", "true":
		c.RegistrationEnabled = true
	case "false":
	default:
		return Config{}, fmt.Errorf("REGISTRATION_ENABLED must be true or false")
	}
	switch os.Getenv("LYRICS_SEARCH_ENABLED") {
	case "", "false":
	case "true":
		c.LyricsSearchEnabled = true
	default:
		return Config{}, fmt.Errorf("LYRICS_SEARCH_ENABLED must be true or false")
	}
	switch os.Getenv("IMAGE_SEARCH_ENABLED") {
	case "", "false":
	case "true":
		c.ImageSearchEnabled = true
	default:
		return Config{}, fmt.Errorf("IMAGE_SEARCH_ENABLED must be true or false")
	}
	c.LyricsSearchURL = withDefault("LYRICS_SEARCH_URL", "https://lrclib.net")
	if err := checkLyricsSearchURL(c.LyricsSearchURL); err != nil {
		return Config{}, err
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

// checkLyricsSearchURL accepts an absolute https URL, or http on a loopback
// host (local fakes), without credentials, query or fragment.
func checkLyricsSearchURL(raw string) error {
	bad := fmt.Errorf("LYRICS_SEARCH_URL must be an https URL (http only on loopback) without credentials, query or fragment")
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" {
		return bad
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		host := u.Hostname()
		if strings.EqualFold(host, "localhost") {
			return nil
		}
		if ip, err := netip.ParseAddr(host); err == nil && ip.IsLoopback() {
			return nil
		}
	}
	return bad
}
