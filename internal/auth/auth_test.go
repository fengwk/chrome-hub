package auth

import (
	"context"
	"errors"
	"testing"

	"github.com/fengwk/chrome-hub/internal/store"
)

type fakeLookup map[string]store.APIKey

func (f fakeLookup) GetAPIKeyByHash(_ context.Context, hash string) (store.APIKey, error) {
	k, ok := f[hash]
	if !ok {
		return store.APIKey{}, store.ErrNotFound
	}
	return k, nil
}

func TestAuthenticateBearerAndAdmin(t *testing.T) {
	ctx := context.Background()
	id, plain, hash, prefix, err := GenerateAPIKey()
	if err != nil {
		t.Fatalf("GenerateAPIKey: %v", err)
	}
	if id == "" || plain == "" || prefix == "" {
		t.Fatal("expected non-empty generated key fields")
	}

	disabledHash := HashKey("chk_disabled")
	a := New("super-admin", fakeLookup{
		hash: {
			ID:       id,
			Name:     "Scoped",
			KeyHash:  hash,
			Prefix:   prefix,
			Scope:    store.KeyScopeProfile,
			Browsers: []string{"jimeng"},
			Enabled:  true,
		},
		disabledHash: {
			ID:      "key_disabled",
			KeyHash: disabledHash,
			Scope:   store.KeyScopeGlobal,
			Enabled: false,
		},
	})

	// Admin accepted by both AuthenticateAdmin and AuthenticateBearer.
	p, err := a.AuthenticateAdmin("Bearer super-admin")
	if err != nil || !p.IsAdmin || !p.AllowsBrowser("anything") {
		t.Fatalf("AuthenticateAdmin failed: %+v err=%v", p, err)
	}
	p, err = a.AuthenticateBearer(ctx, "Bearer super-admin")
	if err != nil || !p.IsAdmin {
		t.Fatalf("AuthenticateBearer(admin) failed: %+v err=%v", p, err)
	}

	// Profile-scoped key rejected by AuthenticateAdmin, accepted by AuthenticateBearer.
	if _, err := a.AuthenticateAdmin("Bearer " + plain); !errors.Is(err, ErrAdminRequired) {
		t.Fatalf("expected ErrAdminRequired, got %v", err)
	}
	p, err = a.AuthenticateBearer(ctx, "Bearer "+plain)
	if err != nil {
		t.Fatalf("AuthenticateBearer(scoped) failed: %v", err)
	}
	if !p.AllowsBrowser("jimeng") || p.AllowsBrowser("chatgpt") {
		t.Errorf("unexpected browser authorization: %+v", p)
	}

	// Disabled key and missing header rejected.
	if _, err := a.AuthenticateBearer(ctx, "Bearer chk_disabled"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("expected ErrInvalidCredentials for disabled key, got %v", err)
	}
	if _, err := a.AuthenticateBearer(ctx, ""); !errors.Is(err, ErrMissingCredentials) {
		t.Fatalf("expected ErrMissingCredentials, got %v", err)
	}
}
