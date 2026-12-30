package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"

	"github.com/fengwk/chrome-hub/internal/store"
)

// Profile runtime lifecycle states.
const (
	StatusStopped  = "stopped"
	StatusStarting = "starting"
	StatusRunning  = "running"
	StatusStopping = "stopping"
	StatusError    = "error"

	defaultScreenWidth  = 1920
	defaultScreenHeight = 1080
)

// Sentinel errors returned by Manager.
var (
	ErrProfileNotRunning = errors.New("profile is not running")
	ErrProfileStarting   = errors.New("profile is starting")
	ErrProfileBusy       = errors.New("profile lifecycle operation is in progress")
)

// InstanceInfo is a read-only runtime snapshot exposed to session and API layers.
type InstanceInfo struct {
	ProfileID         string
	Status            string
	CDPPort           int
	VNCPort           int
	VNCError          string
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
// Stop is idempotent, including after Wait reports an unexpected Chrome exit.
// A failed Stop can be retried; a successful Stop confirms the group is gone.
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

// Launcher starts a profile process group from a LaunchSpec. On failure it may
// return a handle alongside the error if cleanup is incomplete and must be retried.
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

func (m *Manager) prepareSpec(p store.Profile, effectiveProxy string) (LaunchSpec, error) {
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

	cdp, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		return LaunchSpec{}, fmt.Errorf("allocate CDP port: %w", err)
	}
	defer cdp.Close()
	cdpPort := cdp.Addr().(*net.TCPAddr).Port
	vncPort := 0
	if vnc, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)}); err == nil {
		defer vnc.Close()
		vncPort = vnc.Addr().(*net.TCPAddr).Port
	}
	m.mu.Lock()
	displayNum := m.nextDisplay
	m.nextDisplay++
	m.mu.Unlock()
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
