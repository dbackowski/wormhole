package client

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/dbackowski/wormhole/common"

	"github.com/gorilla/websocket"
)

type mockDisplay struct {
	mu       sync.Mutex
	rendered bool
	renders  int
	lastLogs []RequestLog
}

func (m *mockDisplay) Render(f Frame) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rendered = true
	m.renders++
	m.lastLogs = f.Logs
}

func (m *mockDisplay) Renders() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.renders
}

// redrawRequested reports whether c asked for a redraw, and takes the request.
func redrawRequested(c *Client) bool {
	select {
	case <-c.redraw:
		return true
	default:
		return false
	}
}

func (m *mockDisplay) Rendered() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.rendered
}

func (m *mockDisplay) LastLogs() []RequestLog {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.lastLogs
}

func setupTestWebsocket(t *testing.T) (*websocket.Conn, *httptest.Server, *websocket.Conn) {
	t.Helper()

	var serverConn *websocket.Conn
	upgrader := websocket.Upgrader{}
	ready := make(chan struct{})

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var err error
		serverConn, err = upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Fatalf("failed to upgrade: %v", err)
		}
		close(ready)
		// Keep connection open until test ends
		select {}
	}))

	wsURL := "ws" + server.URL[len("http"):]
	clientConn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		server.Close()
		t.Fatalf("failed to dial: %v", err)
	}

	<-ready
	return clientConn, server, serverConn
}

func newTestClient(t *testing.T, proxyServerURL string) (*Client, *mockDisplay, *httptest.Server, *websocket.Conn) {
	t.Helper()

	clientConn, wsServer, serverConn := setupTestWebsocket(t)
	display := &mockDisplay{}

	client := &Client{
		domain:    "test",
		tunnelURL: "https://test.example.com",
		Conn:      clientConn,
		proxy:     NewLocalProxy(mustParseURL(t, proxyServerURL), 5*time.Second),
		history:   NewRequestHistory(100),
		display:   display,
		WebUIPort: 4040,
		redraw:    make(chan struct{}, 1),
	}
	client.setupMessageHandlers()

	return client, display, wsServer, serverConn
}

// runHTTPRequest handles msg the way the message loop does, its body arriving
// on the request's stream as the server would send it.
func runHTTPRequest(t *testing.T, client *Client, msg *common.Message) {
	t.Helper()
	st, err := client.bodies.Open(msg.UUID, client.safeWriteJSON)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	client.bodies.Deliver(msg.UUID, msg.Body)
	client.bodies.Finish(msg.UUID)
	client.handleHTTPRequest(msg, st)
}

// readTunnelResponse reads what the server would: the response headers, then
// the body up to stream_close.
func readTunnelResponse(t *testing.T, serverConn *websocket.Conn) (common.Message, []byte) {
	t.Helper()
	serverConn.SetReadDeadline(time.Now().Add(2 * time.Second))
	var head common.Message
	if err := serverConn.ReadJSON(&head); err != nil {
		t.Fatalf("failed to read response: %v", err)
	}
	var body []byte
	for {
		var m common.Message
		if err := serverConn.ReadJSON(&m); err != nil {
			t.Fatalf("failed to read response body: %v", err)
		}
		if m.UUID != head.UUID {
			t.Fatalf("message %+v for another request in the middle of a body", m)
		}
		switch m.Type {
		case common.MessageTypeStreamData:
			body = append(body, m.Body...)
		case common.MessageTypeStreamClose:
			return head, body
		default:
			t.Fatalf("unexpected %q in a response body", m.Type)
		}
	}
}

