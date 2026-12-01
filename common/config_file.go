package common

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	DefaultConfigDir  = ".wormhole"
	DefaultConfigFile = "config"
)

func DefaultConfigPath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, DefaultConfigDir, DefaultConfigFile)
}

// bareTokenKey held the token of every server in clients that kept only one.
const bareTokenKey = "AUTH_TOKEN"

// tokenKey names the token of one server. The origin includes the scheme, so a
// token obtained over https is never sent to the same host over http.
func tokenKey(origin string) string {
	return bareTokenKey + "@" + origin
}

// AuthTokenFromConfigFile returns the token for the server at origin (see
// tokenKey) from the default config file, or "" if there is none. A file that
// cannot be read is reported on stderr.
func AuthTokenFromConfigFile(origin string) string {
	token, err := LoadAuthToken(DefaultConfigPath(), origin)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Warning: %v\n", err)
	}
	return token
}

// LoadAuthToken reads the token for the server at origin from the config file
// at path. A missing file or empty path gives "". A bare AUTH_TOKEN is not
// used, since it may belong to another server, and is an error if there is no
// token for origin.
func LoadAuthToken(path, origin string) (string, error) {
	if path == "" {
		return "", nil
	}

	file, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", fmt.Errorf("reading config file: %w", err)
	}
	defer file.Close()

	token, bare := "", false
	scanner := bufio.NewScanner(file)

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())

		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}

		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}

		switch strings.TrimSpace(key) {
		case tokenKey(origin):
			token = strings.TrimSpace(value)
		case bareTokenKey:
			bare = true
		}
	}

	if err := scanner.Err(); err != nil {
		return "", fmt.Errorf("reading config file: %w", err)
	}

	if token == "" && bare {
		return "", fmt.Errorf("ignoring AUTH_TOKEN in %s: it does not say which server it is for. If it is for this one, rename it to %s", path, tokenKey(origin))
	}
	return token, nil
}

// SaveAuthToken sets the token for the server at origin in the config file at
// path, keeping its other lines except a bare AUTH_TOKEN. The file holds a credential, so it is written owner-only, and via a
// rename so a crash cannot leave it half-written.
func SaveAuthToken(path, origin, token string) error {
	if path == "" {
		return fmt.Errorf("no home directory to save the token in")
	}

	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("reading config file: %w", err)
	}

	var lines []string
	for line := range strings.Lines(string(data)) {
		key, _, _ := strings.Cut(line, "=")
		if key = strings.TrimSpace(key); key != tokenKey(origin) && key != bareTokenKey {
			lines = append(lines, strings.TrimRight(line, "\n"))
		}
	}
	lines = append(lines, tokenKey(origin)+"="+token)

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("creating config directory: %w", err)
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		return fmt.Errorf("writing config file: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("writing config file: %w", err)
	}
	return nil
}
