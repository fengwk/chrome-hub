package hubcli

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"sync/atomic"

	"github.com/fengwk/chrome-hub/internal/wire"
)

// Each stream defaults to 8 MiB of raw bytes. JSON escaping can expand each
// byte to six, so allow 96 MiB for text plus room for the frame and artifacts.
const maxExecFrameBytes = 100 << 20

func postExec(client *http.Client, req *http.Request) (*http.Response, *wire.ErrorEnvelope) {
	var gotConn atomic.Bool
	trace := &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { gotConn.Store(true) }}
	req = req.WithContext(httptrace.WithClientTrace(req.Context(), trace))

	// Do not replay the exec POST at a redirect target or classify an error
	// reaching that target as proof that the original request wasn't sent.
	execClient := *client
	execClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := execClient.Do(req)
	if err == nil {
		return resp, nil
	}

	transport := execClient.Transport
	if transport == nil {
		transport = http.DefaultTransport
	}
	var opErr *net.OpError
	// Only the standard transport gives us the GotConn guarantee. A failed
	// dial after getting any connection isn't proof of non-delivery either.
	if _, standard := transport.(*http.Transport); standard && !gotConn.Load() && errors.As(err, &opErr) && opErr.Op == "dial" {
		env := wire.NewError(wire.CodeHubUnreachable, "could not connect to hub to send exec request", true)
		return nil, &env
	}
	env := unknownExecOutcome("exec request ended before receiving response headers")
	return nil, &env
}

func execHTTPFailure(resp *http.Response) wire.ErrorEnvelope {
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var env wire.ErrorEnvelope
	if err == nil && json.Unmarshal(body, &env) == nil && !env.Success && env.Error != "" && isExecRejection(resp.StatusCode, env.Code) {
		return env
	}
	return unknownExecOutcome(fmt.Sprintf("exec returned HTTP %d without a confirmed rejection", resp.StatusCode))
}

// Only preserve envelopes known to reject exec before starting the command.
// A generic server or gateway error can occur after the command started.
func isExecRejection(status int, code string) bool {
	switch status {
	case http.StatusBadRequest:
		return code == wire.CodeInvalidRequest || code == wire.CodeFlagNotAllowed || code == wire.CodeCommandNotAllowed || code == wire.CodePathNotAllowed
	case http.StatusUnauthorized:
		return code == wire.CodeUnauthorized
	case http.StatusForbidden:
		return code == wire.CodeForbidden
	case http.StatusNotFound:
		return code == wire.CodeNotFound
	case http.StatusRequestEntityTooLarge:
		return code == wire.CodeInvalidRequest || code == wire.CodeQuotaExceeded
	case http.StatusConflict, http.StatusTooManyRequests:
		return code == wire.CodeProfileBusy
	case http.StatusNotImplemented:
		return code == wire.CodeNotImplemented
	case http.StatusServiceUnavailable:
		return code == wire.CodeProfileNotRunning
	default:
		return false
	}
}

func unknownExecOutcome(message string) wire.ErrorEnvelope {
	return wire.NewError(wire.CodeActionOutcomeUnknown, message+"; inspect page or business state before deciding whether to retry", false)
}

func readExecResult(body io.Reader) (wire.ExecEvent, *wire.ErrorEnvelope) {
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 64<<10), maxExecFrameBytes)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		ev, err := wire.DecodeExecEvent(line)
		if err != nil {
			env := unknownExecOutcome("malformed exec stream event")
			return wire.ExecEvent{}, &env
		}
		if ev.Type == wire.ExecEventResult {
			return ev, nil
		}
	}
	message := "exec stream ended before receiving result"
	if scanner.Err() != nil {
		message = "exec stream interrupted or exceeded the frame size limit"
	}
	env := unknownExecOutcome(message)
	return wire.ExecEvent{}, &env
}

func emitExecResult(opts Options, asJSON bool, ev wire.ExecEvent, downloadErr *wire.ErrorEnvelope) int {
	if ev.Stdout != "" && (!asJSON || (downloadErr == nil && !ev.Truncated)) {
		_, _ = io.WriteString(opts.Stdout, ev.Stdout)
	}
	if ev.Stderr != "" {
		_, _ = io.WriteString(opts.Stderr, ev.Stderr)
	}
	if downloadErr == nil && !ev.Truncated {
		return ev.ExitCode
	}

	code, message := wire.CodeOutputTruncated, "remote output was truncated"
	if downloadErr != nil {
		// Don't surface a raw transfer error: it can include local arguments,
		// URLs or an unchecked response body, and its retryability is GET-only.
		code, message = wire.CodeArtifactDownloadFailed, "could not download remote artifacts"
		if downloadErr.Code == wire.CodePathNotAllowed {
			code, message = wire.CodePathNotAllowed, "remote artifact path is not allowed"
		}
		if ev.Truncated {
			message += "; remote output was also truncated"
		}
	}
	message += fmt.Sprintf(" (remote exit code %d); do not automatically rerun the command", ev.ExitCode)
	env := wire.NewError(code, message, false)
	env.RemoteExitCode, env.Truncated = &ev.ExitCode, &ev.Truncated
	exit := ev.ExitCode
	if exit == ExitOK {
		exit = ExitFailure
	}
	return emitFailure(opts, asJSON, exit, env)
}
