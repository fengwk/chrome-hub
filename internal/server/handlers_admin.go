package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/fengwk/chrome-hub/internal/auth"
	"github.com/fengwk/chrome-hub/internal/runtime"
	"github.com/fengwk/chrome-hub/internal/store"
	"github.com/fengwk/chrome-hub/internal/wire"
)

const maxAdminRequestBodyBytes = 1 << 20 // 1 MiB

type adminBrowserView struct {
	store.Profile
	EffectiveProxy string           `json:"effectiveProxy"`
	AppliedProxy   string           `json:"appliedProxy"`
	Status         string           `json:"status"`
	LastError      string           `json:"lastError,omitempty"`
	VNCError       string           `json:"vncError,omitempty"`
	Load           wire.BrowserLoad `json:"load"`
}

type createBrowserRequest struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Tags        []string `json:"tags"`
	MaxSessions *int     `json:"maxSessions,omitempty"`
	Proxy       string   `json:"proxy"`
	Enabled     *bool    `json:"enabled,omitempty"`
	Start       bool     `json:"start,omitempty"`
}

type updateBrowserRequest struct {
	Name        *string   `json:"name,omitempty"`
	Description *string   `json:"description,omitempty"`
	Tags        *[]string `json:"tags,omitempty"`
	MaxSessions *int      `json:"maxSessions,omitempty"`
	Proxy       *string   `json:"proxy,omitempty"`
	Enabled     *bool     `json:"enabled,omitempty"`
}

type createKeyRequest struct {
	Name     string   `json:"name"`
	Scope    string   `json:"scope"`
	Browsers []string `json:"browsers"`
	Enabled  *bool    `json:"enabled,omitempty"`
}

type updateKeyRequest struct {
	Name     *string   `json:"name,omitempty"`
	Scope    *string   `json:"scope,omitempty"`
	Browsers *[]string `json:"browsers,omitempty"`
	Enabled  *bool     `json:"enabled,omitempty"`
}

type putSettingRequest struct {
	Value string `json:"value"`
}

func (s *Server) handleAdminListBrowsers(w http.ResponseWriter, r *http.Request) {
	if s.deps.Store == nil {
		writeError(w, http.StatusNotImplemented, wire.NewError(wire.CodeNotImplemented, "store is not configured", false))
		return
	}
	profiles, err := s.deps.Store.ListProfiles(r.Context())
	if err != nil {
		writeStoreError(w, err)
		return
	}
	defaultProxy := s.resolveDefaultProxy(r.Context())
	out := make([]adminBrowserView, 0, len(profiles))
	for _, p := range profiles {
		out = append(out, s.buildAdminBrowserView(r, p, defaultProxy))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"success":  true,
		"browsers": out,
	})
}

func (s *Server) handleAdminGetBrowser(w http.ResponseWriter, r *http.Request) {
	if s.deps.Store == nil {
		writeError(w, http.StatusNotImplemented, wire.NewError(wire.CodeNotImplemented, "store is not configured", false))
		return
	}
	id := r.PathValue("browser")
	if err := wire.ValidateIdentifier("browser", id); err != nil {
		writeError(w, http.StatusBadRequest, wire.NewError(wire.CodeInvalidRequest, err.Error(), false))
		return
	}
	p, err := s.deps.Store.GetProfile(r.Context(), id)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"success": true,
		"browser": s.buildAdminBrowserView(r, p, s.resolveDefaultProxy(r.Context())),
	})
}

