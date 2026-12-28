package hubcli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/fengwk/chrome-hub/internal/buildinfo"
	"github.com/fengwk/chrome-hub/internal/wire"
)

const (
	ExitOK      = 0
	ExitFailure = 1
	ExitUsage   = 2
)

// Options controls I/O and environment injection for Run (keeps CLI fully testable).
type Options struct {
	Stdin      io.Reader
	Stdout     io.Writer
	Stderr     io.Writer
	LookupEnv  func(string) string
	ConfigPath string
	WorkDir    string
	HTTPClient *http.Client
}

// ParsedArgs holds hub-level flags extracted from raw argv along with the
// remaining command tokens to execute or forward.
type ParsedArgs struct {
	Browser   string
	Session   string
	JSON      bool
	Remaining []string
}

type usageError struct {
	msg string
}

func (e usageError) Error() string { return e.msg }

// ParseArgs extracts --browser, --session, and --json from anywhere before "--",
// keeping --json in Remaining so remote chrome-use also receives it.
func ParseArgs(raw []string) (ParsedArgs, error) {
	var parsed ParsedArgs
	afterDoubleDash := false

	for i := 0; i < len(raw); i++ {
		tok := raw[i]
		if afterDoubleDash {
			parsed.Remaining = append(parsed.Remaining, tok)
			continue
		}
		if tok == "--" {
			afterDoubleDash = true
			parsed.Remaining = append(parsed.Remaining, tok)
			continue
		}
		if tok == "--json" {
			parsed.JSON = true
			parsed.Remaining = append(parsed.Remaining, tok)
			continue
		}
		if tok == "--browser" {
			if i+1 >= len(raw) {
				return ParsedArgs{}, usageError{msg: "--browser requires a profile ID"}
			}
			i++
			parsed.Browser = raw[i]
			continue
		}
		if val, ok := strings.CutPrefix(tok, "--browser="); ok {
			if val == "" {
				return ParsedArgs{}, usageError{msg: "--browser requires a non-empty profile ID"}
			}
			parsed.Browser = val
			continue
		}
		if tok == "--session" {
			if i+1 >= len(raw) {
				return ParsedArgs{}, usageError{msg: "--session requires a session name"}
			}
			i++
			parsed.Session = raw[i]
			continue
		}
		if val, ok := strings.CutPrefix(tok, "--session="); ok {
			if val == "" {
				return ParsedArgs{}, usageError{msg: "--session requires a non-empty session name"}
			}
			parsed.Session = val
			continue
		}
		parsed.Remaining = append(parsed.Remaining, tok)
	}

	return parsed, nil
}

// Run executes chrome-hub-cli and returns the process exit code.
func Run(ctx context.Context, rawArgs []string, opts Options) int {
	if opts.Stdout == nil {
		opts.Stdout = io.Discard
	}
	if opts.Stderr == nil {
		opts.Stderr = io.Discard
	}
	if opts.LookupEnv == nil {
		opts.LookupEnv = func(string) string { return "" }
	}
	if opts.HTTPClient == nil {
		opts.HTTPClient = &http.Client{}
	}

	parsed, err := ParseArgs(rawArgs)
	if err != nil {
		return emitFailure(opts, parsed.JSON, ExitUsage, wire.NewError(wire.CodeInvalidRequest, err.Error(), false))
	}

	cmd, cmdArgs := firstCommand(parsed.Remaining)
	switch cmd {
	case "", "-h", "--help", "help":
		printHelp(opts.Stdout)
		return ExitOK
	case "-V", "--version", "version":
		info := buildinfo.Current()
		if parsed.JSON {
			_ = json.NewEncoder(opts.Stdout).Encode(map[string]any{
				"success": true,
				"data":    info,
			})
		} else {
			_, _ = fmt.Fprintln(opts.Stdout, info.Format("chrome-hub-cli"))
		}
		return ExitOK
	}

	cfgPath := opts.ConfigPath
	if cfgPath == "" {
		cfgPath = DefaultConfigPath(opts.LookupEnv)
	}
	fileCfg, err := LoadFileConfig(cfgPath)
	if err != nil {
		return emitFailure(opts, parsed.JSON, ExitFailure, wire.NewError(wire.CodeInvalidRequest, err.Error(), false))
	}
	cfg := ResolveConfig(opts.LookupEnv, fileCfg, parsed.Browser, parsed.Session)

	switch cmd {
	case "status":
		return runStatus(ctx, opts, cfg, parsed.JSON)
	case "browsers", "list":
		return runBrowsers(ctx, opts, cfg, cmdArgs, parsed.JSON)
	case "session":
		return runSession(ctx, opts, cfg, cmdArgs, parsed.JSON)
	default:
		return runRemoteExec(ctx, opts, cfg, parsed.Remaining, parsed.JSON)
	}
}

