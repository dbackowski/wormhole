package client

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dbackowski/wormhole/common"
)

func TestDashboardServesFiles(t *testing.T) {
	ui := NewWebUI(&Client{}, 0)

	for path, want := range map[string]string{
		"/":              `<script src="dashboard.js">`,
		"/dashboard.css": ".app-header",
		"/dashboard.js":  "function",
	} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Host = "localhost"
		w := httptest.NewRecorder()
		ui.server.Handler.ServeHTTP(w, req)

		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), want) {
			t.Errorf("GET %s = %d, body missing %q", path, w.Code, want)
		}
	}
}

func TestHandleStatus(t *testing.T) {
	history := NewRequestHistory(1)
	history.Add(RequestLog{UUID: "a"})
	history.Add(RequestLog{UUID: "b"})

	ui := &WebUI{
		client: &Client{
			tunnelURL: "https://tunnel.example.com",
			localURL:  "http://localhost:3000",
			domain:    "example.com",
			history:   history,
		},
	}

	req := httptest.NewRequest(http.MethodGet, "/api/status", nil)
	w := httptest.NewRecorder()

	ui.handleStatus(w, req)

	resp := w.Result()

	if resp.StatusCode != http.StatusOK {
		t.Errorf("status = %d, want %d", resp.StatusCode, http.StatusOK)
	}

	if ct := resp.Header.Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q, want %q", ct, "application/json")
	}

	var result map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}

	if result["tunnelURL"] != "https://tunnel.example.com" {
		t.Errorf("tunnelURL = %q, want %q", result["tunnelURL"], "https://tunnel.example.com")
	}

	if result["localURL"] != "http://localhost:3000" {
		t.Errorf("localURL = %q, want %q", result["localURL"], "http://localhost:3000")
	}

	if result["domain"] != "example.com" {
		t.Errorf("domain = %q, want %q", result["domain"], "example.com")
	}

	// Counts past the one entry the history keeps.
	if result["totalRequests"] != float64(2) {
		t.Errorf("totalRequests = %v, want 2", result["totalRequests"])
	}
}

func TestHandleStatusEmptyFields(t *testing.T) {
	ui := &WebUI{
		client: &Client{history: NewRequestHistory(1)},
	}

	req := httptest.NewRequest(http.MethodGet, "/api/status", nil)
	w := httptest.NewRecorder()

	ui.handleStatus(w, req)

	var result map[string]any
	if err := json.NewDecoder(w.Result().Body).Decode(&result); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}

	if result["tunnelURL"] != "" {
		t.Errorf("tunnelURL = %q, want empty string", result["tunnelURL"])
	}

	if result["domain"] != "" {
		t.Errorf("domain = %q, want empty string", result["domain"])
	}
}

func TestHandleRequests(t *testing.T) {
	history := NewRequestHistory(100)
	history.Add(RequestLog{
		UUID:             "abc-123",
		Timestamp:        time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC),
		Method:           "GET",
		URL:              "/hello",
		StatusCode:       200,
		RequestHeaders:   map[string][]string{"Accept": {"*/*"}},
		ResponseBody:     []byte("hello body"),
		ResponseBodySize: len("hello body"),
	})
	history.Add(RequestLog{
		UUID:       "def-456",
		Timestamp:  time.Date(2025, 1, 1, 12, 1, 0, 0, time.UTC),
		Method:     "POST",
		URL:        "/submit",
		StatusCode: 201,
	})

	ui := &WebUI{
		client: &Client{
			history: history,
		},
	}

	req := httptest.NewRequest(http.MethodGet, "/api/requests", nil)
	w := httptest.NewRecorder()

	ui.handleRequests(w, req)

	resp := w.Result()

	if resp.StatusCode != http.StatusOK {
		t.Errorf("status = %d, want %d", resp.StatusCode, http.StatusOK)
	}

	if ct := resp.Header.Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q, want %q", ct, "application/json")
	}
	if total := resp.Header.Get("X-Total-Requests"); total != "2" {
		t.Errorf("X-Total-Requests = %q, want %q", total, "2")
	}

	var logs []RequestLog
	if err := json.NewDecoder(resp.Body).Decode(&logs); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}

	if len(logs) != 2 {
		t.Fatalf("got %d logs, want 2", len(logs))
	}

	if logs[0].UUID != "abc-123" {
		t.Errorf("logs[0].UUID = %q, want %q", logs[0].UUID, "abc-123")
	}

	if logs[1].UUID != "def-456" {
		t.Errorf("logs[1].UUID = %q, want %q", logs[1].UUID, "def-456")
	}

	// Headers and bodies are served per request, see TestHandleRequest.
	if logs[0].RequestHeaders != nil || logs[0].ResponseBody != nil {
		t.Errorf("list entry = %+v, want no headers or bodies", logs[0])
	}
	if logs[0].ResponseBodySize != len("hello body") {
		t.Errorf("ResponseBodySize = %d, want %d", logs[0].ResponseBodySize, len("hello body"))
	}
	if full, _ := history.Get("abc-123"); string(full.ResponseBody) != "hello body" {
		t.Errorf("history lost the body after listing: %q", full.ResponseBody)
	}
}

