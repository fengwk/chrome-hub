package session

import (
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/fengwk/chrome-hub/internal/wire"
)

func TestArtifactsBelongToSuccessfulExec(t *testing.T) {
	rt := newFakeRuntime()
	rt.setRunning("work", 19222)
	const output = "out/0/shot.png" // Existing API clients can reuse a path.
	for _, tc := range []struct {
		name  string
		exit  int
		write bool
	}{
		{"failure without a file", 1, false},
		{"failure with a partial file", 1, true},
		{"success without a change", 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			runner := &fakeRunner{fn: func(_ context.Context, req RunRequest) (RunResult, error) {
				calls++
				path := filepath.Join(req.WorkDir, req.Argv[1])
				if calls == 1 {
					return RunResult{}, os.WriteFile(path, []byte("old"), 0o600)
				}
				if tc.write {
					return RunResult{ExitCode: tc.exit}, os.WriteFile(path, []byte("partial"), 0o600)
				}
				return RunResult{ExitCode: tc.exit}, nil
			}}
			mgr := NewManager(Config{DataDir: t.TempDir()}, rt, nil, nil, WithRunner(runner))
			defer mgr.Close()
			for i, want := range []int{1, 0} {
				var result wire.ExecEvent
				_, err := mgr.Exec(t.Context(), "work", "task", wire.ExecRequest{Argv: []string{"screenshot", output}}, func(ev wire.ExecEvent) error {
					result = ev
					return nil
				})
				if err != nil || result.Type != wire.ExecEventResult || len(result.Artifacts) != want || (i == 1 && result.ExitCode != tc.exit) {
					t.Fatalf("attempt %d: err=%v result=%+v, want %d artifacts", i+1, err, result, want)
				}
			}
		})
	}
}

// The daemon serializes actions, but the Hub must also serialize the snapshots
// on both sides of them. Script outputs have no request-specific directory.
func TestConcurrentExecsOnlySeeTheirOwnScriptFiles(t *testing.T) {
	rt := newFakeRuntime()
	rt.setRunning("work", 19222)
	entered, release := make(chan struct{}), make(chan struct{})
	runner := &fakeRunner{fn: func(ctx context.Context, r RunRequest) (RunResult, error) {
		name := string(r.Stdin)
		if name == "first" {
			close(entered)
			select {
			case <-release:
			case <-ctx.Done():
				return RunResult{}, ctx.Err()
			}
		}
		return RunResult{}, os.WriteFile(filepath.Join(r.WorkDir, name), r.Stdin, 0o600)
	}}
	mgr := NewManager(Config{DataDir: t.TempDir(), KeepaliveInterval: 20 * time.Millisecond}, rt, nil, nil, WithRunner(runner))
	defer mgr.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	firstDone := make(chan error, 1)
	run := func(name string) error {
		started := false
		req := wire.ExecRequest{Argv: []string{"script", "-"}, Stdin: base64.StdEncoding.EncodeToString([]byte(name))}
		_, err := mgr.Exec(ctx, "work", "task", req, func(ev wire.ExecEvent) error {
			if name == "second" && !started {
				// Release the first script only once both calls are in flight.
				started = true
				close(release)
			}
			if ev.Type == wire.ExecEventResult && (len(ev.Artifacts) != 1 || ev.Artifacts[0].Path != name) {
				t.Errorf("%s: unexpected artifacts: %+v", name, ev.Artifacts)
			}
			return nil
		})
		return err
	}
	go func() { firstDone <- run("first") }()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := run("second"); err != nil {
		t.Error(err)
	}
	if err := <-firstDone; err != nil {
		t.Error(err)
	}
}

func TestLateOutputFromAnotherRequestIsNotAnImplicitArtifact(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"out/exec-previous/0/old.png", "out/exec-current/0/fresh.png", "script.png"} {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	arts, err := diffArtifacts(dir, map[string]fileStat{}, []string{"screenshot", "out/exec-current/0/fresh.png"})
	if err != nil || len(arts) != 2 || arts[0].Path != "out/exec-current/0/fresh.png" || arts[1].Path != "script.png" {
		t.Fatalf("unexpected artifacts: %+v err=%v", arts, err)
	}
}
