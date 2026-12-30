package runtime

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"time"

	"github.com/fengwk/chrome-hub/internal/store"
)

var (
	errManagerClosed = errors.New("runtime manager is closed")
	errStopRequested = fmt.Errorf("%w: profile start cancelled by stop", ErrProfileBusy)
)

// Manager coordinates lifecycle, auto-restart, and telemetry for all profiles.
type Manager struct {
	dataDir        string
	socketRoot     string
	launcher       Launcher
	logger         *slog.Logger
	onReset        func(profileID string)
	defaultProxyFn func(context.Context) string
	getProfile     func(context.Context, string) (store.Profile, error)
	screenWidth    int
	screenHeight   int
	restartDelay   time.Duration
	shutdownCtx    context.Context
	close          context.CancelFunc

	// Protects the registry, display allocation and published snapshots only.
	mu          sync.Mutex
	instances   map[string]*managedInstance
	nextDisplay int
}

type managedInstance struct {
	// A stable slot for this Profile, including across failed launches and stops.
	// Only lifecycle holders can modify the handle or snapshot (also taking Manager.mu).
	lifecycle     sync.Mutex
	info          InstanceInfo
	handle        ProcessHandle
	pendingStops  int // guarded by Manager.mu; set before waiting for lifecycle
	generation    uint64
	cancelRestart context.CancelFunc
}

// ManagerOption customizes Manager construction.
type ManagerOption func(*Manager)

// WithLauncher overrides the OS process launcher (primarily for tests).
func WithLauncher(l Launcher) ManagerOption {
	return func(m *Manager) { m.launcher = l }
}

// WithOnProfileReset registers a callback invoked whenever a profile stops,
// restarts, or crashes so the session layer can drop stale sessions. It may
// inspect status but must not perform a lifecycle operation on the same profile.
func WithOnProfileReset(fn func(profileID string)) ManagerOption {
	return func(m *Manager) { m.onReset = fn }
}

// WithRestartDelay overrides the crash auto-restart backoff (for tests).
func WithRestartDelay(d time.Duration) ManagerOption {
	return func(m *Manager) { m.restartDelay = d }
}

// WithDefaultProxyResolver supplies a dynamic resolver for the hub-wide default
// proxy URL (used by profiles whose Proxy field is empty).
func WithDefaultProxyResolver(fn func(ctx context.Context) string) ManagerOption {
	return func(m *Manager) { m.defaultProxyFn = fn }
}

// WithProfileLoader reloads the persisted profile just before crash auto-restart.
func WithProfileLoader(fn func(context.Context, string) (store.Profile, error)) ManagerOption {
	return func(m *Manager) { m.getProfile = fn }
}

// WithScreenSize configures the Xvfb display and Chrome window resolution for launched profiles.
func WithScreenSize(width, height int) ManagerOption {
	return func(m *Manager) {
		if width > 0 && height > 0 {
			m.screenWidth = width
			m.screenHeight = height
		}
	}
}

// NewManager creates a profile runtime Manager.
func NewManager(dataDir, socketRoot string, logger *slog.Logger, opts ...ManagerOption) *Manager {
	if logger == nil {
		logger = slog.New(slog.NewJSONHandler(io.Discard, nil))
	}
	shutdownCtx, closeManager := context.WithCancel(context.Background())
	m := &Manager{
		dataDir:      dataDir,
		socketRoot:   socketRoot,
		launcher:     &OSLauncher{ChromeBinary: "google-chrome-stable"},
		logger:       logger,
		screenWidth:  defaultScreenWidth,
		screenHeight: defaultScreenHeight,
		restartDelay: 3 * time.Second,
		shutdownCtx:  shutdownCtx,
		close:        closeManager,
		instances:    make(map[string]*managedInstance),
		nextDisplay:  100,
	}
	for _, opt := range opts {
		opt(m)
	}
	return m
}

func (m *Manager) instance(profileID string, forStart bool) (*managedInstance, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if forStart && m.shutdownCtx.Err() != nil {
		return nil, errManagerClosed
	}
	inst := m.instances[profileID]
	if inst == nil {
		inst = &managedInstance{info: stoppedInfo(profileID)}
		m.instances[profileID] = inst
	}
	return inst, nil
}

// Start launches the Chrome/Xvfb process group for p if not already running.
func (m *Manager) Start(ctx context.Context, p store.Profile) (InstanceInfo, error) {
	inst, err := m.instance(p.ID, true)
	if err != nil {
		return InstanceInfo{}, err
	}
	if !inst.lifecycle.TryLock() {
		if m.Status(p.ID).Status == StatusStarting {
			return InstanceInfo{}, ErrProfileStarting
		}
		return InstanceInfo{}, ErrProfileBusy
	}
	defer inst.lifecycle.Unlock()
	return m.startLocked(ctx, inst, p, false)
}

