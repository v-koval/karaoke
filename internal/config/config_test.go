package config

import "testing"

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
