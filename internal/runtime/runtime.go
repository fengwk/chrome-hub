package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/fengwk/chrome-hub/internal/store"
)

// Profile runtime lifecycle states.
const (
	StatusStopped  = "stopped"
	StatusStarting = "starting"
	StatusRunning  = "running"
	StatusError    = "error"

	defaultScreenWidth  = 1920
	defaultScreenHeight = 1080
)

// Sentinel errors returned by Manager.
var (
	ErrProfileNotRunning = errors.New("profile is not running")
	ErrProfileStarting   = errors.New("profile is starting")
)

// InstanceInfo is a read-only runtime snapshot exposed to session and API layers.
type InstanceInfo struct {
	ProfileID         string
	Status            string
	CDPPort           int
	VNCPort           int
	Display           string
	ChromeUserDataDir string
	ChromeUseHome     string
	SocketDir         string
	TmpDir            string
	AppliedProxy      string
	LastError         string
}

// Metrics holds live resource telemetry sampled for one running profile.
type Metrics struct {
	Tabs     int
	MemoryMB int
}

// ProcessHandle abstracts a running profile process group so runtime lifecycle
// logic can be unit-tested without launching real Xvfb/Chrome processes.
type ProcessHandle interface {
	Wait() error
	Stop(ctx context.Context) error
	Metrics(ctx context.Context) Metrics
}

// LaunchSpec captures all resolved paths, ports, and arguments for one profile launch.
type LaunchSpec struct {
	Profile           store.Profile
	EffectiveProxy    string
	ScreenWidth       int
	ScreenHeight      int
	CDPPort           int
	VNCPort           int
	Display           string
	ChromeUserDataDir string
	ChromeUseHome     string
	SocketDir         string
	TmpDir            string
	LogDir            string
	Env               []string
}

// Launcher starts a profile process group from a LaunchSpec.
type Launcher interface {
	Launch(ctx context.Context, spec LaunchSpec) (ProcessHandle, error)
}

// BuildChildEnv constructs a strict allowlisted environment for Chrome, Xvfb,
// x11vnc, and chrome-use subprocesses. Parent os.Environ() is never inherited so
// server secrets (e.g. CHROME_HUB_ADMIN_KEY) cannot leak to child processes.
func BuildChildEnv(display, home, socketDir, tmpDir string) []string {
	env := []string{
		"PATH=/usr/local/bin:/usr/bin:/bin",
		"LANG=C.UTF-8",
		"HOME=" + home,
		"TMPDIR=" + tmpDir,
		"AGENT_BROWSER_SOCKET_DIR=" + socketDir,
		"AGENT_BROWSER_SESSION_GC_TTL_SECS=600",
		"CHROME_USE_NO_UPDATE_CHECK=1",
		"USE_NO_AUTOUPDATE=1",
		"CHROME_USE_AUTO_UPGRADE=0",
		"AGENT_BROWSER_SITES_NO_AUTO_UPDATE=1",
	}
	if display != "" {
		env = append(env, "DISPLAY="+display)
	}
	return env
}

// CleanStaleSingletonFiles removes leftover Chrome profile lock files when no
// Chrome process is running for that profile (e.g. after container SIGKILL).
func CleanStaleSingletonFiles(chromeUserDataDir string) error {
	for _, name := range []string{"SingletonLock", "SingletonCookie", "SingletonSocket"} {
		p := filepath.Join(chromeUserDataDir, name)
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove stale %s: %w", name, err)
		}
	}
	return nil
}

// ShortSocketDir derives a compact per-profile socket directory under baseDir
// to stay well beneath the 103-byte Unix sun_path limit.
func ShortSocketDir(baseDir, profileID string) string {
	sum := sha256.Sum256([]byte(profileID))
	return filepath.Join(baseDir, hex.EncodeToString(sum[:4]))
}

