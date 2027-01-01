package argspec

import (
	"slices"
	"testing"
)

func TestInspectAllPathCommands(t *testing.T) {
	tests := []struct {
		name      string
		argv      []string
		wantDir   []Direction
		wantPaths []string
	}{
		{
			name:      "upload multiple files",
			argv:      []string{"upload", "@e1", "./a.png", "./b.png"},
			wantDir:   []Direction{DirInput, DirInput},
			wantPaths: []string{"./a.png", "./b.png"},
		},
		{
			name:      "download selector and path",
			argv:      []string{"download", "@e2", "./out/video.mp4"},
			wantDir:   []Direction{DirOutput},
			wantPaths: []string{"./out/video.mp4"},
		},
		{
			name:      "wait --download with path",
			argv:      []string{"wait", "--download", "clip.mp4", "--timeout", "60000"},
			wantDir:   []Direction{DirOutput},
			wantPaths: []string{"clip.mp4"},
		},
		{
			name:      "screenshot single path",
			argv:      []string{"screenshot", "page.png"},
			wantDir:   []Direction{DirOutput},
			wantPaths: []string{"page.png"},
		},
		{
			name:      "screenshot single selector is not a path",
			argv:      []string{"screenshot", "#hero"},
			wantDir:   nil,
			wantPaths: nil,
		},
		{
			name:      "screenshot path before selector",
			argv:      []string{"screenshot", "out.png", "main"},
			wantDir:   []Direction{DirOutput},
			wantPaths: []string{"out.png"},
		},
		{
			name:      "screenshot selector before path",
			argv:      []string{"screenshot", "@e5", "shot.png"},
			wantDir:   []Direction{DirOutput},
			wantPaths: []string{"shot.png"},
		},
		{
			name:      "screenshot with --selector flag",
			argv:      []string{"screenshot", "--selector", ".card", "card.png"},
			wantDir:   []Direction{DirOutput},
			wantPaths: []string{"card.png"},
		},
		{
			name:      "global --with-screenshot plus fill --file",
			argv:      []string{"--with-screenshot=after.png", "fill", "@e1", "--file", "prompt.txt"},
			wantDir:   []Direction{DirOutput, DirInput},
			wantPaths: []string{"after.png", "prompt.txt"},
		},
		{
			name:      "script stdin dash is not a file path",
			argv:      []string{"script", "-"},
			wantDir:   nil,
			wantPaths: nil,
		},
		{
			name:      "script file positional",
			argv:      []string{"script", "flow.js"},
			wantDir:   []Direction{DirInput},
			wantPaths: []string{"flow.js"},
		},
		{
			name:      "diff screenshot baseline and output",
			argv:      []string{"diff", "screenshot", "--baseline", "base.png", "--output=diff.png"},
			wantDir:   []Direction{DirInput, DirOutput},
			wantPaths: []string{"base.png", "diff.png"},
		},
		{
			name:      "network har stop",
			argv:      []string{"network", "har", "stop", "trace.har"},
			wantDir:   []Direction{DirOutput},
			wantPaths: []string{"trace.har"},
		},
		{
			name:      "state load and save",
			argv:      []string{"state", "save", "auth.json"},
			wantDir:   []Direction{DirOutput},
			wantPaths: []string{"auth.json"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := Inspect(tc.argv)
			var gotDirs []Direction
			var gotPaths []string
			for _, g := range got {
				gotDirs = append(gotDirs, g.Direction)
				gotPaths = append(gotPaths, g.Value)
			}
			if !slices.Equal(gotDirs, tc.wantDir) || !slices.Equal(gotPaths, tc.wantPaths) {
				t.Fatalf("Inspect(%v) = (dirs=%v paths=%v), want (dirs=%v paths=%v)",
					tc.argv, gotDirs, gotPaths, tc.wantDir, tc.wantPaths)
			}
		})
	}
}

