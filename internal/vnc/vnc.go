package vnc

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/fengwk/chrome-hub/internal/runtime"
	"github.com/fengwk/chrome-hub/internal/wire"
)

const (
	defaultTicketTTL = 30 * time.Second
	dialTimeout      = 5 * time.Second
)

// RuntimeProvider is the minimal runtime interface needed to locate a profile's VNC port.
type RuntimeProvider interface {
	GetRunning(profileID string) (runtime.InstanceInfo, error)
}

// Ticket represents a short-lived, single-use, profile-bound WebSocket VNC ticket.
type Ticket struct {
	Token            string `json:"ticket"`
	Browser          string `json:"browser"`
	ExpiresInSeconds int64  `json:"expiresInSeconds"`
}

type storedTicket struct {
	browser   string
	expiresAt time.Time
}

// Manager issues single-use VNC tickets and proxies authenticated WebSocket
// streams to each profile's loopback x11vnc port.
type Manager struct {
	runtime        RuntimeProvider
	allowedOrigins []string
	ticketTTL      time.Duration
	now            func() time.Time
	logger         *slog.Logger

	mu      sync.Mutex
	tickets map[string]storedTicket
}

// Option customizes Manager construction (primarily for tests).
type Option func(*Manager)

// WithTicketTTL overrides the default 30-second VNC ticket TTL.
func WithTicketTTL(d time.Duration) Option {
	return func(m *Manager) { m.ticketTTL = d }
}

// WithClock overrides the clock source.
func WithClock(fn func() time.Time) Option {
	return func(m *Manager) { m.now = fn }
}

// NewManager creates a VNC ticket manager and WebSocket-to-RFB proxy.
func NewManager(rt RuntimeProvider, allowedOrigins []string, logger *slog.Logger, opts ...Option) *Manager {
	if logger == nil {
		logger = slog.New(slog.NewJSONHandler(io.Discard, nil))
	}
	m := &Manager{
		runtime:        rt,
		allowedOrigins: append([]string(nil), allowedOrigins...),
		ticketTTL:      defaultTicketTTL,
		now:            func() time.Time { return time.Now().UTC() },
		logger:         logger,
		tickets:        make(map[string]storedTicket),
	}
	for _, opt := range opts {
		opt(m)
	}
	return m
}

// IssueTicket mints a 256-bit single-use ticket bound to browser if it is currently running.
func (m *Manager) IssueTicket(browser string) (Ticket, int, *wire.ErrorEnvelope) {
	if m.runtime == nil {
		env := wire.NewError(wire.CodeNotImplemented, "runtime manager is not configured", false)
		return Ticket{}, http.StatusNotImplemented, &env
	}
	inst, err := m.runtime.GetRunning(browser)
	if err != nil {
		if errors.Is(err, runtime.ErrProfileStarting) {
			env := wire.NewError(wire.CodeProfileNotRunning, fmt.Sprintf("browser profile %q is starting", browser), true)
			return Ticket{}, http.StatusServiceUnavailable, &env
		}
		env := wire.NewError(wire.CodeProfileNotRunning, fmt.Sprintf("browser profile %q is not running", browser), false)
		return Ticket{}, http.StatusServiceUnavailable, &env
	}
	if inst.VNCPort <= 0 {
		env := wire.NewError(wire.CodeVNCUnavailable, fmt.Sprintf("browser profile %q is running but VNC is unavailable", browser), false)
		return Ticket{}, http.StatusServiceUnavailable, &env
	}

	var buf [32]byte
	if _, err := rand.Read(buf[:]); err != nil {
		env := wire.NewError(wire.CodeInternalError, fmt.Sprintf("generate vnc ticket: %v", err), false)
		return Ticket{}, http.StatusInternalServerError, &env
	}
	token := hex.EncodeToString(buf[:])
	now := m.now()

	m.mu.Lock()
	m.purgeExpiredLocked(now)
	m.tickets[token] = storedTicket{
		browser:   browser,
		expiresAt: now.Add(m.ticketTTL),
	}
	m.mu.Unlock()

	return Ticket{
		Token:            token,
		Browser:          browser,
		ExpiresInSeconds: int64(m.ticketTTL.Seconds()),
	}, http.StatusOK, nil
}