// Manager coordinates lifecycle, auto-restart, and telemetry for all profiles.
type Manager struct {
	dataDir        string
	socketRoot     string
	launcher       Launcher
	logger         *slog.Logger
	onReset        func(profileID string)
	defaultProxyFn func(ctx context.Context) string
	screenWidth    int
	screenHeight   int
	restartDelay   time.Duration

	mu          sync.Mutex
	instances   map[string]*managedInstance
	nextDisplay int
	closed      bool
}

type managedInstance struct {
	profile    store.Profile
	info       InstanceInfo
	handle     ProcessHandle
	stopping   bool
	generation uint64
}

// ManagerOption customizes Manager construction.
type ManagerOption func(*Manager)

// WithLauncher overrides the OS process launcher (primarily for tests).
func WithLauncher(l Launcher) ManagerOption {
	return func(m *Manager) { m.launcher = l }
}

// WithOnProfileReset registers a callback invoked whenever a profile stops,
// restarts, or crashes so the session layer can drop stale sessions.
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
	m := &Manager{
		dataDir:      dataDir,
		socketRoot:   socketRoot,
		launcher:     &OSLauncher{ChromeBinary: "google-chrome-stable"},
		logger:       logger,
		screenWidth:  defaultScreenWidth,
		screenHeight: defaultScreenHeight,
		restartDelay: 3 * time.Second,
		instances:    make(map[string]*managedInstance),
		nextDisplay:  100,
	}
	for _, opt := range opts {
		opt(m)
	}
	return m
}

// Start launches the Chrome/Xvfb process group for p if not already running.
func (m *Manager) Start(ctx context.Context, p store.Profile) (InstanceInfo, error) {
	defaultProxy := ""
	if m.defaultProxyFn != nil {
		defaultProxy = m.defaultProxyFn(ctx)
	}
	effectiveProxy := store.ResolveEffectiveProxy(p.Proxy, defaultProxy)

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return InstanceInfo{}, errors.New("runtime manager is closed")
	}
	if inst, ok := m.instances[p.ID]; ok {
		if inst.info.Status == StatusRunning {
			info := inst.info
			m.mu.Unlock()
			return info, nil
		}
		if inst.info.Status == StatusStarting {
			m.mu.Unlock()
			return InstanceInfo{}, ErrProfileStarting
		}
	}

	spec, err := m.prepareSpecLocked(p, effectiveProxy)
	if err != nil {
		m.mu.Unlock()
		return InstanceInfo{}, err
	}

	inst := &managedInstance{
		profile: p,
		info: InstanceInfo{
			ProfileID:         p.ID,
			Status:            StatusStarting,
			CDPPort:           spec.CDPPort,
			VNCPort:           spec.VNCPort,
			Display:           spec.Display,
			ChromeUserDataDir: spec.ChromeUserDataDir,
			ChromeUseHome:     spec.ChromeUseHome,
			SocketDir:         spec.SocketDir,
			TmpDir:            spec.TmpDir,
			AppliedProxy:      effectiveProxy,
		},
		generation: m.nextGenerationLocked(p.ID),
	}
	m.instances[p.ID] = inst
	gen := inst.generation
	m.mu.Unlock()

	handle, err := m.launcher.Launch(ctx, spec)
	if err != nil {
		m.mu.Lock()
		if cur, ok := m.instances[p.ID]; ok && cur.generation == gen {
			cur.info.Status = StatusError
			cur.info.AppliedProxy = ""
			cur.info.LastError = err.Error()
		}
		m.mu.Unlock()
		return InstanceInfo{}, fmt.Errorf("launch profile %q: %w", p.ID, err)
	}

	m.mu.Lock()
	cur, ok := m.instances[p.ID]
	if !ok || cur.generation != gen || cur.stopping || m.closed {
		m.mu.Unlock()
		stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = handle.Stop(stopCtx)
		cancel()
		return InstanceInfo{}, errors.New("profile start cancelled")
	}
	cur.handle = handle
	cur.info.Status = StatusRunning
	cur.info.LastError = ""
	info := cur.info
	m.mu.Unlock()

	m.logger.Info("profile started", "browser", p.ID, "cdp_port", info.CDPPort, "vnc_port", info.VNCPort, "display", info.Display)
	go m.watchProcess(p.ID, gen, handle)
	return info, nil
}

