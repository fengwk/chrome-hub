package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/fengwk/chrome-hub/internal/guard"
	"github.com/fengwk/chrome-hub/internal/runtime"
	"github.com/fengwk/chrome-hub/internal/session"
	"github.com/fengwk/chrome-hub/internal/wire"
)

func (s *Server) handleListBrowsers(w http.ResponseWriter, r *http.Request) {
	if s.deps.Store == nil {
		writeError(w, http.StatusNotImplemented, wire.NewError(wire.CodeNotImplemented, "store is not configured", false))
		return
	}
	principal := principalFromContext(r.Context())
	profiles, err := s.deps.Store.ListProfiles(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, wire.NewError(wire.CodeInternalError, fmt.Sprintf("list profiles: %v", err), false))
		return
	}

	requiredTags := parseTagQuery(r.URL.Query()["tag"])

	views := make([]wire.BrowserView, 0, len(profiles))
	for _, p := range profiles {
		if !principal.AllowsBrowser(p.ID) {
			continue
		}
		if len(requiredTags) > 0 && !hasAllTags(p.Tags, requiredTags) {
			continue
		}
		status := runtime.StatusStopped
		var metrics runtime.Metrics
		if s.deps.Runtime != nil {
			info := s.deps.Runtime.Status(p.ID)
			status = info.Status
			if status == runtime.StatusRunning {
				metrics = s.deps.Runtime.SampleMetrics(r.Context(), p.ID)
			}
		}
		activeSessions := 0
		if s.deps.Sessions != nil {
			activeSessions = s.deps.Sessions.ActiveCount(p.ID)
		}
		tags := p.Tags
		if tags == nil {
			tags = []string{}
		}
		views = append(views, wire.BrowserView{
			ID:          p.ID,
			Name:        p.Name,
			Description: p.Description,
			Tags:        tags,
			Status:      status,
			Load: wire.BrowserLoad{
				Sessions:    activeSessions,
				MaxSessions: p.MaxSessions,
				Tabs:        metrics.Tabs,
				MemoryMB:    metrics.MemoryMB,
			},
		})
	}

	writeJSON(w, http.StatusOK, wire.BrowsersResponse{
		Success:  true,
		Browsers: views,
	})
}

func parseTagQuery(raw []string) []string {
	var out []string
	seen := make(map[string]struct{})
	for _, item := range raw {
		for _, part := range strings.Split(item, ",") {
			tag := strings.TrimSpace(part)
			if tag == "" {
				continue
			}
			if _, ok := seen[tag]; ok {
				continue
			}
			seen[tag] = struct{}{}
			out = append(out, tag)
		}
	}
	return out
}

func hasAllTags(profileTags, required []string) bool {
	if len(required) == 0 {
		return true
	}
	set := make(map[string]struct{}, len(profileTags))
	for _, t := range profileTags {
		set[t] = struct{}{}
	}
	for _, want := range required {
		if _, ok := set[want]; !ok {
			return false
		}
	}
	return true
}

func (s *Server) handleListSessions(w http.ResponseWriter, r *http.Request) {
	if s.deps.Sessions == nil {
		writeError(w, http.StatusNotImplemented, wire.NewError(wire.CodeNotImplemented, "session manager is not configured", false))
		return
	}
	principal := principalFromContext(r.Context())
	browserFilter := r.URL.Query().Get("browser")
	if browserFilter != "" {
		if err := wire.ValidateIdentifier("browser", browserFilter); err != nil {
			writeError(w, http.StatusBadRequest, wire.NewError(wire.CodeInvalidRequest, err.Error(), false))
			return
		}
		if !principal.AllowsBrowser(browserFilter) {
			writeError(w, http.StatusForbidden, wire.NewError(wire.CodeForbidden, fmt.Sprintf("API key is not authorized for browser %q", browserFilter), false))
			return
		}
	}

	sessions := s.deps.Sessions.List(browserFilter, principal.AllowsBrowser)
	if sessions == nil {
		sessions = []wire.SessionView{}
	}
	writeJSON(w, http.StatusOK, wire.SessionsResponse{
		Success:  true,
		Sessions: sessions,
	})
}

