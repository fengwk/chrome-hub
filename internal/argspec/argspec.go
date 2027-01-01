package argspec

import (
	"errors"
	"net/url"
	"strconv"
	"strings"
	"unicode"
)

// ExecOutputPrefix reserves per-invocation output directories for mapped files.
// A late write into a previous invocation's directory is not a script artifact.
const ExecOutputPrefix = "out/exec-"

// Direction indicates whether a path argument is read as input or written as output.
type Direction int

const (
	DirInput Direction = iota
	DirOutput
)

// PathArg locates one file path token inside a chrome-use argv slice.
type PathArg struct {
	// Index is the token index in argv.
	Index int
	// FlagName is non-empty when the path is supplied via a flag (e.g. "--file").
	FlagName string
	// InlineEq is true when argv[Index] has the form "--flag=value".
	InlineEq bool
	// Direction indicates input vs output file transfer direction.
	Direction Direction
	// Value is the raw path string extracted from argv.
	Value string
}

// globalValueFlags mirrors chrome-use value-taking global flags so Inspect
// never mistakes a global flag's value for a command or positional path.
var globalValueFlags = map[string]bool{
	"--session":            true,
	"--headers":            true,
	"--executable-path":    true,
	"--cdp":                true,
	"--browser":            true,
	"--as":                 true,
	"--extension":          true,
	"--init-script":        true,
	"--enable":             true,
	"--profile":            true,
	"--state":              true,
	"--proxy":              true,
	"--proxy-bypass":       true,
	"--args":               true,
	"--user-agent":         true,
	"-p":                   true,
	"--provider":           true,
	"--device":             true,
	"--session-name":       true,
	"--color-scheme":       true,
	"--download-path":      true,
	"--max-output":         true,
	"--allowed-domains":    true,
	"--action-policy":      true,
	"--confirm-actions":    true,
	"--config":             true,
	"--engine":             true,
	"--settle-ms":          true,
	"--with-screenshot":    true,
	"--screenshot-dir":     true,
	"--screenshot-quality": true,
	"--screenshot-format":  true,
	"--idle-timeout":       true,
	"--model":              true,
	"--humanize":           true,
	"--window":             true,
	"--tab":                true,
	"--tab-label":          true,
}

type posTok struct {
	index int
	value string
}

// Inspect finds all known chrome-use path-bearing arguments in argv.
// It is the single source of truth shared by hubcli rewriting and server guards.
func Inspect(argv []string) []PathArg {
	paths, _ := InspectChecked(argv)
	return paths
}