// Stop gracefully terminates a running profile and triggers session reset.
func (m *Manager) Stop(ctx context.Context, profileID string) error {
	m.mu.Lock()
	inst, ok := m.instances[profileID]
	if !ok || inst.handle == nil {
		if ok {
			inst.info.Status = StatusStopped
			inst.info.AppliedProxy = ""
			inst.info.LastError = ""
			inst.stopping = true
		}
		m.mu.Unlock()
		m.notifyReset(profileID)
		return nil
	}
	inst.stopping = true
	handle := inst.handle
	inst.handle = nil
	inst.info.Status = StatusStopped
	inst.info.AppliedProxy = ""
	inst.info.LastError = ""
	m.mu.Unlock()

	m.notifyReset(profileID)
	err := handle.Stop(ctx)
	m.logger.Info("profile stopped", "browser", profileID)
	return err
}

// Restart stops then starts a profile with its latest configuration.
func (m *Manager) Restart(ctx context.Context, p store.Profile) (InstanceInfo, error) {
	if err := m.Stop(ctx, p.ID); err != nil {
		m.logger.Warn("profile stop during restart returned error", "browser", p.ID, "error", err)
	}
	return m.Start(ctx, p)
}

// Status returns the current InstanceInfo for profileID. Unknown profiles report StatusStopped.
func (m *Manager) Status(profileID string) InstanceInfo {
	m.mu.Lock()
	defer m.mu.Unlock()
	if inst, ok := m.instances[profileID]; ok {
		return inst.info
	}
	return InstanceInfo{
		ProfileID: profileID,
		Status:    StatusStopped,
	}
}

// GetRunning returns InstanceInfo if and only if profileID is currently running.
func (m *Manager) GetRunning(profileID string) (InstanceInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	inst, ok := m.instances[profileID]
	if !ok || inst.info.Status != StatusRunning || inst.handle == nil {
		if ok && inst.info.Status == StatusStarting {
			return InstanceInfo{}, ErrProfileStarting
		}
		return InstanceInfo{}, ErrProfileNotRunning
	}
	return inst.info, nil
}

// SampleMetrics returns live tab count and RSS memory usage for a running profile.
func (m *Manager) SampleMetrics(ctx context.Context, profileID string) Metrics {
	m.mu.Lock()
	inst, ok := m.instances[profileID]
	var handle ProcessHandle
	if ok && inst.info.Status == StatusRunning {
		handle = inst.handle
	}
	m.mu.Unlock()
	if handle == nil {
		return Metrics{}
	}
	return handle.Metrics(ctx)
}

// Shutdown stops all running profiles cleanly.
func (m *Manager) Shutdown(ctx context.Context) {
	m.mu.Lock()
	m.closed = true
	ids := make([]string, 0, len(m.instances))
	for id := range m.instances {
		ids = append(ids, id)
	}
	m.mu.Unlock()

	var wg sync.WaitGroup
	for _, id := range ids {
		wg.Add(1)
		go func(profileID string) {
			defer wg.Done()
			_ = m.Stop(ctx, profileID)
		}(id)
	}
	wg.Wait()
}

