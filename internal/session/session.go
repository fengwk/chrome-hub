package session

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/fengwk/chrome-hub/internal/argspec"
	"github.com/fengwk/chrome-hub/internal/guard"
	"github.com/fengwk/chrome-hub/internal/runtime"
	"github.com/fengwk/chrome-hub/internal/store"
	"github.com/fengwk/chrome-hub/internal/wire"
)

const (
	defaultKeepaliveInterval = 10 * time.Second
	defaultWorkDirRetention  = 10 * time.Minute
	defaultReapInterval      = 30 * time.Second
	closeCommandTimeout      = 15 * time.Second
)

// Error wraps an HTTP status and a chrome-use structured ErrorEnvelope.
type Error struct {
	HTTPStatus int
	Envelope   wire.ErrorEnvelope
}

func (e *Error) Error() string {
	return e.Envelope.Error
}

func newError(status int, code, message string, retryable bool) *Error {
	return &Error{
		HTTPStatus: status,
		Envelope:   wire.NewError(code, message, retryable),
	}
}

// RuntimeProvider is the minimal runtime interface needed by Manager.
type RuntimeProvider interface {
	GetRunning(profileID string) (runtime.InstanceInfo, error)
}

// ProfileLimitLookup is the minimal persistence interface needed by Manager.
type ProfileLimitLookup interface {
	GetProfile(ctx context.Context, id string) (store.Profile, error)
}

// Config configures session capacity, quotas, and timers.
type Config struct {
	DataDir            string
	DefaultMaxSessions int
	IdleTTL            time.Duration
	WorkDirRetention   time.Duration
	KeepaliveInterval  time.Duration
	ReapInterval       time.Duration
	MaxOutputBytes     int
	QuotaBytes         int64
	ChromeUseBinary    string
}

// ExecOutcome reports non-sensitive audit telemetry for one exec call.
type ExecOutcome struct {
	Command  string
	ExitCode int
	Duration time.Duration
	Started  bool
}

type sessionKey struct {
	browser string
	name    string
}

type sessionState struct {
	execMu     sync.Mutex // Covers both snapshots and the command; never acquired under Manager.mu.
	browser    string
	name       string
	workDir    string
	instance   runtime.InstanceInfo
	lastActive time.Time
	inFlight   int
	readers    int // Downloads pin the path only until they have an open file.
	closing    bool
}

// Manager owns in-memory session state, per-profile download locks, workdirs,
// and idle TTL reaping.
type Manager struct {
	cfg      Config
	runtime  RuntimeProvider
	profiles ProfileLimitLookup
	runner   CommandRunner
	logger   *slog.Logger
	now      func() time.Time

	baseCtx    context.Context
	baseCancel context.CancelFunc
	wg         sync.WaitGroup

	mu             sync.Mutex
	sessions       map[sessionKey]*sessionState
	pendingCleanup map[sessionKey]*pendingDelete
	isolated       map[string]struct{}
	downloadLocks  map[string]*sync.Mutex
	closed         bool
}

// ManagerOption customizes Manager behavior (mainly for tests).
type ManagerOption func(*Manager)

// WithRunner overrides the subprocess runner.
func WithRunner(r CommandRunner) ManagerOption {
	return func(m *Manager) { m.runner = r }
}

// WithClock overrides the clock source.
func WithClock(fn func() time.Time) ManagerOption {
	return func(m *Manager) { m.now = fn }
}