// InspectChecked rejects ambiguous upload arguments before any file transfer.
func InspectChecked(argv []string) ([]PathArg, error) {
	seenOrigin := false
	var paths []PathArg
	var positionals []posTok
	var cmdIdx = -1
	var cmd string

	// Track subcommand-specific value flags whose values are NOT positionals.
	type flagHit struct {
		index    int
		name     string
		inlineEq bool
		val      string
	}
	var subFlags []flagHit
	hasSelectorFlag := false

	afterDoubleDash := false
	for i := 0; i < len(argv); i++ {
		tok := argv[i]
		if afterDoubleDash {
			positionals = append(positionals, posTok{index: i, value: tok})
			continue
		}
		if tok == "--" {
			afterDoubleDash = true
			continue
		}

		// chrome-use parses this option only after the upload selector.
		if cmd == "upload" && (tok == "--expect-origin" || strings.HasPrefix(tok, "--expect-origin=")) {
			if len(positionals) < 2 || seenOrigin {
				return nil, errors.New("--expect-origin must occur once after the upload selector")
			}
			seenOrigin = true
			_, origin, inline := strings.Cut(tok, "=")
			if !inline && i+1 < len(argv) {
				i++
				origin = argv[i]
			}
			if !validUploadOrigin(origin) {
				return nil, errors.New("--expect-origin requires a plain HTTP(S) origin")
			}
			continue
		}

		if strings.HasPrefix(tok, "-") && len(tok) > 1 && !strings.ContainsAny(tok, " \t\n\r") {
			name, eqVal, hasEq := strings.Cut(tok, "=")

			// Global --with-screenshot <path>
			if name == "--with-screenshot" {
				if hasEq {
					paths = append(paths, PathArg{Index: i, FlagName: name, InlineEq: true, Direction: DirOutput, Value: eqVal})
				} else if i+1 < len(argv) {
					i++
					paths = append(paths, PathArg{Index: i, FlagName: name, Direction: DirOutput, Value: argv[i]})
				}
				continue
			}

			if globalValueFlags[name] {
				if !hasEq && i+1 < len(argv) {
					i++
				}
				continue
			}

			// Subcommand flags after command name is known.
			if cmdIdx >= 0 {
				if name == "--selector" || name == "-s" {
					hasSelectorFlag = true
					if !hasEq && i+1 < len(argv) {
						i++
					}
					continue
				}
				if takesSubcommandValue(cmd, name) {
					if hasEq {
						subFlags = append(subFlags, flagHit{index: i, name: name, inlineEq: true, val: eqVal})
					} else if i+1 < len(argv) {
						i++
						subFlags = append(subFlags, flagHit{index: i, name: name, val: argv[i]})
					}
					continue
				}
				if cmd == "wait" && (name == "--download" || name == "-d") {
					if hasEq {
						paths = append(paths, PathArg{Index: i, FlagName: name, InlineEq: true, Direction: DirOutput, Value: eqVal})
					} else if i+1 < len(argv) && !strings.HasPrefix(argv[i+1], "-") {
						i++
						paths = append(paths, PathArg{Index: i, FlagName: name, Direction: DirOutput, Value: argv[i]})
					}
					continue
				}
			}
			continue
		}

		if cmdIdx < 0 {
			cmdIdx = i
			cmd = strings.ToLower(tok)
		}
		positionals = append(positionals, posTok{index: i, value: tok})
	}

	if cmdIdx < 0 {
		return paths, nil
	}

	// Map known subcommand path flags.
	for _, f := range subFlags {
		switch {
		case f.name == "--file" && (cmd == "eval" || cmd == "fill" || cmd == "keyboard" || cmd == "script"):
			paths = append(paths, PathArg{Index: f.index, FlagName: f.name, InlineEq: f.inlineEq, Direction: DirInput, Value: f.val})
		case f.name == "--map-file" && cmd == "form":
			paths = append(paths, PathArg{Index: f.index, FlagName: f.name, InlineEq: f.inlineEq, Direction: DirInput, Value: f.val})
		case f.name == "--out" && cmd == "teach":
			paths = append(paths, PathArg{Index: f.index, FlagName: f.name, InlineEq: f.inlineEq, Direction: DirOutput, Value: f.val})
		case f.name == "--curl" && cmd == "cookies":
			paths = append(paths, PathArg{Index: f.index, FlagName: f.name, InlineEq: f.inlineEq, Direction: DirInput, Value: f.val})
		case f.name == "--baseline" && cmd == "diff":
			paths = append(paths, PathArg{Index: f.index, FlagName: f.name, InlineEq: f.inlineEq, Direction: DirInput, Value: f.val})
		case f.name == "--output" && cmd == "diff":
			paths = append(paths, PathArg{Index: f.index, FlagName: f.name, InlineEq: f.inlineEq, Direction: DirOutput, Value: f.val})
		case f.name == "--expect-path" && cmd == "record":
			paths = append(paths, PathArg{Index: f.index, FlagName: f.name, InlineEq: f.inlineEq, Direction: DirOutput, Value: f.val})
		}
	}

	// Map positional path arguments per command.
	args := positionals[1:] // positionals after command name
	switch cmd {
	case "upload":
		// upload <selector> <files...>
		for i := 1; i < len(args); i++ {
			paths = append(paths, PathArg{Index: args[i].index, Direction: DirInput, Value: args[i].value})
		}
	case "download":
		// download <selector> <path>
		if len(args) >= 2 {
			paths = append(paths, PathArg{Index: args[1].index, Direction: DirOutput, Value: args[1].value})
		}
	case "download-url", "download-start":
		// download-url <url> [path]
		if len(args) >= 2 {
			paths = append(paths, PathArg{Index: args[1].index, Direction: DirOutput, Value: args[1].value})
		}
	case "pdf":
		// pdf <path>
		if len(args) >= 1 {
			paths = append(paths, PathArg{Index: args[0].index, Direction: DirOutput, Value: args[0].value})
		}
	case "script":
		// script <file> (unless "-" for stdin)
		if len(args) >= 1 && args[0].value != "-" {
			paths = append(paths, PathArg{Index: args[0].index, Direction: DirInput, Value: args[0].value})
		}
	case "teach":
		// teach replay <file>
		if len(args) >= 2 && strings.ToLower(args[0].value) == "replay" {
			paths = append(paths, PathArg{Index: args[1].index, Direction: DirInput, Value: args[1].value})
		}
	case "state":
		if len(args) >= 2 {
			sub := strings.ToLower(args[0].value)
			switch sub {
			case "load":
				paths = append(paths, PathArg{Index: args[1].index, Direction: DirInput, Value: args[1].value})
			case "save":
				paths = append(paths, PathArg{Index: args[1].index, Direction: DirOutput, Value: args[1].value})
			}
		}
	case "network":
		// network har stop [path]
		if len(args) >= 3 && strings.ToLower(args[0].value) == "har" && strings.ToLower(args[1].value) == "stop" {
			paths = append(paths, PathArg{Index: args[2].index, Direction: DirOutput, Value: args[2].value})
		}
	case "record":
		// record <start|stop|restart> [path] [url]
		if len(args) >= 2 {
			sub := strings.ToLower(args[0].value)
			if (sub == "start" || sub == "stop" || sub == "restart") && !isHTTPURL(args[1].value) {
				paths = append(paths, PathArg{Index: args[1].index, Direction: DirOutput, Value: args[1].value})
			}
		}
	case "trace":
		// trace <start|stop> [path]
		if len(args) >= 2 {
			sub := strings.ToLower(args[0].value)
			if sub == "start" || sub == "stop" {
				paths = append(paths, PathArg{Index: args[1].index, Direction: DirOutput, Value: args[1].value})
			}
		}
	case "screenshot":
		if p, ok := resolveScreenshotPath(args, hasSelectorFlag); ok {
			paths = append(paths, PathArg{Index: p.index, Direction: DirOutput, Value: p.value})
		}
	case "canvas":
		// canvas capture [selector] [path]
		if len(args) >= 2 && strings.ToLower(args[0].value) == "capture" {
			if p, ok := resolveScreenshotPath(args[1:], hasSelectorFlag); ok {
				paths = append(paths, PathArg{Index: p.index, Direction: DirOutput, Value: p.value})
			}
		}
	}

	return paths, nil
}

