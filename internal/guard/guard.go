package guard

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/fengwk/chrome-hub/internal/argspec"
	"github.com/fengwk/chrome-hub/internal/wire"
)

// FlagPolicy classifies a chrome-use global flag for remote execution.
type FlagPolicy int

const (
	// FlagAllow forwards the flag unchanged to chrome-use.
	FlagAllow FlagPolicy = iota
	// FlagDeny rejects the flag because it alters host/process/profile boundaries.
	FlagDeny
	// FlagPath allows the flag only after validating its value stays in workdir.
	FlagPath
)

// FlagRule describes how one chrome-use global flag is parsed and guarded.
type FlagRule struct {
	Policy     FlagPolicy
	TakesValue bool
}

// CommandPolicy classifies a chrome-use top-level command for remote execution.
type CommandPolicy int

const (
	// CommandAllow forwards the command (subject to subcommand rules).
	CommandAllow CommandPolicy = iota
	// CommandDeny rejects host-management or cross-session takeover commands.
	CommandDeny
	// CommandHubOwned rejects direct exec because chrome-hub handles it natively.
	CommandHubOwned
)

// globalFlagRules classifies every chrome-use global flag (mirrors
// chrome-use/cli/src/flags.rs GLOBAL_BOOL_FLAGS and GLOBAL_FLAGS_WITH_VALUE).
var globalFlagRules = map[string]FlagRule{
	// Allowed boolean global flags.
	"--json":                   {Policy: FlagAllow},
	"--headed":                 {Policy: FlagAllow},
	"--debug":                  {Policy: FlagAllow},
	"--ignore-https-errors":    {Policy: FlagAllow},
	"--allow-focus-recovery":   {Policy: FlagAllow},
	"--open-profile-window":    {Policy: FlagAllow},
	"--clear-extension-frames": {Policy: FlagAllow},
	"--hide-scrollbars":        {Policy: FlagAllow},
	"--annotate":               {Policy: FlagAllow},
	"--content-boundaries":     {Policy: FlagAllow},
	"--confirm-interactive":    {Policy: FlagAllow},
	"--no-auto-dialog":         {Policy: FlagAllow},
	"--new-tab":                {Policy: FlagAllow},
	"--if-present":             {Policy: FlagAllow},
	"--optional":               {Policy: FlagAllow},
	"--observe":                {Policy: FlagAllow},
	"--no-settle":              {Policy: FlagAllow},
	"--no-timing":              {Policy: FlagAllow},
	"--show-position":          {Policy: FlagAllow},
	"--as-strict":              {Policy: FlagAllow},
	"-v":                       {Policy: FlagAllow},
	"--verbose":                {Policy: FlagAllow},
	"-q":                       {Policy: FlagAllow},
	"--quiet":                  {Policy: FlagAllow},
	"--offline":                {Policy: FlagAllow},
	"--quick":                  {Policy: FlagAllow},
	"--fix":                    {Policy: FlagAllow},

	// Denied boolean global flags.
	"--allow-file-access": {Policy: FlagDeny},
	"--auto-connect":      {Policy: FlagDeny},
	"--launch":            {Policy: FlagDeny},
	"--new":               {Policy: FlagDeny},
	"--force":             {Policy: FlagDeny},
	"--no-choosebrowser":  {Policy: FlagDeny},
	"--remember":          {Policy: FlagDeny},
	"--no-tab-group":      {Policy: FlagDeny}, // extension relay only

	// Allowed value-taking global flags.
	"--headers":            {Policy: FlagAllow, TakesValue: true},
	"--as":                 {Policy: FlagAllow, TakesValue: true},
	"--enable":             {Policy: FlagAllow, TakesValue: true},
	"--user-agent":         {Policy: FlagAllow, TakesValue: true},
	"--device":             {Policy: FlagAllow, TakesValue: true},
	"--color-scheme":       {Policy: FlagAllow, TakesValue: true},
	"--max-output":         {Policy: FlagAllow, TakesValue: true},
	"--confirm-actions":    {Policy: FlagAllow, TakesValue: true},
	"--settle-ms":          {Policy: FlagAllow, TakesValue: true},
	"--screenshot-quality": {Policy: FlagAllow, TakesValue: true},
	"--screenshot-format":  {Policy: FlagAllow, TakesValue: true},
	"--idle-timeout":       {Policy: FlagAllow, TakesValue: true},
	"--model":              {Policy: FlagAllow, TakesValue: true},
	"--humanize":           {Policy: FlagAllow, TakesValue: true},
	"--window":             {Policy: FlagAllow, TakesValue: true},
	"--tab":                {Policy: FlagAllow, TakesValue: true},
	"--tab-label":          {Policy: FlagAllow, TakesValue: true},

	// Path-bearing global flags (must stay within session workdir).
	"--with-screenshot": {Policy: FlagPath, TakesValue: true},

	// Denied value-taking global flags (host/process/profile boundaries).
	"--allowed-domains": {Policy: FlagDeny, TakesValue: true}, // requires --launch
	"--action-policy":   {Policy: FlagDeny, TakesValue: true}, // host policy file
	"--session":         {Policy: FlagDeny, TakesValue: true},
	"--browser":         {Policy: FlagDeny, TakesValue: true},
	"--cdp":             {Policy: FlagDeny, TakesValue: true},
	"--executable-path": {Policy: FlagDeny, TakesValue: true},
	"--extension":       {Policy: FlagDeny, TakesValue: true},
	"--init-script":     {Policy: FlagDeny, TakesValue: true},
	"--profile":         {Policy: FlagDeny, TakesValue: true},
	"--state":           {Policy: FlagDeny, TakesValue: true},
	"--session-name":    {Policy: FlagDeny, TakesValue: true},
	"--proxy":           {Policy: FlagDeny, TakesValue: true},
	"--proxy-bypass":    {Policy: FlagDeny, TakesValue: true},
	"--args":            {Policy: FlagDeny, TakesValue: true},
	"-p":                {Policy: FlagDeny, TakesValue: true},
	"--provider":        {Policy: FlagDeny, TakesValue: true},
	"--engine":          {Policy: FlagDeny, TakesValue: true},
	"--config":          {Policy: FlagDeny, TakesValue: true},
	"--download-path":   {Policy: FlagDeny, TakesValue: true},
	"--screenshot-dir":  {Policy: FlagDeny, TakesValue: true},
	"--user-data-dir":   {Policy: FlagDeny, TakesValue: true},
}

