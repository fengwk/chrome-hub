package guard

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/fengwk/chrome-hub/internal/wire"
)

// Global boolean arguments must not hide a command or shift its paths.
func TestOfficialFlags(t *testing.T) {
	rules := GlobalFlagPolicies()
	if r, ok := rules["--no-tab-group"]; !ok || r.Policy != FlagDeny || r.TakesValue {
		t.Errorf("missing boolean --no-tab-group: %+v", r)
	}
	for _, name := range []string{"--allowed-domains", "--action-policy"} {
		if r := rules[name]; r.Policy != FlagDeny || !r.TakesValue {
			t.Errorf("%s: %+v", name, r)
		}
	}
}

func TestValidateExecArgvAllowed(t *testing.T) {
	cases := [][]string{
		{"open", "https://example.com"},
		{"--json", "snapshot", "-i", "--diff"},
		{"click", "@e3", "--observe"},
		{"fill", "@e5", "hello --cdp world"},
		{"fill", "@e5", "--", "--cdp"},
		{"--with-screenshot", "out/1/shot.png", "click", "@e2"},
		{"--with-screenshot=out/1/shot.png", "click", "@e2"},
		{"upload", "@e1", "in/abc/a.png"},
		{"upload", "@e1", "--expect-origin", "https://Example.com:443/", "in/a", "--json", "--", "--no-tab-group"},
		{"batch", "upload @e1 in/a --expect-origin=http://localhost:8080 -- --expect-origin"},
		{"download", "@e2", "out/1/video.mp4"},
		{"close"},
		{"done"},
		{"skills", "get", "core"},
		{"site", "list"},
		{"tab", "list"},
		{"network", "ws", "start"},
	}

	for _, argv := range cases {
		if err := ValidateExecArgv(argv); err != nil {
			t.Errorf("ValidateExecArgv(%v) unexpected error: %+v", argv, err)
		}
	}
}

