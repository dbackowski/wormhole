package server

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dbackowski/wormhole/common"
)

func newTestServer(t *testing.T) *Server {
	t.Helper()
	s, err := NewServer(&Config{Port: 9999})
	if err != nil {
		t.Fatalf("NewServer() error = %v", err)
	}
	return s
}

// newTestServerWithAuth returns a server with login enabled, where token is a
// valid client token of the allowlisted user dev@example.com.
func newTestServerWithAuth(t *testing.T, token string) *Server {
	t.Helper()
	s, err := NewServer(&Config{
		Port:               9999,
		GoogleClientID:     "client-id",
		GoogleClientSecret: "client-secret",
		DBPath:             filepath.Join(t.TempDir(), "wormhole.db"),
	})
	if err != nil {
		t.Fatalf("NewServer() error = %v", err)
	}
	t.Cleanup(func() { s.auth.store.Close() })

	if err := s.auth.store.AddUser("dev@example.com", false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.auth.store.db.Exec(`INSERT INTO tokens (hash, email, created_at) VALUES (?, 'dev@example.com', ?)`, tokenHash(token), time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	return s
}

// The setup link must open as logged: a bare path cannot be clicked.
func TestSetupAuth_LogsFullSetupLink(t *testing.T) {
	for _, tc := range []struct{ host, want string }{
		{"", `url="http://localhost:9999/admin/setup?code=`},
		{"wormhole.tools", `url="https://wormhole.tools/admin/setup?code=`},
	} {
		var logs bytes.Buffer
		s := &Server{Logger: slog.New(slog.NewTextHandler(&logs, nil)), host: tc.host}
		err := s.setupAuth(&Config{
			Port:               9999,
			GoogleClientID:     "client-id",
			GoogleClientSecret: "client-secret",
			DBPath:             filepath.Join(t.TempDir(), "wormhole.db"),
		})
		if err != nil {
			t.Fatal(err)
		}
		s.auth.store.Close()
		if !strings.Contains(logs.String(), tc.want) {
			t.Errorf("host %q: log = %q, want it to contain %q", tc.host, logs.String(), tc.want)
		}
	}
}

func TestNewServer_InvalidConfig(t *testing.T) {
	_, err := NewServer(&Config{Port: 0})
	if err == nil {
		t.Error("expected error for invalid config, got nil")
	}
}

// A public server must not come up open because its secrets went missing.
func TestNewServer_HostWithoutLoginNeedsNoLogin(t *testing.T) {
	_, err := NewServer(&Config{Port: 9999, Host: "wormhole.tools"})
	if err == nil || !strings.Contains(err.Error(), "-no-login") {
		t.Errorf("NewServer() error = %v, want a refusal naming -no-login", err)
	}
	if _, err := NewServer(&Config{Port: 9999, Host: "wormhole.tools", NoLogin: true}); err != nil {
		t.Errorf("NewServer() with NoLogin error = %v", err)
	}
}

// Each of these would make every tunnel request a 400 and /admin a 404.
func TestNewServer_HostMustBeBareHostname(t *testing.T) {
	for _, host := range []string{"https://wormhole.tools", "wormhole.tools:443", "wormhole.tools/", "wormhole.tools.", ".wormhole.tools"} {
		_, err := NewServer(&Config{Port: 9999, Host: host, NoLogin: true})
		if err == nil || !strings.Contains(err.Error(), "bare hostname") {
			t.Errorf("NewServer(Host: %q) error = %v, want a refusal", host, err)
		}
	}
}

func TestNewServer_ValidConfig(t *testing.T) {
	s, err := NewServer(&Config{Port: 8080})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if s == nil {
		t.Fatal("expected non-nil server")
	}
	if s.Logger == nil {
		t.Error("expected non-nil Logger")
	}
}

func TestNewServer_DebugMode(t *testing.T) {
	s, err := NewServer(&Config{Port: 8080, Debug: true})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if s == nil {
		t.Fatal("expected non-nil server")
	}
}

func TestExtractDomain(t *testing.T) {
	tests := []struct {
		host       string
		wantDomain string
		wantErr    bool
	}{
		{"myapp.example.com", "myapp", false},
		{"foo.localhost", "foo", false},
		{"MyApp.example.com", "myapp", false},
		{"FOO.localhost:8080", "foo", false},
		{"localhost", "", true},
		{"", "", true},
		{".example.com", "", true},
	}

	s := newTestServer(t)
	for _, tc := range tests {
		t.Run(tc.host, func(t *testing.T) {
			domain, err := s.extractDomain(tc.host)
			if (err != nil) != tc.wantErr {
				t.Errorf("extractDomain(%q) error = %v, wantErr %v", tc.host, err, tc.wantErr)
			}
			if !tc.wantErr && domain != tc.wantDomain {
				t.Errorf("extractDomain(%q) = %q, want %q", tc.host, domain, tc.wantDomain)
			}
		})
	}
}

func TestExtractDomain_WithHost(t *testing.T) {
	tests := []struct {
		host       string
		wantDomain string
		wantErr    bool
	}{
		{"myapp.wormhole.tools", "myapp", false},
		{"MyApp.Wormhole.Tools:443", "myapp", false},
		{"myapp.evil.com", "", true},
		{"myapp.wormhole.tools.evil.com", "", true},
		{"a.b.wormhole.tools", "", true},
		{"10.0.0.1", "", true},
	}

	s := newTestServer(t)
	s.host = "wormhole.tools"
	for _, tc := range tests {
		t.Run(tc.host, func(t *testing.T) {
			domain, err := s.extractDomain(tc.host)
			if (err != nil) != tc.wantErr {
				t.Errorf("extractDomain(%q) error = %v, wantErr %v", tc.host, err, tc.wantErr)
			}
			if !tc.wantErr && domain != tc.wantDomain {
				t.Errorf("extractDomain(%q) = %q, want %q", tc.host, domain, tc.wantDomain)
			}
		})
	}
}

func TestHandleHealth(t *testing.T) {
	s := newTestServer(t)
	r := httptest.NewRequest(http.MethodGet, "/health", nil)
	w := httptest.NewRecorder()

	s.handleHealth(w, r)

	if w.Code != http.StatusOK {
		t.Errorf("status = %d, want %d", w.Code, http.StatusOK)
	}
	if body := w.Body.String(); body != "OK" {
		t.Errorf("body = %q, want %q", body, "OK")
	}
}

func TestShutdown(t *testing.T) {
	s := newTestServer(t)
	ctx := context.Background()

	if err := s.Shutdown(ctx); err != nil {
		t.Errorf("Shutdown() error = %v", err)
	}
}

func TestStart_ShutdownClean(t *testing.T) {
	s, err := NewServer(&Config{Port: 19999})
	if err != nil {
		t.Fatalf("NewServer() error = %v", err)
	}

	errCh := make(chan error, 1)
	go func() { errCh <- s.Start() }()

	time.Sleep(50 * time.Millisecond)

	if err := s.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown() error = %v", err)
	}

	if err := <-errCh; err != nil {
		t.Errorf("Start() error = %v, want nil", err)
	}
}

func TestStart_PortAlreadyInUse(t *testing.T) {
	l, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatalf("failed to acquire port: %v", err)
	}
	defer l.Close()
	port := l.Addr().(*net.TCPAddr).Port

	s, err := NewServer(&Config{Port: port})
	if err != nil {
		t.Fatalf("NewServer() error = %v", err)
	}

	if err := s.Start(); err == nil {
		t.Error("expected error when port is already in use, got nil")
	}
}

