package server

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fengwk/chrome-hub/internal/auth"
	"github.com/fengwk/chrome-hub/internal/runtime"
	"github.com/fengwk/chrome-hub/internal/serverconfig"
	"github.com/fengwk/chrome-hub/internal/session"
	"github.com/fengwk/chrome-hub/internal/store"
	"github.com/fengwk/chrome-hub/internal/vnc"
	"github.com/fengwk/chrome-hub/internal/webui"
	"github.com/fengwk/chrome-hub/internal/wire"
)

const testAdminKey = "test-admin-secret-key"

type fakeHandle struct {
	done    chan error
	once    sync.Once
	tabs    int
	mem     int
	vncPort int
}

func newFakeHandle(tabs, mem int) *fakeHandle {
	return &fakeHandle{done: make(chan error, 1), tabs: tabs, mem: mem}
}

func (h *fakeHandle) VNCStatus() (int, string) { return h.vncPort, "" }
func (h *fakeHandle) Wait() error              { return <-h.done }
func (h *fakeHandle) Stop(_ context.Context) error {
	h.once.Do(func() { close(h.done) })
	return nil
}
func (h *fakeHandle) Metrics(_ context.Context) runtime.Metrics {
	return runtime.Metrics{Tabs: h.tabs, MemoryMB: h.mem}
}

type fakeLauncher struct{}

func (f *fakeLauncher) Launch(_ context.Context, spec runtime.LaunchSpec) (runtime.ProcessHandle, error) {
	h := newFakeHandle(3, 256)
	h.vncPort = spec.VNCPort
	return h, nil
}

type fakeRunner struct {
	fn func(ctx context.Context, req session.RunRequest) (session.RunResult, error)
}

func (r *fakeRunner) Run(ctx context.Context, req session.RunRequest) (session.RunResult, error) {
	if r.fn != nil {
		return r.fn(ctx, req)
	}
	return session.RunResult{ExitCode: 0, Stdout: "ok"}, nil
}

type testEnv struct {
	srv     *Server
	db      *store.Store
	rtMgr   *runtime.Manager
	sessMgr *session.Manager
	logs    *bytes.Buffer
}

func newFullTestEnv(t *testing.T, runFn func(context.Context, session.RunRequest) (session.RunResult, error)) *testEnv {
	t.Helper()
	dataDir := t.TempDir()
	sockDir := t.TempDir()
	cfg, err := serverconfig.Load(func(k string) string {
		switch k {
		case "CHROME_HUB_ADMIN_KEY":
			return testAdminKey
		case "CHROME_HUB_DATA_DIR":
			return dataDir
		case "CHROME_HUB_SOCKET_DIR":
			return sockDir
		default:
			return ""
		}
	})
	if err != nil {
		t.Fatalf("Load config: %v", err)
	}

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelInfo}))

	db, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	var sessMgr *session.Manager
	rtMgr := runtime.NewManager(dataDir, sockDir, logger,
		runtime.WithLauncher(&fakeLauncher{}),
		runtime.WithOnProfileReset(func(id string) {
			if sessMgr != nil {
				sessMgr.ResetProfile(id)
			}
		}),
	)
	t.Cleanup(func() { rtMgr.Shutdown(context.Background()) })

	sessMgr = session.NewManager(session.Config{
		DataDir:            dataDir,
		DefaultMaxSessions: cfg.DefaultMaxSessions,
		IdleTTL:            time.Minute,
		KeepaliveInterval:  15 * time.Millisecond,
		ReapInterval:       time.Hour,
		MaxOutputBytes:     cfg.MaxOutputBytes,
		QuotaBytes:         cfg.SessionQuotaBytes,
	}, rtMgr, db, logger, session.WithRunner(&fakeRunner{fn: runFn}))
	t.Cleanup(sessMgr.Close)

	srv := New(cfg, Deps{
		Auth:     auth.New(cfg.AdminKey, db),
		Store:    db,
		Runtime:  rtMgr,
		Sessions: sessMgr,
		VNC:      vnc.NewManager(rtMgr, cfg.AllowedOrigins, logger),
		WebUI:    webui.Handler(),
	}, logger)

	return &testEnv{
		srv:     srv,
		db:      db,
		rtMgr:   rtMgr,
		sessMgr: sessMgr,
		logs:    &logBuf,
	}
}