func TestHandleHTTPRequest(t *testing.T) {
	const appDelay = 30 * time.Millisecond
	proxyServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(appDelay)
		w.Header().Set("X-Response", "test-value")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("proxy response"))
	}))
	defer proxyServer.Close()

	client, _, wsServer, serverConn := newTestClient(t, proxyServer.URL)
	defer wsServer.Close()
	defer client.Conn.Close()
	defer serverConn.Close()

	msg := &common.Message{
		Type:   common.MessageTypeHTTPRequest,
		UUID:   "test-uuid-123",
		Method: "GET",
		URL:    "/api/test",
		Headers: map[string][]string{
			"Host": {"test.example.com"},
		},
	}

	runHTTPRequest(t, client, msg)

	responseMsg, responseBody := readTunnelResponse(t, serverConn)
	if responseMsg.Type != common.MessageTypeHTTPResponse {
		t.Errorf("response Type = %q, want %q", responseMsg.Type, common.MessageTypeHTTPResponse)
	}
	if responseMsg.UUID != "test-uuid-123" {
		t.Errorf("response UUID = %q, want %q", responseMsg.UUID, "test-uuid-123")
	}
	if responseMsg.Status != http.StatusOK {
		t.Errorf("response Status = %d, want %d", responseMsg.Status, http.StatusOK)
	}
	if string(responseBody) != "proxy response" {
		t.Errorf("response Body = %q, want %q", string(responseBody), "proxy response")
	}

	logs := client.history.GetRecent(10)
	if len(logs) != 1 {
		t.Fatalf("history length = %d, want 1", len(logs))
	}
	log := logs[0]
	if log.UUID != "test-uuid-123" {
		t.Errorf("log UUID = %q, want %q", log.UUID, "test-uuid-123")
	}
	if log.Method != "GET" {
		t.Errorf("log Method = %q, want %q", log.Method, "GET")
	}
	if log.URL != "/api/test" {
		t.Errorf("log URL = %q, want %q", log.URL, "/api/test")
	}
	if log.StatusCode != http.StatusOK {
		t.Errorf("log StatusCode = %d, want %d", log.StatusCode, http.StatusOK)
	}
	if log.Error != "" {
		t.Errorf("log Error = %q, want empty on success", log.Error)
	}
	if log.Duration < appDelay || log.Duration > 2*time.Second {
		t.Errorf("log Duration = %v, want the app's %v delay", log.Duration, appDelay)
	}

	if !redrawRequested(client) {
		t.Error("expected a redraw to be requested")
	}
}

// A slow download must not make the app look slow: Duration stops at the
// response headers, and Total covers the body.
func TestHandleHTTPRequestTimesHeadersAndBodyApart(t *testing.T) {
	const bodyDelay = 50 * time.Millisecond
	sendBody := make(chan struct{})
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.(http.Flusher).Flush()
		<-sendBody
		w.Write([]byte("done"))
	}))
	defer app.Close()

	client, _, wsServer, serverConn := newTestClient(t, app.URL)
	defer wsServer.Close()
	defer client.Conn.Close()
	defer serverConn.Close()

	finished := make(chan struct{})
	go func() {
		defer close(finished)
		runHTTPRequest(t, client, &common.Message{
			Type: common.MessageTypeHTTPRequest, UUID: "u1", Method: "GET", URL: "/",
			Headers: map[string][]string{"Host": {"test.example.com"}},
		})
	}()

	var atHeaders RequestLog
	for deadline := time.Now().Add(2 * time.Second); atHeaders.StatusCode == 0; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			close(sendBody)
			t.Fatal("request not listed once its headers were in")
		}
		atHeaders, _ = client.history.Get("u1")
	}
	time.Sleep(bodyDelay)
	close(sendBody)
	<-finished

	log, _ := client.history.Get("u1")
	if atHeaders.Total != 0 || log.Duration != atHeaders.Duration {
		t.Errorf("at the headers: %v, total %v; finished: %v. Want no total yet, and the duration unchanged", atHeaders.Duration, atHeaders.Total, log.Duration)
	}
	if log.Total < log.Duration+bodyDelay {
		t.Errorf("Total = %v, want at least %v more than the %v to the headers", log.Total, bodyDelay, log.Duration)
	}
}

func TestHandleHTTPRequestProxyError(t *testing.T) {
	client, _, wsServer, serverConn := newTestClient(t, "http://127.0.0.1:1")
	defer wsServer.Close()
	defer client.Conn.Close()
	defer serverConn.Close()

	msg := &common.Message{
		Type:   common.MessageTypeHTTPRequest,
		UUID:   "error-uuid",
		Method: "GET",
		URL:    "/fail",
		Headers: map[string][]string{
			"Host": {"test.example.com"},
		},
	}

	runHTTPRequest(t, client, msg)

	responseMsg, responseBody := readTunnelResponse(t, serverConn)
	if responseMsg.Status != http.StatusBadGateway {
		t.Errorf("response Status = %d, want %d", responseMsg.Status, http.StatusBadGateway)
	}
	if string(responseBody) != http.StatusText(http.StatusBadGateway) {
		t.Errorf("response Body = %q, want %q", string(responseBody), http.StatusText(http.StatusBadGateway))
	}

	logs := client.history.GetRecent(10)
	if len(logs) != 1 {
		t.Fatalf("history length = %d, want 1", len(logs))
	}
	if logs[0].StatusCode != http.StatusBadGateway {
		t.Errorf("log StatusCode = %d, want %d", logs[0].StatusCode, http.StatusBadGateway)
	}
	if logs[0].Error == "" {
		t.Error("expected log Error to capture the forward failure reason, got empty")
	}
}

