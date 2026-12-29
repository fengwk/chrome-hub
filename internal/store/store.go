package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/fengwk/chrome-hub/internal/wire"
)

// Sentinel errors returned by Store operations.
var (
	ErrNotFound      = errors.New("not found")
	ErrAlreadyExists = errors.New("already exists")
	ErrInvalidInput  = errors.New("invalid input")
)

const (
	KeyScopeGlobal  = "global"
	KeyScopeProfile = "profile"

	SettingDefaultProxy = "default_proxy"
	ProxyDirect         = "direct"

	minProfileSessions = 1
	maxProfileSessions = 32
)

// Profile represents a persisted Chrome profile configuration.
type Profile struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	Tags        []string  `json:"tags"`
	MaxSessions int       `json:"maxSessions"`
	Proxy       string    `json:"proxy"`
	Enabled     bool      `json:"enabled"`
	CreatedAt   time.Time `json:"createdAt"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

// APIKey represents a persisted API key metadata record (never holds plaintext).
type APIKey struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	KeyHash   string    `json:"-"`
	Prefix    string    `json:"prefix"`
	Scope     string    `json:"scope"`
	Browsers  []string  `json:"browsers"`
	Enabled   bool      `json:"enabled"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// AllowsBrowser reports whether this key grants access to browserID.
func (k APIKey) AllowsBrowser(browserID string) bool {
	if !k.Enabled {
		return false
	}
	if k.Scope == KeyScopeGlobal {
		return true
	}
	return slices.Contains(k.Browsers, browserID)
}

// Store wraps a single-connection WAL SQLite database for chrome-hub metadata.
type Store struct {
	db  *sql.DB
	now func() time.Time
}

const schemaSQL = `
CREATE TABLE IF NOT EXISTS profiles (
	id           TEXT PRIMARY KEY,
	name         TEXT NOT NULL,
	description  TEXT NOT NULL DEFAULT '',
	tags_json    TEXT NOT NULL DEFAULT '[]',
	max_sessions INTEGER NOT NULL DEFAULT 4,
	proxy        TEXT NOT NULL DEFAULT '',
	enabled      INTEGER NOT NULL DEFAULT 1,
	created_at   TEXT NOT NULL,
	updated_at   TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS api_keys (
	id            TEXT PRIMARY KEY,
	name          TEXT NOT NULL,
	key_hash      TEXT NOT NULL UNIQUE,
	prefix        TEXT NOT NULL,
	scope         TEXT NOT NULL,
	browsers_json TEXT NOT NULL DEFAULT '[]',
	enabled       INTEGER NOT NULL DEFAULT 1,
	created_at    TEXT NOT NULL,
	updated_at    TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS settings (
	key        TEXT PRIMARY KEY,
	value      TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
`

// Open creates or opens the SQLite database at dbPath and applies the schema.
// Passing ":memory:" opens an ephemeral in-memory database for tests.
func Open(dbPath string) (*Store, error) {
	if dbPath == "" {
		return nil, fmt.Errorf("%w: db path must not be empty", ErrInvalidInput)
	}
	if dbPath != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
			return nil, fmt.Errorf("create db dir: %w", err)
		}
	}

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	// Single connection serializes writes cleanly and avoids SQLITE_BUSY contention.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0)

	pragmas := []string{
		"PRAGMA journal_mode=WAL;",
		"PRAGMA busy_timeout=5000;",
		"PRAGMA foreign_keys=ON;",
		"PRAGMA synchronous=NORMAL;",
	}
	for _, p := range pragmas {
		if _, err := db.Exec(p); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("apply sqlite pragma %q: %w", p, err)
		}
	}

	if _, err := db.Exec(schemaSQL); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("apply schema: %w", err)
	}

	return &Store{
		db:  db,
		now: func() time.Time { return time.Now().UTC() },
	}, nil
}

// Close closes the underlying database handle.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// ValidateProxy verifies a proxy URL (empty means none/direct).
// Only explicit scheme://host:port without credentials, path, query or fragment is allowed.
func ValidateProxy(raw string) error {
	if raw == "" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("%w: invalid proxy URL: %v", ErrInvalidInput, err)
	}
	switch u.Scheme {
	case "http", "https", "socks4", "socks5":
	default:
		return fmt.Errorf("%w: proxy scheme must be http, https, socks4, or socks5", ErrInvalidInput)
	}
	if u.Hostname() == "" || u.Port() == "" {
		return fmt.Errorf("%w: proxy URL must include explicit host and port", ErrInvalidInput)
	}
	if u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("%w: proxy URL must not include credentials, path, query, or fragment", ErrInvalidInput)
	}
	return nil
}

