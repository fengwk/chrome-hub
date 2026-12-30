package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type childProcess struct {
	process *os.Process
	done    chan struct{}
	err     error // published by closing done
	cleaned bool  // guarded by the process group's stopMu
}

func startSubprocess(spec LaunchSpec, logFile, bin string, args ...string) (*childProcess, error) {
	f, err := os.OpenFile(filepath.Join(spec.LogDir, logFile), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	cmd := exec.Command(bin, args...)
	cmd.Env = spec.Env
	cmd.Stdout = f
	cmd.Stderr = f
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	child := &childProcess{process: cmd.Process, done: make(chan struct{})}
	go func() {
		child.err = cmd.Wait()
		close(child.done)
	}()
	return child, nil
}

// An auxiliary process may have exited long before the profile stops. Once
// Wait has reaped the leader, a live process with that PID is no longer ours.
func (c *childProcess) leaderReplaced() bool {
	select {
	case <-c.done:
		_, err := syscall.Getpgid(c.process.Pid)
		return err == nil
	default:
		return false
	}
}

func (c *childProcess) forceStop() error {
	if c.leaderReplaced() {
		c.cleaned = true
		return nil
	}
	pgid := c.process.Pid
	if err := syscall.Kill(-pgid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		return fmt.Errorf("kill process group %d: %w", pgid, err)
	}
	// Allow a bounded reap interval even when the graceful-stop context expired.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	select {
	case <-c.done:
	case <-ctx.Done():
		return fmt.Errorf("wait for process %d to exit: %w", pgid, ctx.Err())
	}
	for {
		alive, err := groupHasLiveProcesses(pgid)
		if err != nil {
			return fmt.Errorf("verify process group %d exited: %w", pgid, err)
		}
		if !alive {
			c.cleaned = true
			return nil
		}
		if err := pause(ctx, 20*time.Millisecond); err != nil {
			return fmt.Errorf("wait for process group %d to exit: %w", pgid, err)
		}
	}
}

func groupHasLiveProcesses(pgid int) (bool, error) {
	if err := syscall.Kill(-pgid, 0); errors.Is(err, syscall.ESRCH) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	// Orphaned zombies can keep a process group present until the system reaps
	// them. They cannot use the profile directory; only wait for live members.
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return false, err
	}
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if !entry.IsDir() || err != nil {
			continue
		}
		if group, err := syscall.Getpgid(pid); err != nil || group != pgid {
			continue
		}
		stat, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "stat"))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return false, err
		}
		end := strings.LastIndexByte(string(stat), ')')
		if end < 0 || len(stat) <= end+2 || (stat[end+2] != 'Z' && stat[end+2] != 'X') {
			return true, nil
		}
	}
	return false, nil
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

	if pg.chrome != nil {
		m.MemoryMB = sumProcessGroupRSSMB(pg.chrome.process.Pid)
	}
	return m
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
				if n, err := strconv.ParseInt(fields[1], 10, 64); err == nil {
					return n, true
				}
			}
			break
		}
	}
	return 0, false
}
