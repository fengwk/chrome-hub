package session

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/fengwk/chrome-hub/internal/store"
	"github.com/fengwk/chrome-hub/internal/wire"
)

func cleanupManager(t *testing.T, runner CommandRunner) (*Manager, func(time.Duration)) {
	t.Helper()
	rt := newFakeRuntime()
	rt.setRunning("work", 19222)
	var clockMu sync.Mutex
	now := time.Now()
	m := NewManager(Config{DataDir: t.TempDir(), ReapInterval: time.Hour, IdleTTL: time.Minute}, rt, nil, nil,
		WithRunner(runner), WithClock(func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return now
		}))
	t.Cleanup(m.Close)
	return m, func(d time.Duration) {
		clockMu.Lock()
		defer clockMu.Unlock()
		now = now.Add(d)
	}
}

func cleanupExec(m *Manager, name string) error {
	_, err := m.Exec(context.Background(), "work", name, wire.ExecRequest{Argv: []string{"title"}}, nil)
	return err
}

func seedCleanupFile(t *testing.T, m *Manager, name string) string {
	t.Helper()
	if err := cleanupExec(m, name); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(m.sessionWorkDir("work", name), "result")
	if err := os.WriteFile(p, []byte(name), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func awaitCleanupTest[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for lifecycle operation")
		var zero T
		return zero
	}
}

func TestDefaultWorkDirRetentionStartsAtRelease(t *testing.T) {
	m, advance := cleanupManager(t, &fakeRunner{})
	path := seedCleanupFile(t, m, "job")
	advance(30 * time.Second) // File creation and last activity precede release.
	if err := m.Delete(t.Context(), "work", "job"); err != nil {
		t.Fatal(err)
	}
	if m.ActiveCount("work") != 0 {
		t.Fatal("retained files must not occupy a session slot")
	}
	m.Close()
	advance(12*time.Hour - time.Second)
	restarted := NewManager(m.cfg, m.runtime, nil, nil, WithRunner(&fakeRunner{}), WithClock(m.now))
	defer restarted.Close()
	restarted.reapOnce()
	file, err := restarted.OpenDownloadFile("work", "job", "result")
	if err != nil {
		t.Fatalf("download before the 12-hour deadline: %v", err)
	}
	file.File.Close()

	// Neither a restart nor a download extends the original deadline.
	advance(time.Second)
	if file, err := restarted.OpenDownloadFile("work", "job", "result"); err == nil {
		file.File.Close()
		t.Fatal("download still available at the 12-hour deadline")
	}
	restarted.reapOnce()
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("workdir not reclaimed at deadline: %v", err)
	}
}

func TestReapKeepsRecreatedWorkDir(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	runner := &fakeRunner{fn: func(_ context.Context, req RunRequest) (RunResult, error) {
		if req.Session == "idle" && req.Argv[0] == "close" {
			close(entered)
			<-release
		}
		return RunResult{}, nil
	}}
	m, advance := cleanupManager(t, runner)
	p := seedCleanupFile(t, m, "reuse")
	if err := m.Delete(context.Background(), "work", "reuse"); err != nil {
		t.Fatal(err)
	}
	seedCleanupFile(t, m, "idle")
	advance(m.cfg.WorkDirRetention + time.Minute)
	done := make(chan struct{})
	go func() { defer close(done); m.reapOnce() }()
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	awaitCleanupTest(t, entered)
	requireCleanupRetry(t, cleanupExec(m, "idle"))
	if err := cleanupExec(m, "reuse"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	unblock()
	awaitCleanupTest(t, done)
	df, err := m.OpenDownloadFile("work", "reuse", "result")
	if err != nil {
		t.Fatal(err)
	}
	defer df.File.Close()
	if b, err := io.ReadAll(df.File); err != nil || string(b) != "new" {
		t.Fatalf("new file = %q, %v", b, err)
	}
}

func TestRestartRetainsDeadlineAndNotSessions(t *testing.T) {
	rt := newFakeRuntime()
	rt.setRunning("work", 19222)
	now := time.Now()
	cfg := Config{DataDir: t.TempDir(), ReapInterval: time.Hour, WorkDirRetention: 10 * time.Minute, QuotaBytes: 1}
	start := func() *Manager {
		m := NewManager(cfg, rt, nil, nil, WithRunner(&fakeRunner{}), WithClock(func() time.Time { return now }))
		t.Cleanup(m.Close)
		return m
	}
	m := start()
	closed := seedCleanupFile(t, m, "closed")
	active := seedCleanupFile(t, m, "active")
	reused := seedCleanupFile(t, m, "reuse")
	if err := m.Delete(context.Background(), "work", "closed"); err != nil {
		t.Fatal(err)
	}
	stream, err := m.OpenDownloadFile("work", "closed", "result")
	if err != nil {
		t.Fatal(err)
	}
	defer stream.File.Close()
	m.Close()

	now = now.Add(8 * time.Minute)
	m = start()
	if m.ActiveCount("work") != 0 {
		t.Fatal("session restored across restart")
	}
	df, err := m.OpenDownloadFile("work", "closed", "result")
	if err != nil {
		t.Fatalf("closed before deadline: %v", err)
	}
	df.File.Close()
	if err := cleanupExec(m, "reuse"); err != nil {
		t.Fatalf("same name inherited old quota: %v", err)
	}
	if _, err := os.Stat(reused); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("same name inherited old files (stat: %v)", err)
	}
	m.Close()

	now = now.Add(3 * time.Minute)
	m = start()
	m.reapOnce()
	if _, err := os.Stat(closed); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("closed deadline extended by restart (stat: %v)", err)
	}
	if _, err := os.Stat(active); err != nil {
		t.Errorf("orphan expired before first recovery window ended: %v", err)
	}
	m.Close()
	now = now.Add(8 * time.Minute)
	m = start()
	m.reapOnce()
	if _, err := os.Stat(active); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("orphan deadline extended by restart (stat: %v)", err)
	}
	if b, err := io.ReadAll(stream.File); err != nil || string(b) != "closed" {
		t.Errorf("already-open download = %q, %v", b, err)
	}
}