func (s *Server) handleExec(w http.ResponseWriter, r *http.Request) {
	browser := r.PathValue("browser")
	sessionName := r.PathValue("session")
	if err := wire.ValidateIdentifier("browser", browser); err != nil {
		writeError(w, http.StatusBadRequest, wire.NewError(wire.CodeInvalidRequest, err.Error(), false))
		return
	}
	if err := wire.ValidateIdentifier("session", sessionName); err != nil {
		writeError(w, http.StatusBadRequest, wire.NewError(wire.CodeInvalidRequest, err.Error(), false))
		return
	}

	principal := principalFromContext(r.Context())
	if !principal.AllowsBrowser(browser) {
		writeError(w, http.StatusForbidden, wire.NewError(wire.CodeForbidden, fmt.Sprintf("API key is not authorized for browser %q", browser), false))
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxExecRequestBodyBytes)
	var req wire.ExecRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, http.StatusRequestEntityTooLarge, wire.NewError(wire.CodeInvalidRequest, "request body exceeds maximum size", false))
			return
		}
		writeError(w, http.StatusBadRequest, wire.NewError(wire.CodeInvalidRequest, fmt.Sprintf("invalid exec request JSON: %v", err), false))
		return
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		writeError(w, http.StatusBadRequest, wire.NewError(wire.CodeInvalidRequest, "request body must contain a single JSON object", false))
		return
	}

	if envErr := guard.ValidateExecArgv(req.Argv); envErr != nil {
		writeError(w, http.StatusBadRequest, *envErr)
		return
	}
	if s.deps.Sessions == nil {
		writeError(w, http.StatusNotImplemented, wire.NewError(wire.CodeNotImplemented, "session manager is not configured", false))
		return
	}

	flusher, _ := w.(http.Flusher)
	headersSent := false
	enc := json.NewEncoder(w)

	outcome, err := s.deps.Sessions.Exec(r.Context(), browser, sessionName, req, func(ev wire.ExecEvent) error {
		if !headersSent {
			w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
			w.Header().Set("Cache-Control", "no-cache")
			w.Header().Set("X-Accel-Buffering", "no")
			w.WriteHeader(http.StatusOK)
			headersSent = true
		}
		if encErr := enc.Encode(ev); encErr != nil {
			return encErr
		}
		if flusher != nil {
			flusher.Flush()
		}
		return nil
	})

	if outcome.Started {
		// Audit log strictly excludes full argv and stdin (may contain credentials).
		s.logger.Info("exec audit",
			"request_id", requestIDFromContext(r.Context()),
			"key_id", principal.KeyID,
			"browser", browser,
			"session", sessionName,
			"command", outcome.Command,
			"exit_code", outcome.ExitCode,
			"duration_ms", outcome.Duration.Milliseconds(),
		)
	}

	if err != nil && !headersSent {
		writeSessionError(w, err)
	}
}

func (s *Server) handleUploadFile(w http.ResponseWriter, r *http.Request) {
	browser := r.PathValue("browser")
	sessionName := r.PathValue("session")
	digest := r.PathValue("sha256")
	if err := wire.ValidateIdentifier("browser", browser); err != nil {
		writeError(w, http.StatusBadRequest, wire.NewError(wire.CodeInvalidRequest, err.Error(), false))
		return
	}
	if err := wire.ValidateIdentifier("session", sessionName); err != nil {
		writeError(w, http.StatusBadRequest, wire.NewError(wire.CodeInvalidRequest, err.Error(), false))
		return
	}
	if err := wire.ValidateSHA256(digest); err != nil {
		writeError(w, http.StatusBadRequest, wire.NewError(wire.CodeInvalidRequest, err.Error(), false))
		return
	}

	principal := principalFromContext(r.Context())
	if !principal.AllowsBrowser(browser) {
		writeError(w, http.StatusForbidden, wire.NewError(wire.CodeForbidden, fmt.Sprintf("API key is not authorized for browser %q", browser), false))
		return
	}
	if s.deps.Sessions == nil {
		writeError(w, http.StatusNotImplemented, wire.NewError(wire.CodeNotImplemented, "session manager is not configured", false))
		return
	}

	filename := r.URL.Query().Get("name")
	res, err := s.deps.Sessions.UploadInput(r.Context(), browser, sessionName, digest, filename, r.Body)
	if err != nil {
		writeSessionError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"success": true,
		"path":    res.Path,
		"size":    res.Size,
		"sha256":  res.SHA256,
		"existed": res.Existed,
	})
}