func TestHandleHTTPRequestPreservesRequestDetails(t *testing.T) {
	proxyServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Read the body before answering: the transport only passes it through the
		// capture as the app reads it.
		io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusCreated)
		w.Write([]byte("created"))
	}))
	defer proxyServer.Close()

	client, _, wsServer, serverConn := newTestClient(t, proxyServer.URL)
	defer wsServer.Close()
	defer client.Conn.Close()
	defer serverConn.Close()

	reqHeaders := map[string][]string{
		"Host":           {"test.example.com"},
		"Content-Type":   {"application/json"},
		"Content-Length": {"15"},
	}
	reqBody := []byte(`{"name":"test"}`)

	msg := &common.Message{
		Type:    common.MessageTypeHTTPRequest,
		UUID:    "preserve-uuid",
		Method:  "POST",
		URL:     "/api/items",
		Headers: reqHeaders,
		Body:    reqBody,
	}

	runHTTPRequest(t, client, msg)

	readTunnelResponse(t, serverConn)

	logs := client.history.GetRecent(10)
	if len(logs) != 1 {
		t.Fatalf("history length = %d, want 1", len(logs))
	}
	log := logs[0]
	if log.Method != "POST" {
		t.Errorf("log Method = %q, want %q", log.Method, "POST")
	}
	if string(log.RequestBody) != `{"name":"test"}` {
		t.Errorf("log RequestBody = %q, want %q", string(log.RequestBody), `{"name":"test"}`)
	}
	if log.RequestHeaders["Host"][0] != "test.example.com" {
		t.Errorf("log RequestHeaders Host = %q, want %q", log.RequestHeaders["Host"][0], "test.example.com")
	}
}

func TestDispatchHTTPRequestSheds503WhenSaturated(t *testing.T) {
	client, _, wsServer, serverConn := newTestClient(t, "http://localhost:1")
	defer wsServer.Close()
	defer client.Conn.Close()
	defer serverConn.Close()

	// Saturate the semaphore so no slots are available.
	client.requestSem = make(chan struct{}, 1)
	client.requestSem <- struct{}{}

	msg := &common.Message{
		Type:    common.MessageTypeHTTPRequest,
		UUID:    "saturated-uuid",
		Method:  "GET",
		URL:     "/busy",
		Headers: map[string][]string{"Host": {"test.example.com"}},
	}

	// dispatchHTTPRequest must not block the read loop when saturated.
	done := make(chan error, 1)
	go func() { done <- client.dispatchHTTPRequest(msg) }()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("dispatchHTTPRequest() error = %v, want nil", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("dispatchHTTPRequest blocked while saturated; expected immediate 503")
	}

	responseMsg, responseBody := readTunnelResponse(t, serverConn)
	if responseMsg.UUID != "saturated-uuid" {
		t.Errorf("response UUID = %q, want %q", responseMsg.UUID, "saturated-uuid")
	}
	if responseMsg.Status != http.StatusServiceUnavailable {
		t.Errorf("response Status = %d, want %d", responseMsg.Status, http.StatusServiceUnavailable)
	}
	if string(responseBody) != http.StatusText(http.StatusServiceUnavailable) {
		t.Errorf("response Body = %q, want %q", string(responseBody), http.StatusText(http.StatusServiceUnavailable))
	}

	// A shed request never reaches the proxy, so it should not be logged.
	if logs := client.history.GetRecent(10); len(logs) != 0 {
		t.Errorf("history length = %d, want 0 for shed request", len(logs))
	}
}

