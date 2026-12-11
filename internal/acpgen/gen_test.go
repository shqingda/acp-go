package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestGeneratedUpToDate fails when the checked-in generated files differ
// from what the generator produces now: run "go generate ./..." to fix it.
func TestGeneratedUpToDate(t *testing.T) {
	files, err := Generate("../../schema")
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range files {
		got, err := os.ReadFile(filepath.Join("../../acp", name))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("acp/%s is stale: run go generate ./...", name)
		}
	}
}

func TestGenerateIsDeterministic(t *testing.T) {
	a, err := Generate("../../schema")
	if err != nil {
		t.Fatal(err)
	}
	b, err := Generate("../../schema")
	if err != nil {
		t.Fatal(err)
	}
	for name := range a {
		if !bytes.Equal(a[name], b[name]) {
			t.Errorf("%s differs between runs", name)
		}
	}
}

func TestLockRejectsModifiedSchema(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"schema.json", "meta.json", "lock.json"} {
		data, err := os.ReadFile(filepath.Join("../../schema", name))
		if err != nil {
			t.Fatal(err)
		}
		if name == "schema.json" {
			data = append(data, ' ')
		}
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	_, err := Generate(dir)
	if err == nil || !strings.Contains(err.Error(), "sha256") {
		t.Fatalf("expected a sha256 mismatch, got %v", err)
	}
}

func TestGoName(t *testing.T) {
	cases := map[string]string{
		"sessionId":          "SessionID",
		"SessionId":          "SessionID",
		"session_new":        "SessionNew",
		"McpServerHttp":      "MCPServerHTTP",
		"mimeType":           "MIMEType",
		"_meta":              "Meta",
		"resource_link":      "ResourceLink",
		"HTTPServer":         "HTTPServer",
		"uri":                "URI",
		"max_turn_requests":  "MaxTurnRequests",
		"ElicitationUrlMode": "ElicitationURLMode",
	}
	for in, want := range cases {
		if got := goName(in); got != want {
			t.Errorf("goName(%q) = %q, want %q", in, got, want)
		}
	}
}