func (m *Manager) watchProcess(profileID string, gen uint64, handle ProcessHandle) {
	waitErr := handle.Wait()

	m.mu.Lock()
	inst, ok := m.instances[profileID]
	if !ok || inst.generation != gen || inst.stopping || m.closed {
		m.mu.Unlock()
		return
	}
	profile := inst.profile
	inst.handle = nil
	inst.info.Status = StatusError
	if waitErr != nil {
		inst.info.LastError = fmt.Sprintf("chrome exited unexpectedly: %v", waitErr)
	} else {
		inst.info.LastError = "chrome exited unexpectedly"
	}
	delay := m.restartDelay
	m.mu.Unlock()

	m.logger.Error("profile crashed; scheduling auto-restart", "browser", profileID, "error", waitErr)
	m.notifyReset(profileID)

	if !profile.Enabled {
		return
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	<-timer.C

	m.mu.Lock()
	cur, exists := m.instances[profileID]
	shouldRestart := !m.closed && exists && cur.generation == gen && !cur.stopping && cur.profile.Enabled
	m.mu.Unlock()
	if !shouldRestart {
		return
	}

	restartCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if _, err := m.Start(restartCtx, profile); err != nil {
		m.logger.Error("profile auto-restart failed", "browser", profileID, "error", err)
	}
}

func (m *Manager) notifyReset(profileID string) {
	if m.onReset != nil {
		m.onReset(profileID)
	}
}

func (m *Manager) nextGenerationLocked(profileID string) uint64 {
	if inst, ok := m.instances[profileID]; ok {
		return inst.generation + 1
	}
	return 1
}

func (m *Manager) prepareSpecLocked(p store.Profile, effectiveProxy string) (LaunchSpec, error) {
	profileRoot := filepath.Join(m.dataDir, "profiles", p.ID)
	chromeDir := filepath.Join(profileRoot, "chrome")
	cuHome := filepath.Join(profileRoot, "cu-home")
	logDir := filepath.Join(profileRoot, "logs")
	tmpDir := filepath.Join(profileRoot, "tmp")
	sockDir := ShortSocketDir(m.socketRoot, p.ID)

	for _, dir := range []string{chromeDir, cuHome, logDir, tmpDir, sockDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return LaunchSpec{}, fmt.Errorf("create dir %s: %w", dir, err)
		}
	}
	if err := CleanStaleSingletonFiles(chromeDir); err != nil {
		return LaunchSpec{}, err
	}

	cdpPort, err := pickFreeLoopbackPort()
	if err != nil {
		return LaunchSpec{}, fmt.Errorf("allocate CDP port: %w", err)
	}
	vncPort, err := pickFreeLoopbackPort()
	if err != nil {
		return LaunchSpec{}, fmt.Errorf("allocate VNC port: %w", err)
	}
	displayNum := m.nextDisplay
	m.nextDisplay++
	display := fmt.Sprintf(":%d", displayNum)

	return LaunchSpec{
		Profile:           p,
		EffectiveProxy:    effectiveProxy,
		ScreenWidth:       m.screenWidth,
		ScreenHeight:      m.screenHeight,
		CDPPort:           cdpPort,
		VNCPort:           vncPort,
		Display:           display,
		ChromeUserDataDir: chromeDir,
		ChromeUseHome:     cuHome,
		SocketDir:         sockDir,
		TmpDir:            tmpDir,
		LogDir:            logDir,
		Env:               BuildChildEnv(display, cuHome, sockDir, tmpDir),
	}, nil
}

func pickFreeLoopbackPort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer ln.Close()
	addr, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		return 0, errors.New("unexpected listener address type")
	}
	return addr.Port, nil
}

// OSLauncher starts real Xvfb + openbox + x11vnc + Google Chrome processes.
type OSLauncher struct {
	ChromeBinary string
	XvfbBinary   string
	OpenboxBin   string
	X11VNCBinary string
}

type osProcessGroup struct {
	cdpPort int
	chrome  *exec.Cmd
	aux     []*exec.Cmd
	files   []*os.File
	done    chan error
	stopMu  sync.Mutex
	stopped bool
}