// Only the files change; the origin is an option after the selector and before --.
func TestUploadOrigin(t *testing.T) {
	for _, argv := range [][]string{
		{"--json", "upload", "@e1", "--expect-origin", "https://a.test", "a", "b"},
		{"upload", "@e1", "a", "--expect-origin=https://a.test", "b", "--json"},
		{"upload", "@e1", "a", "b", "--expect-origin", "https://a.test/"},
		{"upload", "@e1", "a", "--", "--expect-origin"},
		{"upload", "--", "@e1", "a", "--expect-origin"},
	} {
		hits := Inspect(argv)
		if CommandName(argv) != "upload" || len(hits) != 2 || hits[0].Value != "a" || (hits[1].Value != "b" && hits[1].Value != "--expect-origin") {
			t.Errorf("%v: %+v", argv, hits)
		}
	}
}

// Even a trailing invalid option must fail before the first upload callback.
func TestUploadOriginInvalid(t *testing.T) {
	for _, tail := range [][]string{
		{"--expect-origin"}, {"--expect-origin="}, {"--expect-origin", "--json"},
		{"--expect-origin", "example.com"}, {"--expect-origin=https://u@example.com"},
		{"--expect-origin=https://a.test?"}, {"--expect-origin=https://a.test#"},
		{"--expect-origin=https://a.test:65536"}, {"--expect-origin=https://a.test/.."},
		{"--expect-origin=https://a.test", "--expect-origin", "https://b.test"},
	} {
		_, err := Rewrite(append([]string{"upload", "@e1", "a"}, tail...), func(PathArg) (string, error) {
			t.Fatalf("unexpected transfer for %v", tail)
			return "", nil
		})
		if err == nil {
			t.Errorf("accepted %v", tail)
		}
	}
}

func TestRewritePreservesInlineEq(t *testing.T) {
	orig := []string{"--with-screenshot=local.png", "upload", "@e1", "/tmp/a.png"}
	rewritten, err := Rewrite(orig, func(p PathArg) (string, error) {
		if p.Direction == DirOutput {
			return "out/1/local.png", nil
		}
		return "in/abc/a.png", nil
	})
	if err != nil {
		t.Fatalf("Rewrite: %v", err)
	}
	want := []string{"--with-screenshot=out/1/local.png", "upload", "@e1", "in/abc/a.png"}
	if !slices.Equal(rewritten, want) {
		t.Fatalf("got %v, want %v", rewritten, want)
	}
	if orig[0] != "--with-screenshot=local.png" {
		t.Error("Rewrite mutated input slice")
	}
}

func TestIsDownloadCommand(t *testing.T) {
	if !IsDownloadCommand([]string{"--json", "download", "@e2", "out/v.mp4"}) {
		t.Error("expected download to be detected")
	}
	if !IsDownloadCommand([]string{"wait", "--download", "out/v.mp4"}) {
		t.Error("expected wait --download to be detected")
	}
	if IsDownloadCommand([]string{"wait", "--text", "download complete"}) {
		t.Error("unexpected match for wait --text")
	}
	if IsDownloadCommand([]string{"click", "@e1"}) {
		t.Error("unexpected match for click")
	}
}

func TestUsesStdinAndExtraPathFlags(t *testing.T) {
	if !UsesStdin([]string{"eval", "--stdin"}) {
		t.Error("expected eval --stdin to use stdin")
	}
	if !UsesStdin([]string{"--device", "iPhone 15", "script", "-"}) {
		t.Error("expected --device ... script - to use stdin")
	}
	if !UsesStdin([]string{"script", "--timeout", "30000", "--json"}) {
		t.Error("expected heredoc script without file to use stdin")
	}
	if UsesStdin([]string{"script", "job.json"}) {
		t.Error("script with file should not use stdin")
	}
	if UsesStdin([]string{"script", "--contexts"}) {
		t.Error("script --contexts should not use stdin")
	}
	if UsesStdin([]string{"script", "--drop", "repl"}) {
		t.Error("script --drop should not use stdin")
	}

	hits := Inspect([]string{"teach", "stop", "--out", "flow.json"})
	if len(hits) != 1 || hits[0].Direction != DirOutput || hits[0].Value != "flow.json" {
		t.Fatalf("teach stop --out unexpected hits: %+v", hits)
	}
	hits = Inspect([]string{"form", "fill", "--map-file", "vals.json"})
	if len(hits) != 1 || hits[0].Direction != DirInput || hits[0].Value != "vals.json" {
		t.Fatalf("form fill --map-file unexpected hits: %+v", hits)
	}
}