func requireCleanupRetry(t *testing.T, err error) {
	t.Helper()
	var se *Error
	if !errors.As(err, &se) || !se.Envelope.Retryable || se.HTTPStatus < http.StatusBadRequest {
		t.Fatalf("want retryable error, got %v", err)
	}
}

func TestDeleteReservesNameUntilBrowserCloseReturns(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	runner := &fakeRunner{fn: func(_ context.Context, req RunRequest) (RunResult, error) {
		if req.Session == "same" && req.Argv[0] == "close" {
			close(entered)
			<-release
		}
		return RunResult{}, nil
	}}
	m, advance := cleanupManager(t, runner)
	p := seedCleanupFile(t, m, "same")
	done := make(chan error, 1)
	go func() { done <- m.Delete(context.Background(), "work", "same") }()
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	awaitCleanupTest(t, entered)
	m.ResetProfile("work")
	advance(m.cfg.WorkDirRetention + time.Minute)
	m.reapOnce()
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("workdir removed while close uses it: %v", err)
	}
	requireCleanupRetry(t, cleanupExec(m, "same"))
	if err := cleanupExec(m, "other"); err != nil {
		t.Fatalf("unrelated session blocked: %v", err)
	}
	unblock()
	if err := awaitCleanupTest(t, done); err != nil {
		t.Fatal(err)
	}
	if err := cleanupExec(m, "same"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("same name inherited old workdir: %v", err)
	}
}

func TestVNCChangeDoesNotPreventExecOrClose(t *testing.T) {
	runner := &fakeRunner{}
	m, _ := cleanupManager(t, runner)
	rt := m.runtime.(*fakeRuntime)
	inst := rt.instances["work"]
	inst.VNCPort = 19223
	rt.instances["work"] = inst
	seedCleanupFile(t, m, "same")
	rt.mu.Lock()
	inst.VNCPort = 0
	inst.VNCError = "x11vnc exited"
	rt.instances["work"] = inst
	rt.mu.Unlock()
	if err := cleanupExec(m, "same"); err != nil {
		t.Errorf("exec after VNC change: %v", err)
	}
	if err := m.Delete(context.Background(), "work", "same"); err != nil {
		t.Fatal(err)
	}
	if calls := runner.callCount(); calls != 3 {
		t.Fatalf("want two execs and one close, got %d calls", calls)
	}
}

func TestDeleteDoesNotCloseReplacementRuntime(t *testing.T) {
	runner := &fakeRunner{}
	m, _ := cleanupManager(t, runner)
	seedCleanupFile(t, m, "same")
	// The existing session still belongs to the former runtime, even if
	// GetRunning already reports a replacement before reset is delivered.
	m.runtime.(*fakeRuntime).setRunning("work", 19223)
	if err := m.Delete(context.Background(), "work", "same"); err != nil {
		t.Fatal(err)
	}
	if calls := runner.callCount(); calls != 1 {
		t.Fatalf("expected only initial exec, runner calls = %d", calls)
	}
}