// NewManager creates a Manager and starts its background idle/cleanup reaper.
func NewManager(cfg Config, rt RuntimeProvider, profiles ProfileLimitLookup, logger *slog.Logger, opts ...ManagerOption) *Manager {
	if logger == nil {
		logger = slog.New(slog.NewJSONHandler(io.Discard, nil))
	}
	if cfg.DefaultMaxSessions <= 0 {
		cfg.DefaultMaxSessions = 4
	}
	if cfg.IdleTTL <= 0 {
		cfg.IdleTTL = 30 * time.Minute
	}
	if cfg.WorkDirRetention <= 0 {
		cfg.WorkDirRetention = defaultWorkDirRetention
	}
	if cfg.KeepaliveInterval <= 0 {
		cfg.KeepaliveInterval = defaultKeepaliveInterval
	}
	if cfg.ReapInterval <= 0 {
		cfg.ReapInterval = defaultReapInterval
	}
	if cfg.MaxOutputBytes <= 0 {
		cfg.MaxOutputBytes = 8 * 1024 * 1024
	}
	if cfg.QuotaBytes <= 0 {
		cfg.QuotaBytes = 2 * 1024 * 1024 * 1024
	}

	baseCtx, baseCancel := context.WithCancel(context.Background())
	m := &Manager{
		cfg:            cfg,
		runtime:        rt,
		profiles:       profiles,
		runner:         &OSCommandRunner{Binary: cfg.ChromeUseBinary},
		logger:         logger,
		now:            func() time.Time { return time.Now().UTC() },
		baseCtx:        baseCtx,
		baseCancel:     baseCancel,
		sessions:       make(map[sessionKey]*sessionState),
		pendingCleanup: make(map[sessionKey]*pendingDelete),
		isolated:       make(map[string]struct{}),
		downloadLocks:  make(map[string]*sync.Mutex),
	}
	for _, opt := range opts {
		opt(m)
	}

	m.recoverCleanup()
	m.wg.Add(1)
	go m.reapLoop()
	return m
}

// Close stops the reaper and waits for in-flight background work to wind down.
func (m *Manager) Close() {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.closed = true
	m.mu.Unlock()

	m.baseCancel()
	m.wg.Wait()
}