func firstCommand(remaining []string) (string, []string) {
	for i, tok := range remaining {
		if tok == "--" {
			if i+1 < len(remaining) {
				return remaining[i+1], remaining[i+2:]
			}
			return "", nil
		}
		if tok == "--json" {
			continue
		}
		return tok, remaining[i+1:]
	}
	return "", nil
}

func runStatus(ctx context.Context, opts Options, cfg ResolvedConfig, asJSON bool) int {
	if cfg.URL == "" {
		return emitFailure(opts, asJSON, ExitUsage, wire.NewError(
			wire.CodeInvalidRequest,
			"CHROME_HUB_URL is not configured (set env or ~/.chrome-hub/config.json)",
			false,
		))
	}

	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, cfg.URL+"/healthz", nil)
	if err != nil {
		return emitFailure(opts, asJSON, ExitFailure, wire.NewError(wire.CodeInvalidRequest, err.Error(), false))
	}

	resp, err := opts.HTTPClient.Do(req)
	if err != nil {
		return emitFailure(opts, asJSON, ExitFailure, wire.NewError(wire.CodeHubUnreachable, fmt.Sprintf("reach chrome-hub: %v", err), true))
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return emitFailure(opts, asJSON, ExitFailure, wire.NewError(wire.CodeHubUnreachable, fmt.Sprintf("read /healthz: %v", err), true))
	}
	if resp.StatusCode != http.StatusOK {
		return emitServerFailure(opts, asJSON, resp.StatusCode, body)
	}

	var health wire.HealthResponse
	if err := json.Unmarshal(body, &health); err != nil {
		return emitFailure(opts, asJSON, ExitFailure, wire.NewError(wire.CodeInternalError, fmt.Sprintf("decode /healthz: %v", err), false))
	}

	if asJSON {
		_ = json.NewEncoder(opts.Stdout).Encode(map[string]any{
			"success": true,
			"data": map[string]any{
				"url":            cfg.URL,
				"keyConfigured":  cfg.Key != "",
				"defaultBrowser": cfg.Browser,
				"session":        cfg.Session,
				"server":         health,
			},
		})
		return ExitOK
	}

	_, _ = fmt.Fprintf(opts.Stdout, "Hub:     %s (%s, version %s)\n", cfg.URL, health.Status, health.Version)
	_, _ = fmt.Fprintf(opts.Stdout, "API Key: %s\n", configuredLabel(cfg.Key != ""))
	if cfg.Browser != "" {
		_, _ = fmt.Fprintf(opts.Stdout, "Browser: %s\n", cfg.Browser)
	}
	_, _ = fmt.Fprintf(opts.Stdout, "Session: %s\n", cfg.Session)
	return ExitOK
}