func (s *Server) handleAdminCreateBrowser(w http.ResponseWriter, r *http.Request) {
	if s.deps.Store == nil {
		writeError(w, http.StatusNotImplemented, wire.NewError(wire.CodeNotImplemented, "store is not configured", false))
		return
	}
	var req createBrowserRequest
	if !decodeStrictJSON(w, r, maxAdminRequestBodyBytes, &req) {
		return
	}

	maxSess := s.cfg.DefaultMaxSessions
	if req.MaxSessions != nil {
		maxSess = *req.MaxSessions
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}

	created, err := s.deps.Store.CreateProfile(r.Context(), store.Profile{
		ID:          req.ID,
		Name:        req.Name,
		Description: req.Description,
		Tags:        req.Tags,
		MaxSessions: maxSess,
		Proxy:       req.Proxy,
		Enabled:     enabled,
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}

	if req.Start && s.deps.Runtime != nil {
		if _, startErr := s.deps.Runtime.Start(r.Context(), created); startErr != nil {
			s.logger.Warn("auto-start after profile creation failed", "browser", created.ID, "error", startErr)
		}
	}

	writeJSON(w, http.StatusCreated, map[string]any{
		"success": true,
		"browser": s.buildAdminBrowserView(r, created, s.resolveDefaultProxy(r.Context())),
	})
}

func (s *Server) handleAdminUpdateBrowser(w http.ResponseWriter, r *http.Request) {
	if s.deps.Store == nil {
		writeError(w, http.StatusNotImplemented, wire.NewError(wire.CodeNotImplemented, "store is not configured", false))
		return
	}
	id := r.PathValue("browser")
	if err := wire.ValidateIdentifier("browser", id); err != nil {
		writeError(w, http.StatusBadRequest, wire.NewError(wire.CodeInvalidRequest, err.Error(), false))
		return
	}
	existing, err := s.deps.Store.GetProfile(r.Context(), id)
	if err != nil {
		writeStoreError(w, err)
		return
	}

	var req updateBrowserRequest
	if !decodeStrictJSON(w, r, maxAdminRequestBodyBytes, &req) {
		return
	}
	if req.Name != nil {
		existing.Name = *req.Name
	}
	if req.Description != nil {
		existing.Description = *req.Description
	}
	if req.Tags != nil {
		existing.Tags = *req.Tags
	}
	if req.MaxSessions != nil {
		existing.MaxSessions = *req.MaxSessions
	}
	if req.Proxy != nil {
		existing.Proxy = *req.Proxy
	}
	if req.Enabled != nil {
		existing.Enabled = *req.Enabled
	}

	updated, err := s.deps.Store.UpdateProfile(r.Context(), existing)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"success": true,
		"browser": s.buildAdminBrowserView(r, updated, s.resolveDefaultProxy(r.Context())),
	})
}

func (s *Server) handleAdminDeleteBrowser(w http.ResponseWriter, r *http.Request) {
	if s.deps.Store == nil {
		writeError(w, http.StatusNotImplemented, wire.NewError(wire.CodeNotImplemented, "store is not configured", false))
		return
	}
	id := r.PathValue("browser")
	if err := wire.ValidateIdentifier("browser", id); err != nil {
		writeError(w, http.StatusBadRequest, wire.NewError(wire.CodeInvalidRequest, err.Error(), false))
		return
	}
	if s.deps.Runtime != nil {
		if err := s.deps.Runtime.Stop(r.Context(), id); err != nil {
			writeError(w, http.StatusInternalServerError, wire.NewError(wire.CodeInternalError, err.Error(), false))
			return
		}
	}
	if err := s.deps.Store.DeleteProfile(r.Context(), id); err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"success": true,
		"id":      id,
	})
}

func (s *Server) handleAdminStartBrowser(w http.ResponseWriter, r *http.Request) {
	if s.deps.Store == nil || s.deps.Runtime == nil {
		writeError(w, http.StatusNotImplemented, wire.NewError(wire.CodeNotImplemented, "runtime/store is not configured", false))
		return
	}
	id := r.PathValue("browser")
	if err := wire.ValidateIdentifier("browser", id); err != nil {
		writeError(w, http.StatusBadRequest, wire.NewError(wire.CodeInvalidRequest, err.Error(), false))
		return
	}
	p, err := s.deps.Store.GetProfile(r.Context(), id)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	if _, err := s.deps.Runtime.Start(r.Context(), p); err != nil {
		if errors.Is(err, runtime.ErrProfileStarting) || errors.Is(err, runtime.ErrProfileBusy) {
			writeError(w, http.StatusConflict, wire.NewError(wire.CodeProfileBusy, err.Error(), true))
			return
		}
		writeError(w, http.StatusInternalServerError, wire.NewError(wire.CodeInternalError, err.Error(), false))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"success": true,
		"browser": s.buildAdminBrowserView(r, p, s.resolveDefaultProxy(r.Context())),
	})
}

func (s *Server) handleAdminStopBrowser(w http.ResponseWriter, r *http.Request) {
	if s.deps.Store == nil || s.deps.Runtime == nil {
		writeError(w, http.StatusNotImplemented, wire.NewError(wire.CodeNotImplemented, "runtime/store is not configured", false))
		return
	}
	id := r.PathValue("browser")
	if err := wire.ValidateIdentifier("browser", id); err != nil {
		writeError(w, http.StatusBadRequest, wire.NewError(wire.CodeInvalidRequest, err.Error(), false))
		return
	}
	p, err := s.deps.Store.GetProfile(r.Context(), id)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	if err := s.deps.Runtime.Stop(r.Context(), id); err != nil {
		writeError(w, http.StatusInternalServerError, wire.NewError(wire.CodeInternalError, err.Error(), false))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"success": true,
		"browser": s.buildAdminBrowserView(r, p, s.resolveDefaultProxy(r.Context())),
	})
}

