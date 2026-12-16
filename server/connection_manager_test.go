package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dbackowski/wormhole/common"
	"github.com/gorilla/websocket"
)

func newTestWSPair(t *testing.T) (client *websocket.Conn, cleanup func()) {
	t.Helper()

	u := websocket.Upgrader{CheckOrigin: func(r *http.Request) bool { return true }}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.Upgrade(w, r, nil) //nolint:errcheck
	}))

	url := "ws" + strings.TrimPrefix(srv.URL, "http")
	conn, _, err := websocket.DefaultDialer.Dial(url, nil)
	if err != nil {
		srv.Close()
		t.Fatalf("dial websocket: %v", err)
	}

	return conn, func() {
		conn.Close()
		srv.Close()
	}
}

func TestNewConnectionManager(t *testing.T) {
	cm := NewConnectionManager()
	if cm == nil {
		t.Fatal("expected non-nil ConnectionManager")
	}
	if cm.Count() != 0 {
		t.Errorf("Count() = %d, want 0", cm.Count())
	}
}

func TestAddConnection(t *testing.T) {
	tests := []struct {
		name      string
		domains   []string
		wantErr   bool
		wantCount int
	}{
		{"success", []string{"example.com"}, false, 1},
		{"duplicate domain", []string{"example.com", "example.com"}, true, 1},
		{"different domains", []string{"a.com", "b.com"}, false, 2},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cm := NewConnectionManager()
			var err error
			for _, d := range tc.domains {
				_, _, err = cm.AddConnection(d, "", nil)
			}
			if (err != nil) != tc.wantErr {
				t.Errorf("AddConnection() error = %v, wantErr %v", err, tc.wantErr)
			}
			if cm.Count() != tc.wantCount {
				t.Errorf("Count() = %d, want %d", cm.Count(), tc.wantCount)
			}
		})
	}
}

func TestGetConnection(t *testing.T) {
	tests := []struct {
		name    string
		setup   []string
		domain  string
		wantErr bool
	}{
		{"exists", []string{"example.com"}, "example.com", false},
		{"not found", nil, "missing.com", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cm := NewConnectionManager()
			for _, d := range tc.setup {
				cm.AddConnection(d, "", nil) //nolint:errcheck
				cm.ActivateConnection(d)
			}
			conn, err := cm.GetConnection(tc.domain)
			if (err != nil) != tc.wantErr {
				t.Errorf("GetConnection() error = %v, wantErr %v", err, tc.wantErr)
			}
			if !tc.wantErr && conn == nil {
				t.Error("expected non-nil Connection")
			}
		})
	}
}

func TestRemoveConnection(t *testing.T) {
	cm := NewConnectionManager()
	c, _, _ := cm.AddConnection("example.com", "", nil)
	cm.RemoveConnection("example.com", c)
	if cm.Count() != 0 {
		t.Errorf("Count() = %d, want 0 after remove", cm.Count())
	}
	_, err := cm.GetConnection("example.com")
	if err == nil {
		t.Error("expected error after removal, got nil")
	}
}

func TestRemoveConnection_NonExistent(t *testing.T) {
	cm := NewConnectionManager()
	// should not panic
	cm.RemoveConnection("missing.com", nil)
}

func TestCount(t *testing.T) {
	cm := NewConnectionManager()
	if cm.Count() != 0 {
		t.Errorf("Count() = %d, want 0", cm.Count())
	}
	a, _, _ := cm.AddConnection("a.com", "", nil)
	if cm.Count() != 1 {
		t.Errorf("Count() = %d, want 1", cm.Count())
	}
	cm.AddConnection("b.com", "", nil) //nolint:errcheck
	if cm.Count() != 2 {
		t.Errorf("Count() = %d, want 2", cm.Count())
	}
	cm.RemoveConnection("a.com", a)
	if cm.Count() != 1 {
		t.Errorf("Count() = %d, want 1 after remove", cm.Count())
	}
}

func TestCloseAll(t *testing.T) {
	ws1, cleanup1 := newTestWSPair(t)
	defer cleanup1()
	ws2, cleanup2 := newTestWSPair(t)
	defer cleanup2()

	cm := NewConnectionManager()
	cm.AddConnection("a.com", "", ws1) //nolint:errcheck
	cm.AddConnection("b.com", "", ws2) //nolint:errcheck

	cm.CloseAll()

	if cm.Count() != 0 {
		t.Errorf("Count() = %d, want 0 after CloseAll", cm.Count())
	}
}

func TestConnectionManager_ConcurrentAccess(t *testing.T) {
	cm := NewConnectionManager()
	var wg sync.WaitGroup

	for i := range 50 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			domain := strings.Repeat("x", i+1) + ".com"
			cm.AddConnection(domain, "", nil) //nolint:errcheck
			cm.GetConnection(domain)          //nolint:errcheck
			cm.Count()
		}(i)
	}
	wg.Wait()
}