func runBrowsers(ctx context.Context, opts Options, cfg ResolvedConfig, args []string, asJSON bool) int {
	if code := requireConnection(opts, cfg, asJSON); code != ExitOK {
		return code
	}

	tags, filterID, err := parseBrowsersArgs(args)
	if err != nil {
		return emitFailure(opts, asJSON, ExitUsage, wire.NewError(wire.CodeInvalidRequest, err.Error(), false))
	}

	browsers, status, rawBody, err := fetchBrowsers(ctx, opts.HTTPClient, cfg, tags)
	if err != nil {
		return emitFailure(opts, asJSON, ExitFailure, wire.NewError(wire.CodeHubUnreachable, err.Error(), true))
	}
	if status != http.StatusOK {
		return emitServerFailure(opts, asJSON, status, rawBody)
	}

	filtered := filterBrowsersLocal(browsers, tags, filterID)
	if asJSON {
		if len(tags) == 0 && filterID == "" {
			_, _ = opts.Stdout.Write(bytes.TrimSpace(rawBody))
			_, _ = fmt.Fprintln(opts.Stdout)
			return ExitOK
		}
		_ = json.NewEncoder(opts.Stdout).Encode(wire.BrowsersResponse{
			Success:  true,
			Browsers: filtered,
		})
		return ExitOK
	}

	if len(filtered) == 0 {
		_, _ = fmt.Fprintln(opts.Stdout, "No authorized browser profiles available.")
		return ExitOK
	}

	tw := tabwriter.NewWriter(opts.Stdout, 0, 2, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "ID\tSTATUS\tLOAD\tTAGS\tDESCRIPTION")
	for _, b := range filtered {
		load := fmt.Sprintf("%d/%d sess (%d tabs, %dMB)", b.Load.Sessions, b.Load.MaxSessions, b.Load.Tabs, b.Load.MemoryMB)
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n",
			b.ID, b.Status, load, strings.Join(b.Tags, ","), b.Description)
	}
	_ = tw.Flush()
	return ExitOK
}

func parseBrowsersArgs(args []string) ([]string, string, error) {
	var tags []string
	var filterID string
	seen := make(map[string]struct{})
	addTags := func(raw string) {
		for _, part := range strings.Split(raw, ",") {
			t := strings.TrimSpace(part)
			if t == "" {
				continue
			}
			if _, ok := seen[t]; !ok {
				seen[t] = struct{}{}
				tags = append(tags, t)
			}
		}
	}

	for i := 0; i < len(args); i++ {
		tok := args[i]
		switch {
		case tok == "--json":
			continue
		case tok == "--tag":
			if i+1 >= len(args) {
				return nil, "", usageError{msg: "--tag requires a tag value"}
			}
			i++
			addTags(args[i])
		case strings.HasPrefix(tok, "--tag="):
			val := strings.TrimPrefix(tok, "--tag=")
			if strings.TrimSpace(val) == "" {
				return nil, "", usageError{msg: "--tag requires a non-empty tag value"}
			}
			addTags(val)
		case strings.HasPrefix(tok, "-"):
			return nil, "", usageError{msg: fmt.Sprintf("unknown flag %q for browsers", tok)}
		default:
			if filterID != "" {
				return nil, "", usageError{msg: "usage: chrome-hub-cli browsers [profile-id] [--tag <tag>] [--json]"}
			}
			filterID = tok
		}
	}
	return tags, filterID, nil
}

func filterBrowsersLocal(browsers []wire.BrowserView, requiredTags []string, filterID string) []wire.BrowserView {
	out := make([]wire.BrowserView, 0, len(browsers))
	for _, b := range browsers {
		if filterID != "" && b.ID != filterID {
			continue
		}
		if len(requiredTags) > 0 {
			set := make(map[string]struct{}, len(b.Tags))
			for _, t := range b.Tags {
				set[t] = struct{}{}
			}
			matched := true
			for _, want := range requiredTags {
				if _, ok := set[want]; !ok {
					matched = false
					break
				}
			}
			if !matched {
				continue
			}
		}
		out = append(out, b)
	}
	return out
}

