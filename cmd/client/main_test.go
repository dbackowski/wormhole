package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// buildBinary compiles the client into a temp dir and returns its path.
// The version string is injected via -ldflags so we can assert on it.
func buildBinary(t *testing.T, version string) string {
	t.Helper()

	dir := t.TempDir()
	bin := filepath.Join(dir, "wormhole-client")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}

	cmd := exec.Command("go", "build",
		"-ldflags", "-X main.version="+version,
		"-o", bin,
		".",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go build failed: %v\n%s", err, out)
	}
	return bin
}

func TestMain_VersionFlag(t *testing.T) {
	bin := buildBinary(t, "1.2.3-test")

	out, err := exec.Command(bin, "-version").CombinedOutput()
	if err != nil {
		t.Fatalf("running -version failed: %v\n%s", err, out)
	}

	got := strings.TrimSpace(string(out))
	if got != "1.2.3-test" {
		t.Errorf("version output = %q, want %q", got, "1.2.3-test")
	}
}

func TestMain_MissingLocal_ExitsWithError(t *testing.T) {
	bin := buildBinary(t, "dev")

	// No -local provided: NewClient must fail validation before any
	// network call, main prints the error and exits 1. No -domain either,
	// which is fine: a random one is picked.
	cmd := exec.Command(bin)
	out, err := cmd.CombinedOutput()

	exitErr, ok := err.(*exec.ExitError)
	if !ok {
		t.Fatalf("expected *exec.ExitError, got %T: %v\noutput: %s", err, err, out)
	}
	if exitErr.ExitCode() != 1 {
		t.Errorf("exit code = %d, want 1", exitErr.ExitCode())
	}

	if !strings.Contains(string(out), "Error creating client") {
		t.Errorf("output missing error prefix; got: %s", out)
	}
	if !strings.Contains(string(out), "local is required") {
		t.Errorf("output missing validation message; got: %s", out)
	}
}

func TestMain_InvalidLocalURL_ExitsWithError(t *testing.T) {
	bin := buildBinary(t, "dev")

	cmd := exec.Command(bin, "-domain", "myapp", "-local", "not-a-url")
	out, err := cmd.CombinedOutput()

	exitErr, ok := err.(*exec.ExitError)
	if !ok {
		t.Fatalf("expected *exec.ExitError, got %T: %v\noutput: %s", err, err, out)
	}
	if exitErr.ExitCode() != 1 {
		t.Errorf("exit code = %d, want 1", exitErr.ExitCode())
	}
	if !strings.Contains(string(out), "invalid local URL") {
		t.Errorf("output missing 'invalid local URL'; got: %s", out)
	}
}

// A token given with -auth-token is how scripts connect: when the server
// rejects it, the client must fail, not wait on a browser login. (The login
// itself is tested in the client package, where no real browser opens.)
func TestMain_UnauthorizedFlagTokenDoesNotLogIn(t *testing.T) {
	bin := buildBinary(t, "dev")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
	}))
	defer srv.Close()
	serverURL := strings.Replace(srv.URL, "127.0.0.1", "localhost", 1)

	// The env var counts as given even when empty, as a missing CI secret is.
	for name, given := range map[string][]string{
		"flag":      {"-auth-token=wrong"},
		"env":       {"WORMHOLE_AUTH_TOKEN=wrong"},
		"empty env": {"WORMHOLE_AUTH_TOKEN="},
	} {
		t.Run(name, func(t *testing.T) {
			args := []string{"-server=" + serverURL, "-domain=myapp", "-local=http://localhost:3000"}
			env := append(os.Environ(), "HOME="+t.TempDir())
			if name == "flag" {
				args = append(args, given...)
			} else {
				env = append(env, given...)
			}
			cmd := exec.Command(bin, args...)
			cmd.Env = env
			out, err := cmd.CombinedOutput()
			if _, ok := err.(*exec.ExitError); !ok {
				t.Fatalf("expected exit error, got %v\n%s", err, out)
			}
			if !strings.Contains(string(out), "authentication failed") {
				t.Errorf("output missing auth error: %s", out)
			}
			if strings.Contains(string(out), "Log in to") {
				t.Errorf("started a browser login for a given token: %s", out)
			}
		})
	}
}