// ValidateProfileProxy verifies a profile's proxy setting:
// empty ("") inherits the global default proxy, "direct" forces direct connection
// bypassing the global proxy, and any other value must be a valid proxy URL.
func ValidateProfileProxy(raw string) error {
	if raw == "" || strings.EqualFold(raw, ProxyDirect) {
		return nil
	}
	return ValidateProxy(raw)
}

// ResolveEffectiveProxy resolves the actual Chrome --proxy-server URL for a
// profile given the current global defaultProxy. An empty result means direct.
func ResolveEffectiveProxy(profileProxy, defaultProxy string) string {
	p := strings.TrimSpace(profileProxy)
	if strings.EqualFold(p, ProxyDirect) {
		return ""
	}
	if p != "" {
		return p
	}
	return strings.TrimSpace(defaultProxy)
}

// ValidateProfile checks all Profile fields and normalizes Tags.
func ValidateProfile(p *Profile) error {
	if err := wire.ValidateIdentifier("profile id", p.ID); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	p.Name = strings.TrimSpace(p.Name)
	if p.Name == "" {
		return fmt.Errorf("%w: profile name must not be empty", ErrInvalidInput)
	}
	p.Description = strings.TrimSpace(p.Description)
	p.Proxy = strings.TrimSpace(p.Proxy)
	if strings.EqualFold(p.Proxy, ProxyDirect) {
		p.Proxy = ProxyDirect
	}
	if err := ValidateProfileProxy(p.Proxy); err != nil {
		return err
	}
	if p.MaxSessions < minProfileSessions || p.MaxSessions > maxProfileSessions {
		return fmt.Errorf("%w: maxSessions must be between %d and %d", ErrInvalidInput, minProfileSessions, maxProfileSessions)
	}
	p.Tags = normalizeStringSlice(p.Tags)
	return nil
}

// CreateProfile inserts a new profile record.
func (s *Store) CreateProfile(ctx context.Context, p Profile) (Profile, error) {
	if err := ValidateProfile(&p); err != nil {
		return Profile{}, err
	}
	now := s.now()
	p.CreatedAt = now
	p.UpdatedAt = now

	tagsJSON, err := json.Marshal(p.Tags)
	if err != nil {
		return Profile{}, fmt.Errorf("marshal tags: %w", err)
	}

	_, err = s.db.ExecContext(ctx, `
		INSERT INTO profiles (id, name, description, tags_json, max_sessions, proxy, enabled, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		p.ID, p.Name, p.Description, string(tagsJSON), p.MaxSessions, p.Proxy, boolToInt(p.Enabled),
		now.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano),
	)
	if err != nil {
		if isUniqueConstraint(err) {
			return Profile{}, fmt.Errorf("%w: profile %q", ErrAlreadyExists, p.ID)
		}
		return Profile{}, fmt.Errorf("insert profile: %w", err)
	}
	return p, nil
}

// GetProfile fetches one profile by ID.
func (s *Store) GetProfile(ctx context.Context, id string) (Profile, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, name, description, tags_json, max_sessions, proxy, enabled, created_at, updated_at
		FROM profiles WHERE id = ?`, id)
	p, err := scanProfile(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Profile{}, fmt.Errorf("%w: profile %q", ErrNotFound, id)
	}
	return p, err
}

