package session

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/fengwk/chrome-hub/internal/wire"
)

const (
	activeMarker   = ".chrome-hub-active"
	deadlinePrefix = ".chrome-hub-delete-at-"
	isolatedPrefix = ".chrome-hub-isolated-"
)

var errUnownedWorkDir = errors.New("not a marked chrome-hub session directory")

type pendingDelete struct {
	state     *sessionState
	deleteAt  time.Time
	persisted bool
}

func (pd *pendingDelete) pinned() bool {
	return pd.state.inFlight > 0 || pd.state.readers > 0
}

func (m *Manager) retireLocked(key sessionKey, st *sessionState) {
	delete(m.sessions, key)
	pd := &pendingDelete{state: st, deleteAt: m.now().Add(m.cfg.WorkDirRetention)}
	m.pendingCleanup[key] = pd
	m.persistDeadlineLocked(key, pd)
}

// A rename records the deadline without a window in which the ownership
// marker is missing. Recovered active directories receive a deadline once.
func (m *Manager) persistDeadlineLocked(key sessionKey, pd *pendingDelete) {
	if pd.persisted {
		return
	}
	root := filepath.Dir(pd.state.workDir)
	marker := deadlineMarker(pd.deleteAt)
	if err := validateDirChain(root, 3, false); err != nil {
		m.logger.Warn("could not validate session workdir", "browser", key.browser, "session", key.name, "error", err)
		return
	}
	if found, _, err := inspectOwnedDir(root); err != nil || found != activeMarker {
		m.logger.Warn("could not verify active session marker", "browser", key.browser, "session", key.name, "error", err)
		return
	}
	if err := os.Rename(filepath.Join(root, activeMarker), filepath.Join(root, marker)); err != nil {
		m.logger.Warn("could not record session workdir deadline", "browser", key.browser, "session", key.name, "error", err)
		return
	}
	pd.persisted = true
}

func deadlineMarker(deadline time.Time) string {
	return deadlinePrefix + strconv.FormatInt(deadline.UnixNano(), 10)
}

// Do not follow symlinks in the checked components. For an absolute path,
// a negative levels checks every component up to the filesystem root.
func validateDirChain(path string, levels int, create bool) error {
	if levels == 0 || filepath.Dir(path) == path {
		return nil
	}
	if err := validateDirChain(filepath.Dir(path), levels-1, create); err != nil {
		return err
	}
	if create {
		if err := os.Mkdir(path, 0o755); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("not a directory: %s", path)
	}
	return nil
}

// A marked session root contains only its ownership marker and optional work.
// Unmarked legacy roots require separate validation at startup.
func inspectOwnedDir(root string) (marker string, deadline time.Time, err error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return "", time.Time{}, err
	}
	for _, e := range entries {
		name := e.Name()
		if name == "work" && e.IsDir() {
			continue
		}
		if marker != "" || !e.Type().IsRegular() {
			return "", time.Time{}, errUnownedWorkDir
		}
		if name != activeMarker {
			stamp, ok := strings.CutPrefix(name, deadlinePrefix)
			ns, parseErr := strconv.ParseInt(stamp, 10, 64)
			if !ok || parseErr != nil {
				return "", time.Time{}, errUnownedWorkDir
			}
			deadline = time.Unix(0, ns)
		}
		marker = name
	}
	if marker == "" {
		return "", time.Time{}, errUnownedWorkDir
	}
	return marker, deadline, nil
}

func (m *Manager) createWorkDir(key sessionKey) error {
	root := m.sessionRootDir(key.browser, key.name)
	browserDir := filepath.Dir(root)
	if err := validateDirChain(browserDir, 2, true); err != nil {
		return err
	}
	// Never adopt existing files, even if a previous discovery failed.
	if _, err := os.Lstat(root); !errors.Is(err, os.ErrNotExist) {
		if err != nil {
			return err
		}
		return fmt.Errorf("session directory already exists: %s", root)
	}
	stage, err := os.MkdirTemp(browserDir, isolatedPrefix)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(stage, activeMarker), nil, 0o600); err != nil {
		_ = os.Remove(stage)
		return err
	}
	// Until published, a partly initialized directory is also safe to reap.
	m.isolated[stage] = struct{}{}
	if err := os.Mkdir(filepath.Join(stage, "work"), 0o755); err != nil {
		return err
	}
	if err := os.Rename(stage, root); err != nil {
		return err
	}
	delete(m.isolated, stage)
	return nil
}

