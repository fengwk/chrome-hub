package hubcli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/fengwk/chrome-hub/internal/guard"
	"github.com/fengwk/chrome-hub/internal/wire"
)

type uploadTransport func(*http.Request) (*http.Response, error)

func (f uploadTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// Exercise CLI parsing through server validation without opening a socket.
func TestUploadOriginTransfer(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	var puts []string
	var posted []string
	client := &http.Client{Transport: uploadTransport(func(r *http.Request) (*http.Response, error) {
		defer r.Body.Close()
		body := `{"type":"result","exitCode":0,"truncated":false}`
		if r.Method == http.MethodPut {
			name := r.URL.Query().Get("name")
			puts = append(puts, name)
			body = `{"path":"in/abc/` + name + `"}`
		} else {
			var req wire.ExecRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Fatal(err)
			}
			posted = req.Argv
			if err := guard.ValidateExecArgv(posted); err != nil {
				t.Fatal(err.Error)
			}
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	files := []string{"a", "--expect-origin"}
	for _, name := range files {
		if err := os.WriteFile(name, []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	argv := []string{"--debug", "upload", "@e1", "a", "--expect-origin", "https://a.test", "--json", "--", "--expect-origin"}
	code, stdout, stderr := runExecTest(t, client, "http://hub.test", dir, argv...)
	want := slices.Clone(argv)
	want[3], want[8] = "in/abc/a", "in/abc/--expect-origin"
	if code != 0 || !slices.Equal(puts, files) || !slices.Equal(posted, want) {
		t.Fatalf("exit=%d stdout=%s stderr=%s puts=%v argv=%v", code, stdout, stderr, puts, posted)
	}
}

func TestOutputScopedPerExec(t *testing.T) {
	planFor := func(argv ...string) transferPlan {
		t.Helper()
		plan, err := prepareExecTransfer(t.Context(), nil, ResolvedConfig{}, "work", argv, nil)
		if err != nil {
			t.Fatal(err.Error)
		}
		return plan
	}
	seen := make(map[string]bool)
	for _, path := range []string{"first/shot.png", "first/shot.png", "second/shot.png"} {
		plan := planFor("screenshot", path)
		remote := plan.argv[1]
		if seen[remote] || plan.outputMap[remote] != path || !strings.HasSuffix(remote, "/0/shot.png") {
			t.Fatalf("output path reused or mismapped: %q -> %q", path, remote)
		}
		seen[remote] = true
	}
	// record stop compares against the path handed to the earlier start call.
	start := planFor("record", "start", "capture.webm")
	stop := planFor("record", "stop", "--expect-path", "capture.webm")
	if start.argv[2] != stop.argv[3] {
		t.Fatalf("recording path mismatch: %v vs %v", start.argv, stop.argv)
	}
}

func TestTransparentUploadOutputMappingAndUnmappedCollision(t *testing.T) {
	workDir := t.TempDir()
	inFile := filepath.Join(workDir, "photo.png")
	inBytes := []byte("FAKE_PNG_UPLOAD_BYTES")
	if err := os.WriteFile(inFile, inBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	inSum := sha256.Sum256(inBytes)
	inDigest := hex.EncodeToString(inSum[:])

	outBytes := []byte("GENERATED_SCREENSHOT_BYTES")
	outSum := sha256.Sum256(outBytes)
	outDigest := hex.EncodeToString(outSum[:])

	unmappedBytes := []byte("IMPLICIT_SCRIPT_OUTPUT")
	unmappedSum := sha256.Sum256(unmappedBytes)
	unmappedDigest := hex.EncodeToString(unmappedSum[:])

	// Pre-create colliding local file for unmapped artifact so we verify non-overwrite suffix.
	if err := os.WriteFile(filepath.Join(workDir, "auto.png"), []byte("EXISTING"), 0o644); err != nil {
		t.Fatal(err)
	}

	var uploadCount atomic.Int32
	var receivedArgv []string

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPut && r.URL.Path == "/v1/browsers/work/sessions/s1/files/in/"+inDigest:
			uploadCount.Add(1)
			body, _ := io.ReadAll(r.Body)
			if !bytes.Equal(body, inBytes) {
				t.Errorf("uploaded bytes mismatch: %q", string(body))
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"path":    "in/" + inDigest + "/" + r.URL.Query().Get("name"),
			})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/browsers/work/sessions/s1/exec":
			var req wire.ExecRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Fatalf("decode exec req: %v", err)
			}
			receivedArgv = req.Argv
			w.Header().Set("Content-Type", "application/x-ndjson")
			_ = json.NewEncoder(w).Encode(wire.ExecEvent{
				Type:     wire.ExecEventResult,
				ExitCode: 0,
				Stdout:   "uploaded\n",
				Artifacts: []wire.Artifact{
					{Path: req.Argv[1], Size: int64(len(outBytes)), SHA256: outDigest},
					{Path: "out/exec-previous/0/shot.png", Size: int64(len(outBytes)), SHA256: outDigest},
					{Path: "auto.png", Size: int64(len(unmappedBytes)), SHA256: unmappedDigest},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/browsers/work/sessions/s1/files/"+receivedArgv[1]:
			w.Header().Set("ETag", `"sha256-`+outDigest+`"`)
			_, _ = w.Write(outBytes)
		case r.Method == http.MethodGet && r.URL.Path == "/v1/browsers/work/sessions/s1/files/auto.png":
			w.Header().Set("ETag", `"sha256-`+unmappedDigest+`"`)
			_, _ = w.Write(unmappedBytes)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.String())
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ts.Close()

	mappedOut := filepath.Join(workDir, "nested", "shot.png")
	var stdout, stderr bytes.Buffer
	code := Run(context.Background(), []string{
		"--browser", "work", "--session", "s1",
		"--with-screenshot", mappedOut,
		"upload", "#file", inFile, inFile, // duplicate input verifies dedup
	}, Options{
		Stdout:     &stdout,
		Stderr:     &stderr,
		WorkDir:    workDir,
		HTTPClient: ts.Client(),
		ConfigPath: filepath.Join(workDir, "missing.json"),
		LookupEnv: func(k string) string {
			if k == "CHROME_HUB_URL" {
				return ts.URL
			}
			if k == "CHROME_HUB_KEY" {
				return "chk_test"
			}
			return ""
		},
	})
	if code != ExitOK {
		t.Fatalf("Run exit=%d, stderr=%s", code, stderr.String())
	}
	if uploadCount.Load() != 1 {
		t.Fatalf("uploadCount = %d, want 1 (dedup failed)", uploadCount.Load())
	}

	wantRemoteIn := "in/" + inDigest + "/photo.png"
	if len(receivedArgv) != 6 || !strings.HasPrefix(receivedArgv[1], "out/exec-") || !strings.HasSuffix(receivedArgv[1], "/0/shot.png") || receivedArgv[4] != wantRemoteIn || receivedArgv[5] != wantRemoteIn {
		t.Fatalf("unexpected rewritten argv: %v", receivedArgv)
	}

	gotMapped, err := os.ReadFile(mappedOut)
	if err != nil || !bytes.Equal(gotMapped, outBytes) {
		t.Fatalf("mapped output mismatch: err=%v data=%q", err, string(gotMapped))
	}

	// Original colliding file untouched; unmapped artifact saved to auto-1.png.
	orig, _ := os.ReadFile(filepath.Join(workDir, "auto.png"))
	if string(orig) != "EXISTING" {
		t.Fatalf("existing auto.png was overwritten: %q", string(orig))
	}
	gotUnmapped, err := os.ReadFile(filepath.Join(workDir, "auto-1.png"))
	if err != nil || !bytes.Equal(gotUnmapped, unmappedBytes) {
		t.Fatalf("unmapped auto-1.png mismatch: err=%v data=%q", err, string(gotUnmapped))
	}
}

func TestUnverifiedArtifactCannotReplaceDestination(t *testing.T) {
	data := []byte("remote")
	sum := sha256.Sum256(data)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(data)
	}))
	defer ts.Close()
	for _, art := range []wire.Artifact{
		{Path: "missing-digest", Size: int64(len(data))},
		{Path: "wrong-size", Size: int64(len(data) + 1), SHA256: hex.EncodeToString(sum[:])},
	} {
		t.Run(art.Path, func(t *testing.T) {
			dest := filepath.Join(t.TempDir(), "shot.png")
			if err := os.WriteFile(dest, []byte("local"), 0o600); err != nil {
				t.Fatal(err)
			}
			// Same length as the expected download, but left by another command.
			if err := os.WriteFile(dest+".part", []byte("stale!"), 0o600); err != nil {
				t.Fatal(err)
			}
			env := downloadOneArtifact(t.Context(), ts.Client(), ResolvedConfig{URL: ts.URL, Session: "s1"}, "work", art, dest)
			if got, err := os.ReadFile(dest); env == nil || err != nil || string(got) != "local" {
				t.Errorf("expected delivery error and unchanged destination: error=%+v dest=%q read=%v", env, got, err)
			}
		})
	}
}

func TestArtifactRangeResumeAndIntegrityVerification(t *testing.T) {
	workDir := t.TempDir()
	full := bytes.Repeat([]byte("0123456789"), 10) // 100 bytes
	sum := sha256.Sum256(full)
	digest := hex.EncodeToString(sum[:])

	// Pre-seed partial .part file with first 40 bytes to exercise Range resume.
	destPath := filepath.Join(workDir, "report.pdf")
	if err := os.WriteFile(destPath+".part", full[:40], 0o644); err != nil {
		t.Fatal(err)
	}

	var remotePath string
	var gotRangeHeader string
	var gotIfRangeHeader string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/exec"):
			var req wire.ExecRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Argv) != 2 {
				t.Errorf("unexpected pdf request: %v, %v", req.Argv, err)
				return
			}
			remotePath = req.Argv[1]
			w.Header().Set("Content-Type", "application/x-ndjson")
			_ = json.NewEncoder(w).Encode(wire.ExecEvent{
				Type:     wire.ExecEventResult,
				ExitCode: 0,
				Artifacts: []wire.Artifact{
					{Path: remotePath, Size: int64(len(full)), SHA256: digest},
				},
			})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/files/"+remotePath):
			gotRangeHeader = r.Header.Get("Range")
			gotIfRangeHeader = r.Header.Get("If-Range")
			w.Header().Set("ETag", `"sha256-`+digest+`"`)
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(full[40:])
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ts.Close()

	var stdout, stderr bytes.Buffer
	code := Run(context.Background(), []string{"--browser", "work", "pdf", destPath}, Options{
		Stdout:     &stdout,
		Stderr:     &stderr,
		WorkDir:    workDir,
		HTTPClient: ts.Client(),
		ConfigPath: filepath.Join(workDir, "missing.json"),
		LookupEnv: func(k string) string {
			if k == "CHROME_HUB_URL" {
				return ts.URL
			}
			if k == "CHROME_HUB_KEY" {
				return "chk_test"
			}
			return ""
		},
	})
	if code != ExitOK {
		t.Fatalf("Run exit=%d, stderr=%s", code, stderr.String())
	}
	if gotRangeHeader != "bytes=40-" {
		t.Fatalf("Range header = %q, want bytes=40-", gotRangeHeader)
	}
	if gotIfRangeHeader != `"sha256-`+digest+`"` {
		t.Fatalf("If-Range header = %q, want strong sha256 ETag", gotIfRangeHeader)
	}
	got, err := os.ReadFile(destPath)
	if err != nil || !bytes.Equal(got, full) {
		t.Fatalf("resumed file mismatch: err=%v len=%d", err, len(got))
	}
	if _, err := os.Stat(destPath + ".part"); !os.IsNotExist(err) {
		t.Fatal("expected .part file removed after atomic rename")
	}
}

func TestStdinForwardingScriptDashAndFlag(t *testing.T) {
	var received []wire.ExecRequest
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req wire.ExecRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		received = append(received, req)
		w.Header().Set("Content-Type", "application/x-ndjson")
		_ = json.NewEncoder(w).Encode(wire.ExecEvent{Type: wire.ExecEventResult, ExitCode: 0, Stdout: "ok\n"})
	}))
	defer ts.Close()

	env := func(k string) string {
		if k == "CHROME_HUB_URL" {
			return ts.URL
		}
		if k == "CHROME_HUB_KEY" {
			return "chk_test"
		}
		return ""
	}

	// Case 1: script -
	var stdout, stderr bytes.Buffer
	code := Run(context.Background(), []string{"--browser", "work", "script", "-"}, Options{
		Stdin:      strings.NewReader("console.log('hi')"),
		Stdout:     &stdout,
		Stderr:     &stderr,
		HTTPClient: ts.Client(),
		ConfigPath: filepath.Join(t.TempDir(), "missing.json"),
		LookupEnv:  env,
	})
	if code != ExitOK {
		t.Fatalf("script - failed: %d %s", code, stderr.String())
	}

	// Case 2: eval --stdin
	code = Run(context.Background(), []string{"--browser", "work", "eval", "--stdin"}, Options{
		Stdin:      strings.NewReader("1+1"),
		Stdout:     &stdout,
		Stderr:     &stderr,
		HTTPClient: ts.Client(),
		ConfigPath: filepath.Join(t.TempDir(), "missing.json"),
		LookupEnv:  env,
	})
	if code != ExitOK {
		t.Fatalf("eval --stdin failed: %d %s", code, stderr.String())
	}

	if len(received) != 2 {
		t.Fatalf("expected 2 requests, got %d", len(received))
	}
	d1, _ := base64.StdEncoding.DecodeString(received[0].Stdin)
	d2, _ := base64.StdEncoding.DecodeString(received[1].Stdin)
	if string(d1) != "console.log('hi')" || string(d2) != "1+1" {
		t.Fatalf("unexpected decoded stdins: %q, %q", string(d1), string(d2))
	}
}

func TestArtifactTraversalPathRejected(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		_ = json.NewEncoder(w).Encode(wire.ExecEvent{
			Type:     wire.ExecEventResult,
			ExitCode: 0,
			Artifacts: []wire.Artifact{
				{Path: "../escape.txt", Size: 4, SHA256: "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"},
			},
		})
	}))
	defer ts.Close()

	var stdout, stderr bytes.Buffer
	code := Run(context.Background(), []string{"--browser", "work", "--json", "eval", "1"}, Options{
		Stdout:     &stdout,
		Stderr:     &stderr,
		WorkDir:    t.TempDir(),
		HTTPClient: ts.Client(),
		ConfigPath: filepath.Join(t.TempDir(), "missing.json"),
		LookupEnv: func(k string) string {
			if k == "CHROME_HUB_URL" {
				return ts.URL
			}
			if k == "CHROME_HUB_KEY" {
				return "chk_test"
			}
			return ""
		},
	})
	if code != ExitFailure {
		t.Fatalf("expected failure on traversal artifact path, got exit=%d", code)
	}
	if !strings.Contains(stdout.String(), wire.CodePathNotAllowed) {
		t.Fatalf("expected path_not_allowed error, got stdout=%s", stdout.String())
	}
}