func TestHandleRequest(t *testing.T) {
	history := NewRequestHistory(100)
	history.Add(RequestLog{
		UUID:           "abc-123",
		Method:         "POST",
		URL:            "/hook",
		StatusCode:     200,
		RequestHeaders: map[string][]string{"Content-Type": {"application/json"}},
		RequestBody:    []byte(`{"a":1}`),
		ResponseBody:   []byte("ok"),
	})

	ui := NewWebUI(&Client{history: history}, 0)
	get := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Host = "localhost"
		w := httptest.NewRecorder()
		ui.server.Handler.ServeHTTP(w, req)
		return w
	}

	w := get("/api/requests/abc-123")
	var log RequestLog
	if err := json.NewDecoder(w.Body).Decode(&log); err != nil {
		t.Fatalf("decode request: %v", err)
	}
	if log.UUID != "abc-123" || string(log.RequestBody) != `{"a":1}` || string(log.ResponseBody) != "ok" ||
		log.RequestHeaders["Content-Type"][0] != "application/json" {
		t.Errorf("request = %+v, want the full record", log)
	}

	if w := get("/api/requests/unknown"); w.Code != http.StatusNotFound {
		t.Errorf("unknown id status = %d, want 404", w.Code)
	}
}

func TestHandleRequestsDelete(t *testing.T) {
	history := NewRequestHistory(100)
	history.Add(RequestLog{UUID: "abc-123", Method: "GET", URL: "/hello", StatusCode: 200})

	ui := &WebUI{
		client: &Client{
			history: history,
			display: &mockDisplay{},
		},
	}

	req := httptest.NewRequest(http.MethodDelete, "/api/requests", nil)
	w := httptest.NewRecorder()

	ui.handleRequests(w, req)

	if w.Result().StatusCode != http.StatusNoContent {
		t.Errorf("status = %d, want %d", w.Result().StatusCode, http.StatusNoContent)
	}

	if logs := history.GetRecent(100); len(logs) != 0 {
		t.Errorf("got %d logs after DELETE, want 0", len(logs))
	}
}

func TestHandleRequestsEmpty(t *testing.T) {
	history := NewRequestHistory(100)

	ui := &WebUI{
		client: &Client{
			history: history,
		},
	}

	req := httptest.NewRequest(http.MethodGet, "/api/requests", nil)
	w := httptest.NewRecorder()

	ui.handleRequests(w, req)

	var logs []RequestLog
	if err := json.NewDecoder(w.Result().Body).Decode(&logs); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}

	if len(logs) != 0 {
		t.Errorf("got %d logs, want 0", len(logs))
	}
}

func TestNewWebUI(t *testing.T) {
	client := &Client{}

	ui := NewWebUI(client, 8080)

	if ui.client != client {
		t.Error("client not set correctly")
	}

	if ui.server == nil {
		t.Fatal("server is nil")
	}

	if ui.server.Addr != "127.0.0.1:8080" {
		t.Errorf("server.Addr = %q, want %q", ui.server.Addr, "127.0.0.1:8080")
	}
}

