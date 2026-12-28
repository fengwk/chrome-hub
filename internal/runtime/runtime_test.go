package runtime

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fengwk/chrome-hub/internal/store"
)

type fakeHandle struct {
	waitCh  chan error
	stopped atomic.Bool
	metrics Metrics
}

func newFakeHandle(m Metrics) *fakeHandle {
	return &fakeHandle{waitCh: make(chan error, 1), metrics: m}
}

func (h *fakeHandle) Wait() error { return <-h.waitCh }
func (h *fakeHandle) Stop(_ context.Context) error {
	if h.stopped.CompareAndSwap(false, true) {
		h.waitCh <- nil
		close(h.waitCh)
	}
	return nil
}
func (h *fakeHandle) Metrics(_ context.Context) Metrics { return h.metrics }

type fakeLauncher struct {
	mu       sync.Mutex
	launches int
	specs    []LaunchSpec
	handles  []*fakeHandle
}

func (l *fakeLauncher) Launch(_ context.Context, spec LaunchSpec) (ProcessHandle, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.launches++
	l.specs = append(l.specs, spec)
	h := newFakeHandle(Metrics{Tabs: 2, MemoryMB: 512})
	l.handles = append(l.handles, h)
	return h, nil
}

func TestBuildChildEnvExcludesHostSecrets(t *testing.T) {
	t.Setenv("CHROME_HUB_ADMIN_KEY", "top-secret-key")
	env := BuildChildEnv(":100", "/tmp/h", "/tmp/s", "/tmp/t")
	var hasSessionGCTTL, hasNoAutoUpdate bool
	for _, kv := range env {
		if strings.Contains(kv, "CHROME_HUB_ADMIN_KEY") || strings.Contains(kv, "top-secret-key") {
			t.Fatalf("child env leaked server secret: %s", kv)
		}
		if kv == "AGENT_BROWSER_SESSION_GC_TTL_SECS=600" {
			hasSessionGCTTL = true
		}
		if kv == "USE_NO_AUTOUPDATE=1" {
			hasNoAutoUpdate = true
		}
	}
	if !hasSessionGCTTL {
		t.Fatalf("expected AGENT_BROWSER_SESSION_GC_TTL_SECS=600 in child env: %v", env)
	}
	if !hasNoAutoUpdate {
		t.Fatalf("expected USE_NO_AUTOUPDATE=1 in child env: %v", env)
	}
}

func TestManagerLifecycleAndCrashAutoRestart(t *testing.T) {
	dataDir := t.TempDir()
	sockDir := t.TempDir()

	// Seed stale SingletonLock to confirm cleanup on start.
	staleLock := filepath.Join(dataDir, "profiles", "jimeng", "chrome", "SingletonLock")
	if err := os.MkdirAll(filepath.Dir(staleLock), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(staleLock, []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}

	var resetCount atomic.Int32
	launcher := &fakeLauncher{}
	mgr := NewManager(dataDir, sockDir, nil,
		WithLauncher(launcher),
		WithRestartDelay(30*time.Millisecond),
		WithOnProfileReset(func(id string) {
			if id == "jimeng" {
				resetCount.Add(1)
			}
		}),
	)
	defer mgr.Shutdown(context.Background())

	prof := store.Profile{ID: "jimeng", Name: "Jimeng", MaxSessions: 4, Enabled: true}
	info, err := mgr.Start(context.Background(), prof)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if info.Status != StatusRunning || info.CDPPort <= 0 || info.VNCPort <= 0 {
		t.Fatalf("unexpected info: %+v", info)
	}
	if _, err := os.Stat(staleLock); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected stale SingletonLock to be cleaned, stat err=%v", err)
	}

	m := mgr.SampleMetrics(context.Background(), "jimeng")
	if m.Tabs != 2 || m.MemoryMB != 512 {
		t.Errorf("unexpected metrics: %+v", m)
	}

	// Simulate unexpected Chrome crash -> triggers reset callback + auto-restart.
	launcher.mu.Lock()
	firstHandle := launcher.handles[0]
	launcher.mu.Unlock()
	firstHandle.waitCh <- errors.New("segfault")
	close(firstHandle.waitCh)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		launcher.mu.Lock()
		n := launcher.launches
		launcher.mu.Unlock()
		if n >= 2 && mgr.Status("jimeng").Status == StatusRunning {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	launcher.mu.Lock()
	launches := launcher.launches
	launcher.mu.Unlock()
	if launches < 2 {
		t.Fatalf("expected auto-restart after crash, launches=%d", launches)
	}
	if resetCount.Load() < 1 {
		t.Fatalf("expected onProfileReset callback on crash, count=%d", resetCount.Load())
	}

	// Explicit Stop stops instance and fires reset callback.
	if err := mgr.Stop(context.Background(), "jimeng"); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if st := mgr.Status("jimeng").Status; st != StatusStopped {
		t.Errorf("status after Stop = %q, want stopped", st)
	}
}
