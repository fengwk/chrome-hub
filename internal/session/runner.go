package session

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"sync"

	"github.com/fengwk/chrome-hub/internal/runtime"
)

// RunRequest describes one low-level chrome-use process invocation.
type RunRequest struct {
	Browser        string
	Session        string
	CDPPort        int
	WorkDir        string
	Env            []string
	Argv           []string
	Stdin          []byte
	MaxOutputBytes int
}

// RunResult captures the bounded output and exit status of a command run.
type RunResult struct {
	ExitCode  int
	Stdout    string
	Stderr    string
	Truncated bool
}

// CommandRunner abstracts subprocess execution so session orchestration can be
// unit-tested without spawning real chrome-use binaries.
type CommandRunner interface {
	Run(ctx context.Context, req RunRequest) (RunResult, error)
}

// OSCommandRunner executes the real chrome-use CLI against a local CDP port.
type OSCommandRunner struct {
	Binary string
}

// Run executes `chrome-use --cdp http://127.0.0.1:<port> --session <session> <argv>`
// inside req.WorkDir with req.Env (never inheriting parent server secrets).
func (r *OSCommandRunner) Run(ctx context.Context, req RunRequest) (RunResult, error) {
	bin := r.Binary
	if bin == "" {
		bin = "chrome-use"
	}

	args := make([]string, 0, 4+len(req.Argv))
	args = append(args,
		"--cdp", fmt.Sprintf("http://127.0.0.1:%d", req.CDPPort),
		"--session", req.Session,
	)
	args = append(args, req.Argv...)

	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = req.WorkDir
	cmd.Env = req.Env
	if len(req.Stdin) > 0 {
		cmd.Stdin = bytes.NewReader(req.Stdin)
	}

	limit := req.MaxOutputBytes
	if limit <= 0 {
		limit = 8 * 1024 * 1024
	}
	stdoutBuf := newLimitedBuffer(limit)
	stderrBuf := newLimitedBuffer(limit)
	cmd.Stdout = stdoutBuf
	cmd.Stderr = stderrBuf

	err := cmd.Run()
	exitCode := 0
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else {
			return RunResult{}, fmt.Errorf("run %s: %w", bin, err)
		}
	}

	return RunResult{
		ExitCode:  exitCode,
		Stdout:    stdoutBuf.String(),
		Stderr:    stderrBuf.String(),
		Truncated: stdoutBuf.Truncated() || stderrBuf.Truncated(),
	}, nil
}

func buildExecEnv(inst runtime.InstanceInfo) []string {
	tmpDir := inst.TmpDir
	if tmpDir == "" && inst.ChromeUseHome != "" {
		tmpDir = filepath.Join(filepath.Dir(inst.ChromeUseHome), "tmp")
	}
	return runtime.BuildChildEnv(inst.Display, inst.ChromeUseHome, inst.SocketDir, tmpDir)
}

// limitedBuffer caps captured bytes per stream while discarding any overflow
// without causing broken-pipe errors in the child process.
type limitedBuffer struct {
	mu        sync.Mutex
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func newLimitedBuffer(limit int) *limitedBuffer {
	return &limitedBuffer{limit: limit}
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	rem := b.limit - b.buf.Len()
	if rem > 0 {
		if len(p) <= rem {
			_, _ = b.buf.Write(p)
		} else {
			_, _ = b.buf.Write(p[:rem])
			b.truncated = true
		}
	} else if len(p) > 0 {
		b.truncated = true
	}
	return len(p), nil
}

func (b *limitedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (b *limitedBuffer) Truncated() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.truncated
}
