package session

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fengwk/chrome-hub/internal/runtime"
	"github.com/fengwk/chrome-hub/internal/store"
	"github.com/fengwk/chrome-hub/internal/wire"
)

type fakeRuntime struct {
	mu        sync.Mutex
	instances map[string]runtime.InstanceInfo
	errByID   map[string]error
}

func newFakeRuntime() *fakeRuntime {
	return &fakeRuntime{
		instances: make(map[string]runtime.InstanceInfo),
		errByID:   make(map[string]error),
	}
}

func (f *fakeRuntime) setRunning(id string, cdpPort int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.errByID, id)
	f.instances[id] = runtime.InstanceInfo{
		ProfileID:     id,
		Status:        runtime.StatusRunning,
		CDPPort:       cdpPort,
		Display:       ":100",
		ChromeUseHome: "/tmp/cu-home",
		SocketDir:     "/tmp/sock",
		TmpDir:        "/tmp/tmp",
	}
}

func (f *fakeRuntime) setError(id string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.instances, id)
	f.errByID[id] = err
}

func (f *fakeRuntime) GetRunning(profileID string) (runtime.InstanceInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err, ok := f.errByID[profileID]; ok {
		return runtime.InstanceInfo{}, err
	}
	inst, ok := f.instances[profileID]
	if !ok {
		return runtime.InstanceInfo{}, runtime.ErrProfileNotRunning
	}
	return inst, nil
}

type fakeProfiles struct {
	mu       sync.Mutex
	profiles map[string]store.Profile
}

func newFakeProfiles() *fakeProfiles {
	return &fakeProfiles{profiles: make(map[string]store.Profile)}
}

func (f *fakeProfiles) put(p store.Profile) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.profiles[p.ID] = p
}

func (f *fakeProfiles) GetProfile(_ context.Context, id string) (store.Profile, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, ok := f.profiles[id]
	if !ok {
		return store.Profile{}, store.ErrNotFound
	}
	return p, nil
}

type fakeRunner struct {
	mu    sync.Mutex
	calls []RunRequest
	fn    func(ctx context.Context, req RunRequest) (RunResult, error)
}

func (r *fakeRunner) Run(ctx context.Context, req RunRequest) (RunResult, error) {
	r.mu.Lock()
	r.calls = append(r.calls, req)
	fn := r.fn
	r.mu.Unlock()
	if fn != nil {
		return fn(ctx, req)
	}
	return RunResult{ExitCode: 0, Stdout: "ok"}, nil
}

func (r *fakeRunner) callCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.calls)
}

func newTestManager(t *testing.T, rt *fakeRuntime, profs *fakeProfiles, runner CommandRunner, mutate func(*Config), opts ...ManagerOption) *Manager {
	t.Helper()
	cfg := Config{
		DataDir:            t.TempDir(),
		DefaultMaxSessions: 2,
		IdleTTL:            time.Minute,
		WorkDirRetention:   10 * time.Minute,
		KeepaliveInterval:  20 * time.Millisecond,
		ReapInterval:       10 * time.Second,
		MaxOutputBytes:     1024,
		QuotaBytes:         1024 * 1024,
	}
	if mutate != nil {
		mutate(&cfg)
	}
	allOpts := append([]ManagerOption{WithRunner(runner)}, opts...)
	mgr := NewManager(cfg, rt, profs, nil, allOpts...)
	t.Cleanup(mgr.Close)
	return mgr
}