// The server frees a request's slot before the client does, so a full set of
// new requests can arrive while the old ones are still being cleaned up.
func TestDispatchHTTPRequestAcceptsNextWhileOldOnesFinish(t *testing.T) {
	release := make(chan struct{})
	app := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	defer app.Close()
	defer close(release)

	client, _, wsServer, serverConn := newTestClient(t, app.URL)
	defer wsServer.Close()
	defer client.Conn.Close()
	defer serverConn.Close()

	for i := range 2 * common.MaxConcurrentRequests {
		msg := &common.Message{
			Type:    common.MessageTypeHTTPRequest,
			UUID:    fmt.Sprintf("request-%d", i),
			Method:  "GET",
			URL:     "/",
			Headers: map[string][]string{"Host": {"test.example.com"}},
		}
		if err := client.dispatchHTTPRequest(msg); err != nil {
			t.Fatalf("request %d: dispatchHTTPRequest() error = %v", i, err)
		}
	}

	// A refused request releases its slot, or never takes one.
	if got, want := len(client.requestSem), 2*common.MaxConcurrentRequests; got != want {
		t.Errorf("requests in progress = %d, want %d", got, want)
	}
}

func TestSetupMessageHandlers(t *testing.T) {
	proxyServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer proxyServer.Close()

	client, _, wsServer, serverConn := newTestClient(t, proxyServer.URL)
	defer wsServer.Close()
	defer client.Conn.Close()
	defer serverConn.Close()

	client.setupMessageHandlers()

	if client.handlers == nil {
		t.Fatal("handlers are nil after setupMessageHandlers")
	}

	t.Run("http_request is registered", func(t *testing.T) {
		err := client.handlers.Dispatch(&common.Message{
			Type:    common.MessageTypeHTTPRequest,
			UUID:    "setup-test",
			Method:  "GET",
			URL:     "/test",
			Headers: map[string][]string{"Host": {"test.example.com"}},
		})
		if err != nil {
			t.Errorf("dispatch http_request failed: %v", err)
		}
		serverConn.SetReadDeadline(time.Now().Add(2 * time.Second))
		var resp common.Message
		serverConn.ReadJSON(&resp)
	})

	err := client.handlers.Dispatch(&common.Message{Type: "unknown_type"})
	if err == nil {
		t.Error("expected error for unknown message type, got nil")
	}
	if !contains(err.Error(), "unknown message type") {
		t.Errorf("error = %q, want containing %q", err.Error(), "unknown message type")
	}
}

// frozenDisplay stands in for a terminal that has stopped reading its output:
// Render blocks until released.
type frozenDisplay struct {
	entered chan struct{}
	release chan struct{}
}

func (d frozenDisplay) Render(Frame) {
	select {
	case d.entered <- struct{}{}:
	default:
	}
	<-d.release
}

// A stuck terminal must not hold up the tunnel: if request handling waited on
// the display, each request would keep its slot and, after
// MaxConcurrentRequests of them, every further request would get a 503.
func TestRequestsCompleteWhileTerminalIsFrozen(t *testing.T) {
	proxyServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("ok"))
	}))
	defer proxyServer.Close()

	client, _, wsServer, serverConn := newTestClient(t, proxyServer.URL)
	defer wsServer.Close()
	defer client.Conn.Close()
	defer serverConn.Close()

	display := frozenDisplay{entered: make(chan struct{}, 1), release: make(chan struct{})}
	defer close(display.release)
	client.display = display
	client.requestSem = make(chan struct{}, common.MaxConcurrentRequests)

	go client.RunDisplay()
	client.requestRedraw()
	select {
	case <-display.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("display loop never started a frame")
	}

	for i := range 3 * common.MaxConcurrentRequests {
		msg := &common.Message{
			Type:    common.MessageTypeHTTPRequest,
			UUID:    fmt.Sprintf("frozen-%d", i),
			Method:  "GET",
			URL:     "/",
			Headers: map[string][]string{"Host": {"test.example.com"}},
		}
		if err := client.dispatchHTTPRequest(msg); err != nil {
			t.Fatalf("request %d: dispatchHTTPRequest() error = %v", i, err)
		}

		resp, _ := readTunnelResponse(t, serverConn)
		if resp.Status != http.StatusOK {
			t.Fatalf("request %d: status = %d, want %d", i, resp.Status, http.StatusOK)
		}
	}

	// The response goes out before history.Add, so wait for every handler to
	// release its semaphore slot before counting.
	for range common.MaxConcurrentRequests {
		client.requestSem <- struct{}{}
	}

	if got := client.history.Total(); got != 3*common.MaxConcurrentRequests {
		t.Errorf("history total = %d, want %d", got, 3*common.MaxConcurrentRequests)
	}
}