func runSession(ctx context.Context, opts Options, cfg ResolvedConfig, args []string, asJSON bool) int {
	if len(args) == 0 {
		return emitFailure(opts, asJSON, ExitUsage, wire.NewError(
			wire.CodeInvalidRequest,
			"usage: chrome-hub-cli session <list|stop [name]>",
			false,
		))
	}
	if code := requireConnection(opts, cfg, asJSON); code != ExitOK {
		return code
	}

	switch args[0] {
	case "list":
		endpoint := cfg.URL + "/v1/sessions"
		if cfg.Browser != "" {
			endpoint += "?browser=" + url.QueryEscape(cfg.Browser)
		}
		req, err := newAuthedRequest(ctx, http.MethodGet, endpoint, cfg.Key, nil)
		if err != nil {
			return emitFailure(opts, asJSON, ExitFailure, wire.NewError(wire.CodeInvalidRequest, err.Error(), false))
		}
		resp, err := opts.HTTPClient.Do(req)
		if err != nil {
			return emitFailure(opts, asJSON, ExitFailure, wire.NewError(wire.CodeHubUnreachable, err.Error(), true))
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		if resp.StatusCode != http.StatusOK {
			return emitServerFailure(opts, asJSON, resp.StatusCode, body)
		}
		if asJSON {
			_, _ = opts.Stdout.Write(bytes.TrimSpace(body))
			_, _ = fmt.Fprintln(opts.Stdout)
			return ExitOK
		}
		var out wire.SessionsResponse
		if err := json.Unmarshal(body, &out); err != nil {
			return emitFailure(opts, asJSON, ExitFailure, wire.NewError(wire.CodeInternalError, err.Error(), false))
		}
		if len(out.Sessions) == 0 {
			_, _ = fmt.Fprintln(opts.Stdout, "No active sessions.")
			return ExitOK
		}
		tw := tabwriter.NewWriter(opts.Stdout, 0, 2, 2, ' ', 0)
		_, _ = fmt.Fprintln(tw, "BROWSER\tSESSION\tIDLE REMAINING")
		for _, s := range out.Sessions {
			_, _ = fmt.Fprintf(tw, "%s\t%s\t%ds\n", s.Browser, s.Name, s.IdleRemainingSeconds)
		}
		_ = tw.Flush()
		return ExitOK

	case "stop":
		targetSession := cfg.Session
		if len(args) > 1 && !strings.HasPrefix(args[1], "-") {
			targetSession = args[1]
		}
		browserID, code := resolveBrowserForCall(ctx, opts, cfg, asJSON)
		if code != ExitOK {
			return code
		}
		if err := wire.ValidateIdentifier("session", targetSession); err != nil {
			return emitFailure(opts, asJSON, ExitUsage, wire.NewError(wire.CodeInvalidRequest, err.Error(), false))
		}
		endpoint := fmt.Sprintf("%s/v1/browsers/%s/sessions/%s",
			cfg.URL, url.PathEscape(browserID), url.PathEscape(targetSession))
		req, err := newAuthedRequest(ctx, http.MethodDelete, endpoint, cfg.Key, nil)
		if err != nil {
			return emitFailure(opts, asJSON, ExitFailure, wire.NewError(wire.CodeInvalidRequest, err.Error(), false))
		}
		resp, err := opts.HTTPClient.Do(req)
		if err != nil {
			return emitFailure(opts, asJSON, ExitFailure, wire.NewError(wire.CodeHubUnreachable, err.Error(), true))
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent {
			return emitServerFailure(opts, asJSON, resp.StatusCode, body)
		}
		if asJSON {
			_ = json.NewEncoder(opts.Stdout).Encode(map[string]any{
				"success": true,
				"browser": browserID,
				"session": targetSession,
			})
		} else {
			_, _ = fmt.Fprintf(opts.Stdout, "Stopped session %s on %s\n", targetSession, browserID)
		}
		return ExitOK

	default:
		return emitFailure(opts, asJSON, ExitUsage, wire.NewError(
			wire.CodeInvalidRequest,
			fmt.Sprintf("unknown session subcommand %q (expected list or stop)", args[0]),
			false,
		))
	}
}

func runRemoteExec(ctx context.Context, opts Options, cfg ResolvedConfig, argv []string, asJSON bool) int {
	if code := requireConnection(opts, cfg, asJSON); code != ExitOK {
		return code
	}
	browserID, code := resolveBrowserForCall(ctx, opts, cfg, asJSON)
	if code != ExitOK {
		return code
	}
	if err := wire.ValidateIdentifier("browser", browserID); err != nil {
		return emitFailure(opts, asJSON, ExitUsage, wire.NewError(wire.CodeInvalidRequest, err.Error(), false))
	}
	if err := wire.ValidateIdentifier("session", cfg.Session); err != nil {
		return emitFailure(opts, asJSON, ExitUsage, wire.NewError(wire.CodeInvalidRequest, err.Error(), false))
	}

	plan, prepErr := prepareExecTransfer(ctx, opts.HTTPClient, cfg, browserID, argv, opts.Stdin)
	if prepErr != nil {
		return emitFailure(opts, asJSON, ExitFailure, *prepErr)
	}

	payload, err := json.Marshal(wire.ExecRequest{
		Argv:  plan.argv,
		Stdin: plan.stdinB64,
	})
	if err != nil {
		return emitFailure(opts, asJSON, ExitFailure, wire.NewError(wire.CodeInternalError, err.Error(), false))
	}

	endpoint := fmt.Sprintf("%s/v1/browsers/%s/sessions/%s/exec",
		cfg.URL, url.PathEscape(browserID), url.PathEscape(cfg.Session))
	req, err := newAuthedRequest(ctx, http.MethodPost, endpoint, cfg.Key, bytes.NewReader(payload))
	if err != nil {
		return emitFailure(opts, asJSON, ExitFailure, wire.NewError(wire.CodeInvalidRequest, err.Error(), false))
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := opts.HTTPClient.Do(req)
	if err != nil {
		return emitFailure(opts, asJSON, ExitFailure, wire.NewError(wire.CodeHubUnreachable, fmt.Sprintf("exec request failed: %v", err), true))
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return emitServerFailure(opts, asJSON, resp.StatusCode, body)
	}

	// Read NDJSON frames until the terminal "result" event.
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 64*1024), 16*1024*1024)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var ev wire.ExecEvent
		if err := json.Unmarshal(line, &ev); err != nil {
			return emitFailure(opts, asJSON, ExitFailure, wire.NewError(
				wire.CodeActionOutcomeUnknown,
				fmt.Sprintf("malformed exec stream event: %v", err),
				false,
			))
		}
		switch ev.Type {
		case wire.ExecEventKeepalive:
			continue
		case wire.ExecEventResult:
			if dlErr := downloadArtifacts(ctx, opts.HTTPClient, cfg, browserID, opts.WorkDir, plan.outputMap, ev.Artifacts); dlErr != nil {
				if ev.Stdout != "" {
					_, _ = io.WriteString(opts.Stdout, ev.Stdout)
				}
				if ev.Stderr != "" {
					_, _ = io.WriteString(opts.Stderr, ev.Stderr)
				}
				return emitFailure(opts, asJSON, ExitFailure, *dlErr)
			}
			if ev.Stdout != "" {
				_, _ = io.WriteString(opts.Stdout, ev.Stdout)
			}
			if ev.Stderr != "" {
				_, _ = io.WriteString(opts.Stderr, ev.Stderr)
			}
			return ev.ExitCode
		}
	}

	if err := scanner.Err(); err != nil && !errors.Is(err, io.EOF) {
		return emitFailure(opts, asJSON, ExitFailure, wire.NewError(
			wire.CodeActionOutcomeUnknown,
			fmt.Sprintf("exec stream interrupted: %v (inspect page state before retrying)", err),
			false,
		))
	}
	return emitFailure(opts, asJSON, ExitFailure, wire.NewError(
		wire.CodeActionOutcomeUnknown,
		"exec stream ended before receiving result (inspect page state before retrying)",
		false,
	))
}