func TestExecLifecycleArtifactsAndClose(t *testing.T) {
	rt := newFakeRuntime()
	rt.setRunning("work", 19222)
	profs := newFakeProfiles()
	profs.put(store.Profile{ID: "work", Name: "Work", MaxSessions: 2})

	runner := &fakeRunner{
		fn: func(_ context.Context, req RunRequest) (RunResult, error) {
			if req.Argv[0] == "screenshot" {
				p := filepath.Join(req.WorkDir, req.Argv[1])
				if err := os.WriteFile(p, []byte("PNGDATA"), 0o644); err != nil {
					return RunResult{}, err
				}
				return RunResult{ExitCode: 0, Stdout: "saved"}, nil
			}
			if req.Argv[0] == "script" {
				if string(req.Stdin) != "console.log(1)" {
					t.Errorf("unexpected stdin: %q", string(req.Stdin))
				}
				return RunResult{ExitCode: 0, Stdout: "1\n"}, nil
			}
			return RunResult{ExitCode: 0, Stdout: "ok"}, nil
		},
	}

	mgr := newTestManager(t, rt, profs, runner, nil)

	var events []wire.ExecEvent
	out, err := mgr.Exec(context.Background(), "work", "s1", wire.ExecRequest{
		Argv: []string{"screenshot", "out/0/shot.png"},
	}, func(ev wire.ExecEvent) error {
		events = append(events, ev)
		return nil
	})
	if err != nil {
		t.Fatalf("Exec screenshot: %v", err)
	}
	if !out.Started || out.Command != "screenshot" || out.ExitCode != 0 {
		t.Fatalf("unexpected outcome: %+v", out)
	}
	if len(events) == 0 || events[len(events)-1].Type != wire.ExecEventResult {
		t.Fatalf("expected final result event, got %+v", events)
	}
	last := events[len(events)-1]
	if len(last.Artifacts) != 1 || last.Artifacts[0].Path != "out/0/shot.png" || last.Artifacts[0].Size != 7 {
		t.Fatalf("unexpected artifacts: %+v", last.Artifacts)
	}
	if mgr.ActiveCount("work") != 1 {
		t.Fatalf("ActiveCount = %d, want 1", mgr.ActiveCount("work"))
	}

	// Stdin base64 forwarding
	_, err = mgr.Exec(context.Background(), "work", "s1", wire.ExecRequest{
		Argv:  []string{"script", "-"},
		Stdin: base64.StdEncoding.EncodeToString([]byte("console.log(1)")),
	}, func(wire.ExecEvent) error { return nil })
	if err != nil {
		t.Fatalf("Exec script stdin: %v", err)
	}

	// Native close releases session slot while keeping files readable during retention window
	_, err = mgr.Exec(context.Background(), "work", "s1", wire.ExecRequest{
		Argv: []string{"close"},
	}, func(wire.ExecEvent) error { return nil })
	if err != nil {
		t.Fatalf("Exec close: %v", err)
	}
	if mgr.ActiveCount("work") != 0 {
		t.Fatalf("ActiveCount after close = %d, want 0", mgr.ActiveCount("work"))
	}

	df, err := mgr.OpenDownloadFile("work", "s1", "out/0/shot.png")
	if err != nil {
		t.Fatalf("OpenDownloadFile during retention window failed: %v", err)
	}
	defer df.File.Close()
	data, _ := io.ReadAll(df.File)
	if string(data) != "PNGDATA" || !strings.HasPrefix(df.ETag, `"sha256-`) {
		t.Fatalf("unexpected downloaded data=%q etag=%q", string(data), df.ETag)
	}
}

func TestCapacityProfileBusyAndNotRunning(t *testing.T) {
	rt := newFakeRuntime()
	rt.setRunning("solo", 19223)
	profs := newFakeProfiles()
	profs.put(store.Profile{ID: "solo", Name: "Solo", MaxSessions: 1})
	profs.put(store.Profile{ID: "off", Name: "Off", MaxSessions: 2})

	mgr := newTestManager(t, rt, profs, &fakeRunner{}, nil)

	// Stopped profile -> 503 profile_not_running
	_, err := mgr.Exec(context.Background(), "off", "s1", wire.ExecRequest{Argv: []string{"title"}}, nil)
	var sErr *Error
	if !errors.As(err, &sErr) || sErr.HTTPStatus != http.StatusServiceUnavailable || sErr.Envelope.Code != wire.CodeProfileNotRunning {
		t.Fatalf("expected 503 profile_not_running, got %v", err)
	}

	// Starting profile -> retryable true
	rt.setError("off", runtime.ErrProfileStarting)
	_, err = mgr.Exec(context.Background(), "off", "s1", wire.ExecRequest{Argv: []string{"title"}}, nil)
	if !errors.As(err, &sErr) || !sErr.Envelope.Retryable {
		t.Fatalf("expected retryable starting error, got %v", err)
	}

	// Fill solo profile (maxSessions=1)
	if _, err := mgr.Exec(context.Background(), "solo", "s1", wire.ExecRequest{Argv: []string{"title"}}, nil); err != nil {
		t.Fatalf("s1 exec failed: %v", err)
	}
	// Second distinct session -> immediate 429 profile_busy
	_, err = mgr.Exec(context.Background(), "solo", "s2", wire.ExecRequest{Argv: []string{"title"}}, nil)
	if !errors.As(err, &sErr) || sErr.HTTPStatus != http.StatusTooManyRequests || sErr.Envelope.Code != wire.CodeProfileBusy || !sErr.Envelope.Retryable {
		t.Fatalf("expected 429 profile_busy, got %v", err)
	}
	// Existing s1 still succeeds
	if _, err := mgr.Exec(context.Background(), "solo", "s1", wire.ExecRequest{Argv: []string{"url"}}, nil); err != nil {
		t.Fatalf("existing s1 should succeed: %v", err)
	}
}