// ListProfiles returns all profiles ordered by ID.
func (s *Store) ListProfiles(ctx context.Context) ([]Profile, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, description, tags_json, max_sessions, proxy, enabled, created_at, updated_at
		FROM profiles ORDER BY id ASC`)
	if err != nil {
		return nil, fmt.Errorf("list profiles: %w", err)
	}
	defer rows.Close()

	var out []Profile
	for rows.Next() {
		p, err := scanProfile(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate profiles: %w", err)
	}
	return out, nil
}

// UpdateProfile updates an existing profile's mutable fields.
func (s *Store) UpdateProfile(ctx context.Context, p Profile) (Profile, error) {
	if err := ValidateProfile(&p); err != nil {
		return Profile{}, err
	}
	existing, err := s.GetProfile(ctx, p.ID)
	if err != nil {
		return Profile{}, err
	}
	now := s.now()
	p.CreatedAt = existing.CreatedAt
	p.UpdatedAt = now

	tagsJSON, err := json.Marshal(p.Tags)
	if err != nil {
		return Profile{}, fmt.Errorf("marshal tags: %w", err)
	}

	res, err := s.db.ExecContext(ctx, `
		UPDATE profiles
		SET name = ?, description = ?, tags_json = ?, max_sessions = ?, proxy = ?, enabled = ?, updated_at = ?
		WHERE id = ?`,
		p.Name, p.Description, string(tagsJSON), p.MaxSessions, p.Proxy, boolToInt(p.Enabled),
		now.Format(time.RFC3339Nano), p.ID,
	)
	if err != nil {
		return Profile{}, fmt.Errorf("update profile: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return Profile{}, fmt.Errorf("%w: profile %q", ErrNotFound, p.ID)
	}
	return p, nil
}

// DeleteProfile deletes a profile by ID.
func (s *Store) DeleteProfile(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM profiles WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("delete profile: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: profile %q", ErrNotFound, id)
	}
	return nil
}

// CreateAPIKey inserts a new hashed API key record.
func (s *Store) CreateAPIKey(ctx context.Context, k APIKey) (APIKey, error) {
	if err := validateAPIKey(&k); err != nil {
		return APIKey{}, err
	}
	now := s.now()
	k.CreatedAt = now
	k.UpdatedAt = now

	browsersJSON, err := json.Marshal(k.Browsers)
	if err != nil {
		return APIKey{}, fmt.Errorf("marshal browsers: %w", err)
	}

	_, err = s.db.ExecContext(ctx, `
		INSERT INTO api_keys (id, name, key_hash, prefix, scope, browsers_json, enabled, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		k.ID, k.Name, k.KeyHash, k.Prefix, k.Scope, string(browsersJSON), boolToInt(k.Enabled),
		now.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano),
	)
	if err != nil {
		if isUniqueConstraint(err) {
			return APIKey{}, fmt.Errorf("%w: api key %q", ErrAlreadyExists, k.ID)
		}
		return APIKey{}, fmt.Errorf("insert api key: %w", err)
	}
	return k, nil
}

// GetAPIKey fetches one API key record by ID.
func (s *Store) GetAPIKey(ctx context.Context, id string) (APIKey, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, name, key_hash, prefix, scope, browsers_json, enabled, created_at, updated_at
		FROM api_keys WHERE id = ?`, id)
	k, err := scanAPIKey(row)
	if errors.Is(err, sql.ErrNoRows) {
		return APIKey{}, fmt.Errorf("%w: api key %q", ErrNotFound, id)
	}
	return k, err
}

// GetAPIKeyByHash fetches one API key record by its SHA-256 hex digest.
func (s *Store) GetAPIKeyByHash(ctx context.Context, keyHash string) (APIKey, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, name, key_hash, prefix, scope, browsers_json, enabled, created_at, updated_at
		FROM api_keys WHERE key_hash = ?`, keyHash)
	k, err := scanAPIKey(row)
	if errors.Is(err, sql.ErrNoRows) {
		return APIKey{}, fmt.Errorf("%w: api key", ErrNotFound)
	}
	return k, err
}

