package client

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"maps"
	"net/http"
	"sync"
	"time"

	"github.com/dbackowski/wormhole/common"
)

// dispatchHTTPRequest opens the request's stream before returning to the
// message loop, so the body chunks the server sends right behind it find it.
func (c *Client) dispatchHTTPRequest(msg *common.Message) error {
	select {
	case c.requestSem <- struct{}{}:
	default:
		return c.sendWholeResponse(msg.UUID, http.StatusServiceUnavailable)
	}

	st, err := c.bodies.Open(msg.UUID, c.safeWriteJSON)
	if err != nil {
		<-c.requestSem
		return c.sendWholeResponse(msg.UUID, http.StatusServiceUnavailable)
	}

	go func() {
		defer func() { <-c.requestSem }()
		c.handleHTTPRequest(msg, st)
	}()
	return nil
}

func (c *Client) handleHTTPRequest(msg *common.Message, st *common.Stream) {
	defer c.bodies.Abort(msg.UUID)

	// The server resets the stream when the browser leaves, which cancels the
	// local request.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		select {
		case <-st.Done():
			cancel()
		case <-ctx.Done():
		}
	}()

	start := time.Now()
	c.recordRequest(msg, "")
	reqBody := &bodyCapture{src: st}
	resp, err := c.proxy.Forward(ctx, msg, reqBody)
	if err != nil {
		// An aborted stream cancelled the request: not the local app's failure.
		switch st.Err() {
		case nil:
		case common.ErrStreamReset:
			err = errBrowserLeft
		default:
			err = errNotSent
		}
		c.relayError(msg, reqBody, err, start)
		return
	}
	c.relayResponse(msg, st, resp, reqBody, start)
}

// relayResponse sends resp to the server, its body streamed on st, and
// records it: its headers now, so a long response shows while it runs, and its
// body once relayed.
func (c *Client) relayResponse(msg *common.Message, st *common.Stream, resp *http.Response, reqBody *bodyCapture, start time.Time) {
	defer resp.Body.Close()

	c.recordResponse(msg.UUID, resp.StatusCode, resp.Header, nil, StreamInfo{}, time.Since(start))
	respBody := &bodyCapture{}
	if err := c.safeWriteJSON(&common.Message{
		Type:    common.MessageTypeHTTPResponse,
		UUID:    msg.UUID,
		Status:  resp.StatusCode,
		Headers: resp.Header,
	}); err != nil {
		c.finishRecord(msg.UUID, reqBody, respBody, errNotSent, time.Since(start))
		return
	}

	err := st.Send(io.TeeReader(resp.Body, respBody))
	if errors.Is(err, common.ErrStreamReset) {
		err = errBrowserLeft
	} else if err != nil {
		err = errors.New("response cut off: " + err.Error())
	}
	c.finishRecord(msg.UUID, reqBody, respBody, err, time.Since(start))
}

var (
	// errNotSent is recorded for a response the tunnel dropped before.
	errNotSent     = errors.New("connection to the server lost before the response was sent")
	errBrowserLeft = errors.New("browser closed the connection")
)

// relayError answers a request the local app could not take with 502.
func (c *Client) relayError(msg *common.Message, reqBody *bodyCapture, err error, start time.Time) {
	duration := time.Since(start)
	// Before the response, which makes the server drop the rest of the body.
	reqBody.readRest(msg.Headers)
	c.sendWholeResponse(msg.UUID, http.StatusBadGateway) //nolint:errcheck // nowhere to report it, see HandleConnection
	c.recordResponse(msg.UUID, http.StatusBadGateway, nil, err, StreamInfo{}, duration)

	respBody := &bodyCapture{}
	respBody.Write([]byte(http.StatusText(http.StatusBadGateway))) //nolint:errcheck
	c.finishRecord(msg.UUID, reqBody, respBody, nil, time.Since(start))
}

// sendWholeResponse sends a response the client makes up itself, with the
// status text as its body.
func (c *Client) sendWholeResponse(uuid string, status int) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()

	for _, m := range []*common.Message{
		{Type: common.MessageTypeHTTPResponse, UUID: uuid, Status: status},
		{Type: common.MessageTypeStreamData, UUID: uuid, Body: []byte(http.StatusText(status))},
		{Type: common.MessageTypeStreamClose, UUID: uuid},
	} {
		if err := common.WriteJSON(c.Conn, m); err != nil {
			return err
		}
	}
	return nil
}

// recordRequest lists a request before the local app sees it, so that one the
// app is slow to answer, or stuck on, shows meanwhile. Every request recorded
// must get a recordResponse, or it stays pending.
func (c *Client) recordRequest(msg *common.Message, replayOf string) {
	c.history.Add(RequestLog{
		UUID:           msg.UUID,
		Timestamp:      time.Now(),
		Method:         msg.Method,
		URL:            msg.URL,
		RequestHeaders: msg.Headers,
		ReplayOf:       replayOf,
	})
	c.requestRedraw()
}

// recordResponse adds the response headers, or the reason there are none, to a
// recorded request.
func (c *Client) recordResponse(uuid string, status int, headers http.Header, err error, stream StreamInfo, duration time.Duration) {
	c.history.Update(uuid, func(log *RequestLog) {
		log.StatusCode = status
		log.ResponseHeaders = headers
		log.Duration = duration
		log.Stream = stream
		if err != nil {
			log.Error = err.Error()
		}
	})
	c.requestRedraw()
}

