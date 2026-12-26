package server

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/fengwk/chrome-hub/internal/buildinfo"
	"github.com/fengwk/chrome-hub/internal/runtime"
	"github.com/fengwk/chrome-hub/internal/serverconfig"
	"github.com/fengwk/chrome-hub/internal/wire"
)

const (
	maxExecRequestBodyBytes = 16 * 1024 * 1024 // 16 MiB (accommodates stdin scripts)
	requestIDHeader         = "X-Request-Id"
)

// Server wraps the chrome-hub HTTP API and its dependencies.
type Server struct {
	cfg     serverconfig.Config
	deps    Deps
	logger  *slog.Logger
	handler http.Handler
}

// New constructs a Server with middleware and all HTTP routes wired.
func New(cfg serverconfig.Config, deps Deps, logger *slog.Logger) *Server {
	if logger == nil {
		logger = slog.New(slog.NewJSONHandler(io.Discard, nil))
	}

	s := &Server{
		cfg:    cfg,
		deps:   deps,
		logger: logger,
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.handleHealthz)
	mux.HandleFunc("GET /metrics", s.requireAdmin(s.handleMetrics))

	// Data-plane API (Bearer API key or Admin key).
	mux.HandleFunc("GET /v1/browsers", s.requireBearer(s.handleListBrowsers))
	mux.HandleFunc("GET /v1/sessions", s.requireBearer(s.handleListSessions))
	mux.HandleFunc("POST /v1/browsers/{browser}/sessions/{session}/exec", s.requireBearer(s.handleExec))
	mux.HandleFunc("PUT /v1/browsers/{browser}/sessions/{session}/files/in/{sha256}", s.requireBearer(s.handleUploadFile))
	mux.HandleFunc("GET /v1/browsers/{browser}/sessions/{session}/files/{path...}", s.requireBearer(s.handleDownloadFile))
	mux.HandleFunc("DELETE /v1/browsers/{browser}/sessions/{session}", s.requireBearer(s.handleDeleteSession))

	// Control-plane API (Admin key only).
	mux.HandleFunc("GET /v1/admin/browsers", s.requireAdmin(s.handleAdminListBrowsers))
	mux.HandleFunc("POST /v1/admin/browsers", s.requireAdmin(s.handleAdminCreateBrowser))
	mux.HandleFunc("GET /v1/admin/browsers/{browser}", s.requireAdmin(s.handleAdminGetBrowser))
	mux.HandleFunc("PUT /v1/admin/browsers/{browser}", s.requireAdmin(s.handleAdminUpdateBrowser))
	mux.HandleFunc("DELETE /v1/admin/browsers/{browser}", s.requireAdmin(s.handleAdminDeleteBrowser))
	mux.HandleFunc("POST /v1/admin/browsers/{browser}/start", s.requireAdmin(s.handleAdminStartBrowser))
	mux.HandleFunc("POST /v1/admin/browsers/{browser}/stop", s.requireAdmin(s.handleAdminStopBrowser))
	mux.HandleFunc("POST /v1/admin/browsers/{browser}/restart", s.requireAdmin(s.handleAdminRestartBrowser))
	mux.HandleFunc("POST /v1/admin/browsers/{browser}/vnc/ticket", s.requireAdmin(s.handleNotImplemented("VNC ticket endpoint is not implemented yet (M3)")))
	mux.HandleFunc("GET /v1/admin/browsers/{browser}/vnc", s.handleNotImplemented("VNC WebSocket proxy is not implemented yet (M3)"))

	mux.HandleFunc("GET /v1/admin/keys", s.requireAdmin(s.handleAdminListKeys))
	mux.HandleFunc("POST /v1/admin/keys", s.requireAdmin(s.handleAdminCreateKey))
	mux.HandleFunc("PUT /v1/admin/keys/{id}", s.requireAdmin(s.handleAdminUpdateKey))
	mux.HandleFunc("DELETE /v1/admin/keys/{id}", s.requireAdmin(s.handleAdminDeleteKey))

	mux.HandleFunc("GET /v1/admin/settings/{key}", s.requireAdmin(s.handleAdminGetSetting))
	mux.HandleFunc("PUT /v1/admin/settings/{key}", s.requireAdmin(s.handleAdminPutSetting))

	mux.HandleFunc("/", s.handleNotFound)

	s.handler = s.requestIDMiddleware(s.recoverMiddleware(s.accessLogMiddleware(mux)))
	return s
}

