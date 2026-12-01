package common

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testOrigin = "https://wormhole.tools"

func TestLoadAuthToken_EmptyPath(t *testing.T) {
	token, err := LoadAuthToken("", testOrigin)
	if err != nil {
		t.Fatalf("LoadAuthToken(\"\") error = %v", err)
	}
	if token != "" {
		t.Errorf("AuthToken = %q, want empty", token)
	}
}

func TestLoadAuthToken_NonExistent(t *testing.T) {
	token, err := LoadAuthToken("/tmp/nonexistent-wormhole-config", testOrigin)
	if err != nil {
		t.Fatalf("LoadAuthToken() error = %v", err)
	}
	if token != "" {
		t.Errorf("AuthToken = %q, want empty", token)
	}
}

func TestLoadAuthToken_ValidEnvFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config")
	os.WriteFile(path, []byte("AUTH_TOKEN@https://wormhole.tools=my-secret\n"), 0600)

	token, err := LoadAuthToken(path, testOrigin)
	if err != nil {
		t.Fatalf("LoadAuthToken() error = %v", err)
	}
	if token != "my-secret" {
		t.Errorf("AuthToken = %q, want %q", token, "my-secret")
	}
}

func TestLoadAuthToken_WithComments(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config")
	content := "# Wormhole config\nAUTH_TOKEN@https://wormhole.tools=token123\n# end\n"
	os.WriteFile(path, []byte(content), 0600)

	token, err := LoadAuthToken(path, testOrigin)
	if err != nil {
		t.Fatalf("LoadAuthToken() error = %v", err)
	}
	if token != "token123" {
		t.Errorf("AuthToken = %q, want %q", token, "token123")
	}
}

func TestLoadAuthToken_WithSpaces(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config")
	os.WriteFile(path, []byte("  AUTH_TOKEN@https://wormhole.tools = spaced-token  \n"), 0600)

	token, err := LoadAuthToken(path, testOrigin)
	if err != nil {
		t.Fatalf("LoadAuthToken() error = %v", err)
	}
	if token != "spaced-token" {
		t.Errorf("AuthToken = %q, want %q", token, "spaced-token")
	}
}

func TestLoadAuthToken_EmptyFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config")
	os.WriteFile(path, []byte(""), 0600)

	token, err := LoadAuthToken(path, testOrigin)
	if err != nil {
		t.Fatalf("LoadAuthToken() error = %v", err)
	}
	if token != "" {
		t.Errorf("AuthToken = %q, want empty", token)
	}
}

func TestLoadAuthToken_BlankLinesOnly(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config")
	os.WriteFile(path, []byte("\n\n\n"), 0600)

	token, err := LoadAuthToken(path, testOrigin)
	if err != nil {
		t.Fatalf("LoadAuthToken() error = %v", err)
	}
	if token != "" {
		t.Errorf("AuthToken = %q, want empty", token)
	}
}

func TestLoadAuthToken_UnknownKeysIgnored(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config")
	os.WriteFile(path, []byte("UNKNOWN_KEY=value\nAUTH_TOKEN@https://wormhole.tools=real\n"), 0600)

	token, err := LoadAuthToken(path, testOrigin)
	if err != nil {
		t.Fatalf("LoadAuthToken() error = %v", err)
	}
	if token != "real" {
		t.Errorf("AuthToken = %q, want %q", token, "real")
	}
}

func TestDefaultConfigPath(t *testing.T) {
	path := DefaultConfigPath()
	if path == "" {
		t.Skip("could not determine home directory")
	}

	if filepath.Base(path) != DefaultConfigFile {
		t.Errorf("config file name = %q, want %q", filepath.Base(path), DefaultConfigFile)
	}
}

func TestSaveAuthToken(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "config")

	if err := SaveAuthToken(path, testOrigin, "first"); err != nil {
		t.Fatalf("SaveAuthToken() error = %v", err)
	}
	os.WriteFile(path, []byte("# keep me\nOTHER=x\nAUTH_TOKEN=old\nAUTH_TOKEN@https://other.example=theirs\nAUTH_TOKEN@https://wormhole.tools=first\n"), 0600)

	if err := SaveAuthToken(path, testOrigin, "second"); err != nil {
		t.Fatalf("SaveAuthToken() error = %v", err)
	}

	data, _ := os.ReadFile(path)
	if want := "# keep me\nOTHER=x\nAUTH_TOKEN@https://other.example=theirs\nAUTH_TOKEN@https://wormhole.tools=second\n"; string(data) != want {
		t.Errorf("config = %q, want %q", data, want)
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
		t.Errorf("config mode = %v, want 0600", info.Mode().Perm())
	}
	if token, _ := LoadAuthToken(path, testOrigin); token != "second" {
		t.Errorf("LoadAuthToken() = %q, want %q", token, "second")
	}
}

// A token goes only to the server it was saved for, scheme included.
func TestLoadAuthToken_OtherServersGetNothing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config")
	if err := SaveAuthToken(path, testOrigin, "secret"); err != nil {
		t.Fatal(err)
	}
	for _, origin := range []string{"http://wormhole.tools", "https://wormhole.tool", "https://wormhole.tools:8443", ""} {
		if token, err := LoadAuthToken(path, origin); token != "" || err != nil {
			t.Errorf("LoadAuthToken(%q) = %q, %v, want nothing", origin, token, err)
		}
	}
}

// A token saved by an older client names no server, so it is reported, not sent.
func TestLoadAuthToken_BareTokenIgnored(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config")
	os.WriteFile(path, []byte("AUTH_TOKEN=old\n"), 0600)

	token, err := LoadAuthToken(path, testOrigin)
	if token != "" || err == nil || !strings.Contains(err.Error(), "AUTH_TOKEN@"+testOrigin) {
		t.Errorf("LoadAuthToken() = %q, %v, want an error with the new name", token, err)
	}
}