func (s *Server) handleDownloadFile(w http.ResponseWriter, r *http.Request) {
	browser := r.PathValue("browser")
	sessionName := r.PathValue("session")
	relPath := r.PathValue("path")
	if err := wire.ValidateIdentifier("browser", browser); err != nil {
		writeError(w, http.StatusBadRequest, wire.NewError(wire.CodeInvalidRequest, err.Error(), false))
		return
	}
	if err := wire.ValidateIdentifier("session", sessionName); err != nil {
		writeError(w, http.StatusBadRequest, wire.NewError(wire.CodeInvalidRequest, err.Error(), false))
		return
	}
	if envErr := guard.ValidateRelativePathSyntax(relPath); envErr != nil {
		writeError(w, http.StatusBadRequest, *envErr)
		return
	}

	principal := principalFromContext(r.Context())
	if !principal.AllowsBrowser(browser) {
		writeError(w, http.StatusForbidden, wire.NewError(wire.CodeForbidden, fmt.Sprintf("API key is not authorized for browser %q", browser), false))
		return
	}
	if s.deps.Sessions == nil {
		writeError(w, http.StatusNotImplemented, wire.NewError(wire.CodeNotImplemented, "session manager is not configured", false))
		return
	}

	df, err := s.deps.Sessions.OpenDownloadFile(browser, sessionName, relPath)
	if err != nil {
		writeSessionError(w, err)
		return
	}
	defer df.File.Close()

	w.Header().Set("ETag", df.ETag)
	w.Header().Set("Cache-Control", "no-store")
	http.ServeContent(w, r, filepath.Base(df.RelPath), df.Info.ModTime(), df.File)
}

func (s *Server) handleDeleteSession(w http.ResponseWriter, r *http.Request) {
	browser := r.PathValue("browser")
	sessionName := r.PathValue("session")
	if err := wire.ValidateIdentifier("browser", browser); err != nil {
		writeError(w, http.StatusBadRequest, wire.NewError(wire.CodeInvalidRequest, err.Error(), false))
		return
	}
	if err := wire.ValidateIdentifier("session", sessionName); err != nil {
		writeError(w, http.StatusBadRequest, wire.NewError(wire.CodeInvalidRequest, err.Error(), false))
		return
	}

	principal := principalFromContext(r.Context())
	if !principal.AllowsBrowser(browser) {
		writeError(w, http.StatusForbidden, wire.NewError(wire.CodeForbidden, fmt.Sprintf("API key is not authorized for browser %q", browser), false))
		return
	}
	if s.deps.Sessions == nil {
		writeError(w, http.StatusNotImplemented, wire.NewError(wire.CodeNotImplemented, "session manager is not configured", false))
		return
	}

	if err := s.deps.Sessions.Delete(r.Context(), browser, sessionName); err != nil {
		writeSessionError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"success": true,
		"browser": browser,
		"session": sessionName,
	})
}

func writeSessionError(w http.ResponseWriter, err error) {
	var sErr *session.Error
	if errors.As(err, &sErr) {
		writeError(w, sErr.HTTPStatus, sErr.Envelope)
		return
	}
	writeError(w, http.StatusInternalServerError, wire.NewError(wire.CodeInternalError, err.Error(), false))
}