// Handler returns the root http.Handler.
func (s *Server) Handler() http.Handler {
	return s.handler
}

// NewHTTPServer builds a hardened *http.Server bound to cfg.ListenAddr.
// WriteTimeout is intentionally left at 0 to support long-running NDJSON exec streams.
func (s *Server) NewHTTPServer() *http.Server {
	return &http.Server{
		Addr:              s.cfg.ListenAddr,
		Handler:           s.handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}
}

func (s *Server) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	info := buildinfo.Current()
	writeJSON(w, http.StatusOK, wire.HealthResponse{
		Status:  "ok",
		Version: info.Version,
		Commit:  info.Commit,
		BuiltAt: info.BuiltAt,
	})
}

func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	if s.deps.Store == nil {
		writeError(w, http.StatusNotImplemented, wire.NewError(wire.CodeNotImplemented, "store is not configured", false))
		return
	}
	profiles, err := s.deps.Store.ListProfiles(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, wire.NewError(wire.CodeInternalError, err.Error(), false))
		return
	}

	var b strings.Builder
	b.WriteString("# HELP chrome_hub_profile_running Whether the profile Chrome process is running (1) or not (0).\n")
	b.WriteString("# TYPE chrome_hub_profile_running gauge\n")
	b.WriteString("# HELP chrome_hub_profile_sessions Active sessions per profile.\n")
	b.WriteString("# TYPE chrome_hub_profile_sessions gauge\n")
	b.WriteString("# HELP chrome_hub_profile_tabs Open page tabs per profile.\n")
	b.WriteString("# TYPE chrome_hub_profile_tabs gauge\n")
	b.WriteString("# HELP chrome_hub_profile_memory_mb Chrome process-group RSS in MiB.\n")
	b.WriteString("# TYPE chrome_hub_profile_memory_mb gauge\n")
	b.WriteString("# HELP chrome_hub_profile_workdir_bytes Disk bytes used by session workdirs.\n")
	b.WriteString("# TYPE chrome_hub_profile_workdir_bytes gauge\n")

	for _, p := range profiles {
		running := 0
		var metrics runtime.Metrics
		if s.deps.Runtime != nil {
			info := s.deps.Runtime.Status(p.ID)
			if info.Status == runtime.StatusRunning {
				running = 1
				metrics = s.deps.Runtime.SampleMetrics(r.Context(), p.ID)
			}
		}
		sessions := 0
		var workBytes int64
		if s.deps.Sessions != nil {
			sessions = s.deps.Sessions.ActiveCount(p.ID)
			workBytes = s.deps.Sessions.WorkDirBytes(p.ID)
		}
		fmt.Fprintf(&b, "chrome_hub_profile_running{browser=%q} %d\n", p.ID, running)
		fmt.Fprintf(&b, "chrome_hub_profile_sessions{browser=%q} %d\n", p.ID, sessions)
		fmt.Fprintf(&b, "chrome_hub_profile_tabs{browser=%q} %d\n", p.ID, metrics.Tabs)
		fmt.Fprintf(&b, "chrome_hub_profile_memory_mb{browser=%q} %d\n", p.ID, metrics.MemoryMB)
		fmt.Fprintf(&b, "chrome_hub_profile_workdir_bytes{browser=%q} %d\n", p.ID, workBytes)
	}

	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, b.String())
}

func (s *Server) handleNotImplemented(message string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusNotImplemented, wire.NewError(wire.CodeNotImplemented, message, false))
	}
}

func (s *Server) handleNotFound(w http.ResponseWriter, r *http.Request) {
	writeError(w, http.StatusNotFound, wire.NewError(
		wire.CodeNotFound,
		fmt.Sprintf("route not found: %s %s", r.Method, r.URL.Path),
		false,
	))
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeError(w http.ResponseWriter, status int, env wire.ErrorEnvelope) {
	writeJSON(w, status, env)
}