func TestDownloadCommandsSerializedPerProfile(t *testing.T) {
	rt := newFakeRuntime()
	rt.setRunning("work", 19224)
	profs := newFakeProfiles()
	profs.put(store.Profile{ID: "work", Name: "Work", MaxSessions: 4})

	var activeDownloads atomic.Int32
	var maxConcurrentDownloads atomic.Int32

	runner := &fakeRunner{
		fn: func(_ context.Context, req RunRequest) (RunResult, error) {
			if req.Argv[0] == "download" {
				cur := activeDownloads.Add(1)
				for {
					prev := maxConcurrentDownloads.Load()
					if cur <= prev || maxConcurrentDownloads.CompareAndSwap(prev, cur) {
						break
					}
				}
				time.Sleep(60 * time.Millisecond)
				activeDownloads.Add(-1)
			}
			return RunResult{ExitCode: 0}, nil
		},
	}

	mgr := newTestManager(t, rt, profs, runner, nil)

	var wg sync.WaitGroup
	for _, sess := range []string{"s1", "s2", "s3"} {
		wg.Add(1)
		go func(name string) {
			defer wg.Done()
			_, err := mgr.Exec(context.Background(), "work", name, wire.ExecRequest{
				Argv: []string{"download", "#btn", "out/0/file.bin"},
			}, nil)
			if err != nil {
				t.Errorf("download %s failed: %v", name, err)
			}
		}(sess)
	}
	wg.Wait()

	if maxConcurrentDownloads.Load() != 1 {
		t.Fatalf("maxConcurrentDownloads = %d, want 1 (profile download lock violated)", maxConcurrentDownloads.Load())
	}
}

func TestKeepaliveAndClientDisconnectDoesNotKillCommand(t *testing.T) {
	rt := newFakeRuntime()
	rt.setRunning("work", 19225)
	profs := newFakeProfiles()
	profs.put(store.Profile{ID: "work", Name: "Work", MaxSessions: 2})

	cmdFinished := make(chan struct{})
	runner := &fakeRunner{
		fn: func(ctx context.Context, _ RunRequest) (RunResult, error) {
			select {
			case <-time.After(100 * time.Millisecond):
				close(cmdFinished)
				return RunResult{ExitCode: 0, Stdout: "done"}, nil
			case <-ctx.Done():
				return RunResult{}, ctx.Err()
			}
		},
	}

	mgr := newTestManager(t, rt, profs, runner, func(c *Config) {
		c.KeepaliveInterval = 15 * time.Millisecond
	})

	// Test keepalive delivery on normal slow request
	var keepalives int
	_, err := mgr.Exec(context.Background(), "work", "s1", wire.ExecRequest{Argv: []string{"wait", "100"}}, func(ev wire.ExecEvent) error {
		if ev.Type == wire.ExecEventKeepalive {
			keepalives++
		}
		return nil
	})
	if err != nil {
		t.Fatalf("slow Exec failed: %v", err)
	}
	if keepalives < 2 {
		t.Fatalf("expected >= 2 keepalive frames, got %d", keepalives)
	}

	// Test client disconnect does NOT cancel underlying command
	cmdFinished2 := make(chan struct{})
	runner.mu.Lock()
	runner.fn = func(ctx context.Context, _ RunRequest) (RunResult, error) {
		select {
		case <-time.After(80 * time.Millisecond):
			close(cmdFinished2)
			return RunResult{ExitCode: 0}, nil
		case <-ctx.Done():
			return RunResult{}, ctx.Err()
		}
	}
	runner.mu.Unlock()

	reqCtx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(20 * time.Millisecond)
		cancel()
	}()
	_, err = mgr.Exec(reqCtx, "work", "s1", wire.ExecRequest{Argv: []string{"click", "#pay"}}, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled from disconnected client, got %v", err)
	}

	select {
	case <-cmdFinished2:
	case <-time.After(2 * time.Second):
		t.Fatal("command was killed on client disconnect instead of finishing")
	}
}