// ListAPIKeys returns all API key metadata records ordered by creation time.
func (s *Store) ListAPIKeys(ctx context.Context) ([]APIKey, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, key_hash, prefix, scope, browsers_json, enabled, created_at, updated_at
		FROM api_keys ORDER BY created_at ASC, id ASC`)
	if err != nil {
		return nil, fmt.Errorf("list api keys: %w", err)
	}
	defer rows.Close()

	var out []APIKey
	for rows.Next() {
		k, err := scanAPIKey(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate api keys: %w", err)
	}
	return out, nil
}

// UpdateAPIKey updates mutable metadata (name, scope, browsers, enabled) for an existing key.
func (s *Store) UpdateAPIKey(ctx context.Context, k APIKey) (APIKey, error) {
	existing, err := s.GetAPIKey(ctx, k.ID)
	if err != nil {
		return APIKey{}, err
	}
	k.KeyHash = existing.KeyHash
	k.Prefix = existing.Prefix
	if err := validateAPIKey(&k); err != nil {
		return APIKey{}, err
	}
	now := s.now()
	k.CreatedAt = existing.CreatedAt
	k.UpdatedAt = now

	browsersJSON, err := json.Marshal(k.Browsers)
	if err != nil {
		return APIKey{}, fmt.Errorf("marshal browsers: %w", err)
	}

	_, err = s.db.ExecContext(ctx, `
		UPDATE api_keys SET name = ?, scope = ?, browsers_json = ?, enabled = ?, updated_at = ?
		WHERE id = ?`,
		k.Name, k.Scope, string(browsersJSON), boolToInt(k.Enabled), now.Format(time.RFC3339Nano), k.ID,
	)
	if err != nil {
		return APIKey{}, fmt.Errorf("update api key: %w", err)
	}
	return k, nil
}

// DeleteAPIKey removes an API key by ID.
func (s *Store) DeleteAPIKey(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM api_keys WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("delete api key: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: api key %q", ErrNotFound, id)
	}
	return nil
}

// GetSetting fetches a setting value by key.
func (s *Store) GetSetting(ctx context.Context, key string) (string, error) {
	var val string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, key).Scan(&val)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("%w: setting %q", ErrNotFound, key)
	}
	return val, err
}

// SetSetting upserts a setting key/value pair.
func (s *Store) SetSetting(ctx context.Context, key, value string) error {
	key = strings.TrimSpace(key)
	if key == "" {
		return fmt.Errorf("%w: setting key must not be empty", ErrInvalidInput)
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO settings (key, value, updated_at) VALUES (?, ?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		key, value, s.now().Format(time.RFC3339Nano),
	)
	if err != nil {
		return fmt.Errorf("upsert setting: %w", err)
	}
	return nil
}

func validateAPIKey(k *APIKey) error {
	k.ID = strings.TrimSpace(k.ID)
	if k.ID == "" {
		return fmt.Errorf("%w: api key id must not be empty", ErrInvalidInput)
	}
	k.Name = strings.TrimSpace(k.Name)
	if k.Name == "" {
		return fmt.Errorf("%w: api key name must not be empty", ErrInvalidInput)
	}
	if err := wire.ValidateSHA256(k.KeyHash); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	k.Prefix = strings.TrimSpace(k.Prefix)
	if k.Prefix == "" {
		return fmt.Errorf("%w: api key prefix must not be empty", ErrInvalidInput)
	}
	switch k.Scope {
	case KeyScopeGlobal:
		k.Browsers = []string{}
	case KeyScopeProfile:
		k.Browsers = normalizeStringSlice(k.Browsers)
		if len(k.Browsers) == 0 {
			return fmt.Errorf("%w: profile-scoped key must bind at least one browser profile", ErrInvalidInput)
		}
		for _, b := range k.Browsers {
			if err := wire.ValidateIdentifier("browser", b); err != nil {
				return fmt.Errorf("%w: %v", ErrInvalidInput, err)
			}
		}
	default:
		return fmt.Errorf("%w: scope must be %q or %q", ErrInvalidInput, KeyScopeGlobal, KeyScopeProfile)
	}
	return nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanProfile(r rowScanner) (Profile, error) {
	var (
		p         Profile
		tagsJSON  string
		enabled   int
		createdAt string
		updatedAt string
	)
	if err := r.Scan(&p.ID, &p.Name, &p.Description, &tagsJSON, &p.MaxSessions, &p.Proxy, &enabled, &createdAt, &updatedAt); err != nil {
		return Profile{}, err
	}
	p.Enabled = enabled != 0
	if err := json.Unmarshal([]byte(tagsJSON), &p.Tags); err != nil {
		return Profile{}, fmt.Errorf("unmarshal profile tags: %w", err)
	}
	if p.Tags == nil {
		p.Tags = []string{}
	}
	var err error
	if p.CreatedAt, err = time.Parse(time.RFC3339Nano, createdAt); err != nil {
		return Profile{}, fmt.Errorf("parse created_at: %w", err)
	}
	if p.UpdatedAt, err = time.Parse(time.RFC3339Nano, updatedAt); err != nil {
		return Profile{}, fmt.Errorf("parse updated_at: %w", err)
	}
	return p, nil
}

func scanAPIKey(r rowScanner) (APIKey, error) {
	var (
		k            APIKey
		browsersJSON string
		enabled      int
		createdAt    string
		updatedAt    string
	)
	if err := r.Scan(&k.ID, &k.Name, &k.KeyHash, &k.Prefix, &k.Scope, &browsersJSON, &enabled, &createdAt, &updatedAt); err != nil {
		return APIKey{}, err
	}
	k.Enabled = enabled != 0
	if err := json.Unmarshal([]byte(browsersJSON), &k.Browsers); err != nil {
		return APIKey{}, fmt.Errorf("unmarshal key browsers: %w", err)
	}
	if k.Browsers == nil {
		k.Browsers = []string{}
	}
	var err error
	if k.CreatedAt, err = time.Parse(time.RFC3339Nano, createdAt); err != nil {
		return APIKey{}, fmt.Errorf("parse created_at: %w", err)
	}
	if k.UpdatedAt, err = time.Parse(time.RFC3339Nano, updatedAt); err != nil {
		return APIKey{}, fmt.Errorf("parse updated_at: %w", err)
	}
	return k, nil
}

func normalizeStringSlice(in []string) []string {
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, raw := range in {
		v := strings.TrimSpace(raw)
		if v == "" {
			continue
		}
		if _, dup := seen[v]; dup {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	return out
}

func boolToInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

func isUniqueConstraint(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unique constraint") || strings.Contains(msg, "constraint failed")
}
