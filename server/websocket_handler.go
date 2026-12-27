package server

import (
	"fmt"
	"maps"
	"net"
	"net/http"
	"strings"

	"github.com/dbackowski/wormhole/common"
	"github.com/gorilla/websocket"
)

var upgrader = websocket.Upgrader{
	CheckOrigin: func(r *http.Request) bool {
		return true
	},
}

// isClientRegistration reports whether an upgrade is a tunnel client claiming a
// domain. Without the marker header any WebSocket a browser opened against a
// tunneled app would register instead, claiming the domain whenever the real
// tunnel happens to be down.
func isClientRegistration(r *http.Request) bool {
	return websocket.IsWebSocketUpgrade(r) && r.Header.Get(common.ClientHeader) != ""
}

func (s *Server) ServeWebSocket(w http.ResponseWriter, r *http.Request) {
	// First, so that an old client is told to upgrade rather than sent to log
	// in again. Clients up to v1.0.9 send no version.
	if r.Header.Get(common.ProtocolHeader) != common.ProtocolVersion {
		http.Error(w, "this wormhole client does not match the server's version; upgrade the client", http.StatusUpgradeRequired)
		return
	}

	// Checked before the upgrade, so the client gets a status it can report
	// rather than a connection closed without a reason.
	domain, err := s.extractDomain(r.Host)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	// The client checks too, but the server cannot count on it.
	if !common.DomainLabel.MatchString(domain) {
		http.Error(w, fmt.Sprintf("invalid domain %q: use lowercase letters, digits and hyphens (up to 63), with no dots", domain), http.StatusBadRequest)
		return
	}

	email, status, msg := s.admit(r, domain)
	if status != 0 {
		http.Error(w, msg, status)
		return
	}
	// Recorded once here rather than by each admit check, which only reads.
	if s.auth != nil {
		if err := s.auth.store.TouchToken(bearerToken(r)); err != nil {
			s.Logger.Warn("Recording token use failed", "domain", domain, "error", err)
		}
	}

	conn, err := upgrader.Upgrade(w, r, http.Header{common.ProtocolHeader: {common.ProtocolVersion}})
	if err != nil {
		s.Logger.Error("WebSocket upgrade failed", "error", err, "remote_addr", r.RemoteAddr)
		return
	}

	owner := tunnelOwner{email: email, clientIP: clientIP(r), token: bearerToken(r)}
	connection, err := s.registerClient(conn, domain, r.Header.Get(common.SessionHeader), owner)

	if err != nil {
		s.Logger.Error("Client registration failed", "error", err, "domain", domain)
		return
	}

	// An admin who removed the user or reserved the domain after admit closed
	// the matching tunnels, but this one was not active yet to be among them.
	// It is now, so the change is either seen here or will close it.
	if _, status, _ := s.admit(r, domain); status != 0 {
		s.Logger.Info("Tunnel closed: refused after registering", "domain", domain, "email", email, "status", status)
		s.connManager.RemoveConnection(domain, connection)
		connection.Close()
		return
	}

	s.Logger.Info("Client connected", "domain", domain, "email", email, "remote_addr", r.RemoteAddr)
	s.handleWebSocketConnection(domain, r.RemoteAddr, connection)
}

// admit checks that r may open a tunnel on domain. It returns the user's
// email (empty with login disabled), or the status and message to refuse it
// with.
func (s *Server) admit(r *http.Request, domain string) (email string, status int, msg string) {
	email, ok, err := s.authenticateRequest(r)
	if err != nil {
		s.Logger.Error("Token lookup failed", "error", err)
		return "", http.StatusInternalServerError, "Internal server error"
	}
	if !ok {
		return "", http.StatusUnauthorized, "Unauthorized"
	}
	if s.auth == nil {
		return email, 0, ""
	}

	owner, reserved, err := s.auth.store.DomainOwner(domain)
	if err != nil {
		s.Logger.Error("Domain lookup failed", "domain", domain, "error", err)
		return "", http.StatusInternalServerError, "Internal server error"
	}
	if reserved && owner != email {
		s.Logger.Info("Refused reserved domain", "domain", domain, "email", email)
		return "", http.StatusForbidden, fmt.Sprintf("domain %q is reserved for another user", domain)
	}
	return email, 0, ""
}

