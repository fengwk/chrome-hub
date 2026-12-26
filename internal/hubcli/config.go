package hubcli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	DefaultSessionName = "default"
	configRelPath      = ".chrome-hub/config.json"
)

// FileConfig mirrors ~/.chrome-hub/config.json.
type FileConfig struct {
	URL     string `json:"url"`
	Key     string `json:"key"`
	Browser string `json:"browser"`
}

// ResolvedConfig holds the effective connection and routing settings for a CLI call.
type ResolvedConfig struct {
	URL     string
	Key     string
	Browser string
	Session string
}

// LoadFileConfig reads the optional user config file. Missing files return an
// empty FileConfig with nil error; malformed JSON returns an explicit error.
func LoadFileConfig(path string) (FileConfig, error) {
	if path == "" {
		return FileConfig{}, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return FileConfig{}, nil
		}
		return FileConfig{}, fmt.Errorf("read config %s: %w", path, err)
	}
	var cfg FileConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return FileConfig{}, fmt.Errorf("parse config %s: %w", path, err)
	}
	return cfg, nil
}

// DefaultConfigPath returns ~/.chrome-hub/config.json when HOME is available.
func DefaultConfigPath(lookupEnv func(string) string) string {
	home := strings.TrimSpace(lookupEnv("HOME"))
	if home == "" {
		var err error
		home, err = os.UserHomeDir()
		if err != nil || home == "" {
			return ""
		}
	}
	return filepath.Join(home, configRelPath)
}

// ResolveConfig applies precedence: CLI flags > environment > config file > default.
func ResolveConfig(lookupEnv func(string) string, fileCfg FileConfig, browserFlag, sessionFlag string) ResolvedConfig {
	urlVal := firstNonEmpty(
		lookupEnv("CHROME_HUB_URL"),
		fileCfg.URL,
	)
	urlVal = strings.TrimRight(urlVal, "/")

	keyVal := firstNonEmpty(
		lookupEnv("CHROME_HUB_KEY"),
		fileCfg.Key,
	)

	browserVal := firstNonEmpty(
		browserFlag,
		lookupEnv("CHROME_HUB_BROWSER"),
		fileCfg.Browser,
	)

	sessionVal := firstNonEmpty(
		sessionFlag,
		lookupEnv("CHROME_HUB_SESSION"),
		lookupEnv("AGENT_BROWSER_SESSION"),
		DefaultSessionName,
	)

	return ResolvedConfig{
		URL:     urlVal,
		Key:     keyVal,
		Browser: browserVal,
		Session: sessionVal,
	}
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