// commandPolicies classifies chrome-use top-level commands for upgrade gating
// and request validation.
var commandPolicies = map[string]CommandPolicy{
	// Allowed commands.
	"open":             CommandAllow,
	"navigate":         CommandAllow,
	"addinitscript":    CommandAllow,
	"removeinitscript": CommandAllow,
	"read":             CommandAllow,
	"expect":           CommandAllow,
	"extract":          CommandAllow,
	"script":           CommandAllow,
	"teach":            CommandAllow,
	"form":             CommandAllow,
	"click":            CommandAllow,
	"dblclick":         CommandAllow,
	"fill":             CommandAllow,
	"type":             CommandAllow,
	"press":            CommandAllow,
	"snapshot":         CommandAllow,
	"a11y":             CommandAllow,
	"screenshot":       CommandAllow,
	"pdf":              CommandAllow,
	"eval":             CommandAllow,
	"get":              CommandAllow,
	"text":             CommandAllow,
	"html":             CommandAllow,
	"frames":           CommandAllow,
	"diagnose":         CommandAllow,
	"find":             CommandAllow,
	"wait":             CommandAllow,
	"scroll":           CommandAllow,
	"hover":            CommandAllow,
	"select":           CommandAllow,
	"select-text":      CommandAllow,
	"pick":             CommandAllow,
	"paste":            CommandAllow,
	"check":            CommandAllow,
	"uncheck":          CommandAllow,
	"tab":              CommandAllow,
	"tabs":             CommandAllow,
	"close":            CommandAllow,
	"back":             CommandAllow,
	"forward":          CommandAllow,
	"reload":           CommandAllow,
	"cookies":          CommandAllow,
	"storage":          CommandAllow,
	"state":            CommandAllow,
	"network":          CommandAllow,
	"mouse":            CommandAllow,
	"keyboard":         CommandAllow,
	"frame":            CommandAllow,
	"title":            CommandAllow,
	"url":              CommandAllow,
	"is":               CommandAllow,
	"drag":             CommandAllow,
	"solve-slider":     CommandAllow,
	"dialog":           CommandAllow,
	"upload":           CommandAllow,
	"download":         CommandAllow,
	"download-url":     CommandAllow,
	"downloads":        CommandAllow,
	"site":             CommandAllow,
	"skills":           CommandAllow,
	"box":              CommandAllow,
	"canvas":           CommandAllow,
	"viewport":         CommandAllow,
	"resize":           CommandAllow,
	"keep":             CommandAllow,
	"done":             CommandAllow,
	"batch":            CommandAllow,
	"diff":             CommandAllow,
	"record":           CommandAllow,
	"trace":            CommandAllow,
	"actions":          CommandAllow,
	"do":               CommandAllow,
	"set":              CommandAllow,
	"focus":            CommandAllow,
	"tap":              CommandAllow,
	"cf-status":        CommandAllow,
	"cf":               CommandAllow,
	"clearance":        CommandAllow,
	"stealth":          CommandAllow,

	// Hub-owned commands (served by chrome-hub API, not raw exec).
	"browsers": CommandHubOwned,
	"profiles": CommandHubOwned,
	"session":  CommandHubOwned,
	"sessions": CommandHubOwned,

	// Denied host/lifecycle/takeover commands.
	"install":   CommandDeny,
	"upgrade":   CommandDeny,
	"extension": CommandDeny,
	"connect":   CommandDeny,
	"reconnect": CommandDeny,
	"daemon":    CommandDeny,
	"mcp":       CommandDeny,
	"stream":    CommandDeny,
	"mobile":    CommandDeny,
	"dashboard": CommandDeny,
	"doctor":    CommandDeny,
	"diag":      CommandDeny,
	"adopt":     CommandDeny,
	"status":    CommandDeny,
	"auth":      CommandDeny,
	"jev":       CommandDeny,
}