type deadlineRecorder struct {
	*httptest.ResponseRecorder
	read  time.Time
	write time.Time
}

func (d *deadlineRecorder) SetReadDeadline(deadline time.Time) error {
	d.read = deadline
	return nil
}

func (d *deadlineRecorder) SetWriteDeadline(deadline time.Time) error {
	d.write = deadline
	return nil
}

func TestSetRequestDeadlines(t *testing.T) {
	s := newTestServer(t)
	w := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}

	before := time.Now()
	s.setRequestDeadlines(w)
	after := time.Now()

	if w.read.Before(before.Add(s.bodyReadTimeout)) || w.read.After(after.Add(s.bodyReadTimeout)) {
		t.Errorf("read deadline = %v, want %v from now", w.read, s.bodyReadTimeout)
	}
	if w.write.Before(before.Add(s.writeTimeout)) || w.write.After(after.Add(s.writeTimeout)) {
		t.Errorf("write deadline = %v, want %v from now", w.write, s.writeTimeout)
	}
}

// A ResponseWriter without deadline support must not fail the request.
func TestSetRequestDeadlines_UnsupportedResponseWriter(t *testing.T) {
	s := newTestServer(t)
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/health", nil)
	r.Host = "localhost"

	s.routeRequest(w, r)

	if w.Code != http.StatusOK {
		t.Errorf("status = %d, want %d", w.Code, http.StatusOK)
	}
}