// Launch starts the Xvfb, openbox, x11vnc, and Chrome processes and waits for CDP readiness.
func (l *OSLauncher) Launch(ctx context.Context, spec LaunchSpec) (ProcessHandle, error) {
	chromeBin := firstOr(l.ChromeBinary, "google-chrome-stable")
	xvfbBin := firstOr(l.XvfbBinary, "Xvfb")
	openboxBin := firstOr(l.OpenboxBin, "openbox")
	vncBin := firstOr(l.X11VNCBinary, "x11vnc")

	pg := &osProcessGroup{
		cdpPort: spec.CDPPort,
		done:    make(chan error, 1),
	}
	cleanupOnErr := func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = pg.Stop(stopCtx)
	}

	screenW := spec.ScreenWidth
	screenH := spec.ScreenHeight
	if screenW <= 0 || screenH <= 0 {
		screenW = defaultScreenWidth
		screenH = defaultScreenHeight
	}

	// 1. Xvfb
	xvfbCmd, err := pg.startSubprocess(spec.LogDir, "xvfb.log", spec.Env, xvfbBin,
		spec.Display, "-screen", "0", fmt.Sprintf("%dx%dx24", screenW, screenH), "-ac", "+extension", "GLX", "+render", "-noreset")
	if err != nil {
		cleanupOnErr()
		return nil, fmt.Errorf("start Xvfb: %w", err)
	}
	pg.aux = append(pg.aux, xvfbCmd)
	time.Sleep(350 * time.Millisecond)

	// 2. openbox (best effort window manager)
	if obCmd, obErr := pg.startSubprocess(spec.LogDir, "openbox.log", spec.Env, openboxBin); obErr == nil {
		pg.aux = append(pg.aux, obCmd)
		time.Sleep(150 * time.Millisecond)
	}

	// 3. x11vnc bound strictly to loopback
	if vncCmd, vncErr := pg.startSubprocess(spec.LogDir, "x11vnc.log", spec.Env, vncBin,
		"-display", spec.Display,
		"-localhost",
		"-rfbport", strconv.Itoa(spec.VNCPort),
		"-forever", "-shared", "-nopw", "-noxdamage",
	); vncErr == nil {
		pg.aux = append(pg.aux, vncCmd)
	}

	// 4. Google Chrome (headed, real sandbox, no --no-sandbox / --enable-automation / swiftshader)
	chromeArgs := []string{
		"--user-data-dir=" + spec.ChromeUserDataDir,
		"--remote-debugging-address=127.0.0.1",
		fmt.Sprintf("--remote-debugging-port=%d", spec.CDPPort),
		"--no-first-run",
		"--no-default-browser-check",
		"--disable-background-networking",
		fmt.Sprintf("--window-size=%d,%d", screenW, screenH),
		"--window-position=0,0",
		"--start-maximized",
	}
	proxyServer := strings.TrimSpace(spec.EffectiveProxy)
	if proxyServer == "" {
		proxyServer = store.ResolveEffectiveProxy(spec.Profile.Proxy, "")
	}
	if proxyServer != "" {
		chromeArgs = append(chromeArgs,
			"--proxy-server="+proxyServer,
			"--proxy-bypass-list=127.0.0.1;localhost",
		)
	}
	chromeArgs = append(chromeArgs, "about:blank")

	chromeCmd, err := pg.startSubprocess(spec.LogDir, "chrome.log", spec.Env, chromeBin, chromeArgs...)
	if err != nil {
		cleanupOnErr()
		return nil, fmt.Errorf("start Chrome: %w", err)
	}
	pg.chrome = chromeCmd

	go func() {
		pg.done <- chromeCmd.Wait()
		close(pg.done)
	}()

	if err := waitForCDPReady(ctx, spec.CDPPort, pg.done); err != nil {
		cleanupOnErr()
		return nil, err
	}
	return pg, nil
}

func (pg *osProcessGroup) startSubprocess(logDir, logFile string, env []string, bin string, args ...string) (*exec.Cmd, error) {
	f, err := os.OpenFile(filepath.Join(logDir, logFile), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(bin, args...)
	cmd.Env = env
	cmd.Stdout = f
	cmd.Stderr = f
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		_ = f.Close()
		return nil, err
	}
	pg.files = append(pg.files, f)
	return cmd, nil
}

