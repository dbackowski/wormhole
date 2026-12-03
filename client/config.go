package client

import (
	"flag"
	"fmt"
	"math/rand/v2"
	"net"
	"net/url"
	"os"
	"slices"
	"strings"

	"github.com/dbackowski/wormhole/common"
)

type Config struct {
	ServerURL string
	Domain    string
	Local     string
	WebUIPort int
	AuthToken string

	// TokenGiven: the token came from -auth-token or AuthTokenEnv, as scripts
	// and services pass one, so a rejected token is final rather than a reason
	// to log in through a browser that is not there.
	TokenGiven bool
}

// AuthTokenEnv passes the token without putting it in the process's arguments,
// which other users can read. Set but empty, it still rules out a browser
// login, so a CI job whose secret is missing fails instead of waiting for one.
const AuthTokenEnv = "WORMHOLE_AUTH_TOKEN"

func parseURL(rawURL string) (url.URL, error) {
	if rawURL == "" {
		return url.URL{}, fmt.Errorf("url is empty")
	}

	parsed, err := url.ParseRequestURI(rawURL)
	if err != nil {
		return url.URL{}, fmt.Errorf("invalid url: %w", err)
	}

	supportedSchemes := []string{"http", "https"}
	if !slices.Contains(supportedSchemes, parsed.Scheme) {
		return url.URL{}, fmt.Errorf("unsupported url scheme: %s", parsed.Scheme)
	}

	if parsed.Host == "" {
		return url.URL{}, fmt.Errorf("url missing host")
	}

	return *parsed, nil
}

// Origin is the server's scheme and host, which its saved token is stored
// under, or "" for an invalid URL, which NewClient reports.
func (c *Config) Origin() string {
	u, err := parseURL(c.ServerURL)
	if err != nil {
		return ""
	}
	return u.Scheme + "://" + strings.ToLower(u.Host)
}

// SendsTokenInClear reports whether a token sent to the server crosses a
// network unencrypted: plain http to anything but this machine.
func (c *Config) SendsTokenInClear() bool {
	u, err := parseURL(c.ServerURL)
	if err != nil || u.Scheme != "http" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	ip := net.ParseIP(host)
	loopback := host == "localhost" || strings.HasSuffix(host, ".localhost") || (ip != nil && ip.IsLoopback())
	return !loopback
}

func validateClientConfig(domain, local string, port int) (url.URL, error) {
	if domain == "" {
		return url.URL{}, fmt.Errorf("domain is required. Use -domain flag")
	}

	if !common.DomainLabel.MatchString(domain) {
		return url.URL{}, fmt.Errorf("invalid domain %q: use lowercase letters, digits and hyphens (up to 63), with no dots", domain)
	}

	if local == "" {
		return url.URL{}, fmt.Errorf("local is required. Use -local flag")
	}

	parsed, err := parseURL(local)
	if err != nil {
		return url.URL{}, fmt.Errorf("invalid local URL: %w", err)
	}

	if err := common.ValidatePort(port); err != nil {
		return url.URL{}, fmt.Errorf("invalid web UI port: %w", err)
	}

	return parsed, nil
}

func ParseFlags(version string) *Config {
	server := flag.String("server", common.DefaultClientServerURL, "Server URL")
	domain := flag.String("domain", "", "Domain to register (e.g., myapp); random if omitted")
	local := flag.String("local", "", "Local service URL to expose")
	webUIPort := flag.Int("webui-port", common.DefaultWebUIPort, "Port for the Web UI")
	authToken := flag.String("auth-token", "", "Token to use instead of browser login (scripts, CI); see also "+AuthTokenEnv)
	showVersion := flag.Bool("version", false, "Print version and exit")

	flag.Parse()

	if *showVersion {
		fmt.Println(version)
		os.Exit(0)
	}

	cfg := &Config{
		ServerURL: *server,
		Domain:    *domain,
		Local:     *local,
		WebUIPort: *webUIPort,
		AuthToken: *authToken,
	}

	if cfg.Domain == "" {
		cfg.Domain = randomDomain()
	}

	flag.Visit(func(f *flag.Flag) { cfg.TokenGiven = cfg.TokenGiven || f.Name == "auth-token" })
	if env, ok := os.LookupEnv(AuthTokenEnv); ok && !cfg.TokenGiven {
		cfg.AuthToken, cfg.TokenGiven = env, true
	}

	if cfg.AuthToken == "" {
		cfg.AuthToken = common.AuthTokenFromConfigFile(cfg.Origin())
	}

	return cfg
}

// randomDomain picks a subdomain when -domain is omitted. Picked once per run,
// so a reconnect keeps the same URL. 36^8 names make a clash with a taken one
// unlikely, and the top-level generator is seeded from the OS, so names are
// not guessable.
func randomDomain() string {
	const alphabet = "abcdefghijklmnopqrstuvwxyz0123456789"
	b := make([]byte, 8)
	for i := range b {
		b[i] = alphabet[rand.N(len(alphabet))]
	}
	return string(b)
}