// GlobalFlagPolicies returns a shallow copy of the global flag classification table.
func GlobalFlagPolicies() map[string]FlagRule {
	out := make(map[string]FlagRule, len(globalFlagRules))
	maps.Copy(out, globalFlagRules)
	return out
}

// CommandPolicies returns a shallow copy of the top-level command classification table.
func CommandPolicies() map[string]CommandPolicy {
	out := make(map[string]CommandPolicy, len(commandPolicies))
	maps.Copy(out, commandPolicies)
	return out
}

// ValidateExecArgv checks raw chrome-use arguments before execution.
// It validates denied global flags, file:// URIs, denied commands/subcommands,
// and workdir constraints on global path flags.
func ValidateExecArgv(argv []string) *wire.ErrorEnvelope {
	if len(argv) == 0 {
		err := wire.NewError(wire.CodeInvalidRequest, "argv must not be empty", false)
		return &err
	}

	// Pass 1: reject file:// everywhere, even after "--".
	for _, tok := range argv {
		if wire.ContainsFileScheme(tok) {
			err := wire.NewError(wire.CodePathNotAllowed, "file:// URLs are not allowed on chrome-hub", false)
			return &err
		}
	}

	// Pass 2: inspect flags before "--" and locate command + subcommand tokens.
	var positionals []string
	var subTokens []string
	afterDoubleDash := false

	for i := 0; i < len(argv); i++ {
		tok := argv[i]
		if afterDoubleDash {
			positionals = append(positionals, tok)
			continue
		}
		if tok == "--" {
			afterDoubleDash = true
			continue
		}

		name, eqVal, hasEq := strings.Cut(tok, "=")
		rule, known := globalFlagRules[name]
		// An inline host path can contain spaces, unlike the flag name itself.
		if strings.HasPrefix(tok, "-") && len(tok) > 1 && (rule.Policy == FlagDeny || !strings.ContainsAny(tok, " \t\n\r")) {
			if known {
				switch rule.Policy {
				case FlagDeny:
					err := wire.NewError(
						wire.CodeFlagNotAllowed,
						fmt.Sprintf("flag %s is not allowed on chrome-hub", name),
						false,
					)
					return &err
				case FlagPath:
					val := eqVal
					if !hasEq {
						if i+1 >= len(argv) {
							err := wire.NewError(
								wire.CodeInvalidRequest,
								fmt.Sprintf("flag %s requires a path value", name),
								false,
							)
							return &err
						}
						i++
						val = argv[i]
					}
					if pathErr := ValidateRelativePathSyntax(val); pathErr != nil {
						return pathErr
					}
					continue
				case FlagAllow:
					if rule.TakesValue && !hasEq && i+1 < len(argv) {
						i++
					}
					continue
				}
			}

			// Reject environment-reading subcommand flags everywhere so callers
			// cannot probe container environment variables.
			if name == "--arg-env" || name == "--from-env" {
				err := wire.NewError(
					wire.CodeFlagNotAllowed,
					fmt.Sprintf("flag %s is not allowed on chrome-hub", name),
					false,
				)
				return &err
			}

			// Unknown or subcommand-specific flag: record for subcommand checks
			// (e.g., "close --all").
			if len(positionals) > 0 {
				subTokens = append(subTokens, tok)
			}
			continue
		}

		positionals = append(positionals, tok)
		if len(positionals) > 1 {
			subTokens = append(subTokens, tok)
		}
	}

	if len(positionals) == 0 {
		err := wire.NewError(wire.CodeInvalidRequest, "missing command in argv", false)
		return &err
	}

	cmd := strings.ToLower(positionals[0])
	if policy, ok := commandPolicies[cmd]; ok {
		switch policy {
		case CommandDeny:
			err := wire.NewError(
				wire.CodeCommandNotAllowed,
				fmt.Sprintf("command %q is not allowed on chrome-hub", cmd),
				false,
			)
			return &err
		case CommandHubOwned:
			err := wire.NewError(
				wire.CodeCommandNotAllowed,
				fmt.Sprintf("command %q is managed by chrome-hub API, not raw exec", cmd),
				false,
			)
			return &err
		}
	}

	// Subcommand-specific guards (§4.3).
	var subcmd string
	if len(positionals) > 1 {
		subcmd = strings.ToLower(positionals[1])
	}

	switch cmd {
	case "tab", "tabs":
		if slices.Contains(subTokens, "--all") || slices.Contains(positionals[1:], "--all") {
			err := wire.NewError(wire.CodeCommandNotAllowed, `"tab list --all" spans sessions`, false)
			return &err
		}
		if subcmd == "adopt" {
			err := wire.NewError(wire.CodeCommandNotAllowed, `subcommand "tab adopt" is not allowed on chrome-hub`, false)
			return &err
		}
	case "close":
		for _, tok := range subTokens {
			if tok == "--all" || tok == "-a" {
				err := wire.NewError(wire.CodeCommandNotAllowed, `"close --all" is not allowed on chrome-hub`, false)
				return &err
			}
		}
	case "skills":
		switch subcmd {
		case "install", "update", "refresh":
			err := wire.NewError(
				wire.CodeCommandNotAllowed,
				fmt.Sprintf(`subcommand "skills %s" is not allowed on chrome-hub`, subcmd),
				false,
			)
			return &err
		}
	case "site":
		switch subcmd {
		case "add", "update", "remove":
			err := wire.NewError(
				wire.CodeCommandNotAllowed,
				fmt.Sprintf(`subcommand "site %s" is not allowed on chrome-hub`, subcmd),
				false,
			)
			return &err
		}
	case "batch":
		for _, step := range positionals[1:] {
			stepTokens, err := splitShellStep(step)
			if err != nil {
				env := wire.NewError(wire.CodeInvalidRequest, fmt.Sprintf("invalid batch step %q: %v", step, err), false)
				return &env
			}
			if len(stepTokens) == 0 {
				continue
			}
			if stepErr := ValidateExecArgv(stepTokens); stepErr != nil {
				return stepErr
			}
		}
	}

	// Validate all known command path arguments stay syntactically inside workdir.
	paths, err := argspec.InspectChecked(argv)
	if err != nil {
		env := wire.NewError(wire.CodeInvalidRequest, err.Error(), false)
		return &env
	}
	for _, p := range paths {
		if pathErr := ValidateRelativePathSyntax(p.Value); pathErr != nil {
			return pathErr
		}
	}

	return nil
}

