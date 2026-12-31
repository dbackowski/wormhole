package server

import (
	"context"
	"encoding/hex"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dbackowski/wormhole/common"
	"github.com/gorilla/websocket"
)

// adminSession logs in boss@example.com as admin without going through Google.
func adminSession(t *testing.T, s *Server) *http.Cookie {
	t.Helper()
	if err := s.auth.store.AddUser("boss@example.com", true); err != nil {
		t.Fatal(err)
	}
	s.auth.setupCode = ""
	id, err := s.auth.sessions.put("boss@example.com")
	if err != nil {
		t.Fatal(err)
	}
	return &http.Cookie{Name: sessionCookie, Value: id}
}

// connectTunnel opens app.localhost as dev@example.com, whose token is "secret".
func connectTunnel(t *testing.T, s *Server) *websocket.Conn {
	t.Helper()
	wsURL, cleanup := startWSServer(t, s)
	t.Cleanup(cleanup)

	header := http.Header{}
	header.Set(common.ClientHeader, "1")
	header.Set(common.ProtocolHeader, common.ProtocolVersion)
	header.Set("Host", "app.localhost")
	header.Set("Authorization", "Bearer secret")
	header.Set("Fly-Client-IP", "203.0.113.7")
	conn, _, err := websocket.DefaultDialer.Dial(wsURL+"/ws", header)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { conn.Close() })

	var msg common.Message
	if err := conn.ReadJSON(&msg); err != nil || msg.Type != common.MessageTypeDomainRegistered {
		t.Fatalf("registration: %v %+v", err, msg)
	}

	// The server checks the token once more after confirming, so a test that
	// ages or revokes it right away could have its tunnel refused. Messages are
	// only read after that check: wait until one has been.
	connection, err := s.connManager.GetConnection("app")
	if err != nil {
		t.Fatal(err)
	}
	read, stop := connection.requests.Register("ready")
	defer stop()
	if err := conn.WriteJSON(&common.Message{Type: common.MessageTypeHTTPResponse, UUID: "ready"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-read:
	case <-time.After(5 * time.Second):
		t.Fatal("server never started reading from the tunnel")
	}
	return conn
}

func TestAdminDashboard(t *testing.T) {
	s := newTestServerWithAuth(t, "secret")
	session := adminSession(t, s)
	conn := connectTunnel(t, s)

	// One request through the tunnel, answered by the "client".
	go func() {
		var req common.Message
		if conn.ReadJSON(&req) == nil {
			conn.WriteJSON(&common.Message{Type: common.MessageTypeHTTPResponse, UUID: req.UUID, Status: 200}) //nolint:errcheck
			conn.WriteJSON(&common.Message{Type: common.MessageTypeStreamClose, UUID: req.UUID})               //nolint:errcheck
		}
	}()
	r := httptest.NewRequest(http.MethodGet, "http://app.localhost/", nil)
	w := httptest.NewRecorder()
	s.routeRequest(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("tunneled request: status %d", w.Code)
	}

	tunnels := s.connManager.Snapshot()
	if len(tunnels) != 1 {
		t.Fatalf("Snapshot() = %+v, want one tunnel", tunnels)
	}
	if got := tunnels[0]; got.Domain != "app" || got.Email != "dev@example.com" || got.ClientIP != "203.0.113.7" || got.Requests != 1 {
		t.Errorf("tunnel = %+v, want app owned by dev@example.com from 203.0.113.7 with 1 request", got)
	}
	if s.requests.Load() != 1 {
		t.Errorf("server requests = %d, want 1", s.requests.Load())
	}

	page := serve(s, http.MethodGet, "/admin", nil, session).Body.String()
	for _, want := range []string{"http://app.localhost", "dev@example.com", "203.0.113.7", "status on"} {
		if !strings.Contains(page, want) {
			t.Errorf("/admin is missing %q", want)
		}
	}

	if w := serve(s, http.MethodGet, "/admin", nil); w.Code != http.StatusFound {
		t.Errorf("/admin without a session: status %d, want redirect to login", w.Code)
	}
}