// Mirror commands.rs upload_origin; leave canonicalization to chrome-use.
func validUploadOrigin(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" ||
		u.User != nil || strings.ContainsAny(raw, "?#") || strings.IndexFunc(raw, unicode.IsSpace) >= 0 ||
		(u.EscapedPath() != "" && u.EscapedPath() != "/") {
		return false
	}
	if port := u.Port(); port != "" {
		_, err = strconv.ParseUint(port, 10, 16)
	}
	return err == nil
}

// Rewrite returns a copy of argv with every PathArg replaced using transform.
func Rewrite(argv []string, transform func(PathArg) (string, error)) ([]string, error) {
	hits, err := InspectChecked(argv)
	if err != nil {
		return nil, err
	}
	if len(hits) == 0 {
		out := make([]string, len(argv))
		copy(out, argv)
		return out, nil
	}

	out := make([]string, len(argv))
	copy(out, argv)
	for _, h := range hits {
		next, err := transform(h)
		if err != nil {
			return nil, err
		}
		if h.InlineEq {
			out[h.Index] = h.FlagName + "=" + next
		} else {
			out[h.Index] = next
		}
	}
	return out, nil
}

// IsDownloadCommand reports whether argv triggers a browser download whose
// Browser.setDownloadBehavior call must be serialized per profile.
func IsDownloadCommand(argv []string) bool {
	cmd := CommandName(argv)
	switch cmd {
	case "download", "download-url", "download-start":
		return true
	case "wait":
		for _, tok := range argv {
			if tok == "--" {
				break
			}
			if tok == "--download" || tok == "-d" || strings.HasPrefix(tok, "--download=") || strings.HasPrefix(tok, "-d=") {
				return true
			}
		}
	}
	return false
}

