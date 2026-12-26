package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"github.com/fengwk/chrome-hub/internal/store"
)

const keyPrefixTag = "chk_"

// Authentication errors.
var (
	ErrMissingCredentials = errors.New("missing bearer token")
	ErrInvalidCredentials = errors.New("invalid or disabled API key")
	ErrAdminRequired      = errors.New("admin key required")
)

// KeyLookup is the minimal read interface Authenticator needs from persistence.
type KeyLookup interface {
	GetAPIKeyByHash(ctx context.Context, keyHash string) (store.APIKey, error)
}

// Principal describes the authenticated caller attached to a request.
type Principal struct {
	KeyID           string
	Scope           string
	IsAdmin         bool
	AllowedBrowsers map[string]struct{}
}

// AllowsBrowser reports whether the caller may access browserID.
func (p Principal) AllowsBrowser(browserID string) bool {
	if p.IsAdmin || p.Scope == store.KeyScopeGlobal {
		return true
	}
	_, ok := p.AllowedBrowsers[browserID]
	return ok
}

// Authenticator verifies Admin and API keys without storing plaintext keys.
type Authenticator struct {
	adminKeyHash []byte
	keys         KeyLookup
}

// New constructs an Authenticator using a fixed admin key and key lookup store.
func New(adminKey string, keys KeyLookup) *Authenticator {
	sum := sha256.Sum256([]byte(adminKey))
	return &Authenticator{
		adminKeyHash: sum[:],
		keys:         keys,
	}
}

// GenerateAPIKey creates a new high-entropy API key (256-bit) along with its
// ID, SHA-256 hash, and non-sensitive display prefix.
func GenerateAPIKey() (id, plaintext, hash, prefix string, err error) {
	var idBytes [8]byte
	if _, err = rand.Read(idBytes[:]); err != nil {
		return "", "", "", "", fmt.Errorf("generate key id: %w", err)
	}
	var secretBytes [32]byte
	if _, err = rand.Read(secretBytes[:]); err != nil {
		return "", "", "", "", fmt.Errorf("generate key secret: %w", err)
	}
	id = "key_" + hex.EncodeToString(idBytes[:])
	rawHex := hex.EncodeToString(secretBytes[:])
	plaintext = keyPrefixTag + rawHex
	hash = HashKey(plaintext)
	prefix = keyPrefixTag + rawHex[:8]
	return id, plaintext, hash, prefix, nil
}

// HashKey returns the lowercase hex SHA-256 digest of a raw key.
func HashKey(plaintext string) string {
	sum := sha256.Sum256([]byte(plaintext))
	return hex.EncodeToString(sum[:])
}

// AuthenticateBearer validates an HTTP Authorization header carrying a Bearer token.
// Both the Admin Key and enabled database API keys are accepted.
func (a *Authenticator) AuthenticateBearer(ctx context.Context, authHeader string) (Principal, error) {
	token, err := extractBearer(authHeader)
	if err != nil {
		return Principal{}, err
	}
	if a.matchesAdmin(token) {
		return Principal{
			KeyID:   "admin",
			Scope:   "admin",
			IsAdmin: true,
		}, nil
	}
	if a.keys == nil {
		return Principal{}, ErrInvalidCredentials
	}
	rec, err := a.keys.GetAPIKeyByHash(ctx, HashKey(token))
	if err != nil || !rec.Enabled {
		return Principal{}, ErrInvalidCredentials
	}
	allowed := make(map[string]struct{}, len(rec.Browsers))
	for _, b := range rec.Browsers {
		allowed[b] = struct{}{}
	}
	return Principal{
		KeyID:           rec.ID,
		Scope:           rec.Scope,
		IsAdmin:         false,
		AllowedBrowsers: allowed,
	}, nil
}

// AuthenticateAdmin validates that the Authorization header carries the Admin Key.
func (a *Authenticator) AuthenticateAdmin(authHeader string) (Principal, error) {
	token, err := extractBearer(authHeader)
	if err != nil {
		return Principal{}, err
	}
	if !a.matchesAdmin(token) {
		return Principal{}, ErrAdminRequired
	}
	return Principal{
		KeyID:   "admin",
		Scope:   "admin",
		IsAdmin: true,
	}, nil
}

func (a *Authenticator) matchesAdmin(token string) bool {
	if len(a.adminKeyHash) == 0 || token == "" {
		return false
	}
	sum := sha256.Sum256([]byte(token))
	return subtle.ConstantTimeCompare(sum[:], a.adminKeyHash) == 1
}

func extractBearer(header string) (string, error) {
	header = strings.TrimSpace(header)
	if header == "" {
		return "", ErrMissingCredentials
	}
	scheme, token, ok := strings.Cut(header, " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return "", ErrMissingCredentials
	}
	token = strings.TrimSpace(token)
	if token == "" {
		return "", ErrMissingCredentials
	}
	return token, nil
}