// Exec validates argv, acquires or creates a session, executes chrome-use in
// the session workdir, and streams keepalive + terminal result events to onEvent.
// Client disconnect (reqCtx cancellation or onEvent error) stops streaming without
// killing the already-started command.
func (m *Manager) Exec(
	reqCtx context.Context,
	browser, sessionName string,
	req wire.ExecRequest,
	onEvent func(wire.ExecEvent) error,
) (ExecOutcome, error) {
	start := time.Now()
	cmdName := argspec.CommandName(req.Argv)
	outcome := ExecOutcome{Command: cmdName}

	if err := wire.ValidateIdentifier("browser", browser); err != nil {
		return outcome, newError(http.StatusBadRequest, wire.CodeInvalidRequest, err.Error(), false)
	}
	if err := wire.ValidateIdentifier("session", sessionName); err != nil {
		return outcome, newError(http.StatusBadRequest, wire.CodeInvalidRequest, err.Error(), false)
	}
	if envErr := guard.ValidateExecArgv(req.Argv); envErr != nil {
		return outcome, &Error{HTTPStatus: http.StatusBadRequest, Envelope: *envErr}
	}

	var stdinBytes []byte
	if req.Stdin != "" {
		decoded, err := base64.StdEncoding.DecodeString(req.Stdin)
		if err != nil {
			return outcome, newError(http.StatusBadRequest, wire.CodeInvalidRequest, fmt.Sprintf("invalid base64 stdin: %v", err), false)
		}
		stdinBytes = decoded
	}

	maxSessions, sErr := m.resolveProfileLimit(reqCtx, browser)
	if sErr != nil {
		return outcome, sErr
	}

	closing := cmdName == "close" || cmdName == "done"
	st, created, sErr := m.acquireSession(browser, sessionName, maxSessions, closing)
	if sErr != nil {
		return outcome, sErr
	}

	releasePreFlight := func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		st.inFlight--
		st.closing = false
		if created && st.inFlight == 0 {
			key := sessionKey{browser: browser, name: sessionName}
			if m.sessions[key] == st {
				m.retireLocked(key, st)
			}
		}
	}

	if envErr := guard.ValidateWorkDirPaths(st.workDir, req.Argv); envErr != nil {
		releasePreFlight()
		return outcome, &Error{HTTPStatus: http.StatusBadRequest, Envelope: *envErr}
	}
	if dirErr := ensureOutputParentDirs(st.workDir, req.Argv); dirErr != nil {
		releasePreFlight()
		return outcome, dirErr
	}
	if used := dirSizeBytes(st.workDir); used > m.cfg.QuotaBytes {
		releasePreFlight()
		return outcome, newError(
			http.StatusRequestEntityTooLarge,
			wire.CodeQuotaExceeded,
			fmt.Sprintf("session workdir quota exceeded (%d/%d bytes)", used, m.cfg.QuotaBytes),
			false,
		)
	}

	argvCopy := append([]string(nil), req.Argv...)
	isDownload := argspec.IsDownloadCommand(argvCopy)
	dlLock := m.profileDownloadLock(browser)

	type runDone struct {
		event    wire.ExecEvent
		duration time.Duration
	}
	doneCh := make(chan runDone, 1)

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		releasePreFlight()
		return outcome, managerClosedError()
	}
	m.wg.Add(1)
	m.mu.Unlock()
	outcome.Started = true
	go func() {
		defer m.wg.Done()

		st.execMu.Lock()
		defer st.execMu.Unlock()
		if isDownload {
			dlLock.Lock()
			defer dlLock.Unlock()
		}

		// A profile reset can retire a queued operation while either lock is held.
		m.mu.Lock()
		retired := m.sessions[sessionKey{browser: browser, name: sessionName}] != st
		m.mu.Unlock()
		if retired {
			m.finishExec(st, cmdName, 1)
			doneCh <- runDone{
				event:    wire.ExecEvent{Type: wire.ExecEventResult, ExitCode: 1, Stderr: "profile reset before command started\n"},
				duration: time.Since(start),
			}
			return
		}

		before, snapshotErr := snapshotWorkDir(st.workDir)
		runRes, runErr := m.runner.Run(m.baseCtx, RunRequest{
			Browser:        browser,
			Session:        sessionName,
			CDPPort:        st.instance.CDPPort,
			WorkDir:        st.workDir,
			Env:            buildExecEnv(st.instance),
			Argv:           argvCopy,
			Stdin:          stdinBytes,
			MaxOutputBytes: m.cfg.MaxOutputBytes,
		})

		event := wire.ExecEvent{
			Type:      wire.ExecEventResult,
			ExitCode:  runRes.ExitCode,
			Stdout:    runRes.Stdout,
			Stderr:    runRes.Stderr,
			Truncated: runRes.Truncated,
		}
		if runErr != nil {
			event.ExitCode = 1
			if event.Stderr != "" {
				event.Stderr += "\n"
			}
			event.Stderr += runErr.Error()
		}

		if event.ExitCode == 0 {
			// A partial baseline could make unrelated files look new.
			if snapshotErr == nil {
				event.Artifacts, snapshotErr = diffArtifacts(st.workDir, before, argvCopy)
			}
			if snapshotErr != nil {
				event.Stderr += "\nWarning: could not determine the files produced by this command.\n"
			}
		}

		m.finishExec(st, cmdName, event.ExitCode)
		doneCh <- runDone{
			event:    event,
			duration: time.Since(start),
		}
	}()

	ticker := time.NewTicker(m.cfg.KeepaliveInterval)
	defer ticker.Stop()

	for {
		select {
		case res := <-doneCh:
			outcome.ExitCode = res.event.ExitCode
			outcome.Duration = res.duration
			if onEvent != nil {
				if err := onEvent(res.event); err != nil {
					return outcome, err
				}
			}
			return outcome, nil
		case <-ticker.C:
			if onEvent != nil {
				if err := onEvent(wire.ExecEvent{Type: wire.ExecEventKeepalive}); err != nil {
					outcome.Duration = time.Since(start)
					return outcome, err
				}
			}
		case <-reqCtx.Done():
			outcome.Duration = time.Since(start)
			return outcome, reqCtx.Err()
		}
	}
}

// UploadInput stores an input file under <workDir>/in/<sha256>/<filename>,
// creating the session workdir if needed while enforcing profile capacity and quota.
func (m *Manager) UploadInput(ctx context.Context, browser, sessionName, digest, filename string, body io.Reader) (UploadResult, error) {
	if err := wire.ValidateIdentifier("browser", browser); err != nil {
		return UploadResult{}, newError(http.StatusBadRequest, wire.CodeInvalidRequest, err.Error(), false)
	}
	if err := wire.ValidateIdentifier("session", sessionName); err != nil {
		return UploadResult{}, newError(http.StatusBadRequest, wire.CodeInvalidRequest, err.Error(), false)
	}
	if err := wire.ValidateSHA256(digest); err != nil {
		return UploadResult{}, newError(http.StatusBadRequest, wire.CodeInvalidRequest, err.Error(), false)
	}

	maxSessions, sErr := m.resolveProfileLimit(ctx, browser)
	if sErr != nil {
		return UploadResult{}, sErr
	}

	st, _, sErr := m.acquireSession(browser, sessionName, maxSessions, false)
	if sErr != nil {
		return UploadResult{}, sErr
	}

	defer m.finishOperation(st, false)
	res, uploadErr := writeFileVerified(st.workDir, digest, filename, body, m.cfg.QuotaBytes)
	if uploadErr != nil {
		return UploadResult{}, uploadErr
	}
	return res, nil
}

