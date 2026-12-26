package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strings"
	"time"

	"github.com/fengwk/chrome-hub/internal/buildinfo"
	"github.com/fengwk/chrome-hub/internal/guard"
	"github.com/fengwk/chrome-hub/internal/serverconfig"
	"github.com/fengwk/chrome-hub/internal/wire"
)

const (
	maxExecRequestBodyBytes = 16 * 1024 * 1024 // 16 MiB (accommodates stdin scripts)
	requestIDHeader         = "X-Request-Id"
)

type requestIDKey struct{}

// Server wraps the chrome-hub HTTP API and its dependencies.
type Server struct {
	cfg     serverconfig.Config
	logger  *slog.Logger
	handler http.Handler
}

// New constructs a Server with middleware and all planned HTTP routes wired.
func New(cfg serverconfig.Config, logger *slog.Logger) *Server {
	if logger == nil {
		logger = slog.New(slog.NewJSONHandler(io.Discard, nil))
	}

	s := &Server{
		cfg:    cfg,
		logger: logger,
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.handleHealthz)
	mux.HandleFunc("GET /metrics", s.handleNotImplemented("metrics endpoint is not implemented yet"))
	mux.HandleFunc("GET /v1/browsers", s.handleNotImplemented("browsers listing requires runtime/store (M1)"))
	mux.HandleFunc("GET /v1/sessions", s.handleNotImplemented("sessions listing requires session manager (M1)"))
	mux.HandleFunc("POST /v1/browsers/{browser}/sessions/{session}/exec", s.handleExec)
	mux.HandleFunc("PUT /v1/browsers/{browser}/sessions/{session}/files/in/{sha256}", s.handleUploadFile)
	mux.HandleFunc("GET /v1/browsers/{browser}/sessions/{session}/files/{path...}", s.handleDownloadFile)
	mux.HandleFunc("DELETE /v1/browsers/{browser}/sessions/{session}", s.handleDeleteSession)
	mux.HandleFunc("/v1/admin/", s.handleNotImplemented("admin endpoints are not implemented yet"))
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

func (s *Server) handleExec(w http.ResponseWriter, r *http.Request) {
	browser := r.PathValue("browser")
	session := r.PathValue("session")
	if err := wire.ValidateIdentifier("browser", browser); err != nil {
		writeError(w, http.StatusBadRequest, wire.NewError(wire.CodeInvalidRequest, err.Error(), false))
		return
	}
	if err := wire.ValidateIdentifier("session", session); err != nil {
		writeError(w, http.StatusBadRequest, wire.NewError(wire.CodeInvalidRequest, err.Error(), false))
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

	writeError(w, http.StatusNotImplemented, wire.NewError(
		wire.CodeNotImplemented,
		"remote exec runtime is not implemented yet (M1)",
		false,
	))
}

func (s *Server) handleUploadFile(w http.ResponseWriter, r *http.Request) {
	if err := wire.ValidateIdentifier("browser", r.PathValue("browser")); err != nil {
		writeError(w, http.StatusBadRequest, wire.NewError(wire.CodeInvalidRequest, err.Error(), false))
		return
	}
	if err := wire.ValidateIdentifier("session", r.PathValue("session")); err != nil {
		writeError(w, http.StatusBadRequest, wire.NewError(wire.CodeInvalidRequest, err.Error(), false))
		return
	}
	if err := wire.ValidateSHA256(r.PathValue("sha256")); err != nil {
		writeError(w, http.StatusBadRequest, wire.NewError(wire.CodeInvalidRequest, err.Error(), false))
		return
	}
	writeError(w, http.StatusNotImplemented, wire.NewError(
		wire.CodeNotImplemented,
		"file upload storage is not implemented yet (M1)",
		false,
	))
}

func (s *Server) handleDownloadFile(w http.ResponseWriter, r *http.Request) {
	if err := wire.ValidateIdentifier("browser", r.PathValue("browser")); err != nil {
		writeError(w, http.StatusBadRequest, wire.NewError(wire.CodeInvalidRequest, err.Error(), false))
		return
	}
	if err := wire.ValidateIdentifier("session", r.PathValue("session")); err != nil {
		writeError(w, http.StatusBadRequest, wire.NewError(wire.CodeInvalidRequest, err.Error(), false))
		return
	}
	if envErr := guard.ValidateRelativePathSyntax(r.PathValue("path")); envErr != nil {
		writeError(w, http.StatusBadRequest, *envErr)
		return
	}
	writeError(w, http.StatusNotImplemented, wire.NewError(
		wire.CodeNotImplemented,
		"file download storage is not implemented yet (M1)",
		false,
	))
}

func (s *Server) handleDeleteSession(w http.ResponseWriter, r *http.Request) {
	if err := wire.ValidateIdentifier("browser", r.PathValue("browser")); err != nil {
		writeError(w, http.StatusBadRequest, wire.NewError(wire.CodeInvalidRequest, err.Error(), false))
		return
	}
	if err := wire.ValidateIdentifier("session", r.PathValue("session")); err != nil {
		writeError(w, http.StatusBadRequest, wire.NewError(wire.CodeInvalidRequest, err.Error(), false))
		return
	}
	writeError(w, http.StatusNotImplemented, wire.NewError(
		wire.CodeNotImplemented,
		"session teardown is not implemented yet (M1)",
		false,
	))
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

func (s *Server) requestIDMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqID := strings.TrimSpace(r.Header.Get(requestIDHeader))
		if reqID == "" || len(reqID) > 64 {
			reqID = generateRequestID()
		}
		w.Header().Set(requestIDHeader, reqID)
		ctx := context.WithValue(r.Context(), requestIDKey{}, reqID)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (s *Server) recoverMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				s.logger.Error("http handler panic",
					"request_id", requestIDFromContext(r.Context()),
					"method", r.Method,
					"path", r.URL.Path,
					"panic", fmt.Sprint(rec),
					"stack", string(debug.Stack()),
				)
				writeError(w, http.StatusInternalServerError, wire.NewError(
					wire.CodeInternalError,
					"internal server error",
					false,
				))
			}
		}()
		next.ServeHTTP(w, r)
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Flush() {
	if flusher, ok := r.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (s *Server) accessLogMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		// Never log Authorization headers or request bodies (may contain secrets/passwords).
		s.logger.Info("http request",
			"request_id", requestIDFromContext(r.Context()),
			"method", r.Method,
			"path", r.URL.Path,
			"status", rec.status,
			"duration_ms", time.Since(start).Milliseconds(),
		)
	})
}

func requestIDFromContext(ctx context.Context) string {
	if v, ok := ctx.Value(requestIDKey{}).(string); ok {
		return v
	}
	return ""
}

func generateRequestID() string {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("req-%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeError(w http.ResponseWriter, status int, env wire.ErrorEnvelope) {
	writeJSON(w, status, env)
}
