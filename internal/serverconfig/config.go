package serverconfig

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	DefaultListenAddr              = "127.0.0.1:8080"
	DefaultDataDir                 = "./data"
	DefaultSocketDir               = "/run/chrome-hub"
	DefaultScreenWidth             = 1920
	DefaultScreenHeight            = 1080
	DefaultMaxSessions             = 4
	DefaultSessionIdleTTL          = 30 * time.Minute
	DefaultMaxOutputBytes          = 8 * 1024 * 1024 // 8 MiB
	DefaultSessionQuotaBytes       = int64(2) * 1024 * 1024 * 1024
	DefaultLogLevel                = "info"
	minScreenWidth                 = 800
	maxScreenWidth                 = 3840
	minScreenHeight                = 600
	maxScreenHeight                = 2160
	minMaxOutputBytes              = 64 * 1024
	maxMaxOutputBytes              = 64 * 1024 * 1024
	maxProfileSessionLimit         = 32
	minSessionIdleTTL              = 10 * time.Second
	minSessionQuotaBytes     int64 = 16 * 1024 * 1024
)

// Config holds validated runtime configuration for chrome-hub-server.
type Config struct {
	ListenAddr          string
	DataDir             string
	SocketDir           string
	AdminKey            string
	AllowedOrigins      []string
	DefaultProxy        string
	ScreenWidth         int
	ScreenHeight        int
	DefaultMaxSessions  int
	SessionIdleTTL      time.Duration
	MaxOutputBytes      int
	SessionQuotaBytes   int64
	LogLevel            string
	ChromeUseBinaryPath string
}

// Load reads Config from lookupEnv (typically os.Getenv) and validates all fields.
func Load(lookupEnv func(string) string) (Config, error) {
	cfg := Config{
		ListenAddr:          envOrDefault(lookupEnv, "CHROME_HUB_LISTEN_ADDR", DefaultListenAddr),
		DataDir:             envOrDefault(lookupEnv, "CHROME_HUB_DATA_DIR", DefaultDataDir),
		SocketDir:           envOrDefault(lookupEnv, "CHROME_HUB_SOCKET_DIR", DefaultSocketDir),
		AdminKey:            strings.TrimSpace(lookupEnv("CHROME_HUB_ADMIN_KEY")),
		DefaultProxy:        strings.TrimSpace(lookupEnv("CHROME_HUB_DEFAULT_PROXY")),
		ScreenWidth:         DefaultScreenWidth,
		ScreenHeight:        DefaultScreenHeight,
		DefaultMaxSessions:  DefaultMaxSessions,
		SessionIdleTTL:      DefaultSessionIdleTTL,
		MaxOutputBytes:      DefaultMaxOutputBytes,
		SessionQuotaBytes:   DefaultSessionQuotaBytes,
		LogLevel:            strings.ToLower(envOrDefault(lookupEnv, "CHROME_HUB_LOG_LEVEL", DefaultLogLevel)),
		ChromeUseBinaryPath: envOrDefault(lookupEnv, "CHROME_HUB_CHROME_USE_BIN", "chrome-use"),
	}

	if raw := strings.TrimSpace(lookupEnv("CHROME_HUB_ALLOWED_ORIGINS")); raw != "" {
		origins, err := parseAllowedOrigins(raw)
		if err != nil {
			return Config{}, err
		}
		cfg.AllowedOrigins = origins
	}

	if raw := strings.TrimSpace(lookupEnv("CHROME_HUB_SCREEN_SIZE")); raw != "" {
		w, h, err := parseScreenSize(raw)
		if err != nil {
			return Config{}, err
		}
		cfg.ScreenWidth = w
		cfg.ScreenHeight = h
	}

	if raw := strings.TrimSpace(lookupEnv("CHROME_HUB_DEFAULT_MAX_SESSIONS")); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil {
			return Config{}, fmt.Errorf("CHROME_HUB_DEFAULT_MAX_SESSIONS must be an integer: %w", err)
		}
		cfg.DefaultMaxSessions = v
	}

	if raw := strings.TrimSpace(lookupEnv("CHROME_HUB_SESSION_IDLE_TTL")); raw != "" {
		d, err := time.ParseDuration(raw)
		if err != nil {
			return Config{}, fmt.Errorf("CHROME_HUB_SESSION_IDLE_TTL must be a Go duration: %w", err)
		}
		cfg.SessionIdleTTL = d
	}

	if raw := strings.TrimSpace(lookupEnv("CHROME_HUB_MAX_OUTPUT_BYTES")); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil {
			return Config{}, fmt.Errorf("CHROME_HUB_MAX_OUTPUT_BYTES must be an integer: %w", err)
		}
		cfg.MaxOutputBytes = v
	}

	if raw := strings.TrimSpace(lookupEnv("CHROME_HUB_SESSION_QUOTA_BYTES")); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return Config{}, fmt.Errorf("CHROME_HUB_SESSION_QUOTA_BYTES must be an integer: %w", err)
		}
		cfg.SessionQuotaBytes = v
	}

	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// Validate checks all invariants on Config.