// Once answered, a visitor that never finishes its upload must not keep the
// connection open.
func TestTunnelRequest_StalledUploadIsClosedAfterResponse(t *testing.T) {
	for _, tc := range []struct {
		name       string
		appAnswers bool
		want       int
	}{
		{"app answers early", true, http.StatusOK},
		{"upload times out", false, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, srv, tunnel := startTunnel(t)
			s.bodyReadTimeout = 200 * time.Millisecond

			conn, err := net.DialTimeout("tcp", srv.Listener.Addr().String(), 2*time.Second)
			if err != nil {
				t.Fatalf("dial: %v", err)
			}
			defer conn.Close()
			fmt.Fprint(conn, "POST / HTTP/1.1\r\nHost: foo.localhost\r\nContent-Length: 1024\r\n\r\nabc")

			if req := readTunnel(t, tunnel); tc.appAnswers {
				tunnel.WriteJSON(common.Message{Type: common.MessageTypeHTTPResponse, UUID: req.UUID, Status: http.StatusOK}) //nolint:errcheck
				tunnel.WriteJSON(common.Message{Type: common.MessageTypeStreamClose, UUID: req.UUID})                         //nolint:errcheck
			}

			conn.SetReadDeadline(time.Now().Add(3 * time.Second)) //nolint:errcheck
			br := bufio.NewReader(conn)
			resp, err := http.ReadResponse(br, nil)
			if err != nil {
				t.Fatalf("read response: %v", err)
			}
			if _, err := io.Copy(io.Discard, resp.Body); err != nil || resp.StatusCode != tc.want {
				t.Fatalf("status = %d, body error %v, want %d", resp.StatusCode, err, tc.want)
			}
			if _, err := br.ReadByte(); err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
				t.Errorf("connection after the response: %v, want it closed", err)
			}
		})
	}
}

// A body trickled in must not hold the handler open
// indefinitely: the read deadline cuts it short.
func TestTunnelRequest_SlowBodyIsCutOff(t *testing.T) {
	s := newTestServer(t)
	s.bodyReadTimeout = 100 * time.Millisecond

	_, acceptor, cleanupWS := newWSPair(t)
	defer cleanupWS()
	if _, _, err := s.connManager.AddConnection("foo", "", acceptor); err != nil {
		t.Fatalf("AddConnection() error = %v", err)
	}
	s.connManager.ActivateConnection("foo")

	srv := httptest.NewServer(s.httpServer.Handler)
	defer srv.Close()

	// Spoken over a raw socket rather than through http.Client: a client that
	// stalls mid-body leaves the transport waiting on its own body writer, which
	// would hang this test instead of failing it if the deadline ever regressed.
	conn, err := net.DialTimeout("tcp", srv.Listener.Addr().String(), 2*time.Second)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()

	// Promise a body, then never send it.
	if _, err := fmt.Fprint(conn, "POST / HTTP/1.1\r\nHost: foo.localhost\r\nContent-Length: 1024\r\n\r\n"); err != nil {
		t.Fatalf("write request: %v", err)
	}
	if err := conn.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatalf("SetReadDeadline() error = %v", err)
	}

	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatalf("handler held the connection open past the %v read deadline: %v", s.bodyReadTimeout, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("status = %d, want %d", resp.StatusCode, http.StatusBadRequest)
	}
}