func TestAdminRemoveUserClosesTunnels(t *testing.T) {
	s := newTestServerWithAuth(t, "secret")
	session := adminSession(t, s)
	conn := connectTunnel(t, s)

	if w := serve(s, http.MethodPost, "/admin/users", url.Values{"action": {"remove"}, "email": {"dev@example.com"}}, session); w.Code != http.StatusSeeOther {
		t.Fatalf("remove: status %d %s", w.Code, w.Body)
	}

	conn.SetReadDeadline(time.Now().Add(2 * time.Second)) //nolint:errcheck
	var msg common.Message
	err := conn.ReadJSON(&msg)
	var netErr net.Error
	if err == nil || errors.As(err, &netErr) && netErr.Timeout() {
		t.Errorf("tunnel still open after removing its owner: %v", err)
	}
}

func TestThousandsAndShortDuration(t *testing.T) {
	for n, want := range map[int64]string{0: "0", 999: "999", 1000: "1,000", 12480: "12,480", 1234567: "1,234,567"} {
		if got := thousands(n); got != want {
			t.Errorf("thousands(%d) = %q, want %q", n, got, want)
		}
	}
	for d, want := range map[time.Duration]string{
		45 * time.Second: "45s", 14 * time.Minute: "14m",
		2*time.Hour + 14*time.Minute: "2h 14m", 76 * time.Hour: "3d 4h",
	} {
		if got := shortDuration(d); got != want {
			t.Errorf("shortDuration(%v) = %q, want %q", d, got, want)
		}
	}
}

func TestStore_Domains(t *testing.T) {
	s := newTestServerWithAuth(t, "secret")
	st := s.auth.store

	if err := st.ReserveDomain("app", "dev@example.com"); err != nil {
		t.Fatal(err)
	}
	if err := st.ReserveDomain("app", "dev@example.com"); err != errDomainReserved {
		t.Errorf("reserving twice: err = %v, want errDomainReserved", err)
	}
	if owner, ok, _ := st.DomainOwner("app"); !ok || owner != "dev@example.com" {
		t.Errorf("DomainOwner(app) = %q, %v", owner, ok)
	}

	st.ReleaseDomain("app")
	if _, ok, _ := st.DomainOwner("app"); ok {
		t.Error("app still reserved after release")
	}

	st.ReserveDomain("app", "dev@example.com")
	st.RemoveUser("dev@example.com")
	if _, ok, _ := st.DomainOwner("app"); ok {
		t.Error("app still reserved after its owner was removed")
	}
}

func dialTunnel(t *testing.T, wsURL, token string) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	header := http.Header{}
	header.Set(common.ClientHeader, "1")
	header.Set(common.ProtocolHeader, common.ProtocolVersion)
	header.Set("Host", "app.localhost")
	header.Set("Authorization", "Bearer "+token)
	return websocket.DefaultDialer.Dial(wsURL+"/ws", header)
}

func TestReservedDomain_OnlyOwnerConnects(t *testing.T) {
	s := newTestServerWithAuth(t, "secret") // dev@example.com
	session := adminSession(t, s)           // boss@example.com
	wsURL, cleanup := startWSServer(t, s)
	t.Cleanup(cleanup)

	if w := serve(s, http.MethodPost, "/admin/domains", url.Values{"action": {"reserve"}, "domain": {" App "}, "email": {"boss@example.com"}}, session); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/admin" {
		t.Fatalf("reserve: %d %s", w.Code, w.Header().Get("Location"))
	}

	_, resp, err := dialTunnel(t, wsURL, "secret")
	if err == nil || resp == nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("other user claiming a reserved domain: err=%v resp=%v, want 403", err, resp)
	}

	// The owner gets in.
	bossToken, _ := s.auth.store.CreateToken("boss@example.com")
	conn, _, err := dialTunnel(t, wsURL, bossToken)
	if err != nil {
		t.Fatalf("owner dial: %v", err)
	}
	conn.Close()

	if page := serve(s, http.MethodGet, "/admin", nil, session).Body.String(); !strings.Contains(page, ">app</td>") {
		t.Error("/admin does not list the reserved domain")
	}
}

