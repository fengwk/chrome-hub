package vnc

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/fengwk/chrome-hub/internal/runtime"
)

type fakeRuntime struct {
	inst map[string]runtime.InstanceInfo
}

func (f *fakeRuntime) GetRunning(profileID string) (runtime.InstanceInfo, error) {
	inst, ok := f.inst[profileID]
	if !ok {
		return runtime.InstanceInfo{}, runtime.ErrProfileNotRunning
	}
	return inst, nil
}

func TestRunningBrowserWithoutVNC(t *testing.T) {
	rt := &fakeRuntime{inst: map[string]runtime.InstanceInfo{
		"work": {ProfileID: "work", Status: runtime.StatusRunning, VNCPort: 0},
	}}
	ticket, status, env := NewManager(rt, nil, nil).IssueTicket("work")
	if status != http.StatusServiceUnavailable || env == nil || env.Code != "vnc_unavailable" || ticket.Token != "" {
		t.Fatalf("missing VNC must not be reported as a stopped browser: status=%d error=%v", status, env)
	}
}

func TestTicketSingleUseScopeAndExpiry(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	rt := &fakeRuntime{inst: map[string]runtime.InstanceInfo{
		"work": {ProfileID: "work", Status: runtime.StatusRunning, VNCPort: 5901},
	}}
	mgr := NewManager(rt, nil, nil, WithTicketTTL(30*time.Second), WithClock(func() time.Time { return now }))

	// Stopped profile rejected
	if _, status, env := mgr.IssueTicket("missing"); status != http.StatusServiceUnavailable || env == nil {
		t.Fatalf("expected 503 for stopped profile, got %d %+v", status, env)
	}

	tk, status, env := mgr.IssueTicket("work")
	if status != http.StatusOK || env != nil || len(tk.Token) != 64 {
		t.Fatalf("IssueTicket failed: status=%d env=%+v tk=%+v", status, env, tk)
	}

	// Wrong browser consumes and rejects (prevents probing)
	if mgr.ConsumeTicket(tk.Token, "other") {
		t.Fatal("ticket accepted for wrong browser")
	}
	// Re-using same token after failed wrong-browser attempt also rejected
	if mgr.ConsumeTicket(tk.Token, "work") {
		t.Fatal("ticket should be single-use")
	}

	// Valid single-use consume
	tk2, _, _ := mgr.IssueTicket("work")
	if !mgr.ConsumeTicket(tk2.Token, "work") {
		t.Fatal("expected valid ticket consume to succeed")
	}
	if mgr.ConsumeTicket(tk2.Token, "work") {
		t.Fatal("expected second consume of same ticket to fail")
	}

	// Expired ticket rejected
	tk3, _, _ := mgr.IssueTicket("work")
	now = now.Add(31 * time.Second)
	if mgr.ConsumeTicket(tk3.Token, "work") {
		t.Fatal("expected expired ticket to fail")
	}
}

func TestWebSocketProxyBridgesRFBAndEnforcesOrigin(t *testing.T) {
	// Start mock loopback TCP RFB server
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen tcp: %v", err)
	}
	defer ln.Close()

	go func() {
		conn, acceptErr := ln.Accept()
		if acceptErr != nil {
			return
		}
		defer conn.Close()
		_, _ = conn.Write([]byte("RFB 003.008\n"))
		buf := make([]byte, 12)
		if _, err := io.ReadFull(conn, buf); err == nil {
			_, _ = conn.Write([]byte("ACK:" + string(buf)))
		}
	}()

	vncPort := ln.Addr().(*net.TCPAddr).Port
	rt := &fakeRuntime{inst: map[string]runtime.InstanceInfo{
		"work": {ProfileID: "work", Status: runtime.StatusRunning, VNCPort: vncPort},
	}}
	mgr := NewManager(rt, []string{"https://admin.example.com"}, nil)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mgr.ServeWS(w, r, "work")
	}))
	defer ts.Close()

	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http")

	// 1. Disallowed origin rejected with 403 before consuming ticket
	tk, _, _ := mgr.IssueTicket("work")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	_, resp, err := websocket.Dial(ctx, wsURL+"?ticket="+tk.Token, &websocket.DialOptions{
		HTTPHeader: http.Header{"Origin": []string{"https://evil.example.com"}},
	})
	if err == nil || resp == nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for disallowed origin, got err=%v resp=%v", err, resp)
	}

	// 2. Allowed origin + valid ticket bridges RFB traffic bidirectionally
	c, resp, err := websocket.Dial(ctx, wsURL+"?ticket="+tk.Token, &websocket.DialOptions{
		Subprotocols: []string{"binary"},
		HTTPHeader:   http.Header{"Origin": []string{"https://admin.example.com"}},
	})
	if err != nil {
		t.Fatalf("websocket dial failed: %v (resp=%v)", err, resp)
	}
	defer c.CloseNow()

	typ, data, err := c.Read(ctx)
	if err != nil || typ != websocket.MessageBinary || string(data) != "RFB 003.008\n" {
		t.Fatalf("read RFB banner failed: typ=%v data=%q err=%v", typ, string(data), err)
	}
	if err := c.Write(ctx, websocket.MessageBinary, []byte("RFB 003.008\n")); err != nil {
		t.Fatalf("write RFB version failed: %v", err)
	}
	_, ack, err := c.Read(ctx)
	if err != nil || string(ack) != "ACK:RFB 003.008\n" {
		t.Fatalf("read RFB ack failed: ack=%q err=%v", string(ack), err)
	}
	_ = c.Close(websocket.StatusNormalClosure, "done")

	// 3. Replaying the same ticket fails with 401
	_, resp2, err2 := websocket.Dial(ctx, wsURL+"?ticket="+tk.Token, &websocket.DialOptions{
		HTTPHeader: http.Header{"Origin": []string{"https://admin.example.com"}},
	})
	if err2 == nil || resp2 == nil || resp2.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 on replayed ticket, got err=%v resp=%v", err2, resp2)
	}
}
