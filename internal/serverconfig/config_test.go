package serverconfig

import (
	"testing"
	"time"
)

func envMap(m map[string]string) func(string) string {
	return func(k string) string {
		return m[k]
	}
}

func TestLoadDefaults(t *testing.T) {
	cfg, err := Load(envMap(map[string]string{
		"CHROME_HUB_ADMIN_KEY": "secret-admin",
	}))
	if err != nil {
		t.Fatalf("Load returned unexpected error: %v", err)
	}
	if cfg.ListenAddr != DefaultListenAddr {
		t.Errorf("ListenAddr = %q, want %q", cfg.ListenAddr, DefaultListenAddr)
	}
	if cfg.DefaultMaxSessions != DefaultMaxSessions {
		t.Errorf("DefaultMaxSessions = %d, want %d", cfg.DefaultMaxSessions, DefaultMaxSessions)
	}
	if cfg.SessionIdleTTL != DefaultSessionIdleTTL {
		t.Errorf("SessionIdleTTL = %s, want %s", cfg.SessionIdleTTL, DefaultSessionIdleTTL)
	}
	if cfg.ScreenWidth != DefaultScreenWidth || cfg.ScreenHeight != DefaultScreenHeight {
		t.Errorf("ScreenSize = %dx%d, want %dx%d", cfg.ScreenWidth, cfg.ScreenHeight, DefaultScreenWidth, DefaultScreenHeight)
	}
}

func TestLoadCustomValues(t *testing.T) {
	cfg, err := Load(envMap(map[string]string{
		"CHROME_HUB_ADMIN_KEY":            "secret-admin",
		"CHROME_HUB_LISTEN_ADDR":          "0.0.0.0:9090",
		"CHROME_HUB_ALLOWED_ORIGINS":      "https://hub.example.com, http://127.0.0.1:5173",
		"CHROME_HUB_DEFAULT_PROXY":        "http://192.168.1.2:7890",
		"CHROME_HUB_SCREEN_SIZE":          "1600x900",
		"CHROME_HUB_DEFAULT_MAX_SESSIONS": "2",
		"CHROME_HUB_SESSION_IDLE_TTL":     "15m",
		"CHROME_HUB_LOG_LEVEL":            "DEBUG",
	}))
	if err != nil {
		t.Fatalf("Load returned unexpected error: %v", err)
	}
	if cfg.ListenAddr != "0.0.0.0:9090" {
		t.Errorf("unexpected ListenAddr: %q", cfg.ListenAddr)
	}
	if len(cfg.AllowedOrigins) != 2 || cfg.AllowedOrigins[0] != "https://hub.example.com" {
		t.Errorf("unexpected AllowedOrigins: %v", cfg.AllowedOrigins)
	}
	if cfg.SessionIdleTTL != 15*time.Minute {
		t.Errorf("unexpected SessionIdleTTL: %s", cfg.SessionIdleTTL)
	}
	if cfg.LogLevel != "debug" {
		t.Errorf("unexpected LogLevel: %q", cfg.LogLevel)
	}
	if cfg.DefaultProxy != "http://192.168.1.2:7890" {
		t.Errorf("unexpected DefaultProxy: %q", cfg.DefaultProxy)
	}
	if cfg.ScreenWidth != 1600 || cfg.ScreenHeight != 900 {
		t.Errorf("unexpected ScreenSize: %dx%d", cfg.ScreenWidth, cfg.ScreenHeight)
	}
}

func TestLoadValidationErrors(t *testing.T) {
	cases := []struct {
		name string
		env  map[string]string
	}{
		{"missing admin key", map[string]string{}},
		{"wildcard origin", map[string]string{"CHROME_HUB_ADMIN_KEY": "k", "CHROME_HUB_ALLOWED_ORIGINS": "*"}},
		{"origin with trailing slash", map[string]string{"CHROME_HUB_ADMIN_KEY": "k", "CHROME_HUB_ALLOWED_ORIGINS": "https://hub.example.com/"}},
		{"origin with path", map[string]string{"CHROME_HUB_ADMIN_KEY": "k", "CHROME_HUB_ALLOWED_ORIGINS": "https://hub.example.com/app"}},
		{"max sessions zero", map[string]string{"CHROME_HUB_ADMIN_KEY": "k", "CHROME_HUB_DEFAULT_MAX_SESSIONS": "0"}},
		{"ttl too small", map[string]string{"CHROME_HUB_ADMIN_KEY": "k", "CHROME_HUB_SESSION_IDLE_TTL": "1s"}},
		{"invalid log level", map[string]string{"CHROME_HUB_ADMIN_KEY": "k", "CHROME_HUB_LOG_LEVEL": "trace"}},
		{"invalid default proxy scheme", map[string]string{"CHROME_HUB_ADMIN_KEY": "k", "CHROME_HUB_DEFAULT_PROXY": "ftp://proxy:21"}},
		{"default proxy missing port", map[string]string{"CHROME_HUB_ADMIN_KEY": "k", "CHROME_HUB_DEFAULT_PROXY": "http://proxy"}},
		{"default proxy with credentials", map[string]string{"CHROME_HUB_ADMIN_KEY": "k", "CHROME_HUB_DEFAULT_PROXY": "http://u:p@proxy:8080"}},
		{"invalid screen size format", map[string]string{"CHROME_HUB_ADMIN_KEY": "k", "CHROME_HUB_SCREEN_SIZE": "1920"}},
		{"screen size too small", map[string]string{"CHROME_HUB_ADMIN_KEY": "k", "CHROME_HUB_SCREEN_SIZE": "640x480"}},
		{"screen size too large", map[string]string{"CHROME_HUB_ADMIN_KEY": "k", "CHROME_HUB_SCREEN_SIZE": "7680x4320"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Load(envMap(tc.env)); err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
		})
	}
}