func TestReserveDomain_ClosesSomeoneElsesTunnel(t *testing.T) {
	s := newTestServerWithAuth(t, "secret")
	session := adminSession(t, s)
	conn := connectTunnel(t, s) // dev@example.com on app

	serve(s, http.MethodPost, "/admin/domains", url.Values{"action": {"reserve"}, "domain": {"app"}, "email": {"boss@example.com"}}, session)

	conn.SetReadDeadline(time.Now().Add(2 * time.Second)) //nolint:errcheck
	var msg common.Message
	err := conn.ReadJSON(&msg)
	var netErr net.Error
	if err == nil || errors.As(err, &netErr) && netErr.Timeout() {
		t.Errorf("tunnel on the newly reserved domain still open: %v", err)
	}
}

func TestReserveDomain_Rejects(t *testing.T) {
	s := newTestServerWithAuth(t, "secret")
	session := adminSession(t, s)

	for _, tc := range []struct{ domain, email, want string }{
		{"my.app", "dev@example.com", "invalid_domain"},
		{"-app", "dev@example.com", "invalid_domain"},
		{"app", "stranger@example.com", "unknown_user"},
	} {
		w := serve(s, http.MethodPost, "/admin/domains", url.Values{"action": {"reserve"}, "domain": {tc.domain}, "email": {tc.email}}, session)
		if loc := w.Header().Get("Location"); loc != "/admin?error="+tc.want {
			t.Errorf("reserve %q for %s: redirected to %q, want error=%s", tc.domain, tc.email, loc, tc.want)
		}
	}

	serve(s, http.MethodPost, "/admin/domains", url.Values{"action": {"reserve"}, "domain": {"app"}, "email": {"dev@example.com"}}, session)
	w := serve(s, http.MethodPost, "/admin/domains", url.Values{"action": {"reserve"}, "domain": {"app"}, "email": {"boss@example.com"}}, session)
	if loc := w.Header().Get("Location"); loc != "/admin?error=domain_taken" {
		t.Errorf("reserving a reserved domain: redirected to %q, want error=domain_taken", loc)
	}
}

// The case from production: the server drops the tunnel (here the client just
// vanishes), and the same client process reconnects. The dashboard shows one
// tunnel that reconnected, not a new one.
func TestDashboard_ReconnectContinuesTunnel(t *testing.T) {
	s := newTestServerWithAuth(t, "secret")
	session := adminSession(t, s)
	wsURL, cleanup := startWSServer(t, s)
	t.Cleanup(cleanup)

	dial := func() *websocket.Conn {
		header := http.Header{}
		header.Set(common.ClientHeader, "1")
		header.Set(common.ProtocolHeader, common.ProtocolVersion)
		header.Set(common.SessionHeader, "client-process-secret")
		header.Set("Host", "app.localhost")
		header.Set("Authorization", "Bearer secret")
		conn, _, err := websocket.DefaultDialer.Dial(wsURL+"/ws", header)
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		var msg common.Message
		if err := conn.ReadJSON(&msg); err != nil || msg.Type != common.MessageTypeDomainRegistered {
			t.Fatalf("registration: %v %+v", err, msg)
		}
		return conn
	}

	conn := dial()
	go func() {
		var req common.Message
		if conn.ReadJSON(&req) == nil {
			conn.WriteJSON(&common.Message{Type: common.MessageTypeHTTPResponse, UUID: req.UUID, Status: 200}) //nolint:errcheck
			conn.WriteJSON(&common.Message{Type: common.MessageTypeStreamClose, UUID: req.UUID})               //nolint:errcheck
		}
	}()
	s.routeRequest(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "http://app.localhost/", nil))
	firstConnected := s.connManager.Snapshot()[0].ConnectedAt

	conn.Close()
	for deadline := time.Now().Add(2 * time.Second); len(s.connManager.Snapshot()) != 0; {
		if time.Now().After(deadline) {
			t.Fatal("server never noticed the dropped tunnel")
		}
		time.Sleep(10 * time.Millisecond)
	}

	conn = dial()
	t.Cleanup(func() { conn.Close() })

	tunnels := s.connManager.Snapshot()
	if len(tunnels) != 1 {
		t.Fatalf("tunnels = %+v, want one", tunnels)
	}
	if got := tunnels[0]; got.Requests != 1 || got.Reconnects != 1 || !got.ConnectedAt.Equal(firstConnected) || got.LastReconnect.IsZero() {
		t.Errorf("after reconnect: %+v, want the first connect time, 1 request and 1 reconnect", got)
	}
	if page := serve(s, http.MethodGet, "/admin", nil, session).Body.String(); !strings.Contains(page, "· 1 reconnect<") {
		t.Error("/admin does not show the reconnect")
	}
}