func resolveBrowserForCall(ctx context.Context, opts Options, cfg ResolvedConfig, asJSON bool) (string, int) {
	if cfg.Browser != "" {
		return cfg.Browser, ExitOK
	}

	browsers, status, rawBody, err := fetchBrowsers(ctx, opts.HTTPClient, cfg, nil)
	if err != nil {
		return "", emitFailure(opts, asJSON, ExitFailure, wire.NewError(wire.CodeHubUnreachable, err.Error(), true))
	}
	if status != http.StatusOK {
		return "", emitServerFailure(opts, asJSON, status, rawBody)
	}

	switch len(browsers) {
	case 0:
		return "", emitFailure(opts, asJSON, ExitFailure, wire.NewError(
			wire.CodeNotFound,
			"no authorized browser profiles found for this API key",
			false,
		))
	case 1:
		return browsers[0].ID, ExitOK
	default:
		ids := make([]string, 0, len(browsers))
		for _, b := range browsers {
			ids = append(ids, b.ID)
		}
		return "", emitFailure(opts, asJSON, ExitUsage, wire.NewError(
			wire.CodeInvalidRequest,
			fmt.Sprintf("multiple profiles authorized (%s); pass --browser <id> or set CHROME_HUB_BROWSER", strings.Join(ids, ", ")),
			false,
		))
	}
}

