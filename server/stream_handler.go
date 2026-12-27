package server

import (
	"crypto/rand"
	"io"
	"net/http"
	"time"

	"github.com/dbackowski/wormhole/common"
)

// tunnelUpgrade forwards a WebSocket handshake to the client and, once the
// local app accepts it, relays the raw connection over the tunnel. The bytes
// are not interpreted, so subprotocols, pings and close codes are negotiated
// end to end between the browser and the app.
func (s *Server) tunnelUpgrade(w http.ResponseWriter, r *http.Request, connection *Connection, domain string) {
	headers := s.prepareRequestHeaders(r)
	// Dropped as hop-by-hop by prepareRequestHeaders, but the handshake needs them.
	headers["Connection"] = []string{"Upgrade"}
	headers["Upgrade"] = []string{"websocket"}

	requestMsg := &common.Message{
		Type:    common.MessageTypeUpgradeRequest,
		UUID:    rand.Text(),
		URL:     r.URL.String(),
		Method:  r.Method,
		Headers: headers,
	}
	id := requestMsg.UUID

	// Opened before the request is sent: the client may relay the app's first
	// frames right behind its 101, before w is hijacked.
	stream, err := connection.streams.Open(id, connection.SendMessage)
	if err != nil {
		http.Error(w, "too many open WebSocket connections", http.StatusServiceUnavailable)
		return
	}
	s.countRequest(connection)

	// Until Pipe takes over, any exit leaves the client holding a stream (or a
	// handshake in flight) for this UUID. Pipe removes the stream itself, so
	// this is a no-op once it has run.
	defer func() {
		if connection.streams.Abort(id) {
			connection.SendMessage(&common.Message{Type: common.MessageTypeStreamReset, UUID: id}) //nolint:errcheck
		}
	}()

	s.logRequest(domain, requestMsg)

	responseChan, stopWaiting := connection.requests.Register(id)
	defer stopWaiting()

	if err := connection.SendMessage(requestMsg); err != nil {
		s.Logger.Debug("failed to forward upgrade to tunnel client", "domain", domain, "uuid", id, "error", err)
		s.writeDisconnectedResponse(w)
		return
	}

	// Behind a handshake the server is already reading the connection, to
	// notice the browser leaving, and routeRequest's read deadline would pass
	// for that before the app's answer is due. One that declares a body, which
	// nothing here reads, keeps the deadline: it bounds the discarding of it.
	if r.ContentLength == 0 {
		http.NewResponseController(w).SetReadDeadline(time.Time{}) //nolint:errcheck // nothing to clear where unsupported
	}

	noBody := make(chan struct{})
	close(noBody)
	responseMsg := s.awaitResponse(r.Context(), w, connection, responseChan, noBody, func() bool { return false })
	if responseMsg == nil {
		return
	}
	// A refused handshake is an ordinary response, its body streamed on the
	// same UUID.
	if responseMsg.Status != http.StatusSwitchingProtocols {
		s.writeStreamedResponse(w, http.NewResponseController(w), responseMsg, stream)
		return
	}

	conn, brw, err := http.NewResponseController(w).Hijack()
	if err != nil {
		s.Logger.Error("WebSocket hijack failed", "domain", domain, "uuid", id, "error", err)
		http.Error(w, "WebSocket upgrade failed", http.StatusInternalServerError)
		return
	}

	// routeRequest's deadlines would otherwise cut the socket off mid-session.
	if err := conn.SetDeadline(time.Time{}); err != nil {
		conn.Close()
		return
	}

	// Written by hand: a 101 must not carry the Content-Length that
	// http.Response.Write would add. Header.Write drops invalid names and
	// strips CR/LF from values, so the client cannot inject lines.
	brw.WriteString("HTTP/1.1 101 Switching Protocols\r\n")
	http.Header(responseMsg.Headers).Write(brw) //nolint:errcheck // surfaced by Flush
	brw.WriteString("\r\n")
	if err := brw.Flush(); err != nil {
		conn.Close()
		return
	}

	// brw.Reader first: it may already hold frames the browser sent behind
	// the handshake.
	browser := struct {
		io.Reader
		io.Writer
		io.Closer
	}{brw.Reader, conn, conn}

	connection.streams.Pipe(id, stream, browser)
	s.Logger.Info("WebSocket closed", "domain", domain, "uuid", id)
}