// OpenDownloadFile resolves relPath inside the session workdir (including
// workdirs still in their post-close retention window) and opens it for serving.
func (m *Manager) OpenDownloadFile(browser, sessionName, relPath string) (*DownloadFile, error) {
	if err := wire.ValidateIdentifier("browser", browser); err != nil {
		return nil, newError(http.StatusBadRequest, wire.CodeInvalidRequest, err.Error(), false)
	}
	if err := wire.ValidateIdentifier("session", sessionName); err != nil {
		return nil, newError(http.StatusBadRequest, wire.CodeInvalidRequest, err.Error(), false)
	}

	key := sessionKey{browser: browser, name: sessionName}
	m.mu.Lock()
	st := m.sessions[key]
	if st == nil {
		if pd := m.pendingCleanup[key]; pd != nil && m.now().Before(pd.deleteAt) {
			st = pd.state
		}
	}
	if st == nil {
		m.mu.Unlock()
		return nil, newError(http.StatusNotFound, wire.CodeNotFound, fmt.Sprintf("session %q workdir not found", sessionName), false)
	}
	st.readers++
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		st.readers--
		m.mu.Unlock()
	}()

	df, dErr := openWorkDirFile(st.workDir, relPath)
	if dErr != nil {
		return nil, dErr
	}
	return df, nil
}

// Delete closes a session idempotently, invokes chrome-use close if the profile
// is running, and schedules workdir deletion after WorkDirRetention. A
// session with an in-flight exec or upload returns a retryable conflict.
func (m *Manager) Delete(ctx context.Context, browser, sessionName string) error {
	if err := wire.ValidateIdentifier("browser", browser); err != nil {
		return newError(http.StatusBadRequest, wire.CodeInvalidRequest, err.Error(), false)
	}
	if err := wire.ValidateIdentifier("session", sessionName); err != nil {
		return newError(http.StatusBadRequest, wire.CodeInvalidRequest, err.Error(), false)
	}

	key := sessionKey{browser: browser, name: sessionName}
	m.mu.Lock()
	st := m.sessions[key]
	if st == nil {
		m.mu.Unlock()
		return nil
	}
	if m.closed {
		m.mu.Unlock()
		return managerClosedError()
	}
	if st.inFlight > 0 {
		m.mu.Unlock()
		return sessionBusyError(sessionName)
	}
	st.inFlight++ // Reserve this generation through the best-effort close.
	m.retireLocked(key, st)
	m.wg.Add(1)
	m.mu.Unlock()

	defer m.wg.Done()
	m.closeInBrowser(ctx, st)
	return nil
}

// ResetProfile drops all active sessions belonging to browser (invoked when a
// profile stops, restarts, or crashes).
func (m *Manager) ResetProfile(browser string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for key, st := range m.sessions {
		if key.browser == browser {
			m.retireLocked(key, st)
		}
	}
}

// ActiveCount returns the number of active sessions on browser.
func (m *Manager) ActiveCount(browser string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	count := 0
	for key := range m.sessions {
		if key.browser == browser {
			count++
		}
	}
	return count
}

// List returns active sessions optionally filtered by browser and an authorization predicate.
func (m *Manager) List(browserFilter string, allowBrowser func(string) bool) []wire.SessionView {
	now := m.now()
	m.mu.Lock()
	out := make([]wire.SessionView, 0, len(m.sessions))
	for _, st := range m.sessions {
		if browserFilter != "" && st.browser != browserFilter {
			continue
		}
		if allowBrowser != nil && !allowBrowser(st.browser) {
			continue
		}
		rem := m.cfg.IdleTTL - now.Sub(st.lastActive)
		if st.inFlight > 0 {
			rem = m.cfg.IdleTTL
		}
		if rem < 0 {
			rem = 0
		}
		out = append(out, wire.SessionView{
			Name:                 st.name,
			Browser:              st.browser,
			LastActiveAt:         st.lastActive,
			IdleRemainingSeconds: int64(rem.Seconds()),
		})
	}
	m.mu.Unlock()

	slices.SortFunc(out, func(a, b wire.SessionView) int {
		if a.Browser != b.Browser {
			if a.Browser < b.Browser {
				return -1
			}
			return 1
		}
		if a.Name < b.Name {
			return -1
		}
		if a.Name > b.Name {
			return 1
		}
		return 0
	})
	return out
}