func TestValidateExecArgvRejected(t *testing.T) {
	tests := []struct {
		name     string
		argv     []string
		wantCode string
	}{
		{"empty", nil, wire.CodeInvalidRequest},
		{"launch only", []string{"--allowed-domains", "example.com", "snapshot"}, wire.CodeFlagNotAllowed},
		{"policy with spaces", []string{"snapshot", "--action-policy=my policy.json"}, wire.CodeFlagNotAllowed},
		{"batch policy path", []string{"batch", "snapshot --action-policy=policy.json"}, wire.CodeFlagNotAllowed},
		{"bool before management", []string{"--no-tab-group", "false", "install"}, wire.CodeFlagNotAllowed},
		{"batch bool before takeover", []string{"batch", "--no-tab-group tab adopt t1"}, wire.CodeFlagNotAllowed},
		{"bool before path", []string{"--no-tab-group", "true", "pdf", "../out"}, wire.CodeFlagNotAllowed},
		{"other command path", []string{"pdf", "--expect-origin", "../out"}, wire.CodePathNotAllowed},
		{"batch upload path", []string{"batch", "upload @e1 --expect-origin https://example.com ../a"}, wire.CodePathNotAllowed},
		{"duplicate origin", []string{"upload", "@e1", "a", "--expect-origin=https://a.test", "--expect-origin", "https://b.test"}, wire.CodeInvalidRequest},
		{"missing origin", []string{"upload", "@e1", "a", "--expect-origin", "--", "b"}, wire.CodeInvalidRequest},
		{"bad origin", []string{"batch", "upload @e1 a --expect-origin=https://example.com/path"}, wire.CodeInvalidRequest},
		{"only flags", []string{"--json"}, wire.CodeInvalidRequest},
		{"denied --cdp", []string{"--cdp", "9222", "open", "https://example.com"}, wire.CodeFlagNotAllowed},
		{"denied --cdp=", []string{"--cdp=ws://127.0.0.1:9222", "open", "https://example.com"}, wire.CodeFlagNotAllowed},
		{"denied --executable-path", []string{"--executable-path", "/bin/sh", "open", "https://example.com"}, wire.CodeFlagNotAllowed},
		{"denied --session", []string{"--session", "other", "snapshot"}, wire.CodeFlagNotAllowed},
		{"denied --browser", []string{"--browser", "other", "snapshot"}, wire.CodeFlagNotAllowed},
		{"denied --force", []string{"--tab", "t1", "--force", "click", "@e1"}, wire.CodeFlagNotAllowed},
		{"denied -p", []string{"-p", "local", "snapshot"}, wire.CodeFlagNotAllowed},
		{"denied --allow-file-access", []string{"--allow-file-access", "open", "https://example.com"}, wire.CodeFlagNotAllowed},
		{"file scheme", []string{"open", "file:///etc/passwd"}, wire.CodePathNotAllowed},
		{"file scheme uppercase after --", []string{"open", "--", "FILE:///etc/passwd"}, wire.CodePathNotAllowed},
		{"with-screenshot abs path", []string{"--with-screenshot", "/tmp/a.png", "click", "@e1"}, wire.CodePathNotAllowed},
		{"with-screenshot traversal", []string{"--with-screenshot=../a.png", "click", "@e1"}, wire.CodePathNotAllowed},
		{"denied command install", []string{"install"}, wire.CodeCommandNotAllowed},
		{"denied command upgrade", []string{"upgrade"}, wire.CodeCommandNotAllowed},
		{"denied command adopt", []string{"adopt", "https://example.com"}, wire.CodeCommandNotAllowed},
		{"hub-owned browsers", []string{"browsers"}, wire.CodeCommandNotAllowed},
		{"hub-owned session", []string{"session", "list"}, wire.CodeCommandNotAllowed},
		{"profile inventory", []string{"tab", "list", "--all", "--owner", "session"}, wire.CodeCommandNotAllowed},
		{"batch inventory", []string{"batch", "tabs --all --host example.com"}, wire.CodeCommandNotAllowed},
		{"denied subcommand tab adopt", []string{"tab", "adopt", "t1"}, wire.CodeCommandNotAllowed},
		{"denied subcommand close --all", []string{"close", "--all"}, wire.CodeCommandNotAllowed},
		{"denied subcommand close -a", []string{"close", "-a"}, wire.CodeCommandNotAllowed},
		{"denied subcommand skills install", []string{"skills", "install"}, wire.CodeCommandNotAllowed},
		{"denied subcommand site add", []string{"site", "add", "https://evil.example"}, wire.CodeCommandNotAllowed},
		{"denied subcommand site update", []string{"site", "update"}, wire.CodeCommandNotAllowed},
		{"denied --remember", []string{"--remember", "open", "https://example.com"}, wire.CodeFlagNotAllowed},
		{"denied --no-choosebrowser", []string{"--no-choosebrowser", "open", "https://example.com"}, wire.CodeFlagNotAllowed},
		{"denied --arg-env", []string{"script", "run.js", "--arg-env", "k=CHROME_HUB_ADMIN_KEY"}, wire.CodeFlagNotAllowed},
		{"denied --from-env", []string{"fill", "@e1", "--from-env", "CHROME_HUB_ADMIN_KEY"}, wire.CodeFlagNotAllowed},
		{"denied nested batch close --all", []string{"batch", "click @e1", "close --all"}, wire.CodeCommandNotAllowed},
		{"denied nested batch tab adopt", []string{"batch", "tab adopt t1"}, wire.CodeCommandNotAllowed},
		{"denied nested batch --executable-path", []string{"batch", "--executable-path /bin/sh open https://example.com"}, wire.CodeFlagNotAllowed},
		{"denied upload abs path", []string{"upload", "@e1", "/etc/passwd"}, wire.CodePathNotAllowed},
		{"denied upload traversal", []string{"upload", "@e1", "../other/Cookies"}, wire.CodePathNotAllowed},
		{"denied download abs path", []string{"download", "@e2", "/tmp/escape.mp4"}, wire.CodePathNotAllowed},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := ValidateExecArgv(tc.argv)
			if got == nil {
				t.Fatalf("expected error %q, got nil", tc.wantCode)
			}
			if got.Code != tc.wantCode {
				t.Errorf("got code %q, want %q (error: %s)", got.Code, tc.wantCode, got.Error)
			}
			if got.Success {
				t.Error("expected Success=false")
			}
		})
	}
}

func TestResolveWorkDirPath(t *testing.T) {
	root := t.TempDir()
	workDir := filepath.Join(root, "work")
	outside := filepath.Join(root, "outside")
	if err := os.MkdirAll(filepath.Join(workDir, "out"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(workDir, "escape")); err != nil {
		t.Fatal(err)
	}

	got, envErr := ResolveWorkDirPath(workDir, "out/video.mp4")
	if envErr != nil {
		t.Fatalf("unexpected error for valid path: %+v", envErr)
	}
	if filepath.Base(got) != "video.mp4" {
		t.Errorf("unexpected resolved path: %s", got)
	}

	badPaths := []string{
		"",
		"/etc/passwd",
		"../outside/secret",
		"out/../../outside/secret",
		"escape/secret.txt",
		"escape",
		`C:\Windows\System32`,
		"~/secret",
		"out/a\x00b",
	}
	for _, p := range badPaths {
		if _, envErr := ResolveWorkDirPath(workDir, p); envErr == nil {
			t.Errorf("ResolveWorkDirPath(%q) expected error, got nil", p)
		}
	}
}