func TestCleanupRetriesIsolationAndRecoversQuarantine(t *testing.T) {
	m, advance := cleanupManager(t, &fakeRunner{})
	p := seedCleanupFile(t, m, "same")
	if err := m.Delete(context.Background(), "work", "same"); err != nil {
		t.Fatal(err)
	}
	// Unexpected data outside work blocks isolation without losing the old
	// generation or adopting it as the new generation.
	extra := filepath.Join(m.sessionRootDir("work", "same"), "unrelated")
	if err := os.WriteFile(extra, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	advance(m.cfg.WorkDirRetention + time.Minute)
	m.reapOnce()
	requireCleanupRetry(t, cleanupExec(m, "same"))
	if b, err := os.ReadFile(p); err != nil || string(b) != "same" {
		t.Fatalf("failed isolation changed old data: %q, %v", b, err)
	}
	if b, err := os.ReadFile(extra); err != nil || string(b) != "keep" {
		t.Fatalf("unrelated data changed: %q, %v", b, err)
	}
	if err := os.Remove(extra); err != nil {
		t.Fatal(err)
	}
	if err := cleanupExec(m, "same"); err != nil {
		t.Fatalf("isolation did not retry: %v", err)
	}
	if err := os.WriteFile(p, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	browserDir := filepath.Dir(m.sessionRootDir("work", "same"))
	quarantined, err := filepath.Glob(filepath.Join(browserDir, isolatedPrefix+"*"))
	if err != nil || len(quarantined) != 1 {
		t.Fatalf("quarantine entries = %v, %v", quarantined, err)
	}
	blocker := filepath.Join(quarantined[0], "unrelated")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	m.reapOnce()
	if _, queued := m.isolated[quarantined[0]]; !queued {
		t.Fatal("failed quarantine removal was not queued for retry")
	}
	if err := os.Remove(blocker); err != nil {
		t.Fatal(err)
	}
	// Stop before the retry and recover the detached directory on disk.
	m.Close()
	restarted := NewManager(m.cfg, m.runtime, nil, nil, WithRunner(&fakeRunner{}), WithClock(m.now))
	defer restarted.Close()
	restarted.reapOnce()
	if _, err := os.Stat(quarantined[0]); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("detached directory not removed after restart: %v", err)
	}
	if b, err := os.ReadFile(p); err != nil || string(b) != "new" {
		t.Fatalf("new data changed during cleanup: %q, %v", b, err)
	}
}

func TestRestartCleanupDoesNotAdoptUnmarkedDirsOrFollowLinks(t *testing.T) {
	m, advance := cleanupManager(t, &fakeRunner{})
	legacy := m.sessionWorkDir("work", "unmarked")
	if err := os.MkdirAll(legacy, 0o755); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	// A symlink must not make a marked outside directory eligible for cleanup.
	for _, p := range []string{filepath.Join(legacy, "precious"), filepath.Join(outside, activeMarker)} {
		if err := os.WriteFile(p, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, m.sessionRootDir("work", "linked")); err != nil {
		t.Fatal(err)
	}
	m.Close()
	restarted := NewManager(m.cfg, m.runtime, nil, nil, WithRunner(&fakeRunner{}), WithClock(m.now))
	defer restarted.Close()
	advance(24 * time.Hour)
	restarted.reapOnce()
	for _, name := range []string{"unmarked", "linked"} {
		requireCleanupRetry(t, cleanupExec(restarted, name))
	}
	for _, p := range []string{filepath.Join(legacy, "precious"), filepath.Join(outside, activeMarker)} {
		if b, err := os.ReadFile(p); err != nil || string(b) != "keep" {
			t.Errorf("unowned file changed: %q, %v", b, err)
		}
	}
}

type cleanupProfileLookup func(context.Context, string) (store.Profile, error)

func (f cleanupProfileLookup) GetProfile(ctx context.Context, id string) (store.Profile, error) {
	return f(ctx, id)
}

func TestRestartAdoptsOnlyKnownLegacyWorkDirs(t *testing.T) {
	rt := newFakeRuntime()
	rt.setRunning("work", 19222)
	cfg := Config{DataDir: t.TempDir(), ReapInterval: time.Hour, WorkDirRetention: 10 * time.Minute, QuotaBytes: 1}
	now := time.Now()
	lookups := make(map[string]int)
	profiles := cleanupProfileLookup(func(_ context.Context, id string) (store.Profile, error) {
		lookups[id]++
		switch id {
		case "work":
			return store.Profile{ID: id}, nil
		case "mismatch":
			return store.Profile{ID: "work"}, nil
		default:
			return store.Profile{}, store.ErrNotFound
		}
	})
	start := func(cfg Config) *Manager {
		m := NewManager(cfg, rt, profiles, nil, WithRunner(&fakeRunner{}), WithClock(func() time.Time { return now }))
		t.Cleanup(m.Close)
		return m
	}
	seed := func(parts ...string) string {
		t.Helper()
		p := filepath.Join(cfg.DataDir, filepath.Join(parts...), "precious")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	legacy := seed("sessions", "work", "default", "work")
	expires := seed("sessions", "work", "expires", "work")
	protected := []string{
		seed("sessions", "unknown", "default", "work"),
		seed("sessions", "mismatch", "default", "work"),
		seed("sessions", "work", "not-valid_", "work"),
		seed("sessions", "work", "extra", "work"),
		seed("sessions", "work", "extra", "sibling"),
		seed("profiles", "work", "chrome"),
	}
	linkedRoot := filepath.Join(cfg.DataDir, "sessions", "work", "linked")
	if err := os.Mkdir(linkedRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(protected[len(protected)-1]), filepath.Join(linkedRoot, "work")); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(cfg.DataDir, alias); err != nil {
		t.Fatal(err)
	}
	linkedCfg := cfg
	linkedCfg.DataDir = alias
	linked := start(linkedCfg)
	if len(linked.pendingCleanup) != 0 {
		t.Fatal("adopted legacy workdirs through a symlink in the data path")
	}
	linked.Close()

	m := start(cfg)
	for _, id := range []string{"work", "unknown", "mismatch"} {
		if lookups[id] != 1 {
			t.Errorf("startup looked up %q %d times, want 1", id, lookups[id])
		}
	}
	if m.ActiveCount("work") != 0 {
		t.Fatal("restored a legacy session as active")
	}
	df, err := m.OpenDownloadFile("work", "default", "precious")
	if err != nil {
		t.Fatalf("legacy download during retention: %v", err)
	}
	df.File.Close()
	if err := cleanupExec(m, "default"); err != nil {
		t.Fatalf("cannot reuse legacy default session: %v", err)
	}
	if _, err := os.Stat(legacy); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("new default inherited old data (stat: %v)", err)
	}
	m.Close()
	now = now.Add(6 * time.Minute)
	m = start(cfg)
	m.reapOnce()
	if _, err := os.Stat(expires); err != nil {
		t.Errorf("legacy path removed before deadline: %v", err)
	}
	now = now.Add(5 * time.Minute)
	m.reapOnce()
	if _, err := os.Stat(expires); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("legacy deadline not recovered (stat: %v)", err)
	}
	for _, p := range protected {
		if b, err := os.ReadFile(p); err != nil || string(b) != "keep" {
			t.Errorf("protected file %q changed: %q, %v", p, b, err)
		}
	}
	if info, err := os.Lstat(filepath.Join(linkedRoot, "work")); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Errorf("legacy work symlink changed (lstat: %v)", err)
	}
}