func TestAddConnection_ReclaimsSameSession(t *testing.T) {
	cm := NewConnectionManager()
	first, _, err := cm.AddConnection("a.com", "secret", nil)
	if err != nil {
		t.Fatalf("first AddConnection() error = %v", err)
	}

	if _, _, err := cm.AddConnection("a.com", "other", nil); err == nil {
		t.Error("AddConnection() with a different session succeeded, want domain taken")
	}
	if _, _, err := cm.AddConnection("a.com", "", nil); err == nil {
		t.Error("AddConnection() with no session succeeded, want domain taken")
	}

	second, stale, err := cm.AddConnection("a.com", "secret", nil)
	if err != nil {
		t.Fatalf("AddConnection() with the same session error = %v", err)
	}
	if stale != first {
		t.Error("stale connection is not the one being replaced")
	}

	// The replaced connection's read loop fails later; it must not release
	// the domain its replacement now holds.
	cm.RemoveConnection("a.com", first)
	cm.ActivateConnection("a.com")
	if got, err := cm.GetConnection("a.com"); err != nil || got != second {
		t.Errorf("GetConnection() = %v, %v; want the replacement", got, err)
	}
}

// Clients that predate the session header must not reclaim each other.
func TestAddConnection_EmptySessionsDoNotMatch(t *testing.T) {
	cm := NewConnectionManager()
	cm.AddConnection("a.com", "", nil) //nolint:errcheck
	if _, _, err := cm.AddConnection("a.com", "", nil); err == nil {
		t.Error("second AddConnection() without a session succeeded, want domain taken")
	}
}

// A reconnect that finds its old connection still registered continues it.
func TestAddConnection_ReclaimContinuesStats(t *testing.T) {
	cm := NewConnectionManager()
	first, _, _ := cm.AddConnection("a", "secret", nil)
	first.stats.served.Add(5)

	second, _, err := cm.AddConnection("a", "secret", nil)
	if err != nil {
		t.Fatal(err)
	}
	if second.stats != first.stats || second.stats.served.Load() != 5 || second.stats.reconnects.Load() != 1 {
		t.Errorf("stats after reclaim: served=%d reconnects=%d, want 5 and 1",
			second.stats.served.Load(), second.stats.reconnects.Load())
	}

	// The replaced connection's read loop ends later; that is not a departure.
	cm.RemoveConnection("a", first)
	if len(cm.departed) != 0 {
		t.Errorf("departed = %v, want none for a replaced connection", cm.departed)
	}
}

// A reconnect after the server already dropped the connection, as when the
// heartbeat timed out first, continues it too.
func TestAddConnection_ReconnectAfterDropContinuesStats(t *testing.T) {
	cm := NewConnectionManager()
	first, _, _ := cm.AddConnection("a", "secret", nil)
	first.stats.served.Add(5)
	cm.RemoveConnection("a", first)

	second, _, _ := cm.AddConnection("a", "secret", nil)
	if second.stats != first.stats || second.stats.reconnects.Load() != 1 {
		t.Errorf("stats after reconnect: served=%d reconnects=%d, want 5 and 1",
			second.stats.served.Load(), second.stats.reconnects.Load())
	}
	if len(cm.departed) != 0 {
		t.Errorf("departed = %v, want it taken by the reconnect", cm.departed)
	}
}

func TestAddConnection_FreshStats(t *testing.T) {
	for _, tc := range []struct {
		name                      string
		session, domain, session2 string
		age                       time.Duration
	}{
		{"new client process", "secret", "a", "other", 0},
		{"no session (old client)", "", "a", "", 0},
		{"other domain", "secret", "b", "secret", 0},
		{"after the reconnect window", "secret", "a", "secret", common.ReconnectMaxElapsed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cm := NewConnectionManager()
			first, _, _ := cm.AddConnection("a", tc.session, nil)
			first.stats.served.Add(5)
			cm.RemoveConnection("a", first)
			if d, ok := cm.departed[tc.session]; ok {
				d.at = d.at.Add(-tc.age)
				cm.departed[tc.session] = d
			}

			second, _, _ := cm.AddConnection(tc.domain, tc.session2, nil)
			if second.stats == first.stats || second.stats.served.Load() != 0 || second.stats.reconnects.Load() != 0 {
				t.Errorf("stats continued, want fresh ones")
			}
		})
	}
}

// Count is for tests only: the server never needs the number.
func (cm *ConnectionManager) Count() int {
	cm.mu.RLock()
	defer cm.mu.RUnlock()
	return len(cm.connections)
}
