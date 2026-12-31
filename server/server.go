package server

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/dbackowski/wormhole/common"
)

type Server struct {
	connManager     *ConnectionManager
	Logger          *slog.Logger
	httpServer      *http.Server
	auth            *auth // nil: login disabled, any client may connect
	host            string
	heartbeat       common.Heartbeat
	bodyReadTimeout time.Duration
	writeTimeout    time.Duration
	responseTimeout time.Duration // for response headers, once the request body is sent

	// For the admin page; reset on restart.
	startedAt    time.Time
	requests     atomic.Int64 // requests routed to a tunnel
	tunnelErrors atomic.Int64 // 504s and 502s for a dropped tunnel
}

func NewServer(cfg *Config) (*Server, error) {
	if err := common.ValidatePort(cfg.Port); err != nil {
		return nil, fmt.Errorf("invalid configuration: %w", err)
	}
	// Routing compares a bare hostname with the Host header, so a URL or a port
	// here would quietly reject every tunnel and hide /admin.
	if strings.ContainsAny(cfg.Host, "/:@ ") || strings.HasPrefix(cfg.Host, ".") || strings.HasSuffix(cfg.Host, ".") {
		return nil, fmt.Errorf("invalid configuration: -host %q must be a bare hostname such as yourdomain.com, with no scheme, port or path", cfg.Host)
	}

	logLvl := slog.LevelInfo
	if cfg.Debug {
		logLvl = slog.LevelDebug
	}

	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: logLvl, AddSource: cfg.Debug}))

	server := Server{
		connManager:     NewConnectionManager(),
		Logger:          logger,
		host:            cfg.Host,
		heartbeat:       common.DefaultHeartbeat(),
		bodyReadTimeout: common.ServerBodyReadTimeout,
		writeTimeout:    common.ServerWriteTimeout,
		responseTimeout: common.RequestTimeoutBuffer,
		startedAt:       time.Now(),
	}

	if err := server.setupAuth(cfg); err != nil {
		return nil, err
	}

	server.httpServer = &http.Server{
		Addr: fmt.Sprintf(":%d", cfg.Port),
		// Everything routes through one handler: a path registered on a mux would
		// be reserved on every tunnel subdomain too, since mux patterns match all hosts.
		Handler:           http.HandlerFunc(server.routeRequest),
		ReadHeaderTimeout: common.ServerReadHeaderTimeout,
		IdleTimeout:       common.ServerIdleTimeout,
	}

	return &server, nil
}

func (s *Server) setRequestDeadlines(w http.ResponseWriter) {
	rc := http.NewResponseController(w)
	now := time.Now()

	if err := rc.SetReadDeadline(now.Add(s.bodyReadTimeout)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		s.Logger.Debug("failed to set read deadline", "error", err)
	}
	if err := rc.SetWriteDeadline(now.Add(s.writeTimeout)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		s.Logger.Debug("failed to set write deadline", "error", err)
	}
}

func (s *Server) routeRequest(w http.ResponseWriter, r *http.Request) {
	s.setRequestDeadlines(w)

	if isClientRegistration(r) {
		s.ServeWebSocket(w, r)
		return
	}

	if s.isBareHost(r.Host) {
		switch r.URL.Path {
		case "/health":
			s.handleHealth(w, r)
		default:
			if s.auth == nil || !s.serveAuth(w, r) {
				http.NotFound(w, r)
			}
		}
		return
	}
	s.tunnelRequest(w, r)
}

func (s *Server) isBareHost(host string) bool {
	h, _, err := net.SplitHostPort(host)
	if err != nil {
		h = host
	}
	// An IP or a dotless name (localhost) can never be <name>.<host>, so
	// probes that send one reach /health whatever -host is.
	if net.ParseIP(h) != nil || !strings.Contains(h, ".") {
		return true
	}
	return s.host != "" && strings.EqualFold(h, s.host)
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	w.Write([]byte("OK")) //nolint:errcheck // nothing to do if the prober left
}