func TestAuthenticateRequest_NoTokenConfigured(t *testing.T) {
	s := newTestServer(t)
	r := httptest.NewRequest(http.MethodGet, "/ws", nil)

	if _, ok, _ := s.authenticateRequest(r); !ok {
		t.Error("expected auth to pass when login is disabled")
	}
}

func TestAuthenticateRequest_ValidBearerToken(t *testing.T) {
	s := newTestServerWithAuth(t, "secret123")
	r := httptest.NewRequest(http.MethodGet, "/ws", nil)
	r.Header.Set("Authorization", "Bearer secret123")

	if _, ok, _ := s.authenticateRequest(r); !ok {
		t.Error("expected auth to pass with valid token")
	}
}

func TestAuthenticateRequest_CaseInsensitiveBearer(t *testing.T) {
	s := newTestServerWithAuth(t, "secret123")
	r := httptest.NewRequest(http.MethodGet, "/ws", nil)
	r.Header.Set("Authorization", "bearer secret123")

	if _, ok, _ := s.authenticateRequest(r); !ok {
		t.Error("expected auth to pass with lowercase bearer prefix")
	}
}

func TestAuthenticateRequest_InvalidToken(t *testing.T) {
	s := newTestServerWithAuth(t, "secret123")
	r := httptest.NewRequest(http.MethodGet, "/ws", nil)
	r.Header.Set("Authorization", "Bearer wrongtoken")

	if _, ok, _ := s.authenticateRequest(r); ok {
		t.Error("expected auth to fail with wrong token")
	}
}

func TestAuthenticateRequest_MissingHeader(t *testing.T) {
	s := newTestServerWithAuth(t, "secret123")
	r := httptest.NewRequest(http.MethodGet, "/ws", nil)

	if _, ok, _ := s.authenticateRequest(r); ok {
		t.Error("expected auth to fail with missing header")
	}
}

func TestAuthenticateRequest_RemovedUser(t *testing.T) {
	s := newTestServerWithAuth(t, "secret123")
	if err := s.auth.store.RemoveUser("dev@example.com"); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodGet, "/ws", nil)
	r.Header.Set("Authorization", "Bearer secret123")

	if _, ok, _ := s.authenticateRequest(r); ok {
		t.Error("expected auth to fail once the user is removed")
	}
}

func TestAuthenticateRequest_RawTokenWithoutBearer(t *testing.T) {
	s := newTestServerWithAuth(t, "secret123")
	r := httptest.NewRequest(http.MethodGet, "/ws", nil)
	r.Header.Set("Authorization", "secret123")

	if _, ok, _ := s.authenticateRequest(r); !ok {
		t.Error("expected auth to pass with raw token (no Bearer prefix)")
	}
}

// A database failure is the server's fault, not the token's: a 401 would make
// the client exit instead of retrying, or start a browser login.
func TestAdmit_TokenLookupFailureIsNot401(t *testing.T) {
	s := newTestServerWithAuth(t, "secret123")
	s.auth.store.Close()
	r := httptest.NewRequest(http.MethodGet, "/ws", nil)
	r.Header.Set("Authorization", "Bearer secret123")

	if _, status, _ := s.admit(r, "myapp"); status != http.StatusInternalServerError {
		t.Errorf("status = %d, want %d", status, http.StatusInternalServerError)
	}
}

