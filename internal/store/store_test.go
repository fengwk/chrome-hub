package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
)

func openTestStore(t *testing.T) *Store {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "hub.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestProfileCRUD(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	created, err := st.CreateProfile(ctx, Profile{
		ID:          "jimeng-01",
		Name:        "即梦主号",
		Description: "Seedance 2.0 VIP",
		Tags:        []string{"jimeng", "douyin", "jimeng"},
		MaxSessions: 4,
		Proxy:       "socks5://127.0.0.1:7890",
		Enabled:     true,
	})
	if err != nil {
		t.Fatalf("CreateProfile: %v", err)
	}
	if len(created.Tags) != 2 {
		t.Fatalf("expected deduped tags, got %v", created.Tags)
	}

	if _, err := st.CreateProfile(ctx, created); !errors.Is(err, ErrAlreadyExists) {
		t.Fatalf("expected ErrAlreadyExists on duplicate, got %v", err)
	}

	got, err := st.GetProfile(ctx, "jimeng-01")
	if err != nil {
		t.Fatalf("GetProfile: %v", err)
	}
	if got.Proxy != "socks5://127.0.0.1:7890" || !got.Enabled {
		t.Errorf("unexpected profile: %+v", got)
	}

	got.Description = "updated"
	got.MaxSessions = 1
	updated, err := st.UpdateProfile(ctx, got)
	if err != nil {
		t.Fatalf("UpdateProfile: %v", err)
	}
	if updated.Description != "updated" || updated.MaxSessions != 1 {
		t.Errorf("unexpected updated profile: %+v", updated)
	}

	list, err := st.ListProfiles(ctx)
	if err != nil || len(list) != 1 {
		t.Fatalf("ListProfiles = %d, err=%v", len(list), err)
	}

	if err := st.DeleteProfile(ctx, "jimeng-01"); err != nil {
		t.Fatalf("DeleteProfile: %v", err)
	}
	if _, err := st.GetProfile(ctx, "jimeng-01"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound after delete, got %v", err)
	}
}

func TestValidateProxy(t *testing.T) {
	good := []string{"", "http://proxy.internal:8080", "socks5://192.168.1.99:7890"}
	for _, p := range good {
		if err := ValidateProxy(p); err != nil {
			t.Errorf("ValidateProxy(%q) unexpected error: %v", p, err)
		}
	}
	bad := []string{
		"direct",
		"ftp://proxy:21",
		"http://proxy",
		"http://user:pass@proxy:8080",
		"http://proxy:8080/path",
		"http://proxy:8080?x=1",
	}
	for _, p := range bad {
		if err := ValidateProxy(p); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("ValidateProxy(%q) expected ErrInvalidInput, got %v", p, err)
		}
	}
}

func TestProfileProxyResolutionAndNormalization(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	// "DIRECT" normalizes to canonical "direct" and is accepted on profiles.
	p, err := st.CreateProfile(ctx, Profile{
		ID:          "direct-prof",
		Name:        "Direct",
		MaxSessions: 2,
		Proxy:       " DIRECT ",
		Enabled:     true,
	})
	if err != nil {
		t.Fatalf("CreateProfile with direct: %v", err)
	}
	if p.Proxy != ProxyDirect {
		t.Fatalf("expected canonical Proxy=%q, got %q", ProxyDirect, p.Proxy)
	}

	cases := []struct {
		profile string
		global  string
		want    string
	}{
		{"", "", ""},
		{"", "http://127.0.0.1:7890", "http://127.0.0.1:7890"},
		{"direct", "http://127.0.0.1:7890", ""},
		{"DIRECT", "http://127.0.0.1:7890", ""},
		{"socks5://10.0.0.2:1080", "http://127.0.0.1:7890", "socks5://10.0.0.2:1080"},
	}
	for _, tc := range cases {
		if got := ResolveEffectiveProxy(tc.profile, tc.global); got != tc.want {
			t.Errorf("ResolveEffectiveProxy(%q, %q) = %q, want %q", tc.profile, tc.global, got, tc.want)
		}
	}
}

func TestAPIKeyCRUDAndSettings(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	hash := "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	k, err := st.CreateAPIKey(ctx, APIKey{
		ID:       "key_1",
		Name:     "Jimeng Bot",
		KeyHash:  hash,
		Prefix:   "chk_abcd1234",
		Scope:    KeyScopeProfile,
		Browsers: []string{"jimeng-01"},
		Enabled:  true,
	})
	if err != nil {
		t.Fatalf("CreateAPIKey: %v", err)
	}
	if !k.AllowsBrowser("jimeng-01") || k.AllowsBrowser("other") {
		t.Errorf("unexpected AllowsBrowser behavior: %+v", k)
	}

	byHash, err := st.GetAPIKeyByHash(ctx, hash)
	if err != nil || byHash.ID != "key_1" {
		t.Fatalf("GetAPIKeyByHash: %+v err=%v", byHash, err)
	}

	if err := st.SetSetting(ctx, "theme", "terminal"); err != nil {
		t.Fatalf("SetSetting: %v", err)
	}
	val, err := st.GetSetting(ctx, "theme")
	if err != nil || val != "terminal" {
		t.Fatalf("GetSetting = %q err=%v", val, err)
	}
}