// WorkDirBytes returns the total disk bytes currently consumed by session
// workdirs for browser (used by /metrics).
func (m *Manager) WorkDirBytes(browser string) int64 {
	return dirSizeBytes(filepath.Join(m.cfg.DataDir, "sessions", browser))
}

func (m *Manager) resolveProfileLimit(ctx context.Context, browser string) (int, *Error) {
	maxSessions := m.cfg.DefaultMaxSessions
	if m.profiles != nil {
		prof, err := m.profiles.GetProfile(ctx, browser)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return 0, newError(http.StatusNotFound, wire.CodeNotFound, fmt.Sprintf("browser profile %q not found", browser), false)
			}
			return 0, newError(http.StatusInternalServerError, wire.CodeInternalError, fmt.Sprintf("lookup profile %q: %v", browser, err), false)
		}
		if prof.MaxSessions > 0 {
			maxSessions = prof.MaxSessions
		}
	}
	return maxSessions, nil
}

func (m *Manager) runningProfile(browser string) (runtime.InstanceInfo, *Error) {
	if m.runtime != nil {
		inst, err := m.runtime.GetRunning(browser)
		if err == nil {
			return inst, nil
		}
		if errors.Is(err, runtime.ErrProfileStarting) {
			return runtime.InstanceInfo{}, newError(http.StatusServiceUnavailable, wire.CodeProfileNotRunning, fmt.Sprintf("browser profile %q is starting", browser), true)
		}
	}
	return runtime.InstanceInfo{}, newError(http.StatusServiceUnavailable, wire.CodeProfileNotRunning, fmt.Sprintf("browser profile %q is not running", browser), false)
}

func sameBrowserInstance(a, b runtime.InstanceInfo) bool {
	return a.ProfileID == b.ProfileID && a.Display == b.Display && a.CDPPort == b.CDPPort
}

func (m *Manager) acquireSession(browser, sessionName string, maxSessions int, closing bool) (*sessionState, bool, *Error) {
	key := sessionKey{browser: browser, name: sessionName}
	now := m.now()

	m.mu.Lock()
	defer m.mu.Unlock()

	if m.closed {
		return nil, false, managerClosedError()
	}

	// Resolve the endpoint while admission is serialized with ResetProfile.
	// Runtime invokes the reset callback after releasing its own mutex.
	inst, sErr := m.runningProfile(browser)
	if sErr != nil {
		return nil, false, sErr
	}
	if st, ok := m.sessions[key]; ok {
		if !sameBrowserInstance(st.instance, inst) || st.closing || (closing && st.inFlight > 0) {
			return nil, false, sessionBusyError(sessionName)
		}
		st.lastActive = now
		st.inFlight++
		st.closing = closing
		return st, false, nil
	}

	active := 0
	for k := range m.sessions {
		if k.browser == browser {
			active++
		}
	}
	if active >= maxSessions {
		return nil, false, newError(
			http.StatusTooManyRequests,
			wire.CodeProfileBusy,
			fmt.Sprintf("browser profile %q is busy (%d/%d active sessions)", browser, active, maxSessions),
			true,
		)
	}

	if pd := m.pendingCleanup[key]; pd != nil {
		if pd.pinned() {
			return nil, false, sessionBusyError(sessionName)
		}
		if err := m.isolateLocked(key); err != nil {
			return nil, false, newError(http.StatusInternalServerError, wire.CodeInternalError, fmt.Sprintf("isolate previous session workdir: %v", err), true)
		}
	}
	if err := m.createWorkDir(key); err != nil {
		return nil, false, newError(http.StatusInternalServerError, wire.CodeInternalError, fmt.Sprintf("create session workdir: %v", err), true)
	}

	st := &sessionState{
		browser:    browser,
		name:       sessionName,
		workDir:    m.sessionWorkDir(browser, sessionName),
		instance:   inst,
		lastActive: now,
		inFlight:   1,
		closing:    closing,
	}
	m.sessions[key] = st
	return st, true, nil
}