func (s *Server) handleAdminRestartBrowser(w http.ResponseWriter, r *http.Request) {
	if s.deps.Store == nil || s.deps.Runtime == nil {
		writeError(w, http.StatusNotImplemented, wire.NewError(wire.CodeNotImplemented, "runtime/store is not configured", false))
		return
	}
	id := r.PathValue("browser")
	if err := wire.ValidateIdentifier("browser", id); err != nil {
		writeError(w, http.StatusBadRequest, wire.NewError(wire.CodeInvalidRequest, err.Error(), false))
		return
	}
	p, err := s.deps.Store.GetProfile(r.Context(), id)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	if _, err := s.deps.Runtime.Restart(r.Context(), p); err != nil {
		writeError(w, http.StatusInternalServerError, wire.NewError(wire.CodeInternalError, err.Error(), false))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"success": true,
		"browser": s.buildAdminBrowserView(r, p, s.resolveDefaultProxy(r.Context())),
	})
}

func (s *Server) handleAdminVNCTicket(w http.ResponseWriter, r *http.Request) {
	if s.deps.VNC == nil {
		writeError(w, http.StatusNotImplemented, wire.NewError(wire.CodeNotImplemented, "VNC proxy is not configured", false))
		return
	}
	id := r.PathValue("browser")
	if err := wire.ValidateIdentifier("browser", id); err != nil {
		writeError(w, http.StatusBadRequest, wire.NewError(wire.CodeInvalidRequest, err.Error(), false))
		return
	}
	if s.deps.Store != nil {
		if _, err := s.deps.Store.GetProfile(r.Context(), id); err != nil {
			writeStoreError(w, err)
			return
		}
	}
	tk, status, envErr := s.deps.VNC.IssueTicket(id)
	if envErr != nil {
		writeError(w, status, *envErr)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"success":          true,
		"ticket":           tk.Token,
		"browser":          tk.Browser,
		"expiresInSeconds": tk.ExpiresInSeconds,
	})
}

func (s *Server) handleAdminVNCWS(w http.ResponseWriter, r *http.Request) {
	if s.deps.VNC == nil {
		writeError(w, http.StatusNotImplemented, wire.NewError(wire.CodeNotImplemented, "VNC proxy is not configured", false))
		return
	}
	id := r.PathValue("browser")
	if err := wire.ValidateIdentifier("browser", id); err != nil {
		writeError(w, http.StatusBadRequest, wire.NewError(wire.CodeInvalidRequest, err.Error(), false))
		return
	}
	s.deps.VNC.ServeWS(w, r, id)
}

func (s *Server) handleAdminListKeys(w http.ResponseWriter, r *http.Request) {
	if s.deps.Store == nil {
		writeError(w, http.StatusNotImplemented, wire.NewError(wire.CodeNotImplemented, "store is not configured", false))
		return
	}
	keys, err := s.deps.Store.ListAPIKeys(r.Context())
	if err != nil {
		writeStoreError(w, err)
		return
	}
	if keys == nil {
		keys = []store.APIKey{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"success": true,
		"keys":    keys,
	})
}

func (s *Server) handleAdminCreateKey(w http.ResponseWriter, r *http.Request) {
	if s.deps.Store == nil {
		writeError(w, http.StatusNotImplemented, wire.NewError(wire.CodeNotImplemented, "store is not configured", false))
		return
	}
	var req createKeyRequest
	if !decodeStrictJSON(w, r, maxAdminRequestBodyBytes, &req) {
		return
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	id, plaintext, hash, prefix, err := auth.GenerateAPIKey()
	if err != nil {
		writeError(w, http.StatusInternalServerError, wire.NewError(wire.CodeInternalError, err.Error(), false))
		return
	}
	created, err := s.deps.Store.CreateAPIKey(r.Context(), store.APIKey{
		ID:       id,
		Name:     req.Name,
		KeyHash:  hash,
		Prefix:   prefix,
		Scope:    req.Scope,
		Browsers: req.Browsers,
		Enabled:  enabled,
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	// Plaintext token is returned exactly once upon creation.
	writeJSON(w, http.StatusCreated, map[string]any{
		"success": true,
		"key":     created,
		"token":   plaintext,
	})
}

func (s *Server) handleAdminUpdateKey(w http.ResponseWriter, r *http.Request) {
	if s.deps.Store == nil {
		writeError(w, http.StatusNotImplemented, wire.NewError(wire.CodeNotImplemented, "store is not configured", false))
		return
	}
	id := r.PathValue("id")
	existing, err := s.deps.Store.GetAPIKey(r.Context(), id)
	if err != nil {
		writeStoreError(w, err)
		return
	}

	var req updateKeyRequest
	if !decodeStrictJSON(w, r, maxAdminRequestBodyBytes, &req) {
		return
	}
	if req.Name != nil {
		existing.Name = *req.Name
	}
	if req.Scope != nil {
		existing.Scope = *req.Scope
	}
	if req.Browsers != nil {
		existing.Browsers = *req.Browsers
	}
	if req.Enabled != nil {
		existing.Enabled = *req.Enabled
	}

	updated, err := s.deps.Store.UpdateAPIKey(r.Context(), existing)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"success": true,
		"key":     updated,
	})
}

func (s *Server) handleAdminDeleteKey(w http.ResponseWriter, r *http.Request) {
	if s.deps.Store == nil {
		writeError(w, http.StatusNotImplemented, wire.NewError(wire.CodeNotImplemented, "store is not configured", false))
		return
	}
	id := r.PathValue("id")
	if err := s.deps.Store.DeleteAPIKey(r.Context(), id); err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"success": true,
		"id":      id,
	})
}