func (s *Server) registerClient(conn *websocket.Conn, domain, session string, owner tunnelOwner) (*Connection, error) {
	connection, stale, err := s.connManager.AddConnection(domain, session, conn)
	if err != nil {
		common.WriteJSON(conn, &common.Message{Type: common.MessageTypeDomainTaken}) //nolint:errcheck // closing anyway
		conn.Close()
		return nil, fmt.Errorf("registering domain: %w", err)
	}
	connection.owner = owner

	if stale != nil {
		s.Logger.Info("Client reconnected, replacing stale connection", "domain", domain)
		stale.Close()
	}

	// Activated under the write lock: a request that finds the domain blocks in
	// SendMessage until the confirmation is out, so the client reads
	// domain_registered first, and the domain is routable once it does.
	connection.mu.Lock()
	s.connManager.ActivateConnection(domain)
	err = common.WriteJSON(connection.conn, &common.Message{Type: common.MessageTypeDomainRegistered})
	connection.mu.Unlock()
	if err != nil {
		s.connManager.RemoveConnection(domain, connection)
		connection.Close()
		return nil, fmt.Errorf("failed to send registration confirmation: %w", err)
	}

	return connection, nil
}

func disconnectReason(err error) string {
	if websocket.IsCloseError(err, websocket.CloseNormalClosure) {
		return "normal closure"
	}
	return "connection error: " + err.Error()
}

func (s *Server) newTunnelHandlers(domain string, connection *Connection) common.Handlers {
	handlers := common.StreamHandlers(connection.bodies, connection.streams)
	maps.Copy(handlers, common.Handlers{
		common.MessageTypeHTTPResponse: func(msg *common.Message) error {
			if err := connection.requests.Deliver(msg); err != nil {
				// The waiter is gone: the request timed out, or the browser hung up.
				// Routine on a public tunnel and not actionable, so it is not
				// reported as a dispatch failure.
				s.Logger.Debug("dropped response with no waiting request",
					"domain", domain, "uuid", msg.UUID, "status", msg.Status, "error", err)
				return nil
			}
			s.Logger.Info("HTTP response received", "domain", domain, "uuid", msg.UUID, "status", msg.Status)
			return nil
		},
	})
	return handlers
}

func (s *Server) handleWebSocketConnection(domain string, remoteAddr string, connection *Connection) {
	conn := connection.conn
	defer connection.Close()

	common.RunMessageLoop(conn, s.newTunnelHandlers(domain, connection), s.heartbeat,
		func(err error) {
			s.Logger.Info("Client disconnected", "domain", domain, "remote_addr", remoteAddr, "reason", disconnectReason(err))
			// Time connected counts as use, so a tunnel open past
			// TokenMaxIdle can still reconnect.
			// On shutdown the store may be closed already; Shutdown has done it.
			if s.auth != nil {
				if err := s.auth.store.TouchToken(connection.owner.token); err != nil {
					s.Logger.Debug("Recording token use failed", "domain", domain, "error", err)
				}
			}
			s.connManager.RemoveConnection(domain, connection)
			connection.Close()
		},
		func(msg *common.Message, err error) {
			s.Logger.Error("Message dispatch failed", "uuid", msg.UUID, "error", err)
		},
	)
}

// clientIP is the tunnel client's address for the admin page. Behind Fly's
// proxy or a reverse proxy, RemoteAddr is the proxy, so the proxy's header is
// preferred. Display only: without a proxy the header is whatever the client sent.
func clientIP(r *http.Request) string {
	if ip := r.Header.Get("Fly-Client-IP"); ip != "" {
		return ip
	}
	if xff := strings.Join(r.Header["X-Forwarded-For"], ","); xff != "" {
		return strings.TrimSpace(xff[strings.LastIndex(xff, ",")+1:])
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
