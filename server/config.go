package server

import (
	"flag"
	"fmt"
	"os"

	"github.com/dbackowski/wormhole/common"
)

type Config struct {
	Port  int
	Debug bool
	Host  string

	// NoLogin lets a server with Host run without login, open to anyone.
	NoLogin bool

	// Login is enabled when both are set; they come from the environment only,
	// to keep the secret off the command line.
	GoogleClientID     string
	GoogleClientSecret string
	DBPath             string
}

func ParseFlags(version string) *Config {
	port := flag.Int("port", common.DefaultServerPort, "Port to run the server on")
	debug := flag.Bool("debug", false, "Enable debug mode")
	host := flag.String("host", "", "Public hostname of this server (e.g. wormhole.tools). When set, /health and /admin are only served on this host; requests to subdomains are tunneled. Required on a real domain: when unset, apex requests are treated as a tunnel (502) and the apex's first label is shadowed.")
	noLogin := flag.Bool("no-login", false, "Let a server with -host run without Google login, so that anyone can open tunnels on it")
	dbPath := flag.String("db", "wormhole.db", "SQLite database holding the allowlist and client tokens (used when login is enabled)")
	showVersion := flag.Bool("version", false, "Print version and exit")
	flag.Parse()

	if *showVersion {
		fmt.Println(version)
		os.Exit(0)
	}

	cfg := &Config{
		Port:               *port,
		Debug:              *debug,
		Host:               *host,
		NoLogin:            *noLogin,
		GoogleClientID:     os.Getenv("GOOGLE_CLIENT_ID"),
		GoogleClientSecret: os.Getenv("GOOGLE_CLIENT_SECRET"),
		DBPath:             *dbPath,
	}

	if cfg.Host == "" {
		cfg.Host = os.Getenv("WORMHOLE_HOST")
	}

	return cfg
}