// ConsumeTicket atomically validates and deletes a single-use ticket for browser.
func (m *Manager) ConsumeTicket(token, browser string) bool {
	if token == "" || browser == "" {
		return false
	}
	now := m.now()

	m.mu.Lock()
	defer m.mu.Unlock()
	m.purgeExpiredLocked(now)

	rec, ok := m.tickets[token]
	if !ok {
		return false
	}
	delete(m.tickets, token)
	if rec.browser != browser || now.After(rec.expiresAt) {
		return false
	}
	return true
}

// ServeWS upgrades an authenticated VNC WebSocket request and bridges binary
// frames directly to the profile's loopback x11vnc TCP port.
func (m *Manager) ServeWS(w http.ResponseWriter, r *http.Request, browser string) {
	if !m.isOriginAllowed(r) {
		writeJSONError(w, http.StatusForbidden, wire.NewError(wire.CodeForbidden, "WebSocket origin not allowed", false))
		return
	}

	ticket := strings.TrimSpace(r.URL.Query().Get("ticket"))
	if !m.ConsumeTicket(ticket, browser) {
		writeJSONError(w, http.StatusUnauthorized, wire.NewError(wire.CodeUnauthorized, "invalid, expired, or already used VNC ticket", false))
		return
	}

	if m.runtime == nil {
		writeJSONError(w, http.StatusNotImplemented, wire.NewError(wire.CodeNotImplemented, "runtime manager is not configured", false))
		return
	}
	inst, err := m.runtime.GetRunning(browser)
	if err != nil {
		writeJSONError(w, http.StatusServiceUnavailable, wire.NewError(wire.CodeProfileNotRunning, fmt.Sprintf("browser profile %q is not running", browser), false))
		return
	}
	if inst.VNCPort <= 0 {
		writeJSONError(w, http.StatusServiceUnavailable, wire.NewError(wire.CodeVNCUnavailable, fmt.Sprintf("browser profile %q is running but VNC is unavailable", browser), false))
		return
	}

	vncAddr := fmt.Sprintf("127.0.0.1:%d", inst.VNCPort)
	dialer := &net.Dialer{Timeout: dialTimeout}
	tcpConn, err := dialer.DialContext(r.Context(), "tcp", vncAddr)
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, wire.NewError(wire.CodeHubUnreachable, fmt.Sprintf("connect to local VNC %s: %v", vncAddr, err), true))
		return
	}
	defer tcpConn.Close()

	// Origin was already validated strictly above so we can return structured JSON 403.
	wsConn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		Subprotocols:       []string{"binary"},
		InsecureSkipVerify: true,
	})
	if err != nil {
		m.logger.Warn("vnc websocket accept failed", "browser", browser, "error", err)
		return
	}
	// VNC framebuffers can emit large binary rectangles; raise read limit from default 32 KiB.
	wsConn.SetReadLimit(16 * 1024 * 1024)

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	netWS := websocket.NetConn(ctx, wsConn, websocket.MessageBinary)
	defer netWS.Close()

	m.logger.Info("vnc session connected", "browser", browser)

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(tcpConn, netWS)
		_ = tcpConn.Close()
		cancel()
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(netWS, tcpConn)
		_ = netWS.Close()
		cancel()
	}()
	wg.Wait()

	m.logger.Info("vnc session closed", "browser", browser)
}

func (m *Manager) isOriginAllowed(r *http.Request) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		// Allow non-browser WebSocket clients only when no explicit origin allowlist is enforced.
		return len(m.allowedOrigins) == 0
	}

	u, err := url.Parse(origin)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return false
	}

	if len(m.allowedOrigins) > 0 {
		normalized := strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host)
		for _, allowed := range m.allowedOrigins {
			if strings.EqualFold(allowed, normalized) {
				return true
			}
		}
		return false
	}

	// Default policy: strict same-host origin check against Host header.
	return strings.EqualFold(u.Host, r.Host)
}

func (m *Manager) purgeExpiredLocked(now time.Time) {
	for tok, rec := range m.tickets {
		if now.After(rec.expiresAt) {
			delete(m.tickets, tok)
		}
	}
}

func writeJSONError(w http.ResponseWriter, status int, env wire.ErrorEnvelope) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(env)
}