func TestLocalHostOnly(t *testing.T) {
	handler := localHostOnly(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	tests := []struct {
		host string
		want int
	}{
		{"localhost:4040", http.StatusOK},
		{"127.0.0.1:4040", http.StatusOK},
		{"localhost", http.StatusOK},
		{"evil.example:4040", http.StatusForbidden},
		{"localhost.evil.example:4040", http.StatusForbidden},
		{"", http.StatusForbidden},
	}

	for _, tt := range tests {
		req := httptest.NewRequest(http.MethodGet, "/api/requests", nil)
		req.Host = tt.host
		w := httptest.NewRecorder()

		handler.ServeHTTP(w, req)

		if w.Code != tt.want {
			t.Errorf("Host %q: status = %d, want %d", tt.host, w.Code, tt.want)
		}
	}
}

func TestWebUIStart_PortInUse(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()

	ui := NewWebUI(&Client{}, ln.Addr().(*net.TCPAddr).Port)

	if err := ui.Start(); err == nil {
		ui.Shutdown(context.Background())
		t.Fatal("Start() on a port in use returned nil, want error")
	}
}

// Messages are served per socket, never in the list the dashboard polls.
func TestHandleMessages(t *testing.T) {
	history := NewRequestHistory(100)
	history.Add(RequestLog{
		UUID:       "ws-1",
		Method:     "GET",
		URL:        "/socket",
		StatusCode: 101,
		Stream:     StreamInfo{Open: true, Messages: 1},
		Messages:   []WSMessage{{Type: "text", Size: 2, Payload: []byte("hi")}},
	})

	ui := NewWebUI(&Client{history: history}, 0)
	get := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Host = "localhost"
		w := httptest.NewRecorder()
		ui.server.Handler.ServeHTTP(w, req)
		return w
	}

	w := get("/api/requests/ws-1/messages")
	var messages []WSMessage
	if err := json.NewDecoder(w.Body).Decode(&messages); err != nil {
		t.Fatalf("decode messages: %v", err)
	}
	if len(messages) != 1 || string(messages[0].Payload) != "hi" {
		t.Errorf("messages = %+v, want one %q", messages, "hi")
	}

	if w := get("/api/requests/unknown/messages"); w.Code != http.StatusNotFound {
		t.Errorf("unknown id status = %d, want 404", w.Code)
	}

	list := get("/api/requests").Body.String()
	if strings.Contains(list, `"Messages":[`) || !strings.Contains(list, `"Stream":{"Open":true`) {
		t.Errorf("list = %s, want Stream without the messages", list)
	}
}

