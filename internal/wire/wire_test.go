package wire

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestValidateIdentifier(t *testing.T) {
	valid := []string{
		"a",
		"0",
		"default",
		"jimeng-vip-01",
		"a1234567890123456789012345678901", // 32 chars
	}
	for _, v := range valid {
		if err := ValidateIdentifier("session", v); err != nil {
			t.Errorf("ValidateIdentifier(%q) unexpected error: %v", v, err)
		}
	}

	invalid := []string{
		"",
		"-abc",
		"ABC",
		"a_b",
		"a/b",
		"..",
		"a.b",
		"a12345678901234567890123456789012", // 33 chars
	}
	for _, v := range invalid {
		if err := ValidateIdentifier("session", v); err == nil {
			t.Errorf("ValidateIdentifier(%q) expected error, got nil", v)
		}
	}
}

func TestValidateSHA256(t *testing.T) {
	good := "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	if err := ValidateSHA256(good); err != nil {
		t.Fatalf("ValidateSHA256 valid digest failed: %v", err)
	}

	bad := []string{
		"",
		"abc",
		"E3B0C44298FC1C149AFBF4C8996FB92427AE41E4649B934CA495991B7852B855",
		"g3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
	}
	for _, v := range bad {
		if err := ValidateSHA256(v); err == nil {
			t.Errorf("ValidateSHA256(%q) expected error, got nil", v)
		}
	}
}

func TestContainsFileScheme(t *testing.T) {
	if !ContainsFileScheme("file:///etc/passwd") {
		t.Error("expected match for lowercase file://")
	}
	if !ContainsFileScheme("open FILE:///data/secret") {
		t.Error("expected match for uppercase FILE://")
	}
	if ContainsFileScheme("https://example.com/file/list") {
		t.Error("unexpected match for https URL")
	}
}

func TestExecEventJSONContract(t *testing.T) {
	ka, err := json.Marshal(ExecEvent{Type: ExecEventKeepalive})
	if err != nil {
		t.Fatalf("marshal keepalive: %v", err)
	}
	if string(ka) != `{"type":"keepalive"}` {
		t.Fatalf("keepalive JSON = %s, want {\"type\":\"keepalive\"}", string(ka))
	}

	res, err := json.Marshal(ExecEvent{Type: ExecEventResult, ExitCode: 0, Stdout: "ok", Truncated: false})
	if err != nil {
		t.Fatalf("marshal result: %v", err)
	}
	if !strings.Contains(string(res), `"exitCode":0`) || !strings.Contains(string(res), `"truncated":false`) {
		t.Fatalf("result JSON missing explicit zero fields: %s", string(res))
	}
}