func (c Config) Validate() error {
	if c.ListenAddr == "" {
		return fmt.Errorf("CHROME_HUB_LISTEN_ADDR must not be empty")
	}
	if c.DataDir == "" {
		return fmt.Errorf("CHROME_HUB_DATA_DIR must not be empty")
	}
	if c.SocketDir == "" {
		return fmt.Errorf("CHROME_HUB_SOCKET_DIR must not be empty")
	}
	if c.AdminKey == "" {
		return fmt.Errorf("CHROME_HUB_ADMIN_KEY is required")
	}
	if c.DefaultProxy != "" {
		if err := validateProxyURL(c.DefaultProxy); err != nil {
			return fmt.Errorf("CHROME_HUB_DEFAULT_PROXY %w", err)
		}
	}
	if c.ScreenWidth < minScreenWidth || c.ScreenWidth > maxScreenWidth || c.ScreenHeight < minScreenHeight || c.ScreenHeight > maxScreenHeight {
		return fmt.Errorf("CHROME_HUB_SCREEN_SIZE must be within %dx%d..%dx%d, got %dx%d",
			minScreenWidth, minScreenHeight, maxScreenWidth, maxScreenHeight, c.ScreenWidth, c.ScreenHeight)
	}
	if c.DefaultMaxSessions < 1 || c.DefaultMaxSessions > maxProfileSessionLimit {
		return fmt.Errorf("CHROME_HUB_DEFAULT_MAX_SESSIONS must be between 1 and %d, got %d", maxProfileSessionLimit, c.DefaultMaxSessions)
	}
	if c.SessionIdleTTL < minSessionIdleTTL {
		return fmt.Errorf("CHROME_HUB_SESSION_IDLE_TTL must be at least %s, got %s", minSessionIdleTTL, c.SessionIdleTTL)
	}
	if c.MaxOutputBytes < minMaxOutputBytes || c.MaxOutputBytes > maxMaxOutputBytes {
		return fmt.Errorf("CHROME_HUB_MAX_OUTPUT_BYTES must be between %d and %d, got %d", minMaxOutputBytes, maxMaxOutputBytes, c.MaxOutputBytes)
	}
	if c.SessionQuotaBytes < minSessionQuotaBytes {
		return fmt.Errorf("CHROME_HUB_SESSION_QUOTA_BYTES must be at least %d, got %d", minSessionQuotaBytes, c.SessionQuotaBytes)
	}
	switch c.LogLevel {
	case "debug", "info", "warn", "error":
	default:
		return fmt.Errorf("CHROME_HUB_LOG_LEVEL must be one of debug|info|warn|error, got %q", c.LogLevel)
	}
	return nil
}

func envOrDefault(lookup func(string) string, key, fallback string) string {
	if v := strings.TrimSpace(lookup(key)); v != "" {
		return v
	}
	return fallback
}

func parseAllowedOrigins(raw string) ([]string, error) {
	parts := strings.Split(raw, ",")
	origins := make([]string, 0, len(parts))
	for _, part := range parts {
		origin := strings.TrimSpace(part)
		if origin == "" {
			continue
		}
		if origin == "*" || strings.Contains(origin, "*") {
			return nil, fmt.Errorf("CHROME_HUB_ALLOWED_ORIGINS must not contain wildcards: %q", origin)
		}
		u, err := url.Parse(origin)
		if err != nil {
			return nil, fmt.Errorf("CHROME_HUB_ALLOWED_ORIGINS invalid URL %q: %w", origin, err)
		}
		if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
			return nil, fmt.Errorf("CHROME_HUB_ALLOWED_ORIGINS entry %q must be exact scheme://host[:port] without path or credentials", origin)
		}
		origins = append(origins, origin)
	}
	return origins, nil
}

func validateProxyURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("invalid proxy URL: %w", err)
	}
	switch u.Scheme {
	case "http", "https", "socks4", "socks5":
	default:
		return fmt.Errorf("scheme must be http, https, socks4, or socks5")
	}
	if u.Hostname() == "" || u.Port() == "" {
		return fmt.Errorf("must include explicit host and port")
	}
	if u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("must not include credentials, path, query, or fragment")
	}
	return nil
}

func parseScreenSize(raw string) (int, int, error) {
	parts := strings.Split(strings.ToLower(strings.TrimSpace(raw)), "x")
	if len(parts) != 2 {
		return 0, 0, fmt.Errorf("CHROME_HUB_SCREEN_SIZE must use WxH format (e.g. 1920x1080), got %q", raw)
	}
	w, err := strconv.Atoi(strings.TrimSpace(parts[0]))
	if err != nil {
		return 0, 0, fmt.Errorf("CHROME_HUB_SCREEN_SIZE invalid width in %q: %w", raw, err)
	}
	h, err := strconv.Atoi(strings.TrimSpace(parts[1]))
	if err != nil {
		return 0, 0, fmt.Errorf("CHROME_HUB_SCREEN_SIZE invalid height in %q: %w", raw, err)
	}
	return w, h, nil
}
