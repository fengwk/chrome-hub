package server

import (
	"context"
	"io"
	"net/http"

	"github.com/fengwk/chrome-hub/internal/auth"
	"github.com/fengwk/chrome-hub/internal/runtime"
	"github.com/fengwk/chrome-hub/internal/session"
	"github.com/fengwk/chrome-hub/internal/store"
	"github.com/fengwk/chrome-hub/internal/vnc"
	"github.com/fengwk/chrome-hub/internal/wire"
)

// Authenticator validates Bearer API keys and the Admin key.
type Authenticator interface {
	AuthenticateBearer(ctx context.Context, authHeader string) (auth.Principal, error)
	AuthenticateAdmin(authHeader string) (auth.Principal, error)
}

// Store is the minimal persistence interface required by the HTTP layer.
type Store interface {
	CreateProfile(ctx context.Context, p store.Profile) (store.Profile, error)
	GetProfile(ctx context.Context, id string) (store.Profile, error)
	ListProfiles(ctx context.Context) ([]store.Profile, error)
	UpdateProfile(ctx context.Context, p store.Profile) (store.Profile, error)
	DeleteProfile(ctx context.Context, id string) error

	CreateAPIKey(ctx context.Context, k store.APIKey) (store.APIKey, error)
	GetAPIKey(ctx context.Context, id string) (store.APIKey, error)
	ListAPIKeys(ctx context.Context) ([]store.APIKey, error)
	UpdateAPIKey(ctx context.Context, k store.APIKey) (store.APIKey, error)
	DeleteAPIKey(ctx context.Context, id string) error

	GetSetting(ctx context.Context, key string) (string, error)
	SetSetting(ctx context.Context, key, value string) error
}

// Runtime is the minimal profile lifecycle interface required by the HTTP layer.
type Runtime interface {
	Start(ctx context.Context, p store.Profile) (runtime.InstanceInfo, error)
	Stop(ctx context.Context, profileID string) error
	Restart(ctx context.Context, p store.Profile) (runtime.InstanceInfo, error)
	Status(profileID string) runtime.InstanceInfo
	SampleMetrics(ctx context.Context, profileID string) runtime.Metrics
}

// SessionManager is the minimal session/exec/file interface required by the HTTP layer.
type SessionManager interface {
	Exec(reqCtx context.Context, browser, sessionName string, req wire.ExecRequest, onEvent func(wire.ExecEvent) error) (session.ExecOutcome, error)
	UploadInput(ctx context.Context, browser, sessionName, digest, filename string, body io.Reader) (session.UploadResult, error)
	OpenDownloadFile(browser, sessionName, relPath string) (*session.DownloadFile, error)
	Delete(ctx context.Context, browser, sessionName string) error
	ActiveCount(browser string) int
	List(browserFilter string, allowBrowser func(string) bool) []wire.SessionView
	WorkDirBytes(browser string) int64
}

// VNCProxy manages single-use VNC tickets and WebSocket-to-RFB proxying.
type VNCProxy interface {
	IssueTicket(browser string) (vnc.Ticket, int, *wire.ErrorEnvelope)
	ServeWS(w http.ResponseWriter, r *http.Request, browser string)
}

// Deps bundles Server collaborators. Any nil field leaves its dependent endpoints
// returning 501 not_implemented instead of panicking.
type Deps struct {
	Auth     Authenticator
	Store    Store
	Runtime  Runtime
	Sessions SessionManager
	VNC      VNCProxy
	WebUI    http.Handler
}
