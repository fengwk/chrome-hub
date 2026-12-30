package hubcli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/fengwk/chrome-hub/internal/wire"
)

func runExecTest(t *testing.T, client *http.Client, url, dir string, argv ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := Run(context.Background(), append([]string{"--browser", "work"}, argv...), Options{
		Stdout: &stdout, Stderr: &stderr, WorkDir: dir, HTTPClient: client,
		ConfigPath: filepath.Join(dir, "missing.json"),
		LookupEnv: func(key string) string {
			switch key {
			case "CHROME_HUB_URL":
				return url
			case "CHROME_HUB_KEY":
				return "test-key"
			}
			return ""
		},
	})
	return code, stdout.String(), stderr.String()
}

func TestExecResponseBeforeStream(t *testing.T) {
	for _, tc := range []struct {
		name, wantCode string
		status         int
		envelope       *wire.ErrorEnvelope
		retryable      bool
	}{
		{name: "disconnect after receipt", wantCode: wire.CodeActionOutcomeUnknown},
		{name: "gateway timeout", status: http.StatusGatewayTimeout, wantCode: wire.CodeActionOutcomeUnknown},
		{name: "generic bad gateway envelope", status: http.StatusBadGateway, wantCode: wire.CodeActionOutcomeUnknown,
			envelope: &wire.ErrorEnvelope{Code: wire.CodeInternalError, Error: "upstream lost", Retryable: true}},
		{name: "unidentified unavailable", status: http.StatusServiceUnavailable, wantCode: wire.CodeActionOutcomeUnknown},
		{name: "session closing", status: http.StatusConflict, wantCode: wire.CodeProfileBusy, retryable: true,
			envelope: &wire.ErrorEnvelope{Code: wire.CodeProfileBusy, Error: "session has in-flight work", Retryable: true}},
		{name: "profile starting", status: http.StatusServiceUnavailable, wantCode: wire.CodeProfileNotRunning, retryable: true,
			envelope: &wire.ErrorEnvelope{Code: wire.CodeProfileNotRunning, Error: "profile is starting", Retryable: true}},
		{name: "unauthorized", status: http.StatusUnauthorized, wantCode: wire.CodeUnauthorized,
			envelope: &wire.ErrorEnvelope{Code: wire.CodeUnauthorized, Error: "bad key"}},
		{name: "redirect", status: http.StatusTemporaryRedirect, wantCode: wire.CodeActionOutcomeUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var posts atomic.Int32
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost {
					t.Errorf("method = %s, want POST", r.Method)
					return
				}
				var req wire.ExecRequest
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Error(err)
					return
				}
				posts.Add(1)
				if tc.status == 0 {
					panic(http.ErrAbortHandler)
				}
				if tc.status == http.StatusTemporaryRedirect {
					w.Header().Set("Location", "/redirected")
					if r.URL.Path == "/redirected" {
						_ = json.NewEncoder(w).Encode(wire.ExecEvent{Type: wire.ExecEventResult})
						return
					}
				}
				w.WriteHeader(tc.status)
				if tc.envelope != nil {
					_ = json.NewEncoder(w).Encode(tc.envelope)
				} else {
					_, _ = w.Write([]byte("untrusted response containing test-key and test-argument"))
				}
			}))
			defer ts.Close()
			code, stdout, _ := runExecTest(t, ts.Client(), ts.URL, t.TempDir(), "click", "test-argument", "--json")
			var env wire.ErrorEnvelope
			if err := json.Unmarshal([]byte(stdout), &env); err != nil || code != ExitFailure || env.Success || env.Code != tc.wantCode || env.Retryable != tc.retryable {
				t.Errorf("exit=%d, stdout=%q, want %s retryable=%v", code, stdout, tc.wantCode, tc.retryable)
			}
			if tc.envelope != nil && tc.wantCode == tc.envelope.Code && env.Error != tc.envelope.Error {
				t.Errorf("server rejection message = %q, want %q", env.Error, tc.envelope.Error)
			}
			if strings.Contains(stdout, "test-key") || strings.Contains(stdout, "test-argument") {
				t.Error("exec error included test credentials or argv")
			}
			if got := posts.Load(); got != 1 {
				t.Errorf("received %d POSTs, want 1", got)
			}
		})
	}
}

func TestExecDialFailureIsRetryable(t *testing.T) {
	client := &http.Client{Transport: &http.Transport{
		DialContext: func(context.Context, string, string) (net.Conn, error) {
			return nil, &net.OpError{Op: "dial", Err: errors.New("simulated connection refusal")}
		},
	}}
	code, stdout, _ := runExecTest(t, client, "http://127.0.0.1:1", t.TempDir(), "click", "@e1", "--json")
	var env wire.ErrorEnvelope
	if err := json.Unmarshal([]byte(stdout), &env); err != nil || code != ExitFailure || env.Success || env.Code != wire.CodeHubUnreachable || !env.Retryable {
		t.Errorf("exit=%d, stdout=%q, want retryable %s", code, stdout, wire.CodeHubUnreachable)
	}
}

func TestIncompleteExecResultIsNotSuccess(t *testing.T) {
	for _, raw := range []string{
		`{"type":"result","truncated":false}`,
		`{"type":"result","exitCode":null,"truncated":false}`,
		`{"type":"result","exitCode":0}`,
		`{"type":"result","exitCode":0,"truncated":null}`,
	} {
		_, env := readExecResult(strings.NewReader(raw))
		if env == nil || env.Code != wire.CodeActionOutcomeUnknown || env.Retryable {
			t.Errorf("incomplete result %s: want non-retryable unknown outcome, got %+v", raw, env)
		}
	}
}

