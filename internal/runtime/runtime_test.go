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
	waitCh   chan error
	exitOnce sync.Once
	stopped  atomic.Bool
	metrics  Metrics
	vncPort  int
}

func newFakeHandle(m Metrics) *fakeHandle {
	return &fakeHandle{waitCh: make(chan error, 1), metrics: m}
}

func (h *fakeHandle) Wait() error { return <-h.waitCh }
func (h *fakeHandle) exit(err error) {
	h.exitOnce.Do(func() {
		h.waitCh <- err
		close(h.waitCh)
	})
}
func (h *fakeHandle) Stop(_ context.Context) error {
	h.stopped.Store(true)
	h.exit(nil)
	return nil
}
func (h *fakeHandle) VNCStatus() (int, string)          { return h.vncPort, "" }
func (h *fakeHandle) Metrics(_ context.Context) Metrics { return h.metrics }

type fakeLauncher struct {
	mu                  sync.Mutex
	launches            int
	specs               []LaunchSpec
	handles             []*fakeHandle
	oldStoppedAtRestart bool
}

func (l *fakeLauncher) Launch(_ context.Context, spec LaunchSpec) (ProcessHandle, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.launches++
	if l.launches == 2 {
		l.oldStoppedAtRestart = l.handles[0].stopped.Load()
	}
	l.specs = append(l.specs, spec)
	h := newFakeHandle(Metrics{Tabs: 2, MemoryMB: 512})
	h.vncPort = spec.VNCPort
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
	firstHandle.exit(errors.New("segfault"))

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
	oldStopped := launcher.oldStoppedAtRestart
	launcher.mu.Unlock()
	if launches < 2 {
		t.Fatalf("expected auto-restart after crash, launches=%d", launches)
	}
	if !oldStopped {
		t.Fatal("auto-restart launched before the old process group was stopped")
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

func TestManagerResolvesGlobalDefaultProxy(t *testing.T) {
	dataDir := t.TempDir()
	sockDir := t.TempDir()

	var currentDefault atomic.Value
	currentDefault.Store("http://192.168.1.2:7890")

	launcher := &fakeLauncher{}
	mgr := NewManager(dataDir, sockDir, nil,
		WithLauncher(launcher),
		WithDefaultProxyResolver(func(_ context.Context) string {
			v, _ := currentDefault.Load().(string)
			return v
		}),
	)
	defer mgr.Shutdown(context.Background())

	ctx := context.Background()

	// 1. Inheriting profile picks up global default proxy.
	inheritProf := store.Profile{ID: "p-inherit", Name: "Inherit", MaxSessions: 2, Proxy: "", Enabled: true}
	info, err := mgr.Start(ctx, inheritProf)
	if err != nil {
		t.Fatalf("Start inherit: %v", err)
	}
	if info.AppliedProxy != "http://192.168.1.2:7890" {
		t.Fatalf("inherit AppliedProxy = %q, want global proxy", info.AppliedProxy)
	}

	// 2. Direct profile bypasses global default proxy.
	directProf := store.Profile{ID: "p-direct", Name: "Direct", MaxSessions: 2, Proxy: store.ProxyDirect, Enabled: true}
	info, err = mgr.Start(ctx, directProf)
	if err != nil {
		t.Fatalf("Start direct: %v", err)
	}
	if info.AppliedProxy != "" {
		t.Fatalf("direct AppliedProxy = %q, want empty", info.AppliedProxy)
	}

	// 3. Custom profile overrides global default proxy.
	customProf := store.Profile{ID: "p-custom", Name: "Custom", MaxSessions: 2, Proxy: "socks5://10.0.0.5:1080", Enabled: true}
	info, err = mgr.Start(ctx, customProf)
	if err != nil {
		t.Fatalf("Start custom: %v", err)
	}
	if info.AppliedProxy != "socks5://10.0.0.5:1080" {
		t.Fatalf("custom AppliedProxy = %q, want custom proxy", info.AppliedProxy)
	}

	// 4. Changing global proxy takes effect on restart of inheriting profile.
	currentDefault.Store("socks5://192.168.1.9:1080")
	info, err = mgr.Restart(ctx, inheritProf)
	if err != nil {
		t.Fatalf("Restart inherit: %v", err)
	}
	if info.AppliedProxy != "socks5://192.168.1.9:1080" {
		t.Fatalf("restarted inherit AppliedProxy = %q, want updated global proxy", info.AppliedProxy)
	}

	launcher.mu.Lock()
	specs := append([]LaunchSpec(nil), launcher.specs...)
	launcher.mu.Unlock()
	wantSpecs := []string{
		"http://192.168.1.2:7890",
		"",
		"socks5://10.0.0.5:1080",
		"socks5://192.168.1.9:1080",
	}
	if len(specs) != len(wantSpecs) {
		t.Fatalf("specs count = %d, want %d", len(specs), len(wantSpecs))
	}
	for i, want := range wantSpecs {
		if specs[i].EffectiveProxy != want {
			t.Errorf("spec[%d].EffectiveProxy = %q, want %q", i, specs[i].EffectiveProxy, want)
		}
		if specs[i].ScreenWidth != defaultScreenWidth || specs[i].ScreenHeight != defaultScreenHeight {
			t.Errorf("spec[%d] default screen = %dx%d, want %dx%d", i, specs[i].ScreenWidth, specs[i].ScreenHeight, defaultScreenWidth, defaultScreenHeight)
		}
	}
}

func TestManagerCustomScreenSize(t *testing.T) {
	launcher := &fakeLauncher{}
	mgr := NewManager(t.TempDir(), t.TempDir(), nil,
		WithLauncher(launcher),
		WithScreenSize(1600, 900),
	)
	defer mgr.Shutdown(context.Background())

	prof := store.Profile{ID: "p-screen", Name: "Screen", MaxSessions: 2, Enabled: true}
	if _, err := mgr.Start(context.Background(), prof); err != nil {
		t.Fatalf("Start: %v", err)
	}
	launcher.mu.Lock()
	defer launcher.mu.Unlock()
	if len(launcher.specs) != 1 || launcher.specs[0].ScreenWidth != 1600 || launcher.specs[0].ScreenHeight != 900 {
		t.Fatalf("unexpected launch spec screen size: %+v", launcher.specs)
	}
}