// Reconnecting reports its progress through setStatus, which must not wait for
// a frame stuck on a frozen terminal either.
func TestSetStatusWhileTerminalIsFrozen(t *testing.T) {
	display := frozenDisplay{entered: make(chan struct{}, 1), release: make(chan struct{})}
	defer close(display.release)
	c := &Client{history: NewRequestHistory(10), display: display, redraw: make(chan struct{}, 1)}

	go c.RunDisplay()
	c.requestRedraw()
	select {
	case <-display.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("display loop never started a frame")
	}

	done := make(chan struct{})
	go func() {
		c.setStatus("reconnecting... (attempt 1)")
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("setStatus blocked on the frozen terminal")
	}
}

// The history keeps only the head of a body, however it arrives, but counts
// all of it.
func TestBodyCaptureKeepsHeadAndCountsAll(t *testing.T) {
	b := &bodyCapture{}
	chunk := make([]byte, 40<<10)
	for range 3 {
		b.Write(chunk) //nolint:errcheck // never fails
	}

	head, size := b.get()
	if len(head) != MaxStoredBodySize || size != 3*len(chunk) {
		t.Errorf("head %d bytes, size %d; want %d and %d", len(head), size, MaxStoredBodySize, 3*len(chunk))
	}
}

// A webhook that came while the app was down can be replayed once it is up:
// the history has its body although no app ever took it.
func TestReplayAfterAppWasDown(t *testing.T) {
	for name, framing := range map[string][2]string{
		"length":  {"Content-Length", "5"},
		"chunked": {"Transfer-Encoding", "chunked"},
	} {
		t.Run(name, func(t *testing.T) {
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			addr := ln.Addr().String()
			ln.Close()

			client, _, wsServer, serverConn := newTestClient(t, "http://"+addr)
			defer wsServer.Close()
			defer client.Conn.Close()
			defer serverConn.Close()

			runHTTPRequest(t, client, &common.Message{
				Type:    common.MessageTypeHTTPRequest,
				UUID:    "orig",
				Method:  "POST",
				URL:     "/hook",
				Headers: map[string][]string{"Host": {"test.example.com"}, framing[0]: {framing[1]}},
				Body:    []byte("hello"),
			})
			if head, _ := readTunnelResponse(t, serverConn); head.Status != http.StatusBadGateway {
				t.Fatalf("status = %d, want 502", head.Status)
			}

			// Still down: the failed replay must be replayable too.
			failed, err := client.Replay("orig")
			if err != nil {
				t.Fatalf("Replay() while down error = %v", err)
			}

			if ln, err = net.Listen("tcp", addr); err != nil {
				t.Skipf("port was taken meanwhile: %v", err)
			}
			got := make(chan string, 1)
			app := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				got <- string(body)
			})}
			go app.Serve(ln) //nolint:errcheck
			defer app.Close()

			for _, id := range []string{"orig", failed} {
				replayed, err := client.Replay(id)
				if err != nil {
					t.Fatalf("Replay(%s) error = %v", id, err)
				}
				if log, _ := client.history.Get(replayed); log.StatusCode != http.StatusOK {
					t.Fatalf("replay = %d %q, want 200", log.StatusCode, log.Error)
				}
				if body := <-got; body != "hello" {
					t.Errorf("app got body %q, want hello", body)
				}
			}
		})
	}
}

// With the app down, only as much of an upload is read as the history keeps,
// and Replay refuses the part it has.
func TestReplayRefusesPartOfBody(t *testing.T) {
	big := make([]byte, 2*MaxStoredBodySize)
	for name, tc := range map[string]struct {
		header, value string
		body          []byte
		finished      bool // or the visitor broke off the upload
	}{
		"large":             {"Content-Length", strconv.Itoa(len(big)), big, true},
		"large chunked":     {"Transfer-Encoding", "chunked", big, true},
		"broken off":        {"Content-Length", "10", []byte("hello"), false},
		"broken off chunks": {"Transfer-Encoding", "chunked", []byte("hello"), false},
	} {
		t.Run(name, func(t *testing.T) {
			client, _, wsServer, serverConn := newTestClient(t, "http://127.0.0.1:1")
			defer wsServer.Close()
			defer client.Conn.Close()
			defer serverConn.Close()

			st, err := client.bodies.Open("orig", client.safeWriteJSON)
			if err != nil {
				t.Fatal(err)
			}
			client.bodies.Deliver("orig", tc.body)
			if tc.finished {
				client.bodies.Finish("orig")
			} else {
				time.AfterFunc(50*time.Millisecond, func() { client.bodies.Reset("orig") })
			}
			client.handleHTTPRequest(&common.Message{
				UUID: "orig", Method: "POST", URL: "/",
				Headers: map[string][]string{"Host": {"test.example.com"}, tc.header: {tc.value}},
			}, st)

			log, _ := client.history.Get("orig")
			if want := min(len(tc.body), MaxStoredBodySize); len(log.RequestBody) != want {
				t.Errorf("stored %d bytes, want %d", len(log.RequestBody), want)
			}
			if tc.header == "Content-Length" && strconv.Itoa(log.RequestBodySize) != tc.value {
				t.Errorf("RequestBodySize = %d, want %s", log.RequestBodySize, tc.value)
			}
			if _, err := client.Replay("orig"); !errors.Is(err, errReplayTruncated) {
				t.Errorf("Replay() error = %v, want errReplayTruncated", err)
			}
		})
	}
}