func managerClosedError() *Error {
	return newError(http.StatusServiceUnavailable, wire.CodeInternalError, "session manager is shutting down", false)
}

func sessionBusyError(name string) *Error {
	return newError(http.StatusConflict, wire.CodeProfileBusy, fmt.Sprintf("session %q has in-flight work", name), true)
}

func (m *Manager) finishExec(st *sessionState, cmdName string, exitCode int) {
	m.finishOperation(st, (cmdName == "close" || cmdName == "done") && exitCode == 0)
}

func (m *Manager) finishOperation(st *sessionState, closed bool) {
	key := sessionKey{browser: st.browser, name: st.name}
	m.mu.Lock()
	defer m.mu.Unlock()

	st.inFlight--
	st.lastActive = m.now()
	st.closing = false
	if closed && m.sessions[key] == st {
		m.retireLocked(key, st)
	}
}

func (m *Manager) profileDownloadLock(browser string) *sync.Mutex {
	m.mu.Lock()
	defer m.mu.Unlock()
	if mu, ok := m.downloadLocks[browser]; ok {
		return mu
	}
	mu := &sync.Mutex{}
	m.downloadLocks[browser] = mu
	return mu
}

func (m *Manager) sessionRootDir(browser, sessionName string) string {
	return filepath.Join(m.cfg.DataDir, "sessions", browser, sessionName)
}

func (m *Manager) sessionWorkDir(browser, sessionName string) string {
	return filepath.Join(m.sessionRootDir(browser, sessionName), "work")
}

func (m *Manager) closeInBrowser(ctx context.Context, st *sessionState) {
	defer m.finishOperation(st, false)
	// Skip a stopped or replaced runtime. Never retarget a retiring
	// generation's close to the replacement endpoint.
	if inst, err := m.runtime.GetRunning(st.browser); err != nil || !sameBrowserInstance(inst, st.instance) {
		return
	}
	closeCtx, cancel := context.WithTimeout(ctx, closeCommandTimeout)
	defer cancel()
	stop := context.AfterFunc(m.baseCtx, cancel)
	defer stop()

	if _, err := m.runner.Run(closeCtx, RunRequest{
		Browser:        st.browser,
		Session:        st.name,
		CDPPort:        st.instance.CDPPort,
		WorkDir:        st.workDir,
		Env:            buildExecEnv(st.instance),
		Argv:           []string{"close"},
		MaxOutputBytes: 64 * 1024,
	}); err != nil {
		m.logger.Warn("best-effort session close failed", "browser", st.browser, "session", st.name, "error", err)
	}
}

func (m *Manager) reapLoop() {
	defer m.wg.Done()
	ticker := time.NewTicker(m.cfg.ReapInterval)
	defer ticker.Stop()

	for {
		select {
		case <-m.baseCtx.Done():
			return
		case <-ticker.C:
			m.reapOnce()
		}
	}
}

func (m *Manager) reapOnce() {
	now := m.now()
	var expired []*sessionState

	m.mu.Lock()
	for key, st := range m.sessions {
		if st.inFlight == 0 && now.Sub(st.lastActive) >= m.cfg.IdleTTL {
			st.inFlight++ // Reserve the name and path while the browser close runs.
			m.retireLocked(key, st)
			expired = append(expired, st)
		}
	}
	for key, pd := range m.pendingCleanup {
		if !pd.pinned() && !now.Before(pd.deleteAt) {
			if err := m.isolateLocked(key); err != nil {
				m.logger.Warn("could not isolate session workdir", "browser", key.browser, "session", key.name, "error", err)
			}
		} else {
			m.persistDeadlineLocked(key, pd)
		}
	}
	isolated := m.isolated
	m.isolated = make(map[string]struct{})
	m.mu.Unlock()

	var closes sync.WaitGroup
	for _, st := range expired {
		closes.Go(func() {
			m.logger.Info("reaping idle session", "browser", st.browser, "session", st.name)
			m.closeInBrowser(m.baseCtx, st)
		})
	}
	m.removeIsolated(isolated)
	closes.Wait()
}
