package runtime

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fengwk/chrome-hub/internal/store"
)

func TestOSLauncherVNCDegradesIndependently(t *testing.T) {
	cdp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/json/version" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer cdp.Close()

	for _, tt := range []struct {
		name, script, wantError string
	}{
		{"missing binary", "", "start x11vnc"},
		{"exits immediately", "exit 17", "x11vnc exited"},
		{"not listening yet", "exec sleep 30", ""},
		{"exits after start", "while [ ! -f \"$0.exit\" ]; do sleep 0.02; done", "x11vnc exited"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			vncBin := filepath.Join(dir, "mockvnc")
			if tt.script != "" {
				if err := os.WriteFile(vncBin, []byte("#!/bin/sh\n"+tt.script+"\n"), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			chromeBin := filepath.Join(dir, "mockchrome")
			if err := os.WriteFile(chromeBin, []byte("#!/bin/sh\nexec sleep 30\n"), 0o700); err != nil {
				t.Fatal(err)
			}

			ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
			defer cancel()
			var listener *net.TCPListener
			var port int
			launcher := &OSLauncher{ChromeBinary: chromeBin, XvfbBinary: "/usr/bin/true", OpenboxBin: "/usr/bin/true", X11VNCBinary: vncBin}
			mgr := NewManager(dir, dir, nil, WithLauncher(vncLauncherFunc(func(ctx context.Context, spec LaunchSpec) (ProcessHandle, error) {
				spec.CDPPort = cdp.Listener.Addr().(*net.TCPAddr).Port
				if tt.name == "exits after start" {
					// Any startup or status probe will queue a connection, even if it
					// times out before this server sends an RFB banner.
					var err error
					listener, err = net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
					if err != nil {
						return nil, err
					}
					t.Cleanup(func() { listener.Close() })
					spec.VNCPort = listener.Addr().(*net.TCPAddr).Port
				}
				port = spec.VNCPort
				return launcher.Launch(ctx, spec)
			})))
			defer mgr.Shutdown(context.Background())
			info, err := mgr.Start(ctx, store.Profile{ID: "mock"})
			if err != nil {
				t.Fatalf("CDP is ready, VNC failure should not prevent Start: %v", err)
			}
			if listener != nil {
				if _, err := mgr.GetRunning("mock"); err != nil {
					t.Fatal(err)
				}
				info = mgr.Status("mock")
				if err := listener.SetDeadline(time.Now().Add(50 * time.Millisecond)); err != nil {
					t.Fatal(err)
				}
				if conn, err := listener.Accept(); err == nil {
					conn.Close()
					t.Fatal("startup or status connected to VNC without a viewer")
				} else if !errors.Is(err, os.ErrDeadlineExceeded) {
					t.Fatal(err)
				}
			}
			if tt.wantError == "" || listener != nil {
				if info.Status != StatusRunning || port <= 0 || info.VNCPort != port || info.VNCError != "" {
					t.Fatalf("expected a VNC endpoint without probing it: %+v", info)
				}
			}
			if tt.wantError == "" {
				return
			}
			if listener != nil {
				if err := os.WriteFile(vncBin+".exit", nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			// CDP can become ready before Wait has observed even an immediate exit.
			for info.VNCPort != 0 && ctx.Err() == nil {
				time.Sleep(5 * time.Millisecond)
				info = mgr.Status("mock")
			}
			if info.Status != StatusRunning || info.VNCPort != 0 {
				t.Fatalf("want running browser without VNC, got %+v", info)
			}
			if !strings.Contains(info.VNCError, tt.wantError) {
				t.Errorf("missing VNC error %q: %+v", tt.wantError, info)
			}
		})
	}
}

type vncLauncherFunc func(context.Context, LaunchSpec) (ProcessHandle, error)

func (f vncLauncherFunc) Launch(ctx context.Context, spec LaunchSpec) (ProcessHandle, error) {
	return f(ctx, spec)
}
