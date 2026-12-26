package webui

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

var hardcodedColorRE = regexp.MustCompile(`(?i)(#[0-9a-f]{3,8}\b|\brgba?\s*\(|\bhsla?\s*\()`)

func TestServesEmbeddedAssetsAndEnforcesSingleTokenSource(t *testing.T) {
	h := Handler()

	// Root serves index.html
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "tokens.css") {
		t.Fatalf("GET / failed: code=%d", rec.Code)
	}

	// Tokens CSS contains both Light (terracotta) and Dark (terminal) themes
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/styles/tokens.css", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /styles/tokens.css failed: code=%d", rec.Code)
	}
	tokensBody := rec.Body.String()
	for _, want := range []string{"#faf9f5", "#a84624", "#0a0e0b", "#5af78e", `[data-theme="dark"]`, `--radius: 10px`, `--radius: 0px`} {
		if !strings.Contains(tokensBody, want) {
			t.Errorf("tokens.css missing expected token %q", want)
		}
	}

	// Bundled noVNC ESM is embedded and served cleanly
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/vendor/novnc-rfb.js", nil))
	if rec.Code != http.StatusOK || rec.Body.Len() < 100000 {
		t.Fatalf("GET /vendor/novnc-rfb.js failed: code=%d len=%d", rec.Code, rec.Body.Len())
	}

	// Programmatic design-token enforcement: NO hardcoded colors outside tokens.css and vendor/
	err := fs.WalkDir(staticFS, "static", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if strings.HasSuffix(p, "styles/tokens.css") || strings.Contains(p, "/vendor/") {
			return nil
		}
		data, readErr := staticFS.ReadFile(p)
		if readErr != nil {
			return readErr
		}
		if match := hardcodedColorRE.FindString(string(data)); match != "" {
			t.Errorf("file %s contains hardcoded color %q (must use CSS tokens from tokens.css)", p, match)
		}
		if strings.HasSuffix(p, ".css") && strings.Contains(string(data), "data-theme") {
			t.Errorf("file %s contains theme-conditional CSS rule (themes must live exclusively in tokens.css)", p)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk embedded static: %v", err)
	}
}