// ValidateWorkDirPaths checks every known path argument in argv against workDir
// on disk, rejecting symlinks that resolve outside workDir.
func ValidateWorkDirPaths(workDir string, argv []string) *wire.ErrorEnvelope {
	for _, p := range argspec.Inspect(argv) {
		if _, err := ResolveWorkDirPath(workDir, p.Value); err != nil {
			return err
		}
	}
	return nil
}

// splitShellStep tokenizes one `chrome-use batch` step string respecting single
// and double quotes so nested guarded flags/commands cannot bypass ValidateExecArgv.
func splitShellStep(s string) ([]string, error) {
	var tokens []string
	var cur strings.Builder
	inToken := false
	var quote rune

	for i := 0; i < len(s); i++ {
		ch := rune(s[i])
		if quote != 0 {
			if ch == '\\' && quote == '"' && i+1 < len(s) {
				i++
				cur.WriteByte(s[i])
				continue
			}
			if ch == quote {
				quote = 0
				continue
			}
			cur.WriteRune(ch)
			continue
		}

		switch ch {
		case '\'', '"':
			quote = ch
			inToken = true
		case ' ', '\t', '\n', '\r':
			if inToken {
				tokens = append(tokens, cur.String())
				cur.Reset()
				inToken = false
			}
		case '\\':
			if i+1 < len(s) {
				i++
				cur.WriteByte(s[i])
				inToken = true
			}
		default:
			cur.WriteRune(ch)
			inToken = true
		}
	}
	if quote != 0 {
		return nil, fmt.Errorf("unterminated quote")
	}
	if inToken {
		tokens = append(tokens, cur.String())
	}
	return tokens, nil
}