// isolateLocked is the only transition that releases a retained live path.
// It does not queue that path for deletion: only the new, unique name is used.
func (m *Manager) isolateLocked(key sessionKey) error {
	root := m.sessionRootDir(key.browser, key.name)
	if err := validateDirChain(root, 3, false); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			delete(m.pendingCleanup, key)
			return nil
		}
		return err
	}
	if _, _, err := inspectOwnedDir(root); err != nil {
		return err
	}
	dir := filepath.Join(filepath.Dir(root), isolatedPrefix+rand.Text())
	if err := os.Rename(root, dir); err != nil {
		return err
	}
	m.isolated[dir] = struct{}{}
	delete(m.pendingCleanup, key)
	return nil
}

func (m *Manager) recoverCleanup() {
	sessions := filepath.Join(m.cfg.DataDir, "sessions")
	if err := validateDirChain(sessions, 1, false); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			m.logger.Warn("could not scan session workdirs", "error", err)
		}
		return
	}
	absSessions, absErr := filepath.Abs(sessions)
	allowLegacy := m.profiles != nil && absErr == nil && validateDirChain(absSessions, -1, false) == nil
	legacyDeadline := m.now().Add(m.cfg.WorkDirRetention)
	for _, browser := range m.cleanupEntries(sessions) {
		if !browser.IsDir() || wire.ValidateIdentifier("browser", browser.Name()) != nil {
			continue
		}
		knownProfile := sync.OnceValue(func() bool {
			p, err := m.profiles.GetProfile(context.Background(), browser.Name())
			return err == nil && p.ID == browser.Name()
		})
		for _, entry := range m.cleanupEntries(filepath.Join(sessions, browser.Name())) {
			if !entry.IsDir() {
				continue
			}
			key := sessionKey{browser: browser.Name(), name: entry.Name()}
			isolated := strings.HasPrefix(key.name, isolatedPrefix)
			if !isolated && wire.ValidateIdentifier("session", key.name) != nil {
				continue
			}
			root := m.sessionRootDir(key.browser, key.name)
			marker, deadline, err := inspectOwnedDir(root)
			if errors.Is(err, errUnownedWorkDir) && !isolated && allowLegacy && knownProfile() && isLegacyWorkDir(root) {
				deadline = legacyDeadline
				marker = deadlineMarker(deadline)
				err = createLegacyMarker(root, marker)
			}
			if err != nil {
				if !errors.Is(err, errUnownedWorkDir) {
					m.logger.Warn("could not recover session workdir", "error", err)
				}
				continue
			}
			if isolated {
				m.isolated[root] = struct{}{}
			} else {
				pd := &pendingDelete{
					state:     &sessionState{workDir: m.sessionWorkDir(key.browser, key.name)},
					deleteAt:  deadline,
					persisted: marker != activeMarker,
				}
				if !pd.persisted {
					pd.deleteAt = m.now().Add(m.cfg.WorkDirRetention)
					m.persistDeadlineLocked(key, pd)
				}
				m.pendingCleanup[key] = pd
			}
		}
	}
}

func isLegacyWorkDir(root string) bool {
	absRoot, err := filepath.Abs(root)
	if err != nil || validateDirChain(absRoot, -1, false) != nil {
		return false
	}
	entries, err := os.ReadDir(absRoot)
	return err == nil && len(entries) == 1 && entries[0].Name() == "work" && entries[0].IsDir()
}

func createLegacyMarker(root, marker string) error {
	f, err := os.OpenFile(filepath.Join(root, marker), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	return f.Close()
}

func (m *Manager) cleanupEntries(dir string) []os.DirEntry {
	entries, err := os.ReadDir(dir)
	if err != nil {
		m.logger.Warn("could not scan session workdirs", "error", err)
	}
	return entries
}

func (m *Manager) removeIsolated(dirs map[string]struct{}) {
	for dir := range dirs {
		if err := removeIsolatedDir(dir); err != nil && !errors.Is(err, os.ErrNotExist) {
			m.logger.Warn("could not remove isolated session workdir", "error", err)
			m.mu.Lock()
			m.isolated[dir] = struct{}{}
			m.mu.Unlock()
		}
	}
}

func removeIsolatedDir(dir string) error {
	if err := validateDirChain(dir, 3, false); err != nil {
		return err
	}
	marker, _, err := inspectOwnedDir(dir)
	if errors.Is(err, errUnownedWorkDir) {
		// A previous attempt may already have removed the marker. Never
		// recurse without it; removing an empty quarantine dir is enough.
		return os.Remove(dir)
	}
	if err != nil {
		return err
	}
	// Retain the marker until recursive removal succeeds so failures can
	// be retried even after a service restart.
	if err := os.RemoveAll(filepath.Join(dir, "work")); err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(dir, marker)); err != nil {
		return err
	}
	return os.Remove(dir)
}