func TestReplay(t *testing.T) {
	type seen struct{ method, url, sig, body string }
	got := make(chan seen, 2)
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got <- seen{r.Method, r.URL.String(), r.Header.Get("X-Signature"), string(body)}
		w.WriteHeader(http.StatusAccepted)
		w.Write([]byte("ok"))
	}))
	defer app.Close()

	client, _, wsServer, serverConn := newTestClient(t, app.URL)
	defer wsServer.Close()
	defer client.Conn.Close()
	defer serverConn.Close()

	runHTTPRequest(t, client, &common.Message{
		Type:   common.MessageTypeHTTPRequest,
		UUID:   "orig",
		Method: "POST",
		URL:    "/hook?a=1",
		Headers: map[string][]string{
			"Host":           {"test.example.com"},
			"X-Signature":    {"sha256=abc"},
			"Content-Length": {"7"},
		},
		Body: []byte(`{"x":1}`),
	})
	readTunnelResponse(t, serverConn)
	first := <-got

	// Entries Replay must refuse.
	client.history.Add(RequestLog{UUID: "cut", Done: true, Method: "POST", URL: "/", RequestBody: []byte("x"), RequestBodySize: 2})
	client.history.Add(RequestLog{UUID: "ws", Done: true, Method: "GET", URL: "/", RequestHeaders: map[string][]string{"Upgrade": {"websocket"}}})
	client.history.Add(RequestLog{UUID: "busy", Method: "GET", URL: "/"})

	ui := NewWebUI(client, 0)
	replay := func(id, origin string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/requests/"+id+"/replay", nil)
		req.Host = "localhost:4040"
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		w := httptest.NewRecorder()
		ui.server.Handler.ServeHTTP(w, req)
		return w
	}

	for _, tc := range []struct {
		id, origin string
		want       int
	}{
		{"orig", "https://evil.example", http.StatusForbidden},
		{"gone", "", http.StatusNotFound},
		{"cut", "", http.StatusConflict},
		{"ws", "", http.StatusConflict},
		{"busy", "", http.StatusConflict},
	} {
		if w := replay(tc.id, tc.origin); w.Code != tc.want {
			t.Errorf("replay %s from %q = %d, want %d", tc.id, tc.origin, w.Code, tc.want)
		}
	}

	w := replay("orig", "http://localhost:4040")
	if w.Code != http.StatusOK {
		t.Fatalf("replay = %d %s, want 200", w.Code, w.Body)
	}
	var result struct{ ID string }
	json.NewDecoder(w.Body).Decode(&result)

	if again := <-got; again != first {
		t.Errorf("app saw replay %+v, want the original %+v", again, first)
	}

	deadline := time.Now().Add(2 * time.Second)
	var log RequestLog
	for time.Now().Before(deadline) {
		log, _ = client.history.Get(result.ID)
		if log.Done {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !log.Done || log.ReplayOf != "orig" || log.StatusCode != http.StatusAccepted ||
		string(log.ResponseBody) != "ok" || string(log.RequestBody) != `{"x":1}` {
		t.Errorf("replay entry = %+v, want a done 202 replay of orig", log)
	}

	// The replay stays between the client and the app.
	serverConn.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
	var m common.Message
	if err := serverConn.ReadJSON(&m); err == nil {
		t.Errorf("server got %+v from a replay", m)
	}
}

// Compressed responses are shown decompressed, also when only their head is
// stored, and the history keeps them as sent.
func TestHandleRequest_DecompressesResponse(t *testing.T) {
	zip := func(newWriter func(io.Writer) io.WriteCloser, data []byte) []byte {
		var b bytes.Buffer
		w := newWriter(&b)
		w.Write(data) //nolint:errcheck
		w.Close()
		return b.Bytes()
	}
	gz := func(w io.Writer) io.WriteCloser { return gzip.NewWriter(w) }
	zl := func(w io.Writer) io.WriteCloser { return zlib.NewWriter(w) }
	text := []byte(strings.Repeat(`{"hello":"world"} `, 100))
	bomb := make([]byte, 5*maxDecodedBody)
	noise := make([]byte, 10000)
	rand.Read(noise) //nolint:errcheck

	for name, tc := range map[string]struct {
		encoding string
		stored   []byte
		want     []byte
		decoded  bool
		cut      bool
	}{
		"gzip":           {"gzip", zip(gz, text), text, true, false},
		"deflate":        {"deflate", zip(zl, text), text, true, false},
		"cut":            {"gzip", zip(gz, noise)[:5000], nil, true, true},
		"bomb":           {"gzip", zip(gz, bomb), bomb[:maxDecodedBody], true, true},
		"mislabelled":    {"gzip", text, text, false, false},
		"brotli":         {"br", noise, noise, false, false},
		"not compressed": {"", text, text, false, false},
		"empty":          {"gzip", nil, nil, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			history := NewRequestHistory(1)
			history.Add(RequestLog{UUID: "a", ResponseBody: tc.stored, ResponseHeaders: map[string][]string{"Content-Encoding": {tc.encoding}}})
			w := httptest.NewRecorder()
			r := httptest.NewRequest(http.MethodGet, "/api/requests/a", nil)
			r.Host = "localhost"
			NewWebUI(&Client{history: history}, 0).server.Handler.ServeHTTP(w, r)

			var got requestDetails
			if err := json.NewDecoder(w.Body).Decode(&got); err != nil {
				t.Fatal(err)
			}
			if (got.ResponseBodyDecoded != "") != tc.decoded || got.ResponseBodyCut != tc.cut {
				t.Errorf("decoded %q, cut %v; want %v, %v", got.ResponseBodyDecoded, got.ResponseBodyCut, tc.decoded, tc.cut)
			}
			if name == "cut" {
				if len(got.ResponseBody) == 0 || !bytes.HasPrefix(noise, got.ResponseBody) {
					t.Errorf("body of %d bytes is not the start of the original", len(got.ResponseBody))
				}
			} else if !bytes.Equal(got.ResponseBody, tc.want) {
				t.Errorf("body = %d bytes, want %d", len(got.ResponseBody), len(tc.want))
			}
			if log, _ := history.Get("a"); !bytes.Equal(log.ResponseBody, tc.stored) {
				t.Error("the stored body changed")
			}
		})
	}
}
