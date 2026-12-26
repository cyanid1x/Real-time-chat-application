package realtime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestHubFanOutAndGracefulShutdownClosesOpenSockets(t *testing.T) {
	hub := NewHub(nil)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
			InsecureSkipVerify: true,
		})
		if err != nil {
			return
		}
		var uid int64 = 10
		if r.URL.Query().Get("uid") == "20" {
			uid = 20
		}
		_ = hub.AttachAuthenticated(conn, uid)
	}))
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	c1, _, err := websocket.Dial(ctx, wsURL+"?uid=10", nil)
	if err != nil {
		t.Fatalf("dial c1: %v", err)
	}
	defer c1.CloseNow()

	c2, _, err := websocket.Dial(ctx, wsURL+"?uid=20", nil)
	if err != nil {
		t.Fatalf("dial c2: %v", err)
	}
	defer c2.CloseNow()

	for _, c := range []*websocket.Conn{c1, c2} {
		_, data, err := c.Read(ctx)
		if err != nil {
			t.Fatalf("read auth_ok: %v", err)
		}
		var ack AuthOKEvent
		if err := json.Unmarshal(data, &ack); err != nil || ack.Type != TypeAuthOK {
			t.Fatalf("unexpected auth ack: %s (err=%v)", string(data), err)
		}
	}

	hub.BroadcastJSON([]int64{20}, map[string]string{"type": "ping_test", "hello": "world"})
	_, msgBytes, err := c2.Read(ctx)
	if err != nil {
		t.Fatalf("c2 read broadcast: %v", err)
	}
	if !strings.Contains(string(msgBytes), `"hello":"world"`) {
		t.Fatalf("unexpected broadcast payload: %s", string(msgBytes))
	}

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer shutdownCancel()
	if err := hub.Shutdown(shutdownCtx); err != nil {
		t.Fatalf("hub.Shutdown failed: %v", err)
	}
	// Calling Shutdown a second time must be completely idempotent.
	if err := hub.Shutdown(shutdownCtx); err != nil {
		t.Fatalf("second hub.Shutdown failed: %v", err)
	}

	_, _, err = c1.Read(ctx)
	if err == nil {
		t.Fatal("expected c1.Read to return close error after hub.Shutdown")
	}
	if status := websocket.CloseStatus(err); status != websocket.StatusGoingAway && !errors.Is(err, context.Canceled) {
		t.Fatalf("expected StatusGoingAway (1001), got status=%v err=%v", status, err)
	}
}

func TestSlowClientEvictedWithoutBlockingFastClient(t *testing.T) {
	hub := NewHubWithOptions(nil, HubOptions{ClientSendBufferSize: 16})
	defer func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = hub.Shutdown(shutCtx)
	}()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
			InsecureSkipVerify: true,
		})
		if err != nil {
			return
		}
		var uid int64 = 1
		if r.URL.Query().Get("role") == "slow" {
			uid = 2
		}
		_ = hub.AttachAuthenticated(conn, uid)
	}))
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	fastConn, _, err := websocket.Dial(ctx, wsURL+"?role=fast", nil)
	if err != nil {
		t.Fatalf("dial fastConn: %v", err)
	}
	defer fastConn.CloseNow()
	fastConn.SetReadLimit(1 << 20)

	slowConn, _, err := websocket.Dial(ctx, wsURL+"?role=slow", nil)
	if err != nil {
		t.Fatalf("dial slowConn: %v", err)
	}
	defer slowConn.CloseNow()

	// Read initial auth_ok on fastConn; leave slowConn completely unread!
	if _, _, err := fastConn.Read(ctx); err != nil {
		t.Fatalf("fastConn auth_ok: %v", err)
	}

	// Drain fastConn concurrently while streaming 64 KB payloads (~500 msgs/sec):
	// fastConn drains continuously, whereas slowConn never reads so its TCP window
	// and 16-slot send buffer fill up and trigger hub eviction.
	const totalMsgs = 80
	fastReceived := make(chan int, 1)
	go func() {
		count := 0
		for count < totalMsgs {
			if _, _, err := fastConn.Read(ctx); err != nil {
				break
			}
			count++
		}
		fastReceived <- count
	}()

	largeBlob := string(bytes.Repeat([]byte("X"), 64*1024))
	for i := range totalMsgs {
		hub.BroadcastJSON([]int64{1, 2}, map[string]any{
			"type": "flood",
			"seq":  i + 1,
			"blob": largeBlob,
		})
		time.Sleep(time.Millisecond)
	}

	select {
	case got := <-fastReceived:
		if got != totalMsgs {
			t.Fatalf("expected fast client to receive all %d messages, got %d", totalMsgs, got)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for fast client while slow client was stalled")
	}

	// Confirm slowConn was evicted and closed by the server
	slowConn.SetReadLimit(1 << 20)
	evicted := false
	readDeadlineCtx, cancelSlow := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancelSlow()
	for range totalMsgs + 5 {
		if _, _, err := slowConn.Read(readDeadlineCtx); err != nil {
			evicted = true
			break
		}
	}
	if !evicted {
		t.Fatal("expected slow client connection to be evicted and closed by hub")
	}
}
