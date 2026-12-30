package runtime

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fengwk/chrome-hub/internal/store"
)

// launchGateLauncher lets a test hold Launch after Manager has reserved the
// profile but before a process handle is returned.
type launchGateLauncher struct {
	entered chan struct{}
	release chan struct{}
	handle  *lifecycleHandle
}

func (l *launchGateLauncher) Launch(_ context.Context, _ LaunchSpec) (ProcessHandle, error) {
	close(l.entered)
	<-l.release
	return l.handle, nil
}

type lifecycleHandle struct {
	waitCh    chan error
	exitOnce  sync.Once
	stopCalls atomic.Int32
	stopFn    func(context.Context, int) error
}

func newLifecycleHandle(stopFn func(context.Context, int) error) *lifecycleHandle {
	return &lifecycleHandle{waitCh: make(chan error, 1), stopFn: stopFn}
}

func (h *lifecycleHandle) Wait() error { return <-h.waitCh }
func (h *lifecycleHandle) exit(err error) {
	h.exitOnce.Do(func() {
		h.waitCh <- err
		close(h.waitCh)
	})
}
func (h *lifecycleHandle) Stop(ctx context.Context) error {
	call := int(h.stopCalls.Add(1))
	if h.stopFn != nil {
		return h.stopFn(ctx, call)
	}
	h.exit(nil)
	return nil
}
func (h *lifecycleHandle) Metrics(context.Context) Metrics { return Metrics{} }

type lifecycleLauncher struct {
	mu       sync.Mutex
	launches int
	handles  []*lifecycleHandle
}

func (l *lifecycleLauncher) Launch(context.Context, LaunchSpec) (ProcessHandle, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.launches++
	if l.launches > len(l.handles) {
		return nil, errors.New("unexpected launch")
	}
	return l.handles[l.launches-1], nil
}

func (l *lifecycleLauncher) count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.launches
}