func TestExecTerminalResult(t *testing.T) {
	const successJSON = " {\"success\":true,\"data\":1}\n"
	const failureJSON = " {\"success\":false,\"error\":\"shot failed\"}\n"
	const oldArtifact = "old-server"
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(oldArtifact)))
	for _, tc := range []struct {
		name, remoteStdout, wantCode string
		remoteExit, wantExit         int
		truncated, artifact, get     bool
		json                         bool
	}{
		{name: "valid success JSON", remoteStdout: successJSON, json: true},
		{name: "failed command leaves destination alone", remoteStdout: failureJSON, remoteExit: 7, wantExit: 7, artifact: true, json: true},
		{name: "truncated success", remoteStdout: `{"success":true,"data":"cut`, wantExit: ExitFailure, wantCode: "output_truncated", truncated: true, json: true},
		{name: "truncated command failure", remoteStdout: `{"error":"cut`, remoteExit: 7, wantExit: 7, wantCode: "output_truncated", truncated: true, artifact: true, json: true},
		{name: "truncated text", remoteStdout: "partial text", wantExit: ExitFailure, wantCode: "output_truncated", truncated: true},
		{name: "artifact failure", remoteStdout: successJSON, wantExit: ExitFailure, wantCode: "artifact_download_failed", artifact: true, get: true, json: true},
		{name: "artifact failure with truncation", remoteStdout: `{"success":`, wantExit: ExitFailure, wantCode: "artifact_download_failed", truncated: true, artifact: true, get: true, json: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			dest := filepath.Join(dir, "shot.png")
			if err := os.WriteFile(dest, []byte("new-local"), 0o600); err != nil {
				t.Fatal(err)
			}
			args := []string{"snapshot"}
			if tc.artifact {
				args = []string{"screenshot", "shot.png"}
			}
			if tc.json {
				args = append(args, "--json")
			}
			var gets atomic.Int32
			var remotePath atomic.Value
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method {
				case http.MethodPost:
					var req wire.ExecRequest
					if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Argv) < len(args) || req.Argv[0] != args[0] {
						t.Errorf("unexpected exec request: %v", err)
						return
					}
					ev := wire.ExecEvent{Type: wire.ExecEventResult, ExitCode: tc.remoteExit, Stdout: tc.remoteStdout, Stderr: "remote diagnostic\n", Truncated: tc.truncated}
					if tc.artifact {
						remotePath.Store(req.Argv[1])
						ev.Artifacts = []wire.Artifact{{Path: req.Argv[1], Size: int64(len(oldArtifact)), SHA256: digest}}
					}
					_ = json.NewEncoder(w).Encode(ev)
				case http.MethodGet:
					gets.Add(1)
					_, path, _ := strings.Cut(r.URL.Path, "/files/")
					if path != remotePath.Load() {
						t.Error("download path did not match screenshot request")
					}
					if tc.get {
						w.WriteHeader(http.StatusServiceUnavailable)
						_ = json.NewEncoder(w).Encode(wire.NewError(wire.CodeInternalError, "download unavailable: test-key", true))
						return
					}
					_, _ = w.Write([]byte(oldArtifact))
				default:
					t.Errorf("unexpected method %s", r.Method)
				}
			}))
			defer ts.Close()
			code, stdout, stderr := runExecTest(t, ts.Client(), ts.URL, dir, args...)
			if code != tc.wantExit || !strings.Contains(stderr, "remote diagnostic\n") {
				t.Errorf("exit=%d stderr=%q, want exit=%d and remote diagnostic", code, stderr, tc.wantExit)
			}
			switch {
			case tc.wantCode == "" || !tc.json:
				if stdout != tc.remoteStdout {
					t.Errorf("stdout=%q, want unchanged %q", stdout, tc.remoteStdout)
				}
				if tc.wantCode != "" && !strings.Contains(stderr, tc.wantCode) {
					t.Errorf("stderr=%q, want %s", stderr, tc.wantCode)
				}
			default:
				var env wire.ErrorEnvelope
				if err := json.Unmarshal([]byte(stdout), &env); err != nil || env.Success || env.Error == "" || env.Code != tc.wantCode || env.Retryable || env.RemoteExitCode == nil || *env.RemoteExitCode != tc.remoteExit || env.Truncated == nil || *env.Truncated != tc.truncated {
					t.Errorf("stdout=%q, want one %s error with remoteExitCode=%d truncated=%v retryable=false", stdout, tc.wantCode, tc.remoteExit, tc.truncated)
				}
				if strings.Contains(stdout, "test-key") {
					t.Error("exec error included test credentials")
				}
			}
			if got := gets.Load(); (got > 0) != tc.get {
				t.Errorf("GET requests = %d, want download attempted=%v", got, tc.get)
			}
			if got, err := os.ReadFile(dest); err != nil || string(got) != "new-local" {
				t.Errorf("destination = %q, err=%v; want unchanged", got, err)
			}
		})
	}
}

func TestExecReadsBothDefaultSizedOutputStreams(t *testing.T) {
	const limit = 8 << 20 // default server limit per stream
	remoteStdout := strings.Repeat("o", limit-1) + "\n"
	remoteStderr := strings.Repeat("e", limit-1) + "\n"
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(wire.ExecEvent{Type: wire.ExecEventResult, Stdout: remoteStdout, Stderr: remoteStderr})
	}))
	defer ts.Close()
	code, stdout, stderr := runExecTest(t, ts.Client(), ts.URL, t.TempDir(), "snapshot")
	if code != ExitOK || stdout != remoteStdout || stderr != remoteStderr {
		t.Errorf("exit=%d, stdout=%d bytes, stderr=%d bytes; want exit=0 and both streams intact", code, len(stdout), len(stderr))
	}
}