func (s *Server) handleAdminGetSetting(w http.ResponseWriter, r *http.Request) {
	if s.deps.Store == nil {
		writeError(w, http.StatusNotImplemented, wire.NewError(wire.CodeNotImplemented, "store is not configured", false))
		return
	}
	key := r.PathValue("key")
	val, err := s.deps.Store.GetSetting(r.Context(), key)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) && key == store.SettingDefaultProxy {
			writeJSON(w, http.StatusOK, map[string]any{
				"success": true,
				"key":     key,
				"value":   s.cfg.DefaultProxy,
			})
			return
		}
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"success": true,
		"key":     key,
		"value":   val,
	})
}

func (s *Server) handleAdminPutSetting(w http.ResponseWriter, r *http.Request) {
	if s.deps.Store == nil {
		writeError(w, http.StatusNotImplemented, wire.NewError(wire.CodeNotImplemented, "store is not configured", false))
		return
	}
	key := r.PathValue("key")
	var req putSettingRequest
	if !decodeStrictJSON(w, r, maxAdminRequestBodyBytes, &req) {
		return
	}
	val := req.Value
	if key == store.SettingDefaultProxy {
		val = strings.TrimSpace(val)
		if err := store.ValidateProxy(val); err != nil {
			writeStoreError(w, err)
			return
		}
	}
	if err := s.deps.Store.SetSetting(r.Context(), key, val); err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"success": true,
		"key":     key,
		"value":   val,
	})
}

func (s *Server) resolveDefaultProxy(ctx context.Context) string {
	if s.deps.Store != nil {
		if val, err := s.deps.Store.GetSetting(ctx, store.SettingDefaultProxy); err == nil {
			return strings.TrimSpace(val)
		} else if !errors.Is(err, store.ErrNotFound) {
			s.logger.Warn("failed to read default_proxy setting", "error", err)
		}
	}
	return s.cfg.DefaultProxy
}

func (s *Server) buildAdminBrowserView(r *http.Request, p store.Profile, defaultProxy string) adminBrowserView {
	info := runtime.InstanceInfo{Status: runtime.StatusStopped}
	var metrics runtime.Metrics
	if s.deps.Runtime != nil {
		info = s.deps.Runtime.Status(p.ID)
		if info.Status == runtime.StatusRunning {
			metrics = s.deps.Runtime.SampleMetrics(r.Context(), p.ID)
		}
	}
	activeSessions := 0
	if s.deps.Sessions != nil {
		activeSessions = s.deps.Sessions.ActiveCount(p.ID)
	}
	if p.Tags == nil {
		p.Tags = []string{}
	}
	return adminBrowserView{
		Profile:        p,
		EffectiveProxy: store.ResolveEffectiveProxy(p.Proxy, defaultProxy),
		AppliedProxy:   info.AppliedProxy,
		Status:         info.Status,
		LastError:      info.LastError,
		VNCError:       info.VNCError,
		Load: wire.BrowserLoad{
			Sessions:    activeSessions,
			MaxSessions: p.MaxSessions,
			Tabs:        metrics.Tabs,
			MemoryMB:    metrics.MemoryMB,
		},
	}
}

func decodeStrictJSON(w http.ResponseWriter, r *http.Request, maxBytes int64, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, http.StatusRequestEntityTooLarge, wire.NewError(wire.CodeInvalidRequest, "request body exceeds maximum size", false))
			return false
		}
		writeError(w, http.StatusBadRequest, wire.NewError(wire.CodeInvalidRequest, fmt.Sprintf("invalid JSON body: %v", err), false))
		return false
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		writeError(w, http.StatusBadRequest, wire.NewError(wire.CodeInvalidRequest, "request body must contain a single JSON object", false))
		return false
	}
	return true
}

func writeStoreError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, wire.NewError(wire.CodeNotFound, err.Error(), false))
	case errors.Is(err, store.ErrAlreadyExists):
		writeError(w, http.StatusConflict, wire.NewError(wire.CodeInvalidRequest, err.Error(), false))
	case errors.Is(err, store.ErrInvalidInput):
		writeError(w, http.StatusBadRequest, wire.NewError(wire.CodeInvalidRequest, err.Error(), false))
	default:
		writeError(w, http.StatusInternalServerError, wire.NewError(wire.CodeInternalError, err.Error(), false))
	}
}