// waitForSignal uses a deadline only to bound a test that would otherwise hang.
func waitForSignal(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func TestStopWaitsForInflightLaunchAndLeavesProfileStopped(t *testing.T) {
	h := newLifecycleHandle(nil)
	launcher := &launchGateLauncher{entered: make(chan struct{}), release: make(chan struct{}), handle: h}
	mgr := NewManager(t.TempDir(), t.TempDir(), nil, WithLauncher(launcher))
	p := store.Profile{ID: "launch-stop", Enabled: true}

	var releaseOnce sync.Once
	releaseLaunch := func() { releaseOnce.Do(func() { close(launcher.release) }) }
	defer releaseLaunch()
	startDone := make(chan error, 1)
	go func() { _, err := mgr.Start(context.Background(), p); startDone <- err }()
	waitForSignal(t, launcher.entered, "Launch entry")

	stopDone := make(chan error, 1)
	go func() { stopDone <- mgr.Stop(context.Background(), p.ID) }()
	waitForPendingStop(t, mgr, p.ID)
	select {
	case err := <-stopDone:
		t.Fatalf("Stop returned before in-flight Launch completed: %v", err)
	default:
	}
	releaseLaunch()

	select {
	case err := <-startDone:
		if err == nil {
			t.Error("Start succeeded although Stop cancelled the in-flight launch")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Start did not finish after Launch was released")
	}
	select {
	case err := <-stopDone:
		if err != nil {
			t.Errorf("Stop: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Stop did not finish after Launch was released")
	}
	if got := mgr.Status(p.ID).Status; got != StatusStopped {
		t.Errorf("status after Stop = %q, want %q", got, StatusStopped)
	}
	if got := h.stopCalls.Load(); got != 1 {
		t.Errorf("process handle Stop calls = %d, want 1", got)
	}
}

func waitForPendingStop(t *testing.T, m *Manager, id string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		m.mu.Lock()
		pending := m.instances[id].pendingStops
		m.mu.Unlock()
		if pending > 0 {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("timed out waiting for Stop to register")
}

func TestStartDuringBlockedStopDoesNotLaunchOrCleanSingletonLock(t *testing.T) {
	stopEntered := make(chan struct{})
	stopRelease := make(chan struct{})
	var h1 *lifecycleHandle
	h1 = newLifecycleHandle(func(context.Context, int) error {
		close(stopEntered)
		<-stopRelease
		h1.exit(nil)
		return nil
	})
	launcher := &lifecycleLauncher{handles: []*lifecycleHandle{h1, newLifecycleHandle(nil), newLifecycleHandle(nil)}}
	mgr := NewManager(t.TempDir(), t.TempDir(), nil, WithLauncher(launcher))
	p := store.Profile{ID: "same", Enabled: true}
	other := store.Profile{ID: "other", Enabled: true}
	info, err := mgr.Start(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(info.ChromeUserDataDir, "SingletonLock")
	if err := os.WriteFile(lock, []byte("active"), 0o600); err != nil {
		t.Fatal(err)
	}

	var releaseOnce sync.Once
	releaseStop := func() { releaseOnce.Do(func() { close(stopRelease) }) }
	defer releaseStop()
	stopDone := make(chan error, 1)
	go func() { stopDone <- mgr.Stop(context.Background(), p.ID) }()
	waitForSignal(t, stopEntered, "handle Stop entry")

	startDone := make(chan error, 1)
	go func() { _, startErr := mgr.Start(context.Background(), p); startDone <- startErr }()
	// Start must resolve while the old handle is still inside Stop, without
	// invoking Launcher or cleaning the live profile's temporary lock file.
	select {
	case startErr := <-startDone:
		if !errors.Is(startErr, ErrProfileBusy) {
			t.Errorf("Start during blocked Stop = %v, want ErrProfileBusy", startErr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Start remained unresolved while Stop was blocked")
	}
	if got := launcher.count(); got != 1 {
		t.Errorf("Launch calls during blocked Stop = %d, want 1", got)
	}
	if _, statErr := os.Stat(lock); statErr != nil {
		t.Errorf("SingletonLock changed during blocked Stop: %v", statErr)
	}

	// A different profile is independent of the blocked stop.
	if _, err := mgr.Start(context.Background(), other); err != nil {
		t.Errorf("Start of other profile while Stop blocked: %v", err)
	}
	if got := launcher.count(); got != 2 {
		t.Errorf("Launch calls after starting other profile = %d, want 2", got)
	}
	releaseStop()
	select {
	case err := <-stopDone:
		if err != nil {
			t.Errorf("Stop: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Stop did not finish after release")
	}
	if err := mgr.Stop(context.Background(), other.ID); err != nil {
		t.Errorf("Stop other profile: %v", err)
	}
}

func TestReapedProcessDoesNotOwnReusedPID(t *testing.T) {
	// Simulate a process ID that already belongs to a live process. Only
	// inspect ownership; this test must never send a signal.
	child := &childProcess{process: &os.Process{Pid: os.Getpid()}, done: make(chan struct{})}
	if child.leaderReplaced() {
		t.Fatal("live child incorrectly identified as a replacement")
	}
	close(child.done)
	if !child.leaderReplaced() {
		t.Fatal("a PID in use after Wait must not be signalled")
	}
}

func TestFailedStopRetainsHandleAndCanBeRetried(t *testing.T) {
	stopErr := errors.New("stop failed")
	var h *lifecycleHandle
	h = newLifecycleHandle(func(_ context.Context, call int) error {
		if call <= 2 {
			return stopErr
		}
		h.exit(nil)
		return nil
	})
	launcher := &lifecycleLauncher{handles: []*lifecycleHandle{h}}
	mgr := NewManager(t.TempDir(), t.TempDir(), nil, WithLauncher(launcher))
	p := store.Profile{ID: "retry-stop", Enabled: true}
	if _, err := mgr.Start(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	if err := mgr.Stop(context.Background(), p.ID); !errors.Is(err, stopErr) {
		t.Errorf("first Stop error = %v, want %v", err, stopErr)
	}
	if _, err := mgr.Start(context.Background(), p); err == nil {
		t.Error("Start succeeded after Stop failed; handle must remain owned")
	}
	if _, err := mgr.Restart(context.Background(), p); !errors.Is(err, stopErr) {
		t.Errorf("Restart with another failed Stop: %v, want %v", err, stopErr)
	}
	if got := launcher.count(); got != 1 {
		t.Errorf("Launch calls after failed Stop and Restart = %d, want 1", got)
	}
	if err := mgr.Stop(context.Background(), p.ID); err != nil {
		t.Errorf("Stop retry: %v", err)
	}
	if got := h.stopCalls.Load(); got != 3 {
		t.Errorf("handle Stop calls = %d, want 3", got)
	}
	if got := mgr.Status(p.ID).Status; got != StatusStopped {
		t.Errorf("status after successful retry = %q, want %q", got, StatusStopped)
	}
}

type shutdownGateLauncher struct {
	entered     chan struct{}
	ctxCanceled chan struct{}
	release     chan struct{}
	handle      ProcessHandle
}

func (l *shutdownGateLauncher) Launch(ctx context.Context, _ LaunchSpec) (ProcessHandle, error) {
	close(l.entered)
	<-ctx.Done()
	close(l.ctxCanceled)
	<-l.release
	return l.handle, nil
}

func TestShutdownCancelsAndWaitsForInflightLaunchCleanup(t *testing.T) {
	launchRelease := make(chan struct{})
	stopEntered := make(chan struct{})
	stopRelease := make(chan struct{})
	var stopEnteredOnce sync.Once
	var h *lifecycleHandle
	h = newLifecycleHandle(func(context.Context, int) error {
		stopEnteredOnce.Do(func() { close(stopEntered) })
		<-stopRelease
		h.exit(nil)
		return nil
	})
	launcher := &shutdownGateLauncher{
		entered: make(chan struct{}), ctxCanceled: make(chan struct{}),
		release: launchRelease, handle: h,
	}
	mgr := NewManager(t.TempDir(), t.TempDir(), nil, WithLauncher(launcher), WithRestartDelay(5*time.Millisecond))
	p := store.Profile{ID: "shutdown-inflight", Enabled: true}

	var launchReleaseOnce, stopReleaseOnce sync.Once
	releaseLaunch := func() { launchReleaseOnce.Do(func() { close(launchRelease) }) }
	releaseStop := func() { stopReleaseOnce.Do(func() { close(stopRelease) }) }
	defer releaseLaunch()
	defer releaseStop()

	startDone := make(chan error, 1)
	go func() { _, err := mgr.Start(context.Background(), p); startDone <- err }()
	waitForSignal(t, launcher.entered, "in-flight Launch entry")
	shutdownDone := make(chan struct{})
	go func() { mgr.Shutdown(context.Background()); close(shutdownDone) }()
	waitForSignal(t, launcher.ctxCanceled, "Launch context cancellation by Shutdown")
	select {
	case <-shutdownDone:
		t.Fatal("Shutdown returned before the in-flight Launch was released and cleaned up")
	case <-time.After(30 * time.Millisecond):
	}
	if _, err := mgr.Start(context.Background(), store.Profile{ID: "rejected", Enabled: true}); err == nil {
		t.Error("Start succeeded after Shutdown began")
	}
	if got := mgr.Status(p.ID).Status; got == StatusRunning {
		t.Error("in-flight profile was published as running before launch cleanup")
	}

	releaseLaunch()
	waitForSignal(t, stopEntered, "old process handle Stop")
	select {
	case <-shutdownDone:
		t.Fatal("Shutdown returned before old process Stop completed")
	case <-time.After(30 * time.Millisecond):
	}
	releaseStop()
	select {
	case <-shutdownDone:
	case <-time.After(2 * time.Second):
		t.Fatal("Shutdown did not finish after process cleanup")
	}
	select {
	case err := <-startDone:
		if err == nil {
			t.Error("Start succeeded although Shutdown cancelled its Launch")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Start did not finish after Shutdown cleanup")
	}
	if got := mgr.Status(p.ID).Status; got == StatusRunning {
		t.Errorf("status after Shutdown = %q, must not be running", got)
	}
	if got := h.stopCalls.Load(); got < 1 {
		t.Errorf("old process handle Stop calls = %d, want at least 1", got)
	}
	if got := h.stopCalls.Load(); got > 1 {
		t.Errorf("old process handle Stop calls = %d, want no duplicate cleanup", got)
	}
}

func TestExplicitStopCancelsPendingAutoRestart(t *testing.T) {
	cleanupEntered := make(chan struct{})
	cleanupRelease := make(chan struct{})
	releaseCleanup := sync.OnceFunc(func() { close(cleanupRelease) })
	var h *lifecycleHandle
	h = newLifecycleHandle(func(context.Context, int) error {
		close(cleanupEntered)
		<-cleanupRelease
		h.exit(nil)
		return nil
	})
	launcher := &lifecycleLauncher{handles: []*lifecycleHandle{h}}
	mgr := NewManager(t.TempDir(), t.TempDir(), nil,
		WithLauncher(launcher), WithRestartDelay(10*time.Millisecond))
	defer releaseCleanup()
	p := store.Profile{ID: "no-resurrection", Enabled: true}
	if _, err := mgr.Start(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	h.exit(errors.New("crash"))
	waitForSignal(t, cleanupEntered, "crash cleanup")
	stopDone := make(chan error, 1)
	go func() { stopDone <- mgr.Stop(context.Background(), p.ID) }()
	waitForPendingStop(t, mgr, p.ID)
	releaseCleanup()
	select {
	case err := <-stopDone:
		if err != nil {
			t.Fatalf("Stop after crash: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Stop did not finish after crash cleanup")
	}
	// Allow even a mistakenly uncanceled timer to expire.
	time.Sleep(40 * time.Millisecond)
	if got := launcher.count(); got != 1 {
		t.Errorf("Launch calls after explicit Stop = %d, want 1", got)
	}
	if got := mgr.Status(p.ID).Status; got != StatusStopped {
		t.Errorf("status after pending restart window = %q, want %q", got, StatusStopped)
	}
}