func TestUploadIdempotencyHashMismatchAndQuota(t *testing.T) {
	rt := newFakeRuntime()
	rt.setRunning("work", 19226)
	profs := newFakeProfiles()
	profs.put(store.Profile{ID: "work", Name: "Work", MaxSessions: 2})

	mgr := newTestManager(t, rt, profs, &fakeRunner{}, func(c *Config) {
		c.QuotaBytes = 32
	})

	payload := []byte("hello-chrome-hub")
	sum := sha256.Sum256(payload)
	digest := hex.EncodeToString(sum[:])

	// First upload
	res1, err := mgr.UploadInput(context.Background(), "work", "s1", digest, "doc.txt", bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("first upload failed: %v", err)
	}
	if res1.Existed || res1.Path != "in/"+digest+"/doc.txt" || res1.Size != int64(len(payload)) {
		t.Fatalf("unexpected upload result: %+v", res1)
	}

	// Idempotent second upload
	res2, err := mgr.UploadInput(context.Background(), "work", "s1", digest, "doc.txt", bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("idempotent upload failed: %v", err)
	}
	if !res2.Existed {
		t.Fatal("expected Existed=true on duplicate upload")
	}

	// Hash mismatch rejected
	_, err = mgr.UploadInput(context.Background(), "work", "s1", digest, "doc.txt", bytes.NewReader([]byte("tampered")))
	var sErr *Error
	if !errors.As(err, &sErr) || sErr.Envelope.Code != wire.CodeInvalidRequest {
		t.Fatalf("expected invalid_request on digest mismatch, got %v", err)
	}

	// Quota exceeded rejected
	big := bytes.Repeat([]byte("a"), 40)
	bigSum := sha256.Sum256(big)
	_, err = mgr.UploadInput(context.Background(), "work", "s1", hex.EncodeToString(bigSum[:]), "big.bin", bytes.NewReader(big))
	if !errors.As(err, &sErr) || sErr.Envelope.Code != wire.CodeQuotaExceeded {
		t.Fatalf("expected quota_exceeded, got %v", err)
	}
}

func TestIdleReaperAndResetProfile(t *testing.T) {
	rt := newFakeRuntime()
	rt.setRunning("work", 19227)
	profs := newFakeProfiles()
	profs.put(store.Profile{ID: "work", Name: "Work", MaxSessions: 4})

	var clockMu sync.Mutex
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	getNow := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	runner := &fakeRunner{}
	mgr := newTestManager(t, rt, profs, runner, func(c *Config) {
		c.IdleTTL = 30 * time.Second
		c.WorkDirRetention = 60 * time.Second
		c.ReapInterval = time.Hour // trigger reapOnce explicitly for determinism
	}, WithClock(getNow))

	if _, err := mgr.Exec(context.Background(), "work", "s1", wire.ExecRequest{Argv: []string{"title"}}, nil); err != nil {
		t.Fatalf("exec s1: %v", err)
	}
	workDir := mgr.sessionWorkDir("work", "s1")
	if _, err := os.Stat(workDir); err != nil {
		t.Fatalf("expected workDir to exist: %v", err)
	}

	// Advance past idle TTL -> s1 reaped, chrome-use close invoked, workdir still retained
	advance(31 * time.Second)
	mgr.reapOnce()
	if mgr.ActiveCount("work") != 0 {
		t.Fatalf("expected s1 reaped, ActiveCount=%d", mgr.ActiveCount("work"))
	}
	if runner.callCount() != 2 { // 1 title + 1 close
		t.Fatalf("expected close call on idle reap, total calls=%d", runner.callCount())
	}
	if _, err := os.Stat(workDir); err != nil {
		t.Fatalf("expected workDir retained during grace period: %v", err)
	}

	// Advance past retention window -> workdir deleted
	advance(61 * time.Second)
	mgr.reapOnce()
	if _, err := os.Stat(workDir); !os.IsNotExist(err) {
		t.Fatalf("expected workDir removed after retention window, stat err=%v", err)
	}

	// ResetProfile clears active sessions immediately
	if _, err := mgr.Exec(context.Background(), "work", "s2", wire.ExecRequest{Argv: []string{"title"}}, nil); err != nil {
		t.Fatalf("exec s2: %v", err)
	}
	mgr.ResetProfile("work")
	if mgr.ActiveCount("work") != 0 {
		t.Fatalf("expected ActiveCount=0 after ResetProfile, got %d", mgr.ActiveCount("work"))
	}
}

func TestLimitedBufferTruncation(t *testing.T) {
	buf := newLimitedBuffer(5)
	_, _ = buf.Write([]byte("hello"))
	if buf.Truncated() || buf.String() != "hello" {
		t.Fatalf("unexpected exact fit: truncated=%v str=%q", buf.Truncated(), buf.String())
	}
	_, _ = buf.Write([]byte(" world"))
	if !buf.Truncated() || buf.String() != "hello" {
		t.Fatalf("unexpected overflow: truncated=%v str=%q", buf.Truncated(), buf.String())
	}
}
