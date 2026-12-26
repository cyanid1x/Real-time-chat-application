package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"realtime-chat/backend/internal/chat"
	"realtime-chat/backend/internal/realtime"
)

func dialAuthenticatedWS(t *testing.T, ctx context.Context, httpURL, origin, token string) *websocket.Conn {
	t.Helper()
	wsURL := "ws" + strings.TrimPrefix(httpURL, "http") + "/ws"
	conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Origin": []string{origin}},
	})
	if err != nil {
		t.Fatalf("dial ws (%s): %v", origin, err)
	}

	authFrame, _ := json.Marshal(realtime.ClientEnvelope{
		Type:  realtime.TypeAuth,
		Token: token,
	})
	if err := conn.Write(ctx, websocket.MessageText, authFrame); err != nil {
		_ = conn.CloseNow()
		t.Fatalf("write auth frame: %v", err)
	}

	_, raw, err := conn.Read(ctx)
	if err != nil {
		_ = conn.CloseNow()
		t.Fatalf("read auth_ok frame: %v", err)
	}
	var ack realtime.AuthOKEvent
	if err := json.Unmarshal(raw, &ack); err != nil || ack.Type != realtime.TypeAuthOK {
		_ = conn.CloseNow()
		t.Fatalf("expected auth_ok, got %s (err=%v)", string(raw), err)
	}
	return conn
}

func TestWebSocketOriginCheckAndFirstMessageAuth(t *testing.T) {
	_, handler, _, prefix := setupTestAPIWithHub(t)
	srv := httptest.NewServer(handler)
	defer srv.Close()

	_, aliceToken := registerAndLogin(t, handler, prefix+"ws_alice", "strongPass123")
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws"

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// 1. Disallowed origin must be rejected during WebSocket handshake.
	evilConn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Origin": []string{"https://evil.example.com"}},
	})
	if err == nil {
		_ = evilConn.CloseNow()
		t.Fatal("expected WebSocket dial from evil origin to be rejected")
	}

	// 2. Allowed origin connects, but invalid token in first auth frame closes with 1008 Policy Violation.
	badAuthConn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Origin": []string{testAllowedOrigin}},
	})
	if err != nil {
		t.Fatalf("dial from allowed origin failed: %v", err)
	}
	defer badAuthConn.CloseNow()

	if err := badAuthConn.Write(ctx, websocket.MessageText, []byte(`{"type":"auth","token":"invalid-token"}`)); err != nil {
		t.Fatalf("write invalid auth: %v", err)
	}
	_, _, readErr := badAuthConn.Read(ctx)
	if status := websocket.CloseStatus(readErr); status != websocket.StatusPolicyViolation {
		t.Fatalf("expected StatusPolicyViolation (1008) for invalid token, got status=%v err=%v", status, readErr)
	}

	// 3. Valid first auth message succeeds and receives auth_ok.
	goodConn := dialAuthenticatedWS(t, ctx, srv.URL, testAllowedOrigin, aliceToken)
	defer goodConn.CloseNow()
}