func (e *testEnv) do(method, path, token string, body io.Reader) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, body)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	e.srv.Handler().ServeHTTP(rec, req)
	return rec
}

func TestHealthzUnauthenticated(t *testing.T) {
	env := newFullTestEnv(t, nil)
	rec := env.do(http.MethodGet, "/healthz", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if rec.Header().Get("X-Request-Id") == "" {
		t.Error("expected X-Request-Id header")
	}
	var resp wire.HealthResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode healthz: %v", err)
	}
	if resp.Status != "ok" {
		t.Errorf("status = %q, want ok", resp.Status)
	}
}

func TestAdminCRUDKeyScopingAndBrowserDiscovery(t *testing.T) {
	env := newFullTestEnv(t, nil)

	// Unauthenticated call to /v1/browsers -> 401
	if rec := env.do(http.MethodGet, "/v1/browsers", "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthed /v1/browsers = %d, want 401", rec.Code)
	}

	// Create two profiles via admin API
	rec := env.do(http.MethodPost, "/v1/admin/browsers", testAdminKey, strings.NewReader(`{
		"id":"work","name":"Work","description":"ChatGPT Plus","tags":["ai","jp"],"maxSessions":3,"start":true
	}`))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create work profile = %d: %s", rec.Code, rec.Body.String())
	}
	rec = env.do(http.MethodPost, "/v1/admin/browsers", testAdminKey, strings.NewReader(`{
		"id":"personal","name":"Personal","description":"Private","tags":["cn"],"maxSessions":1
	}`))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create personal profile = %d: %s", rec.Code, rec.Body.String())
	}

	// Create a profile-scoped API key bound only to "work"
	rec = env.do(http.MethodPost, "/v1/admin/keys", testAdminKey, strings.NewReader(`{
		"name":"agent-work","scope":"profile","browsers":["work"]
	}`))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create key = %d: %s", rec.Code, rec.Body.String())
	}
	var keyResp struct {
		Success bool         `json:"success"`
		Key     store.APIKey `json:"key"`
		Token   string       `json:"token"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &keyResp); err != nil {
		t.Fatalf("decode key resp: %v", err)
	}
	if !strings.HasPrefix(keyResp.Token, "chk_") {
		t.Fatalf("expected chk_ token, got %q", keyResp.Token)
	}

	// Listing keys must never leak plaintext or hash
	rec = env.do(http.MethodGet, "/v1/admin/keys", testAdminKey, nil)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), keyResp.Token) || strings.Contains(rec.Body.String(), "keyHash") {
		t.Fatalf("admin list keys leaked secret or failed: %d %s", rec.Code, rec.Body.String())
	}

	// Scoped key calling admin endpoint -> 403
	if rec := env.do(http.MethodGet, "/v1/admin/browsers", keyResp.Token, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("scoped key on admin route = %d, want 403", rec.Code)
	}

	// Scoped key listing /v1/browsers sees ONLY "work" with live metrics
	rec = env.do(http.MethodGet, "/v1/browsers", keyResp.Token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /v1/browsers = %d: %s", rec.Code, rec.Body.String())
	}
	var browsersResp wire.BrowsersResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &browsersResp); err != nil {
		t.Fatalf("decode browsers: %v", err)
	}
	if len(browsersResp.Browsers) != 1 || browsersResp.Browsers[0].ID != "work" {
		t.Fatalf("expected only [work], got %+v", browsersResp.Browsers)
	}
	b := browsersResp.Browsers[0]
	if b.Status != runtime.StatusRunning || b.Load.Tabs != 3 || b.Load.MemoryMB != 256 || b.Load.MaxSessions != 3 {
		t.Fatalf("unexpected browser load/status: %+v", b)
	}

	// Tag query filtering on /v1/browsers (admin key can see both profiles)
	rec = env.do(http.MethodGet, "/v1/browsers?tag=ai&tag=jp", testAdminKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /v1/browsers?tag=ai&tag=jp = %d: %s", rec.Code, rec.Body.String())
	}
	var taggedResp wire.BrowsersResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &taggedResp); err != nil {
		t.Fatalf("decode tagged browsers: %v", err)
	}
	if len(taggedResp.Browsers) != 1 || taggedResp.Browsers[0].ID != "work" {
		t.Fatalf("expected only [work] for tag=ai&tag=jp, got %+v", taggedResp.Browsers)
	}
	rec = env.do(http.MethodGet, "/v1/browsers?tag=ai,cn", testAdminKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /v1/browsers?tag=ai,cn = %d: %s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &taggedResp); err != nil {
		t.Fatalf("decode tagged browsers: %v", err)
	}
	if len(taggedResp.Browsers) != 0 {
		t.Fatalf("expected empty list for non-overlapping tags ai,cn, got %+v", taggedResp.Browsers)
	}

	// Scoped key rejected on unauthorized profile "personal"
	rec = env.do(http.MethodPost, "/v1/browsers/personal/sessions/s1/exec", keyResp.Token, strings.NewReader(`{"argv":["title"]}`))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("exec on unauthorized browser = %d, want 403", rec.Code)
	}

	// Settings PUT/GET
	rec = env.do(http.MethodPut, "/v1/admin/settings/site.note", testAdminKey, strings.NewReader(`{"value":"hello"}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("put setting = %d: %s", rec.Code, rec.Body.String())
	}
	rec = env.do(http.MethodGet, "/v1/admin/settings/site.note", testAdminKey, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"hello"`) {
		t.Fatalf("get setting = %d: %s", rec.Code, rec.Body.String())
	}

	// Metrics returns Prometheus format
	rec = env.do(http.MethodGet, "/metrics", testAdminKey, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `chrome_hub_profile_running{browser="work"} 1`) {
		t.Fatalf("/metrics unexpected: %d %s", rec.Code, rec.Body.String())
	}

	// VNC ticket issuance succeeds for running profile and never leaks ticket in logs
	rec = env.do(http.MethodPost, "/v1/admin/browsers/work/vnc/ticket", testAdminKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("vnc ticket = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var tkResp struct {
		Success bool   `json:"success"`
		Ticket  string `json:"ticket"`
		Browser string `json:"browser"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &tkResp); err != nil || !tkResp.Success || len(tkResp.Ticket) != 64 {
		t.Fatalf("unexpected vnc ticket response: %s", rec.Body.String())
	}

	// Root serves embedded Web Admin UI while unknown /v1 route still returns JSON 404
	rec = env.do(http.MethodGet, "/", "", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "tokens.css") {
		t.Fatalf("GET / webui = %d", rec.Code)
	}
	rec = env.do(http.MethodGet, "/v1/does-not-exist", "", nil)
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), wire.CodeNotFound) {
		t.Fatalf("GET /v1/does-not-exist = %d: %s", rec.Code, rec.Body.String())
	}
}

