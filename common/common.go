package common

import (
	"fmt"
	"net/http"
	"net/textproto"
	"regexp"
	"runtime/debug"
	"strings"
	"time"
)

const (
	MinValidPort           = 1
	MaxValidPort           = 65535
	DefaultServerPort      = 8080
	DefaultWebUIPort       = 4040
	DefaultClientServerURL = "https://wormhole.tools"
	// Long enough for a dev server's first, compiling request; short of the 60 s
	// after which proxies in front of the server (nginx, load balancers) commonly
	// cut a response that has not started.
	RequestTimeout           = 30 * time.Second
	RequestTimeoutGrace      = 5 * time.Second
	RequestTimeoutBuffer     = RequestTimeout + RequestTimeoutGrace
	ClientRequestHistorySize = 500
	ServerShutdownTimeout    = 10 * time.Second
	ClientShutdownTimeout    = 5 * time.Second
	ServerReadHeaderTimeout  = 10 * time.Second
	ServerIdleTimeout        = 120 * time.Second
	ServerBodyReadTimeout    = 30 * time.Second
	ServerWriteTimeout       = 60 * time.Second
	MaxWebSocketMessageSize  = 16 << 20 // 16 MB
	PongWait                 = 30 * time.Second
	PingPeriod               = (PongWait * 9) / 10
	WriteWait                = 10 * time.Second

	// HTTP requests one tunnel carries at once, enforced by both sides. A
	// request holds its slot until its response body has been sent, so each
	// open Server-Sent Events connection takes one.
	MaxConcurrentRequests = 64
)

type Heartbeat struct {
	PongWait   time.Duration
	PingPeriod time.Duration
	WriteWait  time.Duration
}

func DefaultHeartbeat() Heartbeat {
	return Heartbeat{
		PongWait:   PongWait,
		PingPeriod: PingPeriod,
		WriteWait:  WriteWait,
	}
}

// ClientHeader marks a WebSocket upgrade as a tunnel client registering, rather
// than a browser opening a socket against a tunneled app. Browsers cannot set a
// request header on a WebSocket, so only a real client can send it.
const ClientHeader = "X-Wormhole-Client"

// SessionHeader carries a random secret a client generates once per process and
// sends on every dial. When a reconnect finds its domain still held by a
// connection registered with the same secret, that connection is a stale one
// from the same client (dropped uncleanly, heartbeat not yet expired), and the
// server replaces it instead of reporting the domain as taken.
const SessionHeader = "X-Wormhole-Session"

// ProtocolHeader carries ProtocolVersion on the client's dial and the server's
// handshake response. Each side refuses a peer that speaks another version,
// rather than misreading its messages.
const (
	ProtocolHeader  = "X-Wormhole-Protocol"
	ProtocolVersion = "2" // 2: bodies are streamed
)

type MessageType string

const (
	MessageTypeHTTPRequest      MessageType = "http_request"
	MessageTypeHTTPResponse     MessageType = "http_response"
	MessageTypeDomainTaken      MessageType = "domain_taken"
	MessageTypeDomainRegistered MessageType = "domain_registered"

	// A WebSocket handshake. The client answers with an http_response; on 101
	// both sides then carry the raw connection as stream_data until one of them
	// sends stream_close.
	MessageTypeUpgradeRequest MessageType = "upgrade_request"

	// Bodies follow their http_request or http_response under the same UUID, as
	// stream_data chunks ended by stream_close, or by stream_reset when cut
	// short. stream_ack returns credit to the sender. See Stream.
	MessageTypeStreamData  MessageType = "stream_data"
	MessageTypeStreamClose MessageType = "stream_close"
	MessageTypeStreamReset MessageType = "stream_reset"
	MessageTypeStreamAck   MessageType = "stream_ack"
)

type Message struct {
	Type    MessageType         `json:"type"`
	UUID    string              `json:"uuid"`
	Method  string              `json:"method,omitempty"`
	URL     string              `json:"url,omitempty"`
	Headers map[string][]string `json:"headers,omitempty"`
	Body    []byte              `json:"body,omitempty"`
	Status  int                 `json:"status,omitempty"`
	Ack     int                 `json:"ack,omitempty"` // stream_ack: bytes consumed
}

func CopyHTTPHeaders(src http.Header, dest http.Header) {
	for key, values := range src {
		if http.CanonicalHeaderKey(key) == "Host" {
			continue
		}
		for _, value := range values {
			dest.Add(key, value)
		}
	}
}

var hopByHopHeaders = []string{
	"Connection",
	"Proxy-Connection",
	"Keep-Alive",
	"Proxy-Authenticate",
	"Proxy-Authorization",
	"Te",
	"Trailer",
	"Transfer-Encoding",
	"Upgrade",
}

func RemoveHopByHopHeaders(h http.Header) {
	for _, f := range h["Connection"] {
		for sf := range strings.SplitSeq(f, ",") {
			if sf = textproto.TrimString(sf); sf != "" {
				h.Del(sf)
			}
		}
	}
	for _, k := range hopByHopHeaders {
		h.Del(k)
	}
}

// ReconnectMaxElapsed is how long a client keeps trying to reconnect after its
// connection drops. The server keeps a dropped tunnel's stats as long, for a
// reconnect from the same client to continue them.
const ReconnectMaxElapsed = 5 * time.Minute

// DomainLabel is a single DNS label, the form of a tunnel subdomain. The server
// routes on the first label of the Host, so a dot would register only the
// part before it.
var DomainLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

func ValidatePort(port int) error {
	if port < MinValidPort || port > MaxValidPort {
		return fmt.Errorf("invalid port: %d (must be %d-%d)", port, MinValidPort, MaxValidPort)
	}
	return nil
}

// Version returns the release version stamped with -ldflags, or else the one
// the go command derived from git (a build in a checkout, go install @tag).
func Version(stamped string) string {
	if info, ok := debug.ReadBuildInfo(); ok && stamped == "dev" &&
		info.Main.Version != "" && info.Main.Version != "(devel)" {
		return info.Main.Version
	}
	return stamped
}