func (s *Server) setupAuth(cfg *Config) error {
	if cfg.GoogleClientID == "" && cfg.GoogleClientSecret == "" {
		// A public server whose secrets went missing would otherwise come up
		// open, for anyone to serve phishing pages from on its domain.
		if s.host != "" && !cfg.NoLogin {
			return fmt.Errorf("invalid configuration: login is disabled. Set GOOGLE_CLIENT_ID and GOOGLE_CLIENT_SECRET, or pass -no-login to let anyone open tunnels on %s", s.host)
		}
		s.Logger.Warn("Login disabled: GOOGLE_CLIENT_ID and GOOGLE_CLIENT_SECRET are not set, so any client can connect")
		return nil
	}
	if cfg.GoogleClientID == "" || cfg.GoogleClientSecret == "" {
		return errors.New("invalid configuration: GOOGLE_CLIENT_ID and GOOGLE_CLIENT_SECRET must be set together")
	}
	if cfg.NoLogin {
		s.Logger.Warn("Ignoring -no-login: GOOGLE_CLIENT_ID and GOOGLE_CLIENT_SECRET are set, so login is enabled")
	}

	store, err := OpenStore(cfg.DBPath)
	if err != nil {
		return err
	}
	hasAdmin, err := store.HasAdmin()
	if err != nil {
		store.Close()
		return fmt.Errorf("reading database: %w", err)
	}

	s.auth = &auth{
		store:    store,
		google:   newGoogleOAuth(cfg.GoogleClientID, cfg.GoogleClientSecret),
		loginKey: make([]byte, 32),
		codes:    newTTLMap[cliCode](cliCodeTTL),
		sessions: newTTLMap[string](sessionTTL),
	}

	rand.Read(s.auth.loginKey) //nolint:errcheck // never fails, see crypto/rand

	if !hasAdmin {
		s.auth.setupCode = rand.Text()
		link := "/admin/setup?code=" + s.auth.setupCode
		if s.host != "" {
			link = "https://" + s.host + link
		} else {
			// localhost, not 127.0.0.1: Google only accepts the redirect URI that
			// docs/authentication.md has you register, and the server builds it
			// from the Host.
			link = fmt.Sprintf("http://localhost:%d%s", cfg.Port, link)
		}
		s.Logger.Warn("No admin yet. Open this link and log in with Google to become the admin", "url", link)
	}
	return nil
}

// authenticateRequest returns the email of the user whose token r carries.
// With login disabled every request passes, with no email. err is a failed
// lookup, not a bad token: the caller must not answer it with 401, which the
// client takes as final.
func (s *Server) authenticateRequest(r *http.Request) (email string, ok bool, err error) {
	if s.auth == nil {
		return "", true, nil
	}

	token := bearerToken(r)
	if token == "" {
		return "", false, nil
	}
	return s.auth.store.TokenEmail(token)
}

func bearerToken(r *http.Request) string {
	token := r.Header.Get("Authorization")
	if len(token) > 7 && strings.EqualFold(token[:7], "bearer ") {
		token = token[7:]
	}
	return token
}

// extractDomain returns the tunnel subdomain of host. With -host set, only
// <name>.<host> qualifies: any other suffix would let a visitor pick the Host
// (and X-Forwarded-Host) the local app sees, e.g. to poison reset links.
func (s *Server) extractDomain(host string) (string, error) {
	h, _, err := net.SplitHostPort(host)
	if err != nil {
		h = host
	}
	label, rest, ok := strings.Cut(h, ".")
	if !ok || label == "" || (s.host != "" && !strings.EqualFold(rest, s.host)) {
		return "", fmt.Errorf("invalid host: %s", host)
	}
	return strings.ToLower(label), nil
}

func (s *Server) Start() error {
	s.Logger.Info("Starting WebSocket server", "addr", s.httpServer.Addr, "host", s.host)

	if s.auth != nil {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go s.keepTokensLive(ctx, tokenTouchInterval)
	}

	if err := s.httpServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		return fmt.Errorf("server failed: %w", err)
	}

	return nil
}

// Well under TokenMaxIdle, so that a crash costs a live tunnel's token little.
const tokenTouchInterval = 24 * time.Hour

// keepTokensLive records use of the live tunnels' tokens every interval until
// ctx ends. Recording it only when a tunnel closes is too late for one open
// past TokenMaxIdle: CreateToken may have deleted its token by then.
func (s *Server) keepTokensLive(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.touchLiveTokens()
		}
	}
}

func (s *Server) touchLiveTokens() {
	for _, token := range s.connManager.Tokens() {
		if err := s.auth.store.TouchToken(token); err != nil {
			s.Logger.Warn("Recording token use failed", "error", err)
		}
	}
}

func (s *Server) Shutdown(ctx context.Context) error {
	s.Logger.Info("Shutting down server gracefully")
	if s.auth != nil {
		// Here rather than on each disconnect, which may come after the store
		// is closed.
		s.touchLiveTokens()
		defer s.auth.store.Close()
	}
	s.connManager.CloseAll()

	if err := s.httpServer.Shutdown(ctx); err != nil {
		return fmt.Errorf("server shutdown failed: %w", err)
	}

	s.Logger.Info("Server stopped")
	return nil
}
