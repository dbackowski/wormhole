package client

import (
	"flag"
	"os"
	"strings"
	"testing"

	"github.com/dbackowski/wormhole/common"
)

func TestParseURL(t *testing.T) {
	tests := []struct {
		name       string
		rawURL     string
		wantHost   string
		wantScheme string
		wantErr    bool
	}{
		{"valid http url", "http://localhost:3000", "localhost:3000", "http", false},
		{"valid https url", "https://example.com", "example.com", "https", false},
		{"valid https url with port", "https://example.com:443", "example.com:443", "https", false},
		{"empty url", "", "", "", true},
		{"unsupported scheme", "ftp://example.com", "", "", true},
		{"missing scheme", "example.com", "", "", true},
		{"missing host", "http://", "", "", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			parsed, err := parseURL(tt.rawURL)
			if (err != nil) != tt.wantErr {
				t.Errorf("parseURL(%q) error = %v, wantErr %v", tt.rawURL, err, tt.wantErr)
				return
			}
			if err != nil {
				return
			}
			if parsed.Host != tt.wantHost {
				t.Errorf("parseURL(%q).Host = %q, want %q", tt.rawURL, parsed.Host, tt.wantHost)
			}
			if parsed.Scheme != tt.wantScheme {
				t.Errorf("parseURL(%q).Scheme = %q, want %q", tt.rawURL, parsed.Scheme, tt.wantScheme)
			}
		})
	}
}

func TestParseFlags(t *testing.T) {
	tests := []struct {
		name          string
		args          []string
		wantServerURL string
		wantDomain    string
		wantLocal     string
		wantWebUIPort int
	}{
		{
			"defaults",
			[]string{"cmd"},
			common.DefaultClientServerURL,
			"",
			"",
			common.DefaultWebUIPort,
		},
		{
			"all flags",
			[]string{"cmd", "-server", "http://localhost:8080", "-domain", "myapp", "-local", "http://localhost:3000", "-webui-port", "5050"},
			"http://localhost:8080",
			"myapp",
			"http://localhost:3000",
			5050,
		},
		{
			"partial flags",
			[]string{"cmd", "-domain", "test", "-local", "http://localhost:9000"},
			common.DefaultClientServerURL,
			"test",
			"http://localhost:9000",
			common.DefaultWebUIPort,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			flag.CommandLine = flag.NewFlagSet(tt.args[0], flag.ContinueOnError)
			os.Args = tt.args

			cfg := ParseFlags("test")

			if cfg.ServerURL != tt.wantServerURL {
				t.Errorf("ServerURL = %q, want %q", cfg.ServerURL, tt.wantServerURL)
			}
			if tt.wantDomain == "" {
				// No -domain: a random one, valid and 8 characters long.
				if !common.DomainLabel.MatchString(cfg.Domain) || len(cfg.Domain) != 8 {
					t.Errorf("random Domain = %q, want 8 chars matching DomainLabel", cfg.Domain)
				}
			} else if cfg.Domain != tt.wantDomain {
				t.Errorf("Domain = %q, want %q", cfg.Domain, tt.wantDomain)
			}
			if cfg.Local != tt.wantLocal {
				t.Errorf("Local = %q, want %q", cfg.Local, tt.wantLocal)
			}
			if cfg.WebUIPort != tt.wantWebUIPort {
				t.Errorf("WebUIPort = %d, want %d", cfg.WebUIPort, tt.wantWebUIPort)
			}
		})
	}
}

func TestValidateClientConfig(t *testing.T) {
	tests := []struct {
		name    string
		domain  string
		local   string
		port    int
		wantErr bool
	}{
		{"valid config", "myapp", "http://localhost:3000", 4040, false},
		{"empty domain", "", "http://localhost:3000", 4040, true},
		{"domain with hyphen and digits", "my-app2", "http://localhost:3000", 4040, false},
		{"domain of 63 chars", strings.Repeat("a", 63), "http://localhost:3000", 4040, false},
		{"domain of 64 chars", strings.Repeat("a", 64), "http://localhost:3000", 4040, true},
		{"domain with dot", "a.b", "http://localhost:3000", 4040, true},
		{"domain uppercase", "MyApp", "http://localhost:3000", 4040, true},
		{"domain underscore", "my_app", "http://localhost:3000", 4040, true},
		{"domain leading hyphen", "-app", "http://localhost:3000", 4040, true},
		{"domain trailing hyphen", "app-", "http://localhost:3000", 4040, true},
		{"domain with slash", "app/", "http://localhost:3000", 4040, true},
		{"empty local", "myapp", "", 4040, true},
		{"invalid local url", "myapp", "not-a-url", 4040, true},
		{"invalid port zero", "myapp", "http://localhost:3000", 0, true},
		{"invalid port too high", "myapp", "http://localhost:3000", 65536, true},
		{"invalid port negative", "myapp", "http://localhost:3000", -1, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := validateClientConfig(tt.domain, tt.local, tt.port)
			if (err != nil) != tt.wantErr {
				t.Errorf("validateClientConfig(%q, %q, %d) error = %v, wantErr %v", tt.domain, tt.local, tt.port, err, tt.wantErr)
			}
		})
	}
}

func TestConfigOrigin(t *testing.T) {
	tests := []struct {
		server  string
		origin  string
		inClear bool
	}{
		{"https://wormhole.tools", "https://wormhole.tools", false},
		{"https://Wormhole.Tools/", "https://wormhole.tools", false},
		{"http://wormhole.tools", "http://wormhole.tools", true},
		{"http://tunnel.lan:8080", "http://tunnel.lan:8080", true},
		{"http://localhost.example.com", "http://localhost.example.com", true},
		{"http://localhost:8080", "http://localhost:8080", false},
		{"http://app.localhost:8080", "http://app.localhost:8080", false},
		{"http://[::1]:8080", "http://[::1]:8080", false},
		{"not a url", "", false},
	}
	for _, tt := range tests {
		cfg := &Config{ServerURL: tt.server}
		if got := cfg.Origin(); got != tt.origin {
			t.Errorf("Origin(%q) = %q, want %q", tt.server, got, tt.origin)
		}
		if got := cfg.SendsTokenInClear(); got != tt.inClear {
			t.Errorf("SendsTokenInClear(%q) = %v, want %v", tt.server, got, tt.inClear)
		}
	}
}

func TestParseFlags_AuthToken(t *testing.T) {
	tests := []struct {
		name      string
		args      []string
		env       *string // nil: unset
		wantToken string
		wantGiven bool
	}{
		{"none", nil, nil, "", false},
		{"flag", []string{"-auth-token", "from-flag"}, nil, "from-flag", true},
		{"env", nil, ptr("from-env"), "from-env", true},
		{"flag beats env", []string{"-auth-token", "from-flag"}, ptr("from-env"), "from-flag", true},
		{"empty env", nil, ptr(""), "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir()) // no config file token
			t.Setenv(AuthTokenEnv, "")
			if tt.env == nil {
				os.Unsetenv(AuthTokenEnv)
			} else {
				os.Setenv(AuthTokenEnv, *tt.env)
			}
			flag.CommandLine = flag.NewFlagSet("cmd", flag.ContinueOnError)
			os.Args = append([]string{"cmd"}, tt.args...)

			cfg := ParseFlags("test")
			if cfg.AuthToken != tt.wantToken || cfg.TokenGiven != tt.wantGiven {
				t.Errorf("AuthToken, TokenGiven = %q, %v, want %q, %v", cfg.AuthToken, cfg.TokenGiven, tt.wantToken, tt.wantGiven)
			}
		})
	}
}

func ptr(s string) *string { return &s }