// UsesStdin reports whether argv reads command input from standard input
// (via `--stdin`, `script -`, or `script` with no file argument).
func UsesStdin(argv []string) bool {
	cmd := ""
	firstArg := ""
	scriptNoStdin := false
	afterDoubleDash := false
	for i := 0; i < len(argv); i++ {
		tok := argv[i]
		if !afterDoubleDash && tok == "--" {
			afterDoubleDash = true
			continue
		}
		if !afterDoubleDash && tok == "--stdin" {
			return true
		}
		if !afterDoubleDash && strings.HasPrefix(tok, "-") && len(tok) > 1 && !strings.ContainsAny(tok, " \t\n\r") {
			name, _, hasEq := strings.Cut(tok, "=")
			if cmd == "script" && (name == "--contexts" || name == "--drop" || name == "--file") {
				scriptNoStdin = true
			}
			if (globalValueFlags[name] || (cmd != "" && takesSubcommandValue(cmd, name))) && !hasEq && i+1 < len(argv) {
				i++
			}
			continue
		}
		if cmd == "" {
			cmd = strings.ToLower(tok)
		} else if firstArg == "" {
			firstArg = tok
		}
	}
	if cmd == "script" && !scriptNoStdin {
		return firstArg == "" || firstArg == "-"
	}
	return false
}

// CommandName returns the lowercased top-level chrome-use command name in argv,
// skipping global flags before "--".
func CommandName(argv []string) string {
	for i := 0; i < len(argv); i++ {
		tok := argv[i]
		if tok == "--" {
			if i+1 < len(argv) {
				return strings.ToLower(argv[i+1])
			}
			return ""
		}
		if strings.HasPrefix(tok, "-") && len(tok) > 1 && !strings.ContainsAny(tok, " \t\n\r") {
			name, _, hasEq := strings.Cut(tok, "=")
			if globalValueFlags[name] && !hasEq && i+1 < len(argv) {
				i++
			}
			continue
		}
		return strings.ToLower(tok)
	}
	return ""
}

// resolveScreenshotPath mirrors chrome-use/cli/src/commands.rs screenshot path
// disambiguation so CLI and server agree on selector vs path positionals.
func resolveScreenshotPath(args []posTok, hasSelectorFlag bool) (posTok, bool) {
	if hasSelectorFlag {
		if len(args) >= 1 {
			return args[0], true
		}
		return posTok{}, false
	}
	switch len(args) {
	case 0:
		return posTok{}, false
	case 1:
		v := args[0].value
		isRel := strings.HasPrefix(v, "./") || strings.HasPrefix(v, "../")
		isSel := !isRel && (strings.HasPrefix(v, ".") || strings.HasPrefix(v, "#") || strings.HasPrefix(v, "@"))
		isPath := isRel || strings.Contains(v, "/") || isImagePath(v)
		if isSel || !isPath {
			return posTok{}, false
		}
		return args[0], true
	default:
		if isImagePath(args[0].value) && !isImagePath(args[1].value) {
			return args[0], true
		}
		return args[1], true
	}
}

func isImagePath(s string) bool {
	low := strings.ToLower(s)
	return strings.HasSuffix(low, ".png") ||
		strings.HasSuffix(low, ".jpg") ||
		strings.HasSuffix(low, ".jpeg") ||
		strings.HasSuffix(low, ".webp")
}

func isHTTPURL(s string) bool {
	low := strings.ToLower(s)
	return strings.HasPrefix(low, "http://") || strings.HasPrefix(low, "https://")
}

func takesSubcommandValue(cmd, flag string) bool {
	switch flag {
	case "--file", "--curl", "--baseline", "--output", "--expect-path", "--out", "--map-file",
		"--timeout", "--clip", "--threshold", "--depth", "--max-bytes",
		"--max-chars", "--domain", "--url", "--path", "--sameSite", "--expires",
		"--arg", "--arg-env", "--from-env", "--wait-until", "--name", "--within",
		"--keep", "--in", "--drop":
		return true
	}
	_ = cmd
	return false
}
