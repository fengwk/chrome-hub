package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/fengwk/chrome-hub/internal/serverconfig"
	"github.com/fengwk/chrome-hub/internal/wire"
)

func newTestServer(t *testing.T) *Server {
	t.Helper()
	cfg, err := serverconfig.Load(func(k string) string {
		if k == "CHROME_HUB_ADMIN_KEY" {
			return "test-admin"
		}
		return ""
	})
	if err != nil {
		t.Fatalf("Load config: %v", err)
	}
	return New(cfg, nil)
}

func TestHealthz(t *testing.T) {
	srv := newTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if rec.Header().Get("X-Request-Id") == "" {
		t.Error("expected X-Request-Id header")
	}

	var resp wire.HealthResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode healthz: %v", err)
	}
	if resp.Status != "ok" {
		t.Errorf("status = %q, want ok", resp.Status)
	}
}

func TestExecValidationAndNotImplemented(t *testing.T) {
	srv := newTestServer(t)

	tests := []struct {
		name       string
		path       string
		body       string
		wantStatus int
		wantCode   string
	}{
		{
			name:       "invalid browser id",
			path:       "/v1/browsers/BAD_ID/sessions/default/exec",
			body:       `{"argv":["snapshot"]}`,
			wantStatus: http.StatusBadRequest,
			wantCode:   wire.CodeInvalidRequest,
		},
		{
			name:       "denied global flag",
			path:       "/v1/browsers/jimeng/sessions/default/exec",
			body:       `{"argv":["--executable-path","/bin/sh","open","https://example.com"]}`,
			wantStatus: http.StatusBadRequest,
			wantCode:   wire.CodeFlagNotAllowed,
		},
		{
			name:       "denied command",
			path:       "/v1/browsers/jimeng/sessions/default/exec",
			body:       `{"argv":["upgrade"]}`,
			wantStatus: http.StatusBadRequest,
			wantCode:   wire.CodeCommandNotAllowed,
		},
		{
			name:       "file scheme rejected",
			path:       "/v1/browsers/jimeng/sessions/default/exec",
			body:       `{"argv":["open","file:///etc/passwd"]}`,
			wantStatus: http.StatusBadRequest,
			wantCode:   wire.CodePathNotAllowed,
		},
		{
			name:       "unknown JSON field rejected",
			path:       "/v1/browsers/jimeng/sessions/default/exec",
			body:       `{"argv":["snapshot"],"unexpected":1}`,
			wantStatus: http.StatusBadRequest,
			wantCode:   wire.CodeInvalidRequest,
		},
		{
			name:       "valid command returns 501 in skeleton stage",
			path:       "/v1/browsers/jimeng/sessions/default/exec",
			body:       `{"argv":["snapshot","-i"]}`,
			wantStatus: http.StatusNotImplemented,
			wantCode:   wire.CodeNotImplemented,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, tc.path, bytes.NewBufferString(tc.body))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rec, req)

			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d; body=%s", rec.Code, tc.wantStatus, rec.Body.String())
			}
			var env wire.ErrorEnvelope
			if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
				t.Fatalf("decode error envelope: %v", err)
			}
			if env.Code != tc.wantCode {
				t.Errorf("code = %q, want %q", env.Code, tc.wantCode)
			}
		})
	}
}

func TestNotFoundEnvelope(t *testing.T) {
	srv := newTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/v1/does-not-exist", nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
	var env wire.ErrorEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode error envelope: %v", err)
	}
	if env.Code != wire.CodeNotFound {
		t.Errorf("code = %q, want %q", env.Code, wire.CodeNotFound)
	}
}

func TestFileRouteValidation(t *testing.T) {
	srv := newTestServer(t)

	// Invalid sha256 on upload.
	req := httptest.NewRequest(http.MethodPut, "/v1/browsers/jimeng/sessions/s1/files/in/not-a-sha", nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("upload invalid sha256 status = %d, want 400", rec.Code)
	}

	// Valid sha256 on upload -> 501.
	sha := "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	req = httptest.NewRequest(http.MethodPut, "/v1/browsers/jimeng/sessions/s1/files/in/"+sha, nil)
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("upload valid sha256 status = %d, want 501", rec.Code)
	}

	// Traversal path on download -> 400.
	req = httptest.NewRequest(http.MethodGet, "/v1/browsers/jimeng/sessions/s1/files/..%2Fsecret", nil)
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("download traversal status = %d, want 400", rec.Code)
	}
}