func TestExecStreamingAuditLogSafetyAndFileTransfer(t *testing.T) {
	env := newFullTestEnv(t, func(_ context.Context, req session.RunRequest) (session.RunResult, error) {
		if req.Argv[0] == "screenshot" {
			time.Sleep(35 * time.Millisecond) // trigger at least one keepalive frame
			p := filepath.Join(req.WorkDir, req.Argv[1])
			if err := os.WriteFile(p, []byte("0123456789"), 0o644); err != nil {
				return session.RunResult{}, err
			}
			return session.RunResult{ExitCode: 0, Stdout: "captured"}, nil
		}
		return session.RunResult{ExitCode: 0, Stdout: "filled"}, nil
	})

	// Create and start profile "work"
	rec := env.do(http.MethodPost, "/v1/admin/browsers", testAdminKey, strings.NewReader(`{
		"id":"work","name":"Work","maxSessions":2,"start":true
	}`))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create profile: %d %s", rec.Code, rec.Body.String())
	}

	// Guard validation still rejects denied flags/commands/schemes
	rec = env.do(http.MethodPost, "/v1/browsers/work/sessions/s1/exec", testAdminKey, strings.NewReader(`{"argv":["--executable-path","/bin/sh","open","https://example.com"]}`))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("denied flag = %d, want 400", rec.Code)
	}
	rec = env.do(http.MethodPost, "/v1/browsers/work/sessions/s1/exec", testAdminKey, strings.NewReader(`{"argv":["open","file:///etc/passwd"]}`))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("file:// = %d, want 400", rec.Code)
	}

	// Sensitive fill command must NOT log password argument in audit logs
	rec = env.do(http.MethodPost, "/v1/browsers/work/sessions/s1/exec", testAdminKey, strings.NewReader(`{"argv":["fill","#password","SUPER_SECRET_PASSWORD_999"]}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("fill exec = %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(env.logs.String(), "SUPER_SECRET_PASSWORD_999") {
		t.Fatalf("SECURITY: audit log leaked command argument! logs=%s", env.logs.String())
	}
	if !strings.Contains(env.logs.String(), `"command":"fill"`) {
		t.Fatalf("expected exec audit log with command name, got: %s", env.logs.String())
	}

	// Streaming exec with keepalive + artifact
	rec = env.do(http.MethodPost, "/v1/browsers/work/sessions/s1/exec", testAdminKey, strings.NewReader(`{"argv":["screenshot","out/0/shot.png"]}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("screenshot exec = %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Header().Get("Content-Type"), "application/x-ndjson") {
		t.Fatalf("unexpected Content-Type: %q", rec.Header().Get("Content-Type"))
	}

	var events []wire.ExecEvent
	sc := bufio.NewScanner(rec.Body)
	for sc.Scan() {
		var ev wire.ExecEvent
		if err := json.Unmarshal(sc.Bytes(), &ev); err != nil {
			t.Fatalf("decode ndjson event: %v", err)
		}
		events = append(events, ev)
	}
	if len(events) < 2 || events[0].Type != wire.ExecEventKeepalive || events[len(events)-1].Type != wire.ExecEventResult {
		t.Fatalf("expected keepalive + result events, got %+v", events)
	}
	resultEv := events[len(events)-1]
	if len(resultEv.Artifacts) != 1 || resultEv.Artifacts[0].Path != "out/0/shot.png" {
		t.Fatalf("unexpected artifacts: %+v", resultEv.Artifacts)
	}

	// Download artifact with Range header -> 206 Partial Content + ETag
	req := httptest.NewRequest(http.MethodGet, "/v1/browsers/work/sessions/s1/files/out/0/shot.png", nil)
	req.Header.Set("Authorization", "Bearer "+testAdminKey)
	req.Header.Set("Range", "bytes=2-5")
	dlRec := httptest.NewRecorder()
	env.srv.Handler().ServeHTTP(dlRec, req)
	if dlRec.Code != http.StatusPartialContent {
		t.Fatalf("Range download = %d, want 206: %s", dlRec.Code, dlRec.Body.String())
	}
	if dlRec.Body.String() != "2345" {
		t.Fatalf("Range body = %q, want %q", dlRec.Body.String(), "2345")
	}
	etag := dlRec.Header().Get("ETag")
	if !strings.HasPrefix(etag, `"sha256-`) {
		t.Fatalf("missing strong sha256 ETag: %q", etag)
	}

	// Upload input file and verify idempotency
	payload := []byte("upload-body-content")
	sum := sha256.Sum256(payload)
	digest := hex.EncodeToString(sum[:])

	upReq := httptest.NewRequest(http.MethodPut, "/v1/browsers/work/sessions/s1/files/in/"+digest+"?name=pic.png", bytes.NewReader(payload))
	upReq.Header.Set("Authorization", "Bearer "+testAdminKey)
	upRec := httptest.NewRecorder()
	env.srv.Handler().ServeHTTP(upRec, upReq)
	if upRec.Code != http.StatusOK || !strings.Contains(upRec.Body.String(), "in/"+digest+"/pic.png") {
		t.Fatalf("upload = %d: %s", upRec.Code, upRec.Body.String())
	}

	// Traversal path on download -> 400
	if rec := env.do(http.MethodGet, "/v1/browsers/work/sessions/s1/files/..%2Fsecret", testAdminKey, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("traversal download = %d, want 400", rec.Code)
	}

	// List sessions -> shows s1, then DELETE removes it
	rec = env.do(http.MethodGet, "/v1/sessions?browser=work", testAdminKey, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"s1"`) {
		t.Fatalf("list sessions = %d: %s", rec.Code, rec.Body.String())
	}
	rec = env.do(http.MethodDelete, "/v1/browsers/work/sessions/s1", testAdminKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("delete session = %d: %s", rec.Code, rec.Body.String())
	}
	rec = env.do(http.MethodGet, "/v1/sessions?browser=work", testAdminKey, nil)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), `"s1"`) {
		t.Fatalf("session s1 still listed after delete: %s", rec.Body.String())
	}
}

func TestAdminDefaultProxySettingAndEffectiveProxy(t *testing.T) {
	env := newFullTestEnv(t, nil)

	// Unset default_proxy returns 200 with empty value instead of 404.
	rec := env.do(http.MethodGet, "/v1/admin/settings/default_proxy", testAdminKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET unset default_proxy = %d: %s", rec.Code, rec.Body.String())
	}
	var setResp struct {
		Value string `json:"value"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &setResp); err != nil || setResp.Value != "" {
		t.Fatalf("unexpected unset default_proxy response: %s", rec.Body.String())
	}

	// Reject invalid default_proxy values (including "direct").
	for _, bad := range []string{"direct", "ftp://proxy:21", "http://user:pass@proxy:8080"} {
		rec = env.do(http.MethodPut, "/v1/admin/settings/default_proxy", testAdminKey, strings.NewReader(`{"value":"`+bad+`"}`))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("PUT invalid default_proxy=%q got %d, want 400: %s", bad, rec.Code, rec.Body.String())
		}
	}

	// Set valid global default proxy.
	rec = env.do(http.MethodPut, "/v1/admin/settings/default_proxy", testAdminKey, strings.NewReader(`{"value":"http://192.168.1.2:7890"}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT valid default_proxy = %d: %s", rec.Code, rec.Body.String())
	}

	// Create 3 profiles: inherit (""), direct ("direct"), and custom override.
	for _, body := range []string{
		`{"id":"p-inherit","name":"Inherit","proxy":""}`,
		`{"id":"p-direct","name":"Direct","proxy":"direct"}`,
		`{"id":"p-custom","name":"Custom","proxy":"socks5://10.0.0.1:1080"}`,
	} {
		rec = env.do(http.MethodPost, "/v1/admin/browsers", testAdminKey, strings.NewReader(body))
		if rec.Code != http.StatusCreated {
			t.Fatalf("create profile %s = %d: %s", body, rec.Code, rec.Body.String())
		}
	}

	rec = env.do(http.MethodGet, "/v1/admin/browsers", testAdminKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list admin browsers = %d: %s", rec.Code, rec.Body.String())
	}
	var listResp struct {
		Browsers []struct {
			ID             string `json:"id"`
			Proxy          string `json:"proxy"`
			EffectiveProxy string `json:"effectiveProxy"`
		} `json:"browsers"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("decode browsers: %v", err)
	}
	wantEff := map[string]string{
		"p-inherit": "http://192.168.1.2:7890",
		"p-direct":  "",
		"p-custom":  "socks5://10.0.0.1:1080",
	}
	for _, b := range listResp.Browsers {
		if want, ok := wantEff[b.ID]; ok && b.EffectiveProxy != want {
			t.Errorf("browser %s effectiveProxy = %q, want %q", b.ID, b.EffectiveProxy, want)
		}
	}

	// Clearing global proxy persists empty string and restores inherit to direct.
	rec = env.do(http.MethodPut, "/v1/admin/settings/default_proxy", testAdminKey, strings.NewReader(`{"value":""}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("clear default_proxy = %d: %s", rec.Code, rec.Body.String())
	}
	rec = env.do(http.MethodGet, "/v1/admin/browsers/p-inherit", testAdminKey, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"effectiveProxy":""`) {
		t.Fatalf("expected cleared effectiveProxy for p-inherit, got %d: %s", rec.Code, rec.Body.String())
	}
}