func fetchBrowsers(ctx context.Context, client *http.Client, cfg ResolvedConfig, tags []string) ([]wire.BrowserView, int, []byte, error) {
	endpoint := cfg.URL + "/v1/browsers"
	if len(tags) > 0 {
		q := url.Values{}
		for _, t := range tags {
			q.Add("tag", t)
		}
		endpoint += "?" + q.Encode()
	}
	req, err := newAuthedRequest(ctx, http.MethodGet, endpoint, cfg.Key, nil)
	if err != nil {
		return nil, 0, nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, nil, fmt.Errorf("reach chrome-hub: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, resp.StatusCode, nil, fmt.Errorf("read browsers response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, resp.StatusCode, body, nil
	}

	var parsed wire.BrowsersResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, resp.StatusCode, body, fmt.Errorf("decode browsers response: %w", err)
	}
	return parsed.Browsers, resp.StatusCode, body, nil
}

func requireConnection(opts Options, cfg ResolvedConfig, asJSON bool) int {
	if cfg.URL == "" {
		return emitFailure(opts, asJSON, ExitUsage, wire.NewError(
			wire.CodeInvalidRequest,
			"CHROME_HUB_URL is not configured (set env or ~/.chrome-hub/config.json)",
			false,
		))
	}
	if cfg.Key == "" {
		return emitFailure(opts, asJSON, ExitUsage, wire.NewError(
			wire.CodeUnauthorized,
			"CHROME_HUB_KEY is not configured (set env or ~/.chrome-hub/config.json)",
			false,
		))
	}
	return ExitOK
}

func newAuthedRequest(ctx context.Context, method, endpoint, key string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return nil, err
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	return req, nil
}

func emitServerFailure(opts Options, asJSON bool, status int, body []byte) int {
	var env wire.ErrorEnvelope
	if err := json.Unmarshal(body, &env); err == nil && env.Code != "" {
		return emitFailure(opts, asJSON, ExitFailure, env)
	}
	msg := strings.TrimSpace(string(body))
	if msg == "" {
		msg = fmt.Sprintf("hub returned HTTP %d", status)
	}
	return emitFailure(opts, asJSON, ExitFailure, wire.NewError(wire.CodeInternalError, msg, status >= 500))
}

func emitFailure(opts Options, asJSON bool, exitCode int, env wire.ErrorEnvelope) int {
	if asJSON {
		_ = json.NewEncoder(opts.Stdout).Encode(env)
	} else {
		_, _ = fmt.Fprintf(opts.Stderr, "error [%s]: %s\n", env.Code, env.Error)
	}
	return exitCode
}

func configuredLabel(ok bool) string {
	if ok {
		return "configured"
	}
	return "not configured"
}

func printHelp(w io.Writer) {
	_, _ = fmt.Fprint(w, `chrome-hub-cli - Drive remote Chrome profiles through chrome-hub

Usage:
  chrome-hub-cli [--browser <id>] [--session <name>] <chrome-use args...>
  chrome-hub-cli browsers [id] [--tag <tag>] [--json]  List authorized profiles, tags, and live load (alias: list)
  chrome-hub-cli session list [--browser <id>] [--json]
  chrome-hub-cli session stop [name] [--browser <id>] [--json]
  chrome-hub-cli status [--json]            Check hub connectivity and configuration
  chrome-hub-cli --version

Configuration (flag > env > ~/.chrome-hub/config.json):
  CHROME_HUB_URL       Base URL of chrome-hub-server (e.g. https://hub.example.com)
  CHROME_HUB_KEY       Bearer API key
  CHROME_HUB_BROWSER   Default profile ID (--browser overrides)
  CHROME_HUB_SESSION   Default session name (--session overrides; falls back to AGENT_BROWSER_SESSION, then "default")
`)
}