func (pg *osProcessGroup) Wait() error {
	return <-pg.done
}

func (pg *osProcessGroup) Stop(ctx context.Context) error {
	pg.stopMu.Lock()
	if pg.stopped {
		pg.stopMu.Unlock()
		return nil
	}
	pg.stopped = true
	pg.stopMu.Unlock()

	// Graceful Chrome shutdown first so cookies flush to disk (up to 5s).
	if pg.chrome != nil && pg.chrome.Process != nil {
		_ = pg.chrome.Process.Signal(syscall.SIGTERM)
		grace := 5 * time.Second
		if deadline, ok := ctx.Deadline(); ok {
			if rem := time.Until(deadline); rem < grace && rem > 0 {
				grace = rem
			}
		}
		timer := time.NewTimer(grace)
		select {
		case <-pg.done:
		case <-timer.C:
			_ = syscall.Kill(-pg.chrome.Process.Pid, syscall.SIGKILL)
			<-pg.done
		}
		timer.Stop()
	}

	// Terminate auxiliary processes (Xvfb, openbox, x11vnc) by process group.
	for _, cmd := range pg.aux {
		if cmd != nil && cmd.Process != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
		}
	}
	time.Sleep(150 * time.Millisecond)
	for _, cmd := range pg.aux {
		if cmd != nil && cmd.Process != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			_, _ = cmd.Process.Wait()
		}
	}
	for _, f := range pg.files {
		_ = f.Close()
	}
	return nil
}

func (pg *osProcessGroup) Metrics(ctx context.Context) Metrics {
	var m Metrics
	reqCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/json/list", pg.cdpPort), nil)
	if err == nil {
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			defer resp.Body.Close()
			var targets []struct {
				Type string `json:"type"`
			}
			if json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&targets) == nil {
				for _, t := range targets {
					if t.Type == "page" {
						m.Tabs++
					}
				}
			}
		}
	}

	if pg.chrome != nil && pg.chrome.Process != nil {
		m.MemoryMB = sumProcessGroupRSSMB(pg.chrome.Process.Pid)
	}
	return m
}

func waitForCDPReady(ctx context.Context, port int, done <-chan error) error {
	deadline := time.Now().Add(15 * time.Second)
	endpoint := fmt.Sprintf("http://127.0.0.1:%d/json/version", port)
	client := &http.Client{Timeout: 500 * time.Millisecond}

	for time.Now().Before(deadline) {
		select {
		case err := <-done:
			return fmt.Errorf("chrome exited before CDP became ready: %v", err)
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		resp, err := client.Do(req)
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	return fmt.Errorf("timed out waiting for Chrome CDP on 127.0.0.1:%d", port)
}

// sumProcessGroupRSSMB sums proportional memory (Pss from smaps_rollup, falling
// back to VmRSS from status) across all Linux processes belonging to pgid so
// shared Chrome binary pages are not multiply counted across helper processes.
func sumProcessGroupRSSMB(pgid int) int {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return 0
	}
	var totalKB int64
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid <= 0 {
			continue
		}
		if p, err := syscall.Getpgid(pid); err != nil || p != pgid {
			continue
		}
		if kb, ok := readProcKB(filepath.Join("/proc", entry.Name(), "smaps_rollup"), "Pss:"); ok {
			totalKB += kb
			continue
		}
		if kb, ok := readProcKB(filepath.Join("/proc", entry.Name(), "status"), "VmRSS:"); ok {
			totalKB += kb
		}
	}
	return int(totalKB / 1024)
}

func readProcKB(path, prefix string) (int64, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, prefix) {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				if kb, err := strconv.ParseInt(fields[1], 10, 64); err == nil {
					return kb, true
				}
			}
			break
		}
	}
	return 0, false
}

func firstOr(v, fallback string) string {
	if strings.TrimSpace(v) != "" {
		return v
	}
	return fallback
}
