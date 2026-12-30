package runtime

import (
	"context"
	"fmt"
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
		{"never listens", "exec sleep 30", "not ready"},
		{"exits after ready", "while [ ! -f \"$0.exit\" ]; do sleep 0.02; done", "x11vnc exited"},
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

			ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
			defer cancel()
			var vncListener net.Listener
			defer func() {
				if vncListener != nil {
					_ = vncListener.Close()
				}
			}()
			launcher := &OSLauncher{ChromeBinary: chromeBin, XvfbBinary: "/usr/bin/true", OpenboxBin: "/usr/bin/true", X11VNCBinary: vncBin}
			mgr := NewManager(dir, dir, nil, WithLauncher(vncLauncherFunc(func(ctx context.Context, spec LaunchSpec) (ProcessHandle, error) {
				spec.CDPPort = cdp.Listener.Addr().(*net.TCPAddr).Port
				if tt.name == "exits after ready" {
					var err error
					vncListener, err = net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", spec.VNCPort))
					if err != nil {
						return nil, err
					}
					go serveMockRFB(vncListener)
				}
				return launcher.Launch(ctx, spec)
			})))
			defer mgr.Shutdown(context.Background())
			info, err := mgr.Start(ctx, store.Profile{ID: "mock"})
			if err != nil {
				t.Fatalf("CDP is ready, VNC failure should not prevent Start: %v", err)
			}
			if vncListener != nil {
				if info.VNCPort != vncListener.Addr().(*net.TCPAddr).Port {
					t.Fatalf("ready VNC: %+v", info)
				}
				if err := os.WriteFile(vncBin+".exit", nil, 0o600); err != nil {
					t.Fatal(err)
				}
				for info.VNCPort != 0 && ctx.Err() == nil {
					time.Sleep(5 * time.Millisecond)
					info = mgr.Status("mock")
				}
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

func serveMockRFB(ln net.Listener) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		_, _ = conn.Write([]byte("RFB 003.008\n"))
		_ = conn.Close()
	}
}

type vncLauncherFunc func(context.Context, LaunchSpec) (ProcessHandle, error)

func (f vncLauncherFunc) Launch(ctx context.Context, spec LaunchSpec) (ProcessHandle, error) {
	return f(ctx, spec)
}