func (m *Manager) startLocked(ctx context.Context, inst *managedInstance, p store.Profile, auto bool) (InstanceInfo, error) {
	if m.shutdownCtx.Err() != nil {
		return InstanceInfo{}, errManagerClosed
	}
	m.mu.Lock()
	stopRequested := inst.pendingStops > 0
	m.mu.Unlock()
	if stopRequested {
		return InstanceInfo{}, errStopRequested
	}
	if inst.info.Status == StatusRunning {
		return withVNCStatus(inst.info, inst.handle), nil
	}
	if inst.handle != nil {
		return InstanceInfo{}, fmt.Errorf("previous process group for profile %q has not been stopped", p.ID)
	}
	inst.invalidateRestart()

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stopOnShutdown := context.AfterFunc(m.shutdownCtx, cancel)
	defer stopOnShutdown()

	defaultProxy := ""
	if m.defaultProxyFn != nil {
		defaultProxy = m.defaultProxyFn(ctx)
	}
	if auto && m.getProfile != nil {
		latest, err := m.getProfile(ctx, p.ID)
		if errors.Is(err, store.ErrNotFound) {
			return InstanceInfo{}, nil
		}
		if err != nil {
			return InstanceInfo{}, fmt.Errorf("reload profile %q: %w", p.ID, err)
		}
		if !latest.Enabled {
			return InstanceInfo{}, nil
		}
		p = latest
	}
	if err := ctx.Err(); err != nil {
		return InstanceInfo{}, err
	}
	effectiveProxy := store.ResolveEffectiveProxy(p.Proxy, defaultProxy)
	spec, err := m.prepareSpec(p, effectiveProxy)
	if err != nil {
		return InstanceInfo{}, err
	}

	m.mu.Lock()
	if m.shutdownCtx.Err() != nil {
		m.mu.Unlock()
		return InstanceInfo{}, errManagerClosed
	}
	if inst.pendingStops > 0 {
		m.mu.Unlock()
		return InstanceInfo{}, errStopRequested
	}
	inst.info = InstanceInfo{
		ProfileID:         p.ID,
		Status:            StatusStarting,
		CDPPort:           spec.CDPPort,
		Display:           spec.Display,
		ChromeUserDataDir: spec.ChromeUserDataDir,
		ChromeUseHome:     spec.ChromeUseHome,
		SocketDir:         spec.SocketDir,
		TmpDir:            spec.TmpDir,
		AppliedProxy:      effectiveProxy,
	}
	m.mu.Unlock()

	handle, err := m.launcher.Launch(ctx, spec)
	m.mu.Lock()
	inst.handle = handle
	if err != nil {
		inst.info.Status = StatusError
		inst.info.AppliedProxy = ""
		inst.info.LastError = err.Error()
		m.mu.Unlock()
		return InstanceInfo{}, fmt.Errorf("launch profile %q: %w", p.ID, err)
	}
	if m.shutdownCtx.Err() != nil {
		// Shutdown waits for this slot, and will stop even a late successful launch.
		m.mu.Unlock()
		return InstanceInfo{}, errManagerClosed
	}
	if inst.pendingStops > 0 {
		// Hand the late launch over to the waiting Stop without publishing it.
		m.mu.Unlock()
		return InstanceInfo{}, errStopRequested
	}
	inst.info.Status = StatusRunning
	info := inst.info
	m.mu.Unlock()

	info = withVNCStatus(info, handle)
	m.logger.Info("profile started", "browser", p.ID, "cdp_port", info.CDPPort, "vnc_port", info.VNCPort, "display", info.Display)
	go m.watchProcess(inst, p, inst.generation, handle)
	return info, nil
}

// Stop waits for any in-flight lifecycle operation, then terminates the profile.
func (m *Manager) Stop(ctx context.Context, profileID string) error {
	inst, _ := m.instance(profileID, false)
	m.mu.Lock()
	inst.pendingStops++
	m.mu.Unlock()
	inst.lifecycle.Lock()
	defer inst.lifecycle.Unlock()
	defer func() {
		m.mu.Lock()
		inst.pendingStops--
		m.mu.Unlock()
	}()
	return m.stopLocked(ctx, inst)
}

func (m *Manager) stopLocked(ctx context.Context, inst *managedInstance) error {
	inst.invalidateRestart()
	id := inst.info.ProfileID
	handle := inst.handle
	if handle != nil {
		m.mu.Lock()
		inst.info.Status = StatusStopping
		m.mu.Unlock()
	}
	m.notifyReset(id)
	if handle != nil {
		if err := handle.Stop(ctx); err != nil {
			m.mu.Lock()
			inst.info.Status = StatusError
			inst.info.LastError = err.Error()
			m.mu.Unlock()
			return err
		}
	}
	m.mu.Lock()
	inst.handle = nil
	inst.info = stoppedInfo(id)
	m.mu.Unlock()
	m.logger.Info("profile stopped", "browser", id)
	return nil
}

// Restart stops then starts a profile with its latest configuration.
func (m *Manager) Restart(ctx context.Context, p store.Profile) (InstanceInfo, error) {
	inst, err := m.instance(p.ID, true)
	if err != nil {
		return InstanceInfo{}, err
	}
	inst.lifecycle.Lock()
	defer inst.lifecycle.Unlock()
	if err := m.stopLocked(ctx, inst); err != nil {
		return InstanceInfo{}, fmt.Errorf("stop profile %q before restart: %w", p.ID, err)
	}
	return m.startLocked(ctx, inst, p, false)
}

