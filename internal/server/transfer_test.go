package server

import (
	"bytes"
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/fengwk/chrome-hub/internal/hubcli"
	"github.com/fengwk/chrome-hub/internal/session"
	"github.com/fengwk/chrome-hub/internal/store"
)

func TestFailedScreenshotPreservesLocalFile(t *testing.T) {
	calls := 0
	env := newFullTestEnv(t, func(_ context.Context, req session.RunRequest) (session.RunResult, error) {
		calls++
		if calls == 1 {
			return session.RunResult{}, os.WriteFile(filepath.Join(req.WorkDir, req.Argv[1]), []byte("old-server"), 0o600)
		}
		if calls == 2 {
			return session.RunResult{ExitCode: 1, Stderr: "shot failed"}, nil
		}
		// A claimed success without the requested file is not a delivery either.
		return session.RunResult{}, nil
	})
	p, err := env.db.CreateProfile(t.Context(), store.Profile{ID: "work", Name: "Work", MaxSessions: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.rtMgr.Start(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(env.srv.Handler())
	defer ts.Close()
	dir := t.TempDir()
	path := filepath.Join(dir, "shot.png")
	var stderr bytes.Buffer
	opts := hubcli.Options{
		Stderr: &stderr, WorkDir: dir, ConfigPath: filepath.Join(dir, "missing.json"), HTTPClient: ts.Client(),
		LookupEnv: func(k string) string {
			switch k {
			case "CHROME_HUB_URL":
				return ts.URL
			case "CHROME_HUB_KEY":
				return testAdminKey
			}
			return ""
		},
	}
	args := []string{"--browser", "work", "screenshot", path}
	for i, want := range []string{"old-server", "new-local", "new-local"} {
		if i == 1 {
			if err := os.WriteFile(path, []byte(want), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		stderr.Reset()
		code := hubcli.Run(t.Context(), args, opts)
		data, err := os.ReadFile(path)
		if err != nil || (code == 0) != (i == 0) || string(data) != want {
			t.Errorf("attempt %d: exit=%d stderr=%q read=%v got=%q want=%q", i+1, code, stderr.String(), err, data, want)
		}
	}
}
