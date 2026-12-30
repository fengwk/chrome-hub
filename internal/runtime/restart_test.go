package runtime

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fengwk/chrome-hub/internal/store"
)

func TestCrashRestartUsesLatestPersistedProfile(t *testing.T) {
	for _, name := range []string{"proxy changed to direct", "disabled", "deleted"} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			db, err := store.Open(":memory:")
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			profile, err := db.CreateProfile(ctx, store.Profile{ID: "work", Name: "Work", Enabled: true, MaxSessions: 2, Proxy: "http://old.example:8080"})
			if err != nil {
				t.Fatal(err)
			}

			var calls atomic.Int32
			restarting := make(chan struct{})
			resume := make(chan struct{})
			resumeLaunch := sync.OnceFunc(func() { close(resume) })
			launcher := &fakeLauncher{}
			m := NewManager(t.TempDir(), t.TempDir(), nil,
				WithLauncher(launcher), WithRestartDelay(0), WithProfileLoader(db.GetProfile),
				WithDefaultProxyResolver(func(ctx context.Context) string {
					if calls.Add(1) == 2 {
						close(restarting)
						select {
						case <-resume:
						case <-ctx.Done():
						}
					}
					return "http://global.example:8080"
				}),
			)
			defer m.Shutdown(context.Background())
			defer resumeLaunch()
			if _, err = m.Start(ctx, profile); err != nil {
				t.Fatal(err)
			}
			launcher.handles[0].exit(errors.New("chrome crashed"))
			select {
			case <-restarting:
			case <-ctx.Done():
				t.Fatal("auto-restart never entered launch preparation")
			}

			// Change the row after backoff, while restart preparation is in progress.
			switch name {
			case "proxy changed to direct":
				profile.Proxy = store.ProxyDirect
				_, err = db.UpdateProfile(ctx, profile)
			case "disabled":
				profile.Enabled = false
				_, err = db.UpdateProfile(ctx, profile)
			case "deleted":
				err = db.DeleteProfile(ctx, profile.ID)
			}
			if err != nil {
				t.Fatal(err)
			}
			resumeLaunch()
			inst, _ := m.instance(profile.ID, false)
			inst.lifecycle.Lock() // Barrier: the restart held this lock when it signaled restarting.
			defer inst.lifecycle.Unlock()

			launcher.mu.Lock()
			defer launcher.mu.Unlock()
			if name == "proxy changed to direct" {
				if len(launcher.specs) != 2 {
					t.Fatalf("launches = %d; want initial launch and auto-restart", len(launcher.specs))
				}
				if got := launcher.specs[1]; got.EffectiveProxy != "" || got.Profile.Proxy != store.ProxyDirect {
					t.Errorf("restart used stale proxy: effective=%q persisted=%q", got.EffectiveProxy, got.Profile.Proxy)
				}
			} else if len(launcher.specs) != 1 {
				t.Errorf("unexpected auto-restart of %s profile; launches=%d", name, len(launcher.specs))
			}
		})
	}
}
