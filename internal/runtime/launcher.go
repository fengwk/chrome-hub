package runtime

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/fengwk/chrome-hub/internal/store"
)

// OSLauncher starts real Xvfb + openbox + x11vnc + Google Chrome processes.
type OSLauncher struct {
	ChromeBinary string
	XvfbBinary   string
	OpenboxBin   string
	X11VNCBinary string
}

type osProcessGroup struct {
	cdpPort  int
	chrome   *childProcess
	aux      []*childProcess
	vnc      *childProcess
	vncPort  int
	vncError string
	stopMu   sync.Mutex
}

// Launch starts the profile, requiring CDP readiness but treating VNC as optional.
func (l *OSLauncher) Launch(ctx context.Context, spec LaunchSpec) (ProcessHandle, error) {
	chromeBin := firstOr(l.ChromeBinary, "google-chrome-stable")
	xvfbBin := firstOr(l.XvfbBinary, "Xvfb")
	openboxBin := firstOr(l.OpenboxBin, "openbox")
	vncBin := firstOr(l.X11VNCBinary, "x11vnc")

	pg := &osProcessGroup{cdpPort: spec.CDPPort}
	fail := func(err error) (ProcessHandle, error) {
		stopCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if cleanupErr := pg.Stop(stopCtx); cleanupErr != nil {
			return pg, errors.Join(err, fmt.Errorf("clean up partial launch: %w", cleanupErr))
		}
		return nil, err
	}

	screenW, screenH := spec.ScreenWidth, spec.ScreenHeight
	if screenW <= 0 || screenH <= 0 {
		screenW, screenH = defaultScreenWidth, defaultScreenHeight
	}

	// 1. Xvfb
	xvfb, err := startSubprocess(spec, "xvfb.log", xvfbBin,
		spec.Display, "-screen", "0", fmt.Sprintf("%dx%dx24", screenW, screenH), "-ac", "+extension", "GLX", "+render", "-noreset")
	if err != nil {
		return fail(fmt.Errorf("start Xvfb: %w", err))
	}
	pg.aux = append(pg.aux, xvfb)
	if err := pause(ctx, 350*time.Millisecond); err != nil {
		return fail(err)
	}

	// 2. openbox (best effort window manager)
	if ob, err := startSubprocess(spec, "openbox.log", openboxBin); err == nil {
		pg.aux = append(pg.aux, ob)
		if err := pause(ctx, 150*time.Millisecond); err != nil {
			return fail(err)
		}
	}

	// 3. x11vnc bound strictly to loopback
	if spec.VNCPort <= 0 {
		pg.vncError = "could not allocate a loopback VNC port"
	} else if vnc, err := startSubprocess(spec, "x11vnc.log", vncBin,
		"-display", spec.Display,
		"-localhost",
		"-rfbport", strconv.Itoa(spec.VNCPort),
		"-forever", "-shared", "-nopw", "-noxdamage",
	); err != nil {
		pg.vncError = fmt.Sprintf("start x11vnc: %v", err)
	} else {
		pg.vnc = vnc
		pg.aux = append(pg.aux, vnc)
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

	pg.chrome, err = startSubprocess(spec, "chrome.log", chromeBin, chromeArgs...)
	if err != nil {
		return fail(fmt.Errorf("start Chrome: %w", err))
	}
	if err := waitForCDPReady(ctx, spec.CDPPort, pg.chrome); err != nil {
		return fail(err)
	}
	if pg.vnc != nil {
		if err := waitForVNCReady(ctx, spec.VNCPort, pg.vnc); err != nil {
			pg.vncError = err.Error()
		} else {
			pg.vncPort = spec.VNCPort
		}
	}
	return pg, nil
}

func (pg *osProcessGroup) Wait() error {
	<-pg.chrome.done
	return pg.chrome.err
}

func (pg *osProcessGroup) Stop(ctx context.Context) error {
	pg.stopMu.Lock()
	defer pg.stopMu.Unlock()

	var stopErr error
	if c := pg.chrome; c != nil && !c.cleaned {
		// Graceful Chrome shutdown first so cookies flush to disk (up to 5s).
		_ = c.process.Signal(syscall.SIGTERM)
		grace, cancel := context.WithTimeout(ctx, 5*time.Second)
		select {
		case <-c.done:
		case <-grace.Done():
		}
		cancel()
		// The Chrome leader may already have exited; kill remaining group members too.
		stopErr = c.forceStop()
	}

	activeAux := false
	for _, c := range pg.aux {
		if !c.cleaned && !c.leaderReplaced() {
			if err := syscall.Kill(-c.process.Pid, syscall.SIGTERM); !errors.Is(err, syscall.ESRCH) {
				activeAux = true
			}
		}
	}
	if activeAux {
		_ = pause(ctx, 150*time.Millisecond)
	}
	for _, c := range pg.aux {
		if !c.cleaned {
			stopErr = errors.Join(stopErr, c.forceStop())
		}
	}
	return stopErr
}

func waitForCDPReady(ctx context.Context, port int, chrome *childProcess) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	endpoint := fmt.Sprintf("http://127.0.0.1:%d/json/version", port)
	client := &http.Client{Timeout: 500 * time.Millisecond}

	for ctx.Err() == nil {
		select {
		case <-chrome.done:
			return fmt.Errorf("chrome exited before CDP became ready: %v", chrome.err)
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
		_ = pause(ctx, 200*time.Millisecond)
	}
	return fmt.Errorf("waiting for Chrome CDP on 127.0.0.1:%d: %w", port, ctx.Err())
}

func pause(ctx context.Context, duration time.Duration) error {
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func firstOr(v, fallback string) string {
	if strings.TrimSpace(v) != "" {
		return v
	}
	return fallback
}