// ageToken makes token look unused for longer than TokenMaxIdle.
func ageToken(t *testing.T, st *Store, token string) {
	t.Helper()
	old := time.Now().Add(-TokenMaxIdle - time.Hour).Unix()
	if _, err := st.db.Exec(`UPDATE tokens SET created_at = ?, last_used_at = ? WHERE hash = ?`, old, old, tokenHash(token)); err != nil {
		t.Fatal(err)
	}
}

func TestStore_TokenExpiry(t *testing.T) {
	s := newTestServerWithAuth(t, "secret")
	st := s.auth.store

	if _, ok, err := st.TokenEmail("secret"); !ok || err != nil {
		t.Fatalf("fresh token: ok=%v err=%v", ok, err)
	}
	ageToken(t, st, "secret")
	if _, ok, err := st.TokenEmail("secret"); ok || err != nil {
		t.Errorf("token unused past TokenMaxIdle: ok=%v err=%v, want refused", ok, err)
	}
	if tokens, _ := st.Tokens(); len(tokens) != 0 {
		t.Errorf("Tokens() lists an expired token: %+v", tokens)
	}

	// Issuing a token clears out the expired ones.
	if _, err := st.CreateToken("dev@example.com"); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := st.db.QueryRow(`SELECT COUNT(*) FROM tokens`).Scan(&n); err != nil || n != 1 {
		t.Errorf("tokens after CreateToken = %d %v, want only the new one", n, err)
	}
}

func TestAdminRevokeToken(t *testing.T) {
	s := newTestServerWithAuth(t, "secret")
	session := adminSession(t, s)
	other, err := s.auth.store.CreateToken("dev@example.com")
	if err != nil {
		t.Fatal(err)
	}
	conn := connectTunnel(t, s) // with "secret"

	tokens, err := s.auth.store.Tokens()
	if err != nil || len(tokens) != 2 {
		t.Fatalf("Tokens() = %+v %v, want two", tokens, err)
	}
	id := hex.EncodeToString(tokenHash("secret")[:8])
	if w := serve(s, http.MethodGet, "/admin", nil, session); !strings.Contains(w.Body.String(), id) {
		t.Errorf("admin page does not list token %s", id)
	}

	form := url.Values{"action": {"revoke"}, "email": {"dev@example.com"}, "id": {id}}
	if w := serve(s, http.MethodPost, "/admin/tokens", form, session); w.Code != http.StatusSeeOther {
		t.Fatalf("revoke: status %d %s", w.Code, w.Body)
	}

	if _, ok, _ := s.auth.store.TokenEmail("secret"); ok {
		t.Error("revoked token still accepted")
	}
	if _, ok, _ := s.auth.store.TokenEmail(other); !ok {
		t.Error("the user's other token was revoked too")
	}
	if _, ok, _ := s.auth.store.User("dev@example.com"); !ok {
		t.Error("revoking a token removed its user")
	}

	conn.SetReadDeadline(time.Now().Add(2 * time.Second)) //nolint:errcheck
	var msg common.Message
	err = conn.ReadJSON(&msg)
	var netErr net.Error
	if err == nil || errors.As(err, &netErr) && netErr.Timeout() {
		t.Errorf("tunnel still open after revoking its token: %v", err)
	}

	// A second click finds nothing to revoke, and says so.
	w := serve(s, http.MethodPost, "/admin/tokens", form, session)
	if loc := w.Header().Get("Location"); loc != "/admin?error=token_gone" {
		t.Errorf("revoking twice: Location = %q, want the token_gone error", loc)
	}
}

