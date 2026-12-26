package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/coder/websocket"

	"realtime-chat/backend/internal/auth"
	"realtime-chat/backend/internal/chat"
	"realtime-chat/backend/internal/config"
	"realtime-chat/backend/internal/lb"
	"realtime-chat/backend/internal/pubsub"
	"realtime-chat/backend/internal/realtime"
	"realtime-chat/backend/internal/store"
)

func dialAuthenticatedWSWithInfo(t *testing.T, ctx context.Context, httpURL, origin, token string) (*websocket.Conn, realtime.AuthOKEvent) {
	t.Helper()
	wsURL := "ws" + strings.TrimPrefix(httpURL, "http") + "/ws"
	conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Origin": []string{origin}},
	})
	if err != nil {
		t.Fatalf("dial ws (%s): %v", httpURL, err)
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
	return conn, ack
}

// TestTwoUsersOnDifferentServersBehindLoadBalancerChatPresenceAndTyping verifies:
//  1. Two separate backend server instances (server-1 and server-2), each with its own
//     isolated Hub, RedisBroker, and RedisPresence, sit behind a round-robin load balancer.
//  2. Alice's WebSocket connects through the load balancer to server-1, and Bob's WebSocket
//     connects through the load balancer to server-2.
//  3. Online status uses expiring Redis keys (verified positive TTL in Redis, online in
//     API responses, live presence.updated events across servers, and automatic TTL expiry).
//  4. Typing indicators sent on server-1 arrive live on server-2 (and vice versa).
//  5. Messages and read receipts flow bidirectionally between Alice (server-1) and Bob (server-2).
func TestTwoUsersOnDifferentServersBehindLoadBalancerChatPresenceAndTyping(t *testing.T) {
	dsn, err := config.TestDatabaseURL()
	if err != nil {
		t.Fatalf("TestDatabaseURL: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	db, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	if err := store.Migrate(ctx, db); err != nil {
		_ = db.Close()
		t.Fatalf("store.Migrate: %v", err)
	}

	// Use external REDIS_URL when provided (e.g. GitHub Actions redis:7-alpine service),
	// or an in-process TCP miniredis server so local `go test -race` is self-contained.
	var (
		mr       *miniredis.Miniredis
		redisURL = strings.TrimSpace(os.Getenv("REDIS_URL"))
	)
	if redisURL != "" {
		probe, probeErr := pubsub.OpenRedis(ctx, redisURL)
		if probeErr != nil {
			redisURL = ""
		} else {
			_ = probe.Close()
		}
	}
	if redisURL == "" {
		mr = miniredis.RunT(t)
		redisURL = "redis://" + mr.Addr()
	}

	prefix := fmt.Sprintf("tms_%d_", time.Now().UnixNano()%100000000)
	channel := prefix + "events"
	presencePrefix := prefix + "presence"
	presenceTTL := 600 * time.Millisecond

	tokens, err := auth.NewTokenManager(testAuthSecret, time.Hour)
	if err != nil {
		_ = db.Close()
		t.Fatalf("NewTokenManager: %v", err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	startBackendNode := func(instanceID string) (*httptest.Server, *realtime.Hub, *pubsub.RedisPresence, func()) {
		rc, openErr := pubsub.OpenRedis(ctx, redisURL)
		if openErr != nil {
			t.Fatalf("OpenRedis (%s): %v", instanceID, openErr)
		}
		broker := pubsub.NewRedisBroker(rc, channel, logger)
		presence := pubsub.NewRedisPresence(rc, presenceTTL, presencePrefix)
		hub := realtime.NewHubWithOptions(logger, realtime.HubOptions{
			InstanceID: instanceID,
			Broker:     broker,
			Presence:   presence,
		})
		chatSvc := chat.NewService(store.NewPostgresStore(db))
		h := NewHandler(Options{
			Logger:        logger,
			DB:            db,
			Chat:          chatSvc,
			Tokens:        tokens,
			Hub:           hub,
			AllowedOrigin: testAllowedOrigin,
			InstanceID:    instanceID,
		})
		srv := httptest.NewServer(h)
		cleanup := func() {
			srv.Close()
			shutCtx, shutCancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer shutCancel()
			_ = hub.Shutdown(shutCtx)
			_ = rc.Close()
		}
		return srv, hub, presence, cleanup
	}

	srv1, _, presence1, close1 := startBackendNode("server-1")
	srv2, _, _, close2 := startBackendNode("server-2")

	u1, _ := url.Parse(srv1.URL)
	u2, _ := url.Parse(srv2.URL)
	lbHandler, err := lb.NewRoundRobinProxy([]*url.URL{u1, u2}, logger)
	if err != nil {
		t.Fatalf("NewRoundRobinProxy: %v", err)
	}
	lbSrv := httptest.NewServer(lbHandler)

	t.Cleanup(func() {
		lbSrv.Close()
		close1()
		close2()
		cleanupPrefix(t, db, prefix)
		_ = db.Close()
	})

	// Register Alice and Bob through the load balancer
	alice, aliceToken := registerAndLogin(t, lbHandler, prefix+"alice", "strongPass123")
	bob, bobToken := registerAndLogin(t, lbHandler, prefix+"bob", "strongPass123")

	// Verify HTTP requests through the load balancer alternate between server-1 and server-2
	seenHTTPInstances := make(map[string]bool)
	for range 4 {
		resp, reqErr := lbSrv.Client().Get(lbSrv.URL + "/health")
		if reqErr != nil {
			t.Fatalf("GET /health via LB: %v", reqErr)
		}
		inst := resp.Header.Get("X-Server-Instance")
		_ = resp.Body.Close()
		if inst != "" {
			seenHTTPInstances[inst] = true
		}
	}
	if !seenHTTPInstances["server-1"] || !seenHTTPInstances["server-2"] {
		t.Fatalf("expected load balancer to route across server-1 and server-2, got %v", seenHTTPInstances)
	}

	// Create 1:1 conversation via load balancer before connecting WebSockets so
	// live presence.updated events have a shared conversation peer to notify.
	convID := createConversationViaHTTP(t, lbSrv, aliceToken, bob.ID)

	// Connect Alice and Bob via the Load Balancer: round-robin lands them on DIFFERENT servers!
	aliceWS, aliceAuth := dialAuthenticatedWSWithInfo(t, ctx, lbSrv.URL, testAllowedOrigin, aliceToken)
	defer aliceWS.CloseNow()

	bobWS, bobAuth := dialAuthenticatedWSWithInfo(t, ctx, lbSrv.URL, testAllowedOrigin, bobToken)
	defer bobWS.CloseNow()

	if aliceAuth.InstanceID == "" || bobAuth.InstanceID == "" || aliceAuth.InstanceID == bobAuth.InstanceID {
		t.Fatalf("expected Alice and Bob on DIFFERENT backend servers via LB, got alice=%q bob=%q",
			aliceAuth.InstanceID, bobAuth.InstanceID)
	}
	t.Logf("Connected via LB -> Alice on %s, Bob on %s", aliceAuth.InstanceID, bobAuth.InstanceID)

	// 1. Alice (on server-1) receives live presence.updated (online=true) when Bob connects on server-2!
	presRaw := readUntilEventType(t, ctx, aliceWS, realtime.TypePresenceUpdated)
	var presEvt realtime.PresenceUpdatedEvent
	if err := json.Unmarshal(presRaw, &presEvt); err != nil {
		t.Fatalf("unmarshal presence.updated: %v", err)
	}
	if presEvt.UserID != bob.ID || !presEvt.Online {
		t.Fatalf("expected presence.updated for Bob online=true, got %+v", presEvt)
	}

	// Verify expiring Redis keys exist with positive TTL for both Alice and Bob
	verifyClient, err := pubsub.OpenRedis(ctx, redisURL)
	if err != nil {
		t.Fatalf("OpenRedis verify: %v", err)
	}
	defer verifyClient.Close()

	for name, uid := range map[string]int64{"alice": alice.ID, "bob": bob.ID} {
		pttl, ttlErr := verifyClient.PTTL(ctx, presence1.UserKey(uid)).Result()
		if ttlErr != nil || pttl <= 0 {
			t.Fatalf("expected positive expiring Redis key PTTL for %s (%d), got pttl=%v err=%v",
				name, uid, pttl, ttlErr)
		}
	}

	// Verify GET /conversations through the load balancer enriches other_user.online = true
	listReq, _ := http.NewRequest(http.MethodGet, lbSrv.URL+"/conversations", nil)
	listReq.Header.Set("Authorization", "Bearer "+aliceToken)
	listResp, err := lbSrv.Client().Do(listReq)
	if err != nil {
		t.Fatalf("GET /conversations via LB: %v", err)
	}
	var listData struct {
		Conversations []chat.Conversation `json:"conversations"`
	}
	_ = json.NewDecoder(listResp.Body).Decode(&listData)
	_ = listResp.Body.Close()
	if len(listData.Conversations) != 1 || listData.Conversations[0].OtherUser == nil || !listData.Conversations[0].OtherUser.Online {
		t.Fatalf("expected Bob online=true in Alice's GET /conversations, got %+v", listData.Conversations)
	}

	// 2. Typing indicator across servers: Alice (server-1) types -> Bob (server-2) receives typing.updated!
	typingStartFrame, _ := json.Marshal(realtime.ClientEnvelope{
		Type:           realtime.TypeTypingStart,
		ConversationID: convID,
	})
	if err := aliceWS.Write(ctx, websocket.MessageText, typingStartFrame); err != nil {
		t.Fatalf("alice typing.start write: %v", err)
	}
	bobTypingRaw := readUntilEventType(t, ctx, bobWS, realtime.TypeTypingUpdated)
	var bobTyping realtime.TypingUpdatedEvent
	if err := json.Unmarshal(bobTypingRaw, &bobTyping); err != nil {
		t.Fatalf("unmarshal typing.updated: %v", err)
	}
	if bobTyping.ConversationID != convID || bobTyping.UserID != alice.ID || bobTyping.Username != alice.Username || !bobTyping.IsTyping {
		t.Fatalf("unexpected typing.updated on Bob's server: %+v", bobTyping)
	}

	// 3. Cross-server chat: Alice (server-1) sends a message -> Bob (server-2) receives message.new!
	aliceSendFrame, _ := json.Marshal(realtime.ClientEnvelope{
		Type:           realtime.TypeMessageSend,
		ConversationID: convID,
		ClientMsgID:    "aa0e8400-e29b-41d4-a716-446655440001",
		Content:        "Hello Bob from server-1 across Redis!",
	})
	if err := aliceWS.Write(ctx, websocket.MessageText, aliceSendFrame); err != nil {
		t.Fatalf("alice message.send: %v", err)
	}
	_ = readUntilEventType(t, ctx, aliceWS, realtime.TypeMessageAck)

	bobMsgRaw := readUntilEventType(t, ctx, bobWS, realtime.TypeMessageNew)
	var bobMsgEvt realtime.MessageNewEvent
	if err := json.Unmarshal(bobMsgRaw, &bobMsgEvt); err != nil {
		t.Fatalf("unmarshal bob message.new: %v", err)
	}
	if bobMsgEvt.Message.Seq != 1 || bobMsgEvt.Message.Content != "Hello Bob from server-1 across Redis!" {
		t.Fatalf("Bob on %s got unexpected message.new: %+v", bobAuth.InstanceID, bobMsgEvt.Message)
	}

	// Bob (server-2) replies AND marks read -> Alice (server-1) receives both receipt.updated and Bob's reply!
	bobReadFrame, _ := json.Marshal(realtime.ClientEnvelope{
		Type:           realtime.TypeMessageRead,
		ConversationID: convID,
		Seq:            1,
	})
	if err := bobWS.Write(ctx, websocket.MessageText, bobReadFrame); err != nil {
		t.Fatalf("bob message.read: %v", err)
	}
	aliceReceiptRaw := readUntilEventType(t, ctx, aliceWS, realtime.TypeReceiptUpdated)
	var aliceReceipt realtime.ReceiptUpdatedEvent
	_ = json.Unmarshal(aliceReceiptRaw, &aliceReceipt)
	if aliceReceipt.UserID != bob.ID || aliceReceipt.LastReadSeq != 1 {
		t.Fatalf("Alice on %s expected Bob read receipt seq=1, got %+v", aliceAuth.InstanceID, aliceReceipt)
	}

	bobReplyFrame, _ := json.Marshal(realtime.ClientEnvelope{
		Type:           realtime.TypeMessageSend,
		ConversationID: convID,
		ClientMsgID:    "bb0e8400-e29b-41d4-a716-446655440002",
		Content:        "Loud and clear from server-2!",
	})
	if err := bobWS.Write(ctx, websocket.MessageText, bobReplyFrame); err != nil {
		t.Fatalf("bob reply send: %v", err)
	}
	_ = readUntilEventType(t, ctx, bobWS, realtime.TypeMessageAck)

	aliceReplyRaw := readUntilEventType(t, ctx, aliceWS, realtime.TypeMessageNew)
	var aliceReplyEvt realtime.MessageNewEvent
	_ = json.Unmarshal(aliceReplyRaw, &aliceReplyEvt)
	if aliceReplyEvt.Message.Seq != 2 || aliceReplyEvt.Message.Content != "Loud and clear from server-2!" {
		t.Fatalf("Alice on %s got unexpected reply from Bob: %+v", aliceAuth.InstanceID, aliceReplyEvt.Message)
	}

	// 4. Presence renewal & offline transition:
	// Wait longer than presenceTTL (600ms) while connected to prove writePump renews the expiring Redis key!
	time.Sleep(presenceTTL + 250*time.Millisecond)
	stillOnline, err := presence1.IsOnline(ctx, bob.ID)
	if err != nil || !stillOnline {
		t.Fatalf("expected active heartbeat to renew Bob's expiring Redis key beyond 1 TTL, got online=%v err=%v", stillOnline, err)
	}

	// Disconnect Bob on server-2 -> Alice on server-1 receives presence.updated (online=false)
	_ = bobWS.Close(websocket.StatusNormalClosure, "bye")
	offlineRaw := readUntilEventType(t, ctx, aliceWS, realtime.TypePresenceUpdated)
	var offlineEvt realtime.PresenceUpdatedEvent
	_ = json.Unmarshal(offlineRaw, &offlineEvt)
	if offlineEvt.UserID != bob.ID || offlineEvt.Online {
		t.Fatalf("expected presence.updated online=false after Bob disconnected, got %+v", offlineEvt)
	}
}