// A request the app is stuck on, say at a breakpoint, is listed while it waits.
func TestPendingRequestIsListed(t *testing.T) {
	reached, answer := make(chan struct{}), make(chan struct{})
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(reached)
		<-answer
	}))
	defer app.Close()

	client, _, wsServer, serverConn := newTestClient(t, app.URL)
	defer wsServer.Close()
	defer client.Conn.Close()
	defer serverConn.Close()

	finished := make(chan struct{})
	go func() {
		defer close(finished)
		runHTTPRequest(t, client, &common.Message{
			UUID: "u1", Method: "GET", URL: "/slow",
			Headers: map[string][]string{"Host": {"test.example.com"}},
		})
	}()

	<-reached
	log, ok := client.history.Get("u1")
	_, replayErr := client.Replay("u1")
	close(answer)
	<-finished

	if !ok || log.StatusCode != 0 || log.Done || log.URL != "/slow" || log.RequestHeaders == nil {
		t.Errorf("while waiting: %+v (listed %v), want the request with no status", log, ok)
	}
	if !errors.Is(replayErr, errReplayInProgress) {
		t.Errorf("Replay() error = %v, want errReplayInProgress", replayErr)
	}
	log, _ = client.history.Get("u1")
	if log.StatusCode != http.StatusOK || !log.Done || client.history.Total() != 1 {
		t.Errorf("finished: %+v, total %d, want the same entry done with 200", log, client.history.Total())
	}
}

// A response the tunnel dropped before must not leave its request pending.
func TestLostTunnelFinishesPendingRequest(t *testing.T) {
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer app.Close()
	client, _, wsServer, serverConn := newTestClient(t, app.URL)
	defer wsServer.Close()
	defer serverConn.Close()
	client.Conn.Close()

	runHTTPRequest(t, client, &common.Message{
		UUID: "u1", Method: "GET", URL: "/",
		Headers: map[string][]string{"Host": {"test.example.com"}},
	})
	if log, _ := client.history.Get("u1"); !log.Done || log.StatusCode == 0 || log.Error == "" {
		t.Errorf("entry = %+v, want it done, with an error", log)
	}
}

// A request cancelled because its stream ended did not fail in the local app,
// and must not be recorded as "context canceled".
func TestCancelledRequestNamesTheCause(t *testing.T) {
	for _, tc := range []struct {
		name string
		end  func(*Client)
		want error
	}{
		{"browser left", func(c *Client) { c.bodies.Reset("u1") }, errBrowserLeft},
		{"tunnel lost", func(c *Client) { c.bodies.AbortAll() }, errNotSent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reached := make(chan struct{})
			app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				close(reached)
				<-r.Context().Done()
			}))
			defer app.Close()
			client, _, wsServer, serverConn := newTestClient(t, app.URL)
			defer wsServer.Close()
			defer client.Conn.Close()
			defer serverConn.Close()

			finished := make(chan struct{})
			go func() {
				defer close(finished)
				runHTTPRequest(t, client, &common.Message{
					UUID: "u1", Method: "GET", URL: "/slow",
					Headers: map[string][]string{"Host": {"test.example.com"}},
				})
			}()
			<-reached
			tc.end(client)
			<-finished

			if log, _ := client.history.Get("u1"); !log.Done || log.Error != tc.want.Error() {
				t.Errorf("done %v, error %q, want done with %q", log.Done, log.Error, tc.want)
			}
		})
	}
}
