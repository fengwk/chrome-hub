package runtime

import (
	"context"
	"fmt"
	"io"
	"net"
	"time"
)

// VNCStatus never offers an allocated port unless x11vnc both answered the
// startup probe and is still running. Reading it does not wait on network I/O.
func (pg *osProcessGroup) VNCStatus() (int, string) {
	if pg.vnc != nil {
		select {
		case <-pg.vnc.done:
			return 0, vncExitError(pg.vnc).Error()
		default:
		}
	}
	return pg.vncPort, pg.vncError
}

func vncExitError(vnc *childProcess) error {
	if vnc.err != nil {
		return fmt.Errorf("x11vnc exited: %w", vnc.err)
	}
	return fmt.Errorf("x11vnc exited")
}

func waitForVNCReady(ctx context.Context, port int, vnc *childProcess) error {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	for {
		select {
		case <-vnc.done:
			return vncExitError(vnc)
		case <-ctx.Done():
			return fmt.Errorf("x11vnc not ready on %s: %w", addr, ctx.Err())
		default:
		}
		if probeRFB(ctx, addr) {
			return nil
		}
		timer := time.NewTimer(50 * time.Millisecond)
		select {
		case <-vnc.done:
			timer.Stop()
			return vncExitError(vnc)
		case <-ctx.Done():
			timer.Stop()
		case <-timer.C:
		}
	}
}

func probeRFB(ctx context.Context, addr string) bool {
	ctx, cancel := context.WithTimeout(ctx, 150*time.Millisecond)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", addr)
	if err != nil {
		return false
	}
	defer conn.Close()
	deadline, _ := ctx.Deadline()
	_ = conn.SetReadDeadline(deadline)
	var prefix [4]byte
	_, err = io.ReadFull(conn, prefix[:])
	return err == nil && string(prefix[:]) == "RFB "
}