func TestSetupRoutes(t *testing.T) {
	s := newTestServer(t)
	srv := httptest.NewServer(s.httpServer.Handler)
	defer srv.Close()

	resp, err := http.Get(fmt.Sprintf("%s/health", srv.URL))
	if err != nil {
		t.Fatalf("GET /health: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Errorf("/health status = %d, want %d", resp.StatusCode, http.StatusOK)
	}
}

func TestRouteRequest_HealthOnBareHost(t *testing.T) {
	s := newTestServer(t)
	r := httptest.NewRequest(http.MethodGet, "/health", nil)
	r.Host = "wormhole"
	w := httptest.NewRecorder()

	s.routeRequest(w, r)

	if w.Code != http.StatusOK {
		t.Errorf("status = %d, want %d", w.Code, http.StatusOK)
	}
	if body := w.Body.String(); body != "OK" {
		t.Errorf("body = %q, want %q", body, "OK")
	}
}

func TestRouteRequest_HealthOnSubdomainIsTunneled(t *testing.T) {
	s := newTestServer(t)
	r := httptest.NewRequest(http.MethodGet, "/health", nil)
	r.Host = "myapp.wormhole.tools"
	w := httptest.NewRecorder()

	s.routeRequest(w, r)

	if w.Code == http.StatusOK && w.Body.String() == "OK" {
		t.Error("subdomain /health should be tunneled, not answered by server")
	}
	if w.Code != http.StatusBadGateway {
		t.Errorf("status = %d, want %d (no tunnel registered)", w.Code, http.StatusBadGateway)
	}
}

func TestRouteRequest_UnknownPathOnBareHost(t *testing.T) {
	s := newTestServer(t)
	r := httptest.NewRequest(http.MethodGet, "/nope", nil)
	r.Host = "wormhole"
	w := httptest.NewRecorder()

	s.routeRequest(w, r)

	if w.Code != http.StatusNotFound {
		t.Errorf("status = %d, want %d", w.Code, http.StatusNotFound)
	}
}

func TestRouteRequest_ConfiguredHostMatchesBare(t *testing.T) {
	s, err := NewServer(&Config{Port: 9999, Host: "wormhole.tools", NoLogin: true})
	if err != nil {
		t.Fatalf("NewServer() error = %v", err)
	}
	r := httptest.NewRequest(http.MethodGet, "/health", nil)
	r.Host = "wormhole.tools"
	w := httptest.NewRecorder()

	s.routeRequest(w, r)

	if w.Code != http.StatusOK {
		t.Errorf("status = %d, want %d", w.Code, http.StatusOK)
	}
}

func TestRouteRequest_ConfiguredHost_SubdomainTunneled(t *testing.T) {
	s, err := NewServer(&Config{Port: 9999, Host: "wormhole.tools", NoLogin: true})
	if err != nil {
		t.Fatalf("NewServer() error = %v", err)
	}
	r := httptest.NewRequest(http.MethodGet, "/health", nil)
	r.Host = "damian.wormhole.tools"
	w := httptest.NewRecorder()

	s.routeRequest(w, r)

	if w.Code != http.StatusBadGateway {
		t.Errorf("status = %d, want %d (subdomain /health should tunnel)", w.Code, http.StatusBadGateway)
	}
}

func TestRouteRequest_ConfiguredHost_IgnoresPort(t *testing.T) {
	s, err := NewServer(&Config{Port: 9999, Host: "wormhole.tools", NoLogin: true})
	if err != nil {
		t.Fatalf("NewServer() error = %v", err)
	}
	r := httptest.NewRequest(http.MethodGet, "/health", nil)
	r.Host = "wormhole.tools:8080"
	w := httptest.NewRecorder()

	s.routeRequest(w, r)

	if w.Code != http.StatusOK {
		t.Errorf("status = %d, want %d", w.Code, http.StatusOK)
	}
}

// Health probes from Fly, Kubernetes and Docker send an IP or localhost as
// Host, which must reach /health even with -host set. A foreign domain still
// must not.
func TestRouteRequest_ConfiguredHost_ProbeHosts(t *testing.T) {
	s, err := NewServer(&Config{Port: 9999, Host: "wormhole.tools", NoLogin: true})
	if err != nil {
		t.Fatalf("NewServer() error = %v", err)
	}

	tests := []struct {
		host string
		want int
	}{
		{"172.19.4.2:8080", http.StatusOK},
		{"[fdaa:0:1::2]:8080", http.StatusOK},
		{"localhost:8080", http.StatusOK},
		{"example.com", http.StatusBadRequest},
		{"myapp.example.com", http.StatusBadRequest},
	}
	for _, tt := range tests {
		r := httptest.NewRequest(http.MethodGet, "/health", nil)
		r.Host = tt.host
		w := httptest.NewRecorder()

		s.routeRequest(w, r)

		if w.Code != tt.want {
			t.Errorf("Host %q: status = %d, want %d", tt.host, w.Code, tt.want)
		}
	}
}
