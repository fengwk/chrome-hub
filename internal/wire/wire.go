package wire

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// Stable machine-readable error codes aligned with chrome-use conventions.
const (
	CodeInvalidRequest         = "invalid_request"
	CodeFlagNotAllowed         = "flag_not_allowed"
	CodeCommandNotAllowed      = "command_not_allowed"
	CodePathNotAllowed         = "path_not_allowed"
	CodeUnauthorized           = "unauthorized"
	CodeForbidden              = "forbidden"
	CodeNotFound               = "not_found"
	CodeProfileBusy            = "profile_busy"
	CodeProfileNotRunning      = "profile_not_running"
	CodeVNCUnavailable         = "vnc_unavailable"
	CodeQuotaExceeded          = "quota_exceeded"
	CodeNotImplemented         = "not_implemented"
	CodeInternalError          = "internal_error"
	CodeActionOutcomeUnknown   = "action_outcome_unknown"
	CodeHubUnreachable         = "hub_unreachable"
	CodeOutputTruncated        = "output_truncated"
	CodeArtifactDownloadFailed = "artifact_download_failed"
)

// ErrorEnvelope matches the chrome-use structured failure envelope so agents
// can handle hub and browser failures through one schema.
type ErrorEnvelope struct {
	Success   bool   `json:"success"`
	Error     string `json:"error"`
	Code      string `json:"code"`
	Retryable bool   `json:"retryable"`

	// Set when the remote exec completed but its output or artifact delivery failed.
	RemoteExitCode *int  `json:"remoteExitCode,omitempty"`
	Truncated      *bool `json:"truncated,omitempty"`
}

// NewError constructs a failure ErrorEnvelope.
func NewError(code, message string, retryable bool) ErrorEnvelope {
	return ErrorEnvelope{
		Success:   false,
		Error:     message,
		Code:      code,
		Retryable: retryable,
	}
}

// HealthResponse is returned by GET /healthz.
type HealthResponse struct {
	Status  string `json:"status"`
	Version string `json:"version"`
	Commit  string `json:"commit"`
	BuiltAt string `json:"builtAt"`
}

// BrowserLoad reports live runtime utilization for one profile.
type BrowserLoad struct {
	Sessions    int `json:"sessions"`
	MaxSessions int `json:"maxSessions"`
	Tabs        int `json:"tabs"`
	MemoryMB    int `json:"memoryMb"`
}

// BrowserView describes an authorized profile returned by GET /v1/browsers.
type BrowserView struct {
	ID          string      `json:"id"`
	Name        string      `json:"name"`
	Description string      `json:"description"`
	Tags        []string    `json:"tags"`
	Status      string      `json:"status"`
	Load        BrowserLoad `json:"load"`
}

// BrowsersResponse wraps the list returned by GET /v1/browsers.
type BrowsersResponse struct {
	Success  bool          `json:"success"`
	Browsers []BrowserView `json:"browsers"`
}

// SessionView describes one active session returned by GET /v1/sessions.
type SessionView struct {
	Name                 string    `json:"name"`
	Browser              string    `json:"browser"`
	LastActiveAt         time.Time `json:"lastActiveAt"`
	IdleRemainingSeconds int64     `json:"idleRemainingSeconds"`
}

// SessionsResponse wraps the list returned by GET /v1/sessions.
type SessionsResponse struct {
	Success  bool          `json:"success"`
	Sessions []SessionView `json:"sessions"`
}

// ExecRequest is the body of POST /v1/browsers/{browser}/sessions/{session}/exec.
type ExecRequest struct {
	Argv  []string `json:"argv"`
	Stdin string   `json:"stdin,omitempty"`
}

// Artifact identifies a file created or modified in a session workdir during exec.
type Artifact struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// ExecEventType discriminates NDJSON frames streamed by exec.
const (
	ExecEventKeepalive = "keepalive"
	ExecEventResult    = "result"
)

// ExecEvent is one NDJSON line returned by POST .../exec.
type ExecEvent struct {
	Type      string     `json:"type"`
	ExitCode  int        `json:"exitCode"`
	Stdout    string     `json:"stdout,omitempty"`
	Stderr    string     `json:"stderr,omitempty"`
	Truncated bool       `json:"truncated"`
	Artifacts []Artifact `json:"artifacts,omitempty"`
}

// MarshalJSON encodes keepalive frames minimally while ensuring result frames
// always include explicit exitCode and truncated fields even when 0/false.
func (e ExecEvent) MarshalJSON() ([]byte, error) {
	if e.Type == ExecEventKeepalive {
		return json.Marshal(struct {
			Type string `json:"type"`
		}{Type: e.Type})
	}
	type resultAlias ExecEvent
	return json.Marshal(resultAlias(e))
}

// DecodeExecEvent distinguishes an explicit successful result from missing or
// null status fields. Keepalives carry neither field.
func DecodeExecEvent(line []byte) (ExecEvent, error) {
	var frame struct {
		ExecEvent
		ExitCode  *int  `json:"exitCode"`
		Truncated *bool `json:"truncated"`
	}
	if err := json.Unmarshal(line, &frame); err != nil {
		return ExecEvent{}, err
	}
	if frame.Type == ExecEventResult {
		if frame.ExitCode == nil || frame.Truncated == nil {
			return ExecEvent{}, fmt.Errorf("exec result missing exitCode or truncated")
		}
		frame.ExecEvent.ExitCode = *frame.ExitCode
		frame.ExecEvent.Truncated = *frame.Truncated
	}
	return frame.ExecEvent, nil
}

// ValidateIdentifier validates a browser profile ID or session name.
// Allowed format: ^[a-z0-9][a-z0-9-]{0,31}$.
func ValidateIdentifier(kind, value string) error {
	if value == "" {
		return fmt.Errorf("%s must not be empty", kind)
	}
	if len(value) > 32 {
		return fmt.Errorf("%s %q exceeds 32 characters", kind, value)
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		isLower := c >= 'a' && c <= 'z'
		isDigit := c >= '0' && c <= '9'
		isHyphen := c == '-'
		if i == 0 && !isLower && !isDigit {
			return fmt.Errorf("%s %q must start with lowercase letter or digit", kind, value)
		}
		if !isLower && !isDigit && !isHyphen {
			return fmt.Errorf("%s %q contains invalid character %q (allowed: a-z, 0-9, -)", kind, value, c)
		}
	}
	return nil
}

// ValidateSHA256 verifies a 64-character lowercase hex SHA-256 digest.
func ValidateSHA256(digest string) error {
	if len(digest) != 64 {
		return fmt.Errorf("sha256 must be 64 lowercase hex characters, got length %d", len(digest))
	}
	for i := 0; i < len(digest); i++ {
		c := digest[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return fmt.Errorf("sha256 contains non-lowercase-hex character %q", c)
		}
	}
	return nil
}

// ContainsFileScheme reports whether s contains a "file://" URI scheme
// (case-insensitive).
func ContainsFileScheme(s string) bool {
	return strings.Contains(strings.ToLower(s), "file://")
}