func (inst *managedInstance) invalidateRestart() {
	inst.generation++
	if inst.cancelRestart != nil {
		inst.cancelRestart()
		inst.cancelRestart = nil
	}
}

func stoppedInfo(profileID string) InstanceInfo {
	return InstanceInfo{ProfileID: profileID, Status: StatusStopped}
}

func (m *Manager) snapshot(profileID string) (InstanceInfo, ProcessHandle) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if inst := m.instances[profileID]; inst != nil {
		return inst.info, inst.handle
	}
	return stoppedInfo(profileID), nil
}

// Status returns the current InstanceInfo for profileID. Unknown profiles report StatusStopped.
func (m *Manager) Status(profileID string) InstanceInfo {
	info, handle := m.snapshot(profileID)
	return withVNCStatus(info, handle)
}

// GetRunning returns InstanceInfo if and only if profileID is currently running.
func (m *Manager) GetRunning(profileID string) (InstanceInfo, error) {
	info, handle := m.snapshot(profileID)
	if info.Status == StatusStarting {
		return InstanceInfo{}, ErrProfileStarting
	}
	if info.Status != StatusRunning || handle == nil {
		return InstanceInfo{}, ErrProfileNotRunning
	}
	return withVNCStatus(info, handle), nil
}

func withVNCStatus(info InstanceInfo, handle ProcessHandle) InstanceInfo {
	// Launcher's allocated port is not proof of readiness. Only a handle
	// that confirms current availability can advertise it to consumers.
	if vnc, ok := handle.(interface{ VNCStatus() (int, string) }); ok && info.Status == StatusRunning {
		info.VNCPort, info.VNCError = vnc.VNCStatus()
	}
	return info
}

// SampleMetrics returns live tab count and RSS memory usage for a running profile.
func (m *Manager) SampleMetrics(ctx context.Context, profileID string) Metrics {
	info, handle := m.snapshot(profileID)
	if info.Status != StatusRunning || handle == nil {
		return Metrics{}
	}
	return handle.Metrics(ctx)
}

// Shutdown prevents new launches, cancels pending restarts and stops all profiles.
func (m *Manager) Shutdown(ctx context.Context) {
	m.mu.Lock()
	m.close()
	ids := make([]string, 0, len(m.instances))
	for id := range m.instances {
		ids = append(ids, id)
	}
	m.mu.Unlock()

	var wg sync.WaitGroup
	for _, id := range ids {
		wg.Go(func() {
			if err := m.Stop(ctx, id); err != nil {
				m.logger.Warn("profile shutdown failed", "browser", id, "error", err)
			}
		})
	}
	wg.Wait()
}

func (m *Manager) watchProcess(inst *managedInstance, p store.Profile, gen uint64, handle ProcessHandle) {
	waitErr := handle.Wait()
	inst.lifecycle.Lock()
	if inst.generation != gen || m.shutdownCtx.Err() != nil {
		inst.lifecycle.Unlock()
		return
	}

	crash := "chrome exited unexpectedly"
	if waitErr != nil {
		crash += ": " + waitErr.Error()
	}
	m.mu.Lock()
	inst.info.Status = StatusError
	inst.info.LastError = crash
	m.mu.Unlock()
	m.notifyReset(p.ID)

	cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	err := handle.Stop(cleanupCtx)
	cancel()
	if err != nil {
		m.mu.Lock()
		inst.info.LastError = fmt.Sprintf("%s; clean up old process group: %v", crash, err)
		m.mu.Unlock()
		inst.lifecycle.Unlock()
		m.logger.Error("profile crash cleanup failed", "browser", p.ID, "error", err)
		return
	}
	m.mu.Lock()
	inst.handle = nil
	m.mu.Unlock()
	m.logger.Error("profile crashed", "browser", p.ID, "error", waitErr)
	if m.getProfile == nil && !p.Enabled {
		inst.lifecycle.Unlock()
		return
	}

	backoffCtx, cancelRestart := context.WithCancel(m.shutdownCtx)
	inst.cancelRestart = cancelRestart
	inst.lifecycle.Unlock()
	defer cancelRestart()
	timer := time.NewTimer(m.restartDelay)
	defer timer.Stop()
	select {
	case <-backoffCtx.Done():
		return
	case <-timer.C:
	}

	inst.lifecycle.Lock()
	defer inst.lifecycle.Unlock()
	if inst.generation != gen || backoffCtx.Err() != nil {
		return
	}
	restartCtx, stop := context.WithTimeout(m.shutdownCtx, 20*time.Second)
	defer stop()
	if _, err := m.startLocked(restartCtx, inst, p, true); err != nil {
		m.logger.Error("profile auto-restart failed", "browser", p.ID, "error", err)
	}
}

func (m *Manager) notifyReset(profileID string) {
	if m.onReset != nil {
		m.onReset(profileID)
	}
}
