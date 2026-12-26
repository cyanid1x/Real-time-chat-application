package httpapi

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"realtime-chat/backend/internal/auth"
	"realtime-chat/backend/internal/chat"
	"realtime-chat/backend/internal/config"
	"realtime-chat/backend/internal/realtime"
	"realtime-chat/backend/internal/store"
)

func createConversationViaHTTP(t *testing.T, srv *httptest.Server, token string, targetUserID int64) int64 {
	t.Helper()
	req, err := http.NewRequest(
		http.MethodPost,
		srv.URL+"/conversations",
		bytes.NewBufferString(fmt.Sprintf(`{"target_user_id":%d}`, targetUserID)),
	)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("do POST /conversations: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("POST /conversations status=%d body=%s", resp.StatusCode, string(raw))
	}
	var data struct {
		Conversation chat.Conversation `json:"conversation"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&data); err != nil {
		t.Fatalf("decode conversation: %v", err)
	}
	return data.Conversation.ID
}

// readUntilEventType reads frames from ws until an envelope matching wantType arrives.
func readUntilEventType(t *testing.T, ctx context.Context, ws *websocket.Conn, wantType string) []byte {
	t.Helper()
	for {
		_, raw, err := ws.Read(ctx)
		if err != nil {
			t.Fatalf("waiting for %q frame failed: %v", wantType, err)
		}
		var peek struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(raw, &peek); err != nil {
			t.Fatalf("unmarshal frame %s: %v", string(raw), err)
		}
		if peek.Type == wantType {
			return raw
		}
	}
}

func TestDuplicateWebSocketSendReturnsAlreadySavedMessageAfterCommit(t *testing.T) {
	db, handler, _, prefix := setupTestAPIWithHub(t)
	srv := httptest.NewServer(handler)
	defer srv.Close()

	_, aliceToken := registerAndLogin(t, handler, prefix+"dup_alice", "strongPass123")
	bob, bobToken := registerAndLogin(t, handler, prefix+"dup_bob", "strongPass123")

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	aliceWS := dialAuthenticatedWS(t, ctx, srv.URL, testAllowedOrigin, aliceToken)
	defer aliceWS.CloseNow()
	bobWS := dialAuthenticatedWS(t, ctx, srv.URL, testAllowedOrigin, bobToken)
	defer bobWS.CloseNow()

	convID := createConversationViaHTTP(t, srv, aliceToken, bob.ID)

	const dupClientMsgID = "550e8400-e29b-41d4-a716-446655440000"
	sendFrame, _ := json.Marshal(realtime.ClientEnvelope{
		Type:           realtime.TypeMessageSend,
		ConversationID: convID,
		ClientMsgID:    dupClientMsgID,
		Content:        "Send once, retry safely!",
	})

	// 1. First send over WebSocket
	if err := aliceWS.Write(ctx, websocket.MessageText, sendFrame); err != nil {
		t.Fatalf("alice first send failed: %v", err)
	}

	ackRaw1 := readUntilEventType(t, ctx, aliceWS, realtime.TypeMessageAck)
	var ack1 realtime.MessageAckEvent
	if err := json.Unmarshal(ackRaw1, &ack1); err != nil {
		t.Fatalf("unmarshal ack1: %v", err)
	}
	if ack1.Duplicate || ack1.Message.ID == 0 || ack1.Message.Seq != 1 || ack1.ClientMsgID != dupClientMsgID {
		t.Fatalf("unexpected first ack: %+v", ack1)
	}

	// Verify row is durably committed in PostgreSQL at the moment ACK arrived
	var rowCount int
	var lastSeq int64
	if err := db.QueryRow(`SELECT count(*) FROM messages WHERE conversation_id = $1`, convID).Scan(&rowCount); err != nil {
		t.Fatalf("count messages: %v", err)
	}
	if err := db.QueryRow(`SELECT last_seq FROM conversations WHERE id = $1`, convID).Scan(&lastSeq); err != nil {
		t.Fatalf("select last_seq: %v", err)
	}
	if rowCount != 1 || lastSeq != 1 {
		t.Fatalf("expected 1 committed row with last_seq=1 at ACK time, got count=%d last_seq=%d", rowCount, lastSeq)
	}

	// Bob receives the single message.new broadcast
	bobRaw := readUntilEventType(t, ctx, bobWS, realtime.TypeMessageNew)
	var bobNew realtime.MessageNewEvent
	_ = json.Unmarshal(bobRaw, &bobNew)
	if bobNew.Message.ID != ack1.Message.ID || bobNew.Message.Seq != 1 {
		t.Fatalf("bob received unexpected message.new: %+v", bobNew)
	}

	// 2. Duplicate send with the EXACT same client_msg_id
	if err := aliceWS.Write(ctx, websocket.MessageText, sendFrame); err != nil {
		t.Fatalf("alice duplicate send failed: %v", err)
	}

	ackRaw2 := readUntilEventType(t, ctx, aliceWS, realtime.TypeMessageAck)
	var ack2 realtime.MessageAckEvent
	if err := json.Unmarshal(ackRaw2, &ack2); err != nil {
		t.Fatalf("unmarshal ack2: %v", err)
	}
	if !ack2.Duplicate {
		t.Fatalf("expected duplicate=true on second send, got %+v", ack2)
	}
	if ack2.Message.ID != ack1.Message.ID || ack2.Message.Seq != ack1.Message.Seq || ack2.Message.Content != ack1.Message.Content {
		t.Fatalf("expected already-saved message %+v, got %+v", ack1.Message, ack2.Message)
	}

	// Confirm database STILL has 1 message and last_seq=1 (no burned sequence number)
	_ = db.QueryRow(`SELECT count(*) FROM messages WHERE conversation_id = $1`, convID).Scan(&rowCount)
	_ = db.QueryRow(`SELECT last_seq FROM conversations WHERE id = $1`, convID).Scan(&lastSeq)
	if rowCount != 1 || lastSeq != 1 {
		t.Fatalf("expected count=1 and last_seq=1 after duplicate retry, got count=%d last_seq=%d", rowCount, lastSeq)
	}

	// Confirm Bob did NOT receive a duplicate message.new broadcast
	bobQuietCtx, bobQuietCancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer bobQuietCancel()
	if _, _, err := bobWS.Read(bobQuietCtx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected no duplicate push to Bob, got err=%v", err)
	}

	// 3. Next distinct client_msg_id receives contiguous seq = 2
	nextFrame, _ := json.Marshal(realtime.ClientEnvelope{
		Type:           realtime.TypeMessageSend,
		ConversationID: convID,
		ClientMsgID:    "660e8400-e29b-41d4-a716-446655440001",
		Content:        "Second distinct message",
	})
	if err := aliceWS.Write(ctx, websocket.MessageText, nextFrame); err != nil {
		t.Fatalf("alice next send failed: %v", err)
	}
	ackRaw3 := readUntilEventType(t, ctx, aliceWS, realtime.TypeMessageAck)
	var ack3 realtime.MessageAckEvent
	_ = json.Unmarshal(ackRaw3, &ack3)
	if ack3.Duplicate || ack3.Message.Seq != 2 {
		t.Fatalf("expected contiguous seq=2 on next message, got %+v", ack3)
	}
}

func TestDroppedClientReconnectsAndFetchesAfterLastSeqSeen(t *testing.T) {
	_, handler, _, prefix := setupTestAPIWithHub(t)
	srv := httptest.NewServer(handler)
	defer srv.Close()

	_, aliceToken := registerAndLogin(t, handler, prefix+"drop_alice", "strongPass123")
	bob, bobToken := registerAndLogin(t, handler, prefix+"drop_bob", "strongPass123")

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	aliceWS := dialAuthenticatedWS(t, ctx, srv.URL, testAllowedOrigin, aliceToken)
	defer aliceWS.CloseNow()
	bobWS := dialAuthenticatedWS(t, ctx, srv.URL, testAllowedOrigin, bobToken)

	convID := createConversationViaHTTP(t, srv, aliceToken, bob.ID)

	sendWS := func(num int, text string) realtime.MessageAckEvent {
		t.Helper()
		frame, _ := json.Marshal(realtime.ClientEnvelope{
			Type:           realtime.TypeMessageSend,
			ConversationID: convID,
			ClientMsgID:    fmt.Sprintf("770e8400-e29b-41d4-a716-%012d", num),
			Content:        text,
		})
		if err := aliceWS.Write(ctx, websocket.MessageText, frame); err != nil {
			t.Fatalf("sendWS %d: %v", num, err)
		}
		raw := readUntilEventType(t, ctx, aliceWS, realtime.TypeMessageAck)
		var ack realtime.MessageAckEvent
		_ = json.Unmarshal(raw, &ack)
		return ack
	}

	// 1. Alice sends seq 1 and seq 2 while Bob is online
	sendWS(1, "Online message 1")
	sendWS(2, "Online message 2")

	var lastSeenSeq int64
	for range 2 {
		raw := readUntilEventType(t, ctx, bobWS, realtime.TypeMessageNew)
		var evt realtime.MessageNewEvent
		_ = json.Unmarshal(raw, &evt)
		if evt.Message.Seq > lastSeenSeq {
			lastSeenSeq = evt.Message.Seq
		}
	}
	if lastSeenSeq != 2 {
		t.Fatalf("expected Bob lastSeenSeq=2 before drop, got %d", lastSeenSeq)
	}

	// 2. Simulate Bob's connection dropping abruptly
	_ = bobWS.CloseNow()

	// 3. Alice sends seq 3, 4, 5 while Bob is disconnected
	sendWS(3, "Missed message 3")
	sendWS(4, "Missed message 4")
	sendWS(5, "Missed message 5")

	// 4. Bob reconnects and fetches everything after lastSeenSeq (after_seq=2)
	bobReconnectedWS := dialAuthenticatedWS(t, ctx, srv.URL, testAllowedOrigin, bobToken)
	defer bobReconnectedWS.CloseNow()

	catchUpURL := fmt.Sprintf("%s/conversations/%d/messages?after_seq=%d", srv.URL, convID, lastSeenSeq)
	catchUpReq, _ := http.NewRequest(http.MethodGet, catchUpURL, nil)
	catchUpReq.Header.Set("Authorization", "Bearer "+bobToken)
	catchUpResp, err := srv.Client().Do(catchUpReq)
	if err != nil {
		t.Fatalf("GET after_seq failed: %v", err)
	}
	defer catchUpResp.Body.Close()
	if catchUpResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 OK from after_seq catch-up, got %d", catchUpResp.StatusCode)
	}

	var catchUpPayload struct {
		Messages []chat.Message `json:"messages"`
	}
	if err := json.NewDecoder(catchUpResp.Body).Decode(&catchUpPayload); err != nil {
		t.Fatalf("decode catchUpPayload: %v", err)
	}
	if len(catchUpPayload.Messages) != 3 {
		t.Fatalf("expected 3 missed messages (seq 3..5), got %d: %+v", len(catchUpPayload.Messages), catchUpPayload.Messages)
	}
	for i, wantSeq := range []int64{3, 4, 5} {
		if catchUpPayload.Messages[i].Seq != wantSeq {
			t.Fatalf("catch-up message[%d]: want seq=%d, got seq=%d", i, wantSeq, catchUpPayload.Messages[i].Seq)
		}
	}

	// 5. Live messages after reconnect (seq=6) stream normally to Bob's new socket
	sendWS(6, "Live again message 6")
	liveRaw := readUntilEventType(t, ctx, bobReconnectedWS, realtime.TypeMessageNew)
	var liveEvt realtime.MessageNewEvent
	_ = json.Unmarshal(liveRaw, &liveEvt)
	if liveEvt.Message.Seq != 6 || liveEvt.Message.Content != "Live again message 6" {
		t.Fatalf("expected live seq=6 on reconnected socket, got %+v", liveEvt.Message)
	}
}

func TestSlowWebSocketClientEvictedEndToEnd(t *testing.T) {
	dsn, err := config.TestDatabaseURL()
	if err != nil {
		t.Fatalf("TestDatabaseURL: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	db, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	if err := store.Migrate(ctx, db); err != nil {
		_ = db.Close()
		t.Fatalf("store.Migrate: %v", err)
	}

	tokens, _ := auth.NewTokenManager(testAuthSecret, time.Hour)
	chatSvc := chat.NewService(store.NewPostgresStore(db))
	hub := realtime.NewHubWithOptions(slog.New(slog.NewTextHandler(io.Discard, nil)), realtime.HubOptions{
		ClientSendBufferSize: 2,
	})
	handler := NewHandler(Options{
		DB:            db,
		Chat:          chatSvc,
		Tokens:        tokens,
		Hub:           hub,
		AllowedOrigin: testAllowedOrigin,
	})

	prefix := fmt.Sprintf("tslow_%d_", time.Now().UnixNano()%100000000)
	t.Cleanup(func() {
		shutCtx, shutCancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer shutCancel()
		_ = hub.Shutdown(shutCtx)
		cleanupPrefix(t, db, prefix)
		_ = db.Close()
	})

	srv := httptest.NewServer(handler)
	defer srv.Close()

	_, aliceToken := registerAndLogin(t, handler, prefix+"alice", "strongPass123")
	bob, bobToken := registerAndLogin(t, handler, prefix+"bob", "strongPass123")

	aliceWS := dialAuthenticatedWS(t, ctx, srv.URL, testAllowedOrigin, aliceToken)
	defer aliceWS.CloseNow()
	aliceWS.SetReadLimit(1 << 20)

	// Bob opens TWO tabs: one healthy tab that reads, and one stalled tab that never reads!
	bobHealthyWS := dialAuthenticatedWS(t, ctx, srv.URL, testAllowedOrigin, bobToken)
	defer bobHealthyWS.CloseNow()
	bobHealthyWS.SetReadLimit(1 << 20)

	bobSlowWS := dialAuthenticatedWS(t, ctx, srv.URL, testAllowedOrigin, bobToken)
	defer bobSlowWS.CloseNow()
	bobSlowWS.SetReadLimit(1 << 20)

	convID := createConversationViaHTTP(t, srv, aliceToken, bob.ID)

	// Drain Bob's healthy tab concurrently while Bob's slow tab stays completely unread
	const total = 80
	healthyDone := make(chan int, 1)
	go func() {
		got := 0
		for got < total {
			_, raw, err := bobHealthyWS.Read(ctx)
			if err != nil {
				break
			}
			var peek struct {
				Type string `json:"type"`
			}
			if json.Unmarshal(raw, &peek) == nil && peek.Type == realtime.TypeMessageNew {
				got++
			}
		}
		healthyDone <- got
	}()

	// Drain Alice's acks/broadcasts concurrently too
	go func() {
		for {
			if _, _, err := aliceWS.Read(ctx); err != nil {
				return
			}
		}
	}()

	body3800 := strings.Repeat("M", 3800)
	for i := range total {
		frame, _ := json.Marshal(realtime.ClientEnvelope{
			Type:           realtime.TypeMessageSend,
			ConversationID: convID,
			ClientMsgID:    fmt.Sprintf("880e8400-e29b-41d4-a716-%012d", i+1),
			Content:        body3800,
		})
		if err := aliceWS.Write(ctx, websocket.MessageText, frame); err != nil {
			t.Fatalf("alice write %d failed: %v", i+1, err)
		}
	}

	select {
	case count := <-healthyDone:
		if count != total {
			t.Fatalf("expected Bob's healthy tab to receive all %d messages, got %d", total, count)
		}
	case <-ctx.Done():
		t.Fatal("healthy client timed out because slow client blocked delivery")
	}

	// Verify slow socket was closed by the hub
	evicted := false
	slowCheckCtx, slowCheckCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer slowCheckCancel()
	for range total + 5 {
		if _, _, err := bobSlowWS.Read(slowCheckCtx); err != nil {
			evicted = true
			break
		}
	}
	if !evicted {
		var dummy sql.NullInt64
		_ = dummy
		t.Fatal("expected stalled Bob tab to be evicted and closed")
	}
}