// finishRecord adds the bodies to a recorded request once they have been
// relayed. reqBody is nil for a WebSocket handshake.
func (c *Client) finishRecord(uuid string, reqBody, respBody *bodyCapture, err error, total time.Duration) {
	c.history.Update(uuid, func(log *RequestLog) {
		if reqBody != nil {
			log.RequestBody, log.RequestBodySize = reqBody.get()
			// The app may answer, or fail, without taking the whole body.
			length, chunked := declaredBody(log.RequestHeaders)
			log.RequestBodySize = max(log.RequestBodySize, int(length))
			log.RequestBodyIncomplete = chunked && !reqBody.ended()
		}
		log.ResponseBody, log.ResponseBodySize = respBody.get()
		log.Total = total
		log.Done = true
		if err != nil {
			log.Error = err.Error()
		}
	})
	c.requestRedraw()
}

// The requests Replay refuses.
var (
	errReplayNotFound   = errors.New("request is no longer in the history")
	errReplayInProgress = errors.New("request is still in progress")
	errReplayWebSocket  = errors.New("WebSocket handshakes cannot be replayed")
	errReplayTruncated  = errors.New("the history holds only the start of the request body (it is over 64 KB, or was not read to its end), so it cannot be replayed")
)

// Replay sends the request recorded under id to the local app again, and
// records the result as a new entry whose UUID it returns once the response
// headers are in. Nothing goes to the server: a replay is between this client
// and the local app.
func (c *Client) Replay(id string) (string, error) {
	orig, ok := c.history.Get(id)
	switch {
	case !ok:
		return "", errReplayNotFound
	case !orig.Done:
		return "", errReplayInProgress
	case http.Header(orig.RequestHeaders).Get("Upgrade") != "":
		return "", errReplayWebSocket
	case orig.RequestBodySize > len(orig.RequestBody) || orig.RequestBodyIncomplete:
		return "", errReplayTruncated
	}

	msg := &common.Message{
		Type:    common.MessageTypeHTTPRequest,
		UUID:    rand.Text(),
		Method:  orig.Method,
		URL:     orig.URL,
		Headers: orig.RequestHeaders,
	}
	start := time.Now()
	c.recordRequest(msg, id)
	reqBody := &bodyCapture{src: bytes.NewReader(orig.RequestBody)}
	// Not the dashboard's request context: the body is read after the handler
	// has returned.
	resp, err := c.proxy.Forward(context.Background(), msg, reqBody)
	duration := time.Since(start)
	if err != nil {
		reqBody.readRest(msg.Headers) // so that the replay can be replayed
	}

	status, headers := http.StatusBadGateway, http.Header(nil)
	if err == nil {
		status, headers = resp.StatusCode, resp.Header
	}
	c.recordResponse(msg.UUID, status, headers, err, StreamInfo{}, duration)

	respBody := &bodyCapture{}
	if err != nil {
		respBody.Write([]byte(http.StatusText(http.StatusBadGateway))) //nolint:errcheck
		c.finishRecord(msg.UUID, reqBody, respBody, nil, time.Since(start))
		return msg.UUID, nil
	}
	// ponytail: an endless response (an event stream) is read until the app
	// ends it or the client exits; add a cancel button if that bites.
	go func() {
		defer resp.Body.Close()
		_, err := io.Copy(io.Discard, io.TeeReader(resp.Body, respBody))
		if err != nil {
			err = errors.New("response cut off: " + err.Error())
		}
		c.finishRecord(msg.UUID, reqBody, respBody, err, time.Since(start))
	}()
	return msg.UUID, nil
}

// bodyCapture keeps the head of a body for the history, MaxStoredBodySize
// bytes at most, and counts all of it. A response body is written to it; a
// request body is read through it, from src. The request body can still be
// read while the response is recorded, hence the lock.
type bodyCapture struct {
	src io.Reader

	mu   sync.Mutex
	head []byte
	size int
	eof  bool // src was read to its end
}

func (b *bodyCapture) Read(p []byte) (int, error) {
	n, err := b.src.Read(p)
	b.Write(p[:n]) //nolint:errcheck // never fails
	if err == io.EOF {
		b.mu.Lock()
		b.eof = true
		b.mu.Unlock()
	}
	return n, err
}

// readRest reads what the local app left of a request body when it failed,
// most often all of it, the app being down: the history then has the body to
// show and replay. It stops once past what the history keeps, so a large
// upload is not taken in for nothing. b is nil for a WebSocket handshake.
func (b *bodyCapture) readRest(headers http.Header) {
	if b == nil {
		return
	}
	if length, chunked := declaredBody(headers); length <= 0 && !chunked {
		return
	}
	_, size := b.get()
	io.Copy(io.Discard, io.LimitReader(b, int64(MaxStoredBodySize+1-size))) //nolint:errcheck // a cut body is recorded as such
}

func (b *bodyCapture) ended() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.eof
}

func (b *bodyCapture) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.size += len(p)
	if room := MaxStoredBodySize - len(b.head); room > 0 {
		b.head = append(b.head, p[:min(room, len(p))]...)
	}
	return len(p), nil
}

func (b *bodyCapture) get() ([]byte, int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return bytes.Clone(b.head), b.size
}

func (c *Client) setupMessageHandlers() {
	// Twice what the server allows: it frees a slot as soon as it has the whole
	// response, and may send the next request before the old one is cleaned up
	// here. With equal limits that request would get a 503.
	const maxRequests = 2 * common.MaxConcurrentRequests
	c.requestSem = make(chan struct{}, maxRequests)
	c.streams = common.NewStreams(common.MaxStreamsPerTunnel)
	c.bodies = common.NewStreams(maxRequests)
	c.handlers = common.StreamHandlers(c.bodies, c.streams)
	maps.Copy(c.handlers, common.Handlers{
		common.MessageTypeHTTPRequest:    c.dispatchHTTPRequest,
		common.MessageTypeUpgradeRequest: c.dispatchUpgradeRequest,
	})
}