// Looking a token up only reads; connecting records the use.
func TestConnect_RecordsTokenUse(t *testing.T) {
	s := newTestServerWithAuth(t, "secret")
	st := s.auth.store
	lastUsed := func() (n int64) {
		t.Helper()
		if err := st.db.QueryRow(`SELECT COALESCE(last_used_at, 0) FROM tokens WHERE hash = ?`, tokenHash("secret")).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	if _, ok, _ := st.TokenEmail("secret"); !ok || lastUsed() != 0 {
		t.Fatalf("TokenEmail: ok=%v last_used_at=%d, want ok and no use recorded", ok, lastUsed())
	}
	connectTunnel(t, s)
	if lastUsed() == 0 {
		t.Error("connecting did not record the token's use")
	}
}

// A tunnel open longer than TokenMaxIdle must still be able to reconnect.
func TestTunnelClose_RecordsTokenUse(t *testing.T) {
	s := newTestServerWithAuth(t, "secret")
	conn := connectTunnel(t, s)
	ageToken(t, s.auth.store, "secret")

	conn.Close()
	deadline := time.Now().Add(2 * time.Second)
	for s.connManager.Count() > 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if _, ok, _ := s.auth.store.TokenEmail("secret"); !ok {
		t.Error("token expired although its tunnel was open until just now")
	}
}

// Issuing any token deletes the expired ones, which must not include that of a
// tunnel still open.
func TestKeepTokensLive(t *testing.T) {
	s := newTestServerWithAuth(t, "secret")
	st := s.auth.store
	connectTunnel(t, s)
	ageToken(t, st, "secret")

	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		s.keepTokensLive(ctx, 10*time.Millisecond)
	}()
	live := func() bool {
		_, ok, _ := st.TokenEmail("secret")
		return ok
	}
	for deadline := time.Now().Add(2 * time.Second); !live() && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-stopped

	if _, err := st.CreateToken("dev@example.com"); err != nil {
		t.Fatal(err)
	}
	if !live() {
		t.Error("token of an open tunnel was deleted as expired")
	}
}

func TestShutdown_RecordsTokenUse(t *testing.T) {
	s := newTestServerWithAuth(t, "secret")
	connectTunnel(t, s)
	ageToken(t, s.auth.store, "secret")
	var path string
	if err := s.auth.store.db.QueryRow(`SELECT file FROM pragma_database_list WHERE name = 'main'`).Scan(&path); err != nil {
		t.Fatal(err)
	}

	if err := s.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}

	st, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, ok, _ := st.TokenEmail("secret"); !ok {
		t.Error("token of a tunnel open at shutdown expired")
	}
}

func TestAdminPromoteAndReleaseDomain(t *testing.T) {
	s := newTestServerWithAuth(t, "secret") // dev@example.com
	session := adminSession(t, s)
	post := func(path string, form url.Values) {
		t.Helper()
		w := serve(s, http.MethodPost, path, form, session)
		if loc := w.Header().Get("Location"); w.Code != http.StatusSeeOther || loc != "/admin" {
			t.Fatalf("POST %s %v = %d, redirected to %q, want /admin", path, form, w.Code, loc)
		}
	}

	post("/admin/users", url.Values{"action": {"promote"}, "email": {"dev@example.com"}})
	if u, ok, err := s.auth.store.User("dev@example.com"); err != nil || !ok || !u.IsAdmin {
		t.Errorf("promoted user = %+v, %v, %v, want an admin", u, ok, err)
	}

	// Released, the domain is free for someone else to reserve.
	post("/admin/domains", url.Values{"action": {"reserve"}, "domain": {"app"}, "email": {"boss@example.com"}})
	post("/admin/domains", url.Values{"action": {"release"}, "domain": {" App "}})
	post("/admin/domains", url.Values{"action": {"reserve"}, "domain": {"app"}, "email": {"dev@example.com"}})
}

func TestOpenStore_FileIsPrivate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wormhole.db")
	st, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Errorf("database mode = %v, want 0600", got)
	}
}
