package hubcli

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fengwk/chrome-hub/internal/wire"
)

func TestParseArgs(t *testing.T) {
	parsed, err := ParseArgs([]string{"open", "https://example.com", "--browser", "jimeng", "--session=s1", "--json", "--", "--browser", "literal"})
	if err != nil {
		t.Fatalf("ParseArgs unexpected error: %v", err)
	}
	if parsed.Browser != "jimeng" {
		t.Errorf("Browser = %q, want jimeng", parsed.Browser)
	}
	if parsed.Session != "s1" {
		t.Errorf("Session = %q, want s1", parsed.Session)
	}
	if !parsed.JSON {
		t.Error("expected JSON=true")
	}
	wantRem := []string{"open", "https://example.com", "--json", "--", "--browser", "literal"}
	if strings.Join(parsed.Remaining, "|") != strings.Join(wantRem, "|") {
		t.Errorf("Remaining = %v, want %v", parsed.Remaining, wantRem)
	}

	if _, err := ParseArgs([]string{"--browser"}); err == nil {
		t.Error("expected error for dangling --browser")
	}
	if _, err := ParseArgs([]string{"--session="}); err == nil {
		t.Error("expected error for empty --session=")
	}
}

func TestResolveConfigPrecedence(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	if err := os.WriteFile(cfgPath, []byte(`{"url":"https://file.example/","key":"file-key","browser":"file-b"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	fileCfg, err := LoadFileConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadFileConfig: %v", err)
	}

	env := func(k string) string {
		switch k {
		case "CHROME_HUB_KEY":
			return "env-key"
		case "AGENT_BROWSER_SESSION":
			return "agent-sess"
		default:
			return ""
		}
	}

	cfg := ResolveConfig(env, fileCfg, "flag-b", "")
	if cfg.URL != "https://file.example" {
		t.Errorf("URL = %q, want https://file.example", cfg.URL)
	}
	if cfg.Key != "env-key" {
		t.Errorf("Key = %q, want env-key", cfg.Key)
	}
	if cfg.Browser != "flag-b" {
		t.Errorf("Browser = %q, want flag-b", cfg.Browser)
	}
	if cfg.Session != "agent-sess" {
		t.Errorf("Session = %q, want agent-sess", cfg.Session)
	}
}

func TestRunStatusAndRemoteExecStream(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/healthz":
			_ = json.NewEncoder(w).Encode(wire.HealthResponse{Status: "ok", Version: "0.1.0"})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/browsers":
			if r.Header.Get("Authorization") != "Bearer test-key" {
				w.WriteHeader(http.StatusUnauthorized)
				_ = json.NewEncoder(w).Encode(wire.NewError(wire.CodeUnauthorized, "bad key", false))
				return
			}
			_ = json.NewEncoder(w).Encode(wire.BrowsersResponse{
				Success: true,
				Browsers: []wire.BrowserView{
					{ID: "only-profile", Name: "Primary", Status: "running", Load: wire.BrowserLoad{Sessions: 0, MaxSessions: 4}},
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/browsers/only-profile/sessions/default/exec":
			w.Header().Set("Content-Type", "application/x-ndjson")
			_ = json.NewEncoder(w).Encode(wire.ExecEvent{Type: wire.ExecEventKeepalive})
			_ = json.NewEncoder(w).Encode(wire.ExecEvent{
				Type:     wire.ExecEventResult,
				ExitCode: 0,
				Stdout:   "Example Domain\n",
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ts.Close()

	env := func(k string) string {
		switch k {
		case "CHROME_HUB_URL":
			return ts.URL
		case "CHROME_HUB_KEY":
			return "test-key"
		default:
			return ""
		}
	}

	// 1. status --json
	var stdout, stderr bytes.Buffer
	code := Run(context.Background(), []string{"status", "--json"}, Options{
		Stdout:     &stdout,
		Stderr:     &stderr,
		LookupEnv:  env,
		ConfigPath: filepath.Join(t.TempDir(), "missing.json"),
		HTTPClient: ts.Client(),
	})
	if code != ExitOK {
		t.Fatalf("status exit=%d, stderr=%s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), `"status":"ok"`) {
		t.Errorf("unexpected status output: %s", stdout.String())
	}

	// 2. Auto-select single authorized profile and consume keepalive + result stream.
	stdout.Reset()
	stderr.Reset()
	code = Run(context.Background(), []string{"get", "title"}, Options{
		Stdout:     &stdout,
		Stderr:     &stderr,
		LookupEnv:  env,
		ConfigPath: filepath.Join(t.TempDir(), "missing.json"),
		HTTPClient: ts.Client(),
	})
	if code != ExitOK {
		t.Fatalf("exec exit=%d, stderr=%s", code, stderr.String())
	}
	if stdout.String() != "Example Domain\n" {
		t.Errorf("stdout = %q, want %q", stdout.String(), "Example Domain\n")
	}
}

func TestRunExecInterruptedStreamReportsUnknownOutcome(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		_ = json.NewEncoder(w).Encode(wire.ExecEvent{Type: wire.ExecEventKeepalive})
		// Stream closes without emitting a result frame.
	}))
	defer ts.Close()

	var stdout, stderr bytes.Buffer
	code := Run(context.Background(), []string{"--browser", "jimeng", "--json", "click", "@e1"}, Options{
		Stdout: &stdout,
		Stderr: &stderr,
		LookupEnv: func(k string) string {
			if k == "CHROME_HUB_URL" {
				return ts.URL
			}
			if k == "CHROME_HUB_KEY" {
				return "k"
			}
			return ""
		},
		ConfigPath: filepath.Join(t.TempDir(), "missing.json"),
		HTTPClient: ts.Client(),
	})
	if code != ExitFailure {
		t.Fatalf("exit=%d, want %d", code, ExitFailure)
	}
	var env wire.ErrorEnvelope
	if err := json.Unmarshal(stdout.Bytes(), &env); err != nil {
		t.Fatalf("decode json error: %v (stdout=%s)", err, stdout.String())
	}
	if env.Code != wire.CodeActionOutcomeUnknown || env.Retryable {
		t.Errorf("got %+v, want non-retryable %s", env, wire.CodeActionOutcomeUnknown)
	}
}

func TestRunBrowsersFilterByTagAndProfileID(t *testing.T) {
	var seenQueries []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/browsers" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		seenQueries = append(seenQueries, r.URL.RawQuery)
		_ = json.NewEncoder(w).Encode(wire.BrowsersResponse{
			Success: true,
			Browsers: []wire.BrowserView{
				{ID: "p1", Name: "Flow", Tags: []string{"gflow", "ultra"}, Status: "running", Load: wire.BrowserLoad{MaxSessions: 2}},
				{ID: "p2", Name: "Jimeng", Tags: []string{"jimeng"}, Status: "running", Load: wire.BrowserLoad{MaxSessions: 1}},
			},
		})
	}))
	defer ts.Close()

	env := func(k string) string {
		if k == "CHROME_HUB_URL" {
			return ts.URL
		}
		if k == "CHROME_HUB_KEY" {
			return "k"
		}
		return ""
	}

	var stdout, stderr bytes.Buffer
	code := Run(context.Background(), []string{"browsers", "--tag", "gflow", "--tag=ultra", "--json"}, Options{
		Stdout:     &stdout,
		Stderr:     &stderr,
		LookupEnv:  env,
		ConfigPath: filepath.Join(t.TempDir(), "missing.json"),
		HTTPClient: ts.Client(),
	})
	if code != ExitOK {
		t.Fatalf("exit=%d stderr=%s", code, stderr.String())
	}
	var resp wire.BrowsersResponse
	if err := json.Unmarshal(stdout.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(resp.Browsers) != 1 || resp.Browsers[0].ID != "p1" || len(resp.Browsers[0].Tags) != 2 {
		t.Fatalf("unexpected browsers: %+v", resp.Browsers)
	}
	if len(seenQueries) != 1 || !strings.Contains(seenQueries[0], "tag=gflow") || !strings.Contains(seenQueries[0], "tag=ultra") {
		t.Fatalf("unexpected query forwarded to server: %v", seenQueries)
	}

	stdout.Reset()
	stderr.Reset()
	code = Run(context.Background(), []string{"browsers", "p2", "--json"}, Options{
		Stdout:     &stdout,
		Stderr:     &stderr,
		LookupEnv:  env,
		ConfigPath: filepath.Join(t.TempDir(), "missing.json"),
		HTTPClient: ts.Client(),
	})
	if code != ExitOK {
		t.Fatalf("profile id filter exit=%d stderr=%s", code, stderr.String())
	}
	if err := json.Unmarshal(stdout.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(resp.Browsers) != 1 || resp.Browsers[0].ID != "p2" {
		t.Fatalf("expected only p2, got %+v", resp.Browsers)
	}
}