func TestPOSTMessagePushesToMembersOverWebSocketAndExcludesNonMembers(t *testing.T) {
	_, handler, _, prefix := setupTestAPIWithHub(t)
	srv := httptest.NewServer(handler)
	defer srv.Close()

	alice, aliceToken := registerAndLogin(t, handler, prefix+"push_alice", "strongPass123")
	bob, bobToken := registerAndLogin(t, handler, prefix+"push_bob", "strongPass123")
	_, eveToken := registerAndLogin(t, handler, prefix+"push_eve", "strongPass123")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	aliceWS := dialAuthenticatedWS(t, ctx, srv.URL, testAllowedOrigin, aliceToken)
	defer aliceWS.CloseNow()
	bobWS := dialAuthenticatedWS(t, ctx, srv.URL, testAllowedOrigin, bobToken)
	defer bobWS.CloseNow()
	eveWS := dialAuthenticatedWS(t, ctx, srv.URL, testAllowedOrigin, eveToken)
	defer eveWS.CloseNow()

	// Alice opens a 1:1 conversation with Bob
	convReq, _ := http.NewRequest(
		http.MethodPost,
		srv.URL+"/conversations",
		bytes.NewBufferString(fmt.Sprintf(`{"target_user_id":%d}`, bob.ID)),
	)
	convReq.Header.Set("Authorization", "Bearer "+aliceToken)
	convReq.Header.Set("Content-Type", "application/json")
	convResp, err := srv.Client().Do(convReq)
	if err != nil {
		t.Fatalf("create conversation: %v", err)
	}
	var convData struct {
		Conversation chat.Conversation `json:"conversation"`
	}
	_ = json.NewDecoder(convResp.Body).Decode(&convData)
	convResp.Body.Close()

	// Alice sends a message via HTTP POST
	msgReq, _ := http.NewRequest(
		http.MethodPost,
		fmt.Sprintf("%s/conversations/%d/messages", srv.URL, convData.Conversation.ID),
		bytes.NewBufferString(`{"content":"Instant delivery over WebSocket!"}`),
	)
	msgReq.Header.Set("Authorization", "Bearer "+aliceToken)
	msgReq.Header.Set("Content-Type", "application/json")
	msgResp, err := srv.Client().Do(msgReq)
	if err != nil {
		t.Fatalf("send message: %v", err)
	}
	msgResp.Body.Close()
	if msgResp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 Created, got %d", msgResp.StatusCode)
	}

	// Both Bob and Alice receive the message.new event with conversation & participants
	for name, ws := range map[string]*websocket.Conn{"bob": bobWS, "alice": aliceWS} {
		_, raw, err := ws.Read(ctx)
		if err != nil {
			t.Fatalf("%s failed reading message.new: %v", name, err)
		}
		var evt realtime.MessageNewEvent
		if err := json.Unmarshal(raw, &evt); err != nil {
			t.Fatalf("%s unmarshal event: %v", name, err)
		}
		if evt.Type != realtime.TypeMessageNew ||
			evt.Message.Content != "Instant delivery over WebSocket!" ||
			evt.Message.SenderID != alice.ID ||
			evt.Conversation.ID != convData.Conversation.ID ||
			len(evt.Participants) != 2 {
			t.Fatalf("%s received unexpected event: %+v", name, evt)
		}
	}

	// Eve (non-member) must NOT receive the message
	eveCtx, eveCancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer eveCancel()
	if _, _, err := eveWS.Read(eveCtx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected Eve to receive nothing (DeadlineExceeded), got err=%v", err)
	}
}

func TestShutdownClosesOpenWebSocketsAlongsideHTTPServer(t *testing.T) {
	_, handler, hub, prefix := setupTestAPIWithHub(t)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	httpSrv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
	}
	go func() {
		_ = httpSrv.Serve(ln)
	}()
	defer httpSrv.Close()

	baseURL := "http://" + ln.Addr().String()
	_, token := registerAndLogin(t, handler, prefix+"shut_user", "strongPass123")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	ws := dialAuthenticatedWS(t, ctx, baseURL, testAllowedOrigin, token)
	defer ws.CloseNow()

	// Shutdown hub + http.Server just like cmd/server/main.go
	shutCtx, shutCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer shutCancel()

	if err := hub.Shutdown(shutCtx); err != nil {
		t.Fatalf("hub.Shutdown failed: %v", err)
	}
	if err := httpSrv.Shutdown(shutCtx); err != nil {
		t.Fatalf("httpSrv.Shutdown failed: %v", err)
	}

	// Client immediately observes close frame (StatusGoingAway) instead of hanging open
	_, _, readErr := ws.Read(ctx)
	if readErr == nil {
		t.Fatal("expected open WebSocket to be closed on server shutdown")
	}
	if status := websocket.CloseStatus(readErr); status != websocket.StatusGoingAway {
		t.Fatalf("expected StatusGoingAway (1001), got status=%v err=%v", status, readErr)
	}
}

func TestBuildWSOriginPatterns(t *testing.T) {
	devPatterns := buildWSOriginPatterns("http://localhost:5173")
	if len(devPatterns) != 1 || devPatterns[0] != "localhost:5173" {
		t.Fatalf("expected [\"localhost:5173\"] for local dev, got %v", devPatterns)
	}

	prodPatterns := buildWSOriginPatterns("https://chat.example.com")
	if len(prodPatterns) != 1 || prodPatterns[0] != "https://chat.example.com" {
		t.Fatalf("expected [\"https://chat.example.com\"] for prod, got %v", prodPatterns)
	}
}