// ValidateRelativePathSyntax rejects absolute paths, Windows drive paths,
// NUL bytes, file:// URIs, and parent traversal segments before touching disk.
func ValidateRelativePathSyntax(raw string) *wire.ErrorEnvelope {
	if raw == "" {
		err := wire.NewError(wire.CodePathNotAllowed, "path must not be empty", false)
		return &err
	}
	if strings.ContainsRune(raw, '\x00') {
		err := wire.NewError(wire.CodePathNotAllowed, "path must not contain NUL byte", false)
		return &err
	}
	if wire.ContainsFileScheme(raw) {
		err := wire.NewError(wire.CodePathNotAllowed, "file:// URLs are not allowed", false)
		return &err
	}
	if strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, `\`) || strings.HasPrefix(raw, "~") {
		err := wire.NewError(wire.CodePathNotAllowed, fmt.Sprintf("path %q must be relative to session workdir", raw), false)
		return &err
	}
	// Windows drive letter such as C:\foo or C:/foo.
	if len(raw) >= 2 && ((raw[0] >= 'a' && raw[0] <= 'z') || (raw[0] >= 'A' && raw[0] <= 'Z')) && raw[1] == ':' {
		err := wire.NewError(wire.CodePathNotAllowed, fmt.Sprintf("path %q must not use a drive prefix", raw), false)
		return &err
	}

	normalized := strings.ReplaceAll(raw, `\`, "/")
	for _, seg := range strings.Split(normalized, "/") {
		if seg == ".." {
			err := wire.NewError(wire.CodePathNotAllowed, fmt.Sprintf("path %q must not contain parent traversal", raw), false)
			return &err
		}
	}

	cleaned := filepath.Clean(normalized)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") || filepath.IsAbs(cleaned) {
		err := wire.NewError(wire.CodePathNotAllowed, fmt.Sprintf("path %q escapes session workdir", raw), false)
		return &err
	}
	return nil
}

// ResolveWorkDirPath validates rawPath and resolves it strictly inside workDir,
// rejecting any symlink component that points outside workDir.
func ResolveWorkDirPath(workDir, rawPath string) (string, *wire.ErrorEnvelope) {
	if err := ValidateRelativePathSyntax(rawPath); err != nil {
		return "", err
	}

	absRoot, err := filepath.Abs(workDir)
	if err != nil {
		env := wire.NewError(wire.CodeInternalError, fmt.Sprintf("resolve workdir: %v", err), false)
		return "", &env
	}
	realRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		env := wire.NewError(wire.CodeInternalError, fmt.Sprintf("eval workdir symlinks: %v", err), false)
		return "", &env
	}

	cleanedRel := filepath.Clean(strings.ReplaceAll(rawPath, `\`, "/"))
	candidate := filepath.Join(realRoot, cleanedRel)

	// Walk upward to the deepest existing path to catch symlink escapes even
	// when the target file does not exist yet (e.g. download destination).
	check := candidate
	for {
		realCheck, evalErr := filepath.EvalSymlinks(check)
		if evalErr == nil {
			rel, relErr := filepath.Rel(realRoot, realCheck)
			if relErr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
				env := wire.NewError(wire.CodePathNotAllowed, fmt.Sprintf("path %q escapes session workdir via symlink", rawPath), false)
				return "", &env
			}
			break
		}
		if !os.IsNotExist(evalErr) {
			env := wire.NewError(wire.CodePathNotAllowed, fmt.Sprintf("invalid path %q: %v", rawPath, evalErr), false)
			return "", &env
		}
		parent := filepath.Dir(check)
		if parent == check {
			env := wire.NewError(wire.CodePathNotAllowed, fmt.Sprintf("path %q escapes session workdir", rawPath), false)
			return "", &env
		}
		check = parent
	}

	return candidate, nil
}