type blockedUploadBody struct {
	*bytes.Reader
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (b *blockedUploadBody) Read(p []byte) (int, error) {
	b.once.Do(func() { close(b.entered); <-b.release })
	return b.Reader.Read(p)
}

func TestUploadPinsGenerationThroughReset(t *testing.T) {
	m, advance := cleanupManager(t, &fakeRunner{})
	payload := []byte("old upload")
	digest := fmt.Sprintf("%x", sha256.Sum256(payload))
	body := &blockedUploadBody{Reader: bytes.NewReader(payload), entered: make(chan struct{}), release: make(chan struct{})}
	done := make(chan error, 1)
	go func() {
		_, err := m.UploadInput(context.Background(), "work", "same", digest, "old", body)
		done <- err
	}()
	unblock := sync.OnceFunc(func() { close(body.release) })
	defer unblock()
	awaitCleanupTest(t, body.entered)
	advance(2 * time.Minute)
	m.reapOnce()
	if m.ActiveCount("work") != 1 {
		t.Fatal("reaper retired a session with an in-flight upload")
	}
	requireCleanupRetry(t, m.Delete(context.Background(), "work", "same"))
	m.ResetProfile("work")
	advance(m.cfg.WorkDirRetention + time.Minute)
	m.reapOnce()
	if m.ActiveCount("work") != 0 {
		t.Fatal("reset did not remove active session")
	}
	requireCleanupRetry(t, cleanupExec(m, "same"))
	unblock()
	if err := awaitCleanupTest(t, done); err != nil {
		t.Fatalf("reset interrupted old upload: %v", err)
	}
	if err := cleanupExec(m, "same"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(m.sessionWorkDir("work", "same"), "in")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("old upload leaked into new workdir: %v", err)
	}
}
