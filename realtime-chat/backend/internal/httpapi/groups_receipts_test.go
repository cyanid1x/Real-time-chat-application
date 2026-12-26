package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/coder/websocket"

	"realtime-chat/backend/internal/chat"
	"realtime-chat/backend/internal/realtime"
)

func TestThreePersonGroupChatMembersChatListAndReadReceipts(t *testing.T) {
	_, handler, _, prefix := setupTestAPIWithHub(t)
	srv := httptest.NewServer(handler)
	defer srv.Close()

	alice, aliceToken := registerAndLogin(t, handler, prefix+"grp_alice", "strongPass123")
	bob, bobToken := registerAndLogin(t, handler, prefix+"grp_bob", "strongPass123")
	charlie, charlieToken := registerAndLogin(t, handler, prefix+"grp_charlie", "strongPass123")
	dave, daveToken := registerAndLogin(t, handler, prefix+"grp_dave", "strongPass123")

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	aliceWS := dialAuthenticatedWS(t, ctx, srv.URL, testAllowedOrigin, aliceToken)
	defer aliceWS.CloseNow()
	bobWS := dialAuthenticatedWS(t, ctx, srv.URL, testAllowedOrigin, bobToken)
	defer bobWS.CloseNow()
	charlieWS := dialAuthenticatedWS(t, ctx, srv.URL, testAllowedOrigin, charlieToken)
	defer charlieWS.CloseNow()
	daveWS := dialAuthenticatedWS(t, ctx, srv.URL, testAllowedOrigin, daveToken)
	defer daveWS.CloseNow()

	doJSON := func(method, path, token, body string) (int, []byte) {
		t.Helper()
		var reader io.Reader
		if body != "" {
			reader = bytes.NewBufferString(body)
		}
		req, err := http.NewRequest(method, srv.URL+path, reader)
		if err != nil {
			t.Fatalf("new req: %v", err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Origin", testAllowedOrigin)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatalf("do %s %s: %v", method, path, err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, raw
	}

	// 1. Create a 3-person group chat (Alice + Bob + Charlie)
	createGroupBody := fmt.Sprintf(
		`{"is_group":true,"name":"Platform Guild","member_ids":[%d,%d]}`,
		bob.ID, charlie.ID,
	)
	status, raw := doJSON(http.MethodPost, "/conversations", aliceToken, createGroupBody)
	if status != http.StatusCreated {
		t.Fatalf("expected 201 Created creating group, got %d: %s", status, string(raw))
	}
	var createResp struct {
		Conversation chat.Conversation `json:"conversation"`
	}
	if err := json.Unmarshal(raw, &createResp); err != nil {
		t.Fatalf("unmarshal group create: %v", err)
	}
	groupConv := createResp.Conversation
	if !groupConv.IsGroup || groupConv.Name != "Platform Guild" || len(groupConv.Members) != 3 {
		t.Fatalf("unexpected group conversation: %+v", groupConv)
	}

	// Bob and Charlie receive conversation.updated on group creation
	_ = readUntilEventType(t, ctx, bobWS, realtime.TypeConversationUpdated)
	_ = readUntilEventType(t, ctx, charlieWS, realtime.TypeConversationUpdated)
	_ = readUntilEventType(t, ctx, aliceWS, realtime.TypeConversationUpdated)

	// 2. Also create a 1:1 direct chat (Alice + Dave) and verify GET /conversations
	// returns BOTH the 3-person group (without duplicate rows!) and the 1:1 direct chat!
	directConvID := createConversationViaHTTP(t, srv, aliceToken, dave.ID)

	status, listRaw := doJSON(http.MethodGet, "/conversations", aliceToken, "")
	if status != http.StatusOK {
		t.Fatalf("GET /conversations failed: %d %s", status, string(listRaw))
	}
	var listResp struct {
		Conversations []chat.Conversation `json:"conversations"`
	}
	if err := json.Unmarshal(listRaw, &listResp); err != nil {
		t.Fatalf("unmarshal list: %v", err)
	}
	if len(listResp.Conversations) != 2 {
		t.Fatalf("expected exactly 2 conversations (1 group + 1 direct, no duplicates), got %d: %+v",
			len(listResp.Conversations), listResp.Conversations)
	}

	var foundGroup, foundDirect bool
	for _, c := range listResp.Conversations {
		if c.ID == groupConv.ID && c.IsGroup && c.Name == "Platform Guild" && len(c.Members) == 3 && c.OtherUser == nil {
			foundGroup = true
		}
		if c.ID == directConvID && !c.IsGroup && c.OtherUser != nil && c.OtherUser.ID == dave.ID && len(c.Members) == 2 {
			foundDirect = true
		}
	}
	if !foundGroup || !foundDirect {
		t.Fatalf("expected both 3-member group and direct chat in list, got: %+v", listResp.Conversations)
	}

	// 3. Alice sends a message in the 3-person group over WebSocket
	sendFrame, _ := json.Marshal(realtime.ClientEnvelope{
		Type:           realtime.TypeMessageSend,
		ConversationID: groupConv.ID,
		ClientMsgID:    "990e8400-e29b-41d4-a716-446655440001",
		Content:        "Who has read the deployment checklist?",
	})
	if err := aliceWS.Write(ctx, websocket.MessageText, sendFrame); err != nil {
		t.Fatalf("alice send group msg: %v", err)
	}
	ackRaw := readUntilEventType(t, ctx, aliceWS, realtime.TypeMessageAck)
	var ack realtime.MessageAckEvent
	_ = json.Unmarshal(ackRaw, &ack)
	if ack.Message.Seq != 1 {
		t.Fatalf("expected seq=1, got %+v", ack)
	}

	// Bob & Charlie receive message.new
	_ = readUntilEventType(t, ctx, bobWS, realtime.TypeMessageNew)
	_ = readUntilEventType(t, ctx, charlieWS, realtime.TypeMessageNew)

	// 4. Bob sends delivered (seq=1), Charlie sends read (seq=1)
	bobDelivFrame, _ := json.Marshal(realtime.ClientEnvelope{
		Type:           realtime.TypeMessageDelivered,
		ConversationID: groupConv.ID,
		Seq:            1,
	})
	if err := bobWS.Write(ctx, websocket.MessageText, bobDelivFrame); err != nil {
		t.Fatalf("bob write delivered: %v", err)
	}

	recRaw1 := readUntilEventType(t, ctx, aliceWS, realtime.TypeReceiptUpdated)
	var rec1 realtime.ReceiptUpdatedEvent
	_ = json.Unmarshal(recRaw1, &rec1)
	if rec1.UserID != bob.ID || rec1.LastDeliveredSeq != 1 || rec1.LastReadSeq != 0 {
		t.Fatalf("expected Bob delivered=1 read=0, got %+v", rec1)
	}

	charlieReadFrame, _ := json.Marshal(realtime.ClientEnvelope{
		Type:           realtime.TypeMessageRead,
		ConversationID: groupConv.ID,
		Seq:            1,
	})
	if err := charlieWS.Write(ctx, websocket.MessageText, charlieReadFrame); err != nil {
		t.Fatalf("charlie write read: %v", err)
	}

	recRaw2 := readUntilEventType(t, ctx, aliceWS, realtime.TypeReceiptUpdated)
	var rec2 realtime.ReceiptUpdatedEvent
	_ = json.Unmarshal(recRaw2, &rec2)
	if rec2.UserID != charlie.ID || rec2.Username != charlie.Username || rec2.LastDeliveredSeq != 1 || rec2.LastReadSeq != 1 {
		t.Fatalf("expected Charlie delivered=1 read=1, got %+v", rec2)
	}

	// Inspect group state via GET /conversations/{id}: shows Charlie read #1, Bob delivered #1 (read #0), Alice read #1
	status, openRaw := doJSON(http.MethodGet, fmt.Sprintf("/conversations/%d", groupConv.ID), aliceToken, "")
	if status != http.StatusOK {
		t.Fatalf("GET /conversations/%d failed: %d %s", groupConv.ID, status, string(openRaw))
	}
	var openResp struct {
		Conversation chat.Conversation `json:"conversation"`
		Messages     []chat.Message    `json:"messages"`
	}
	_ = json.Unmarshal(openRaw, &openResp)

	memberMap := make(map[int64]chat.ConversationMember)
	for _, m := range openResp.Conversation.Members {
		memberMap[m.UserID] = m
	}
	if memberMap[alice.ID].LastReadSeq != 1 {
		t.Fatalf("expected sender Alice LastReadSeq=1, got %+v", memberMap[alice.ID])
	}
	if memberMap[charlie.ID].LastReadSeq != 1 || memberMap[charlie.ID].LastDeliveredSeq != 1 {
		t.Fatalf("expected Charlie read=1 delivered=1, got %+v", memberMap[charlie.ID])
	}
	if memberMap[bob.ID].LastDeliveredSeq != 1 || memberMap[bob.ID].LastReadSeq != 0 {
		t.Fatalf("expected Bob delivered=1 read=0, got %+v", memberMap[bob.ID])
	}

	// Bob now reads seq=1 (clamped safely even if client sends seq=999!)
	bobReadFrame, _ := json.Marshal(realtime.ClientEnvelope{
		Type:           realtime.TypeMessageRead,
		ConversationID: groupConv.ID,
		Seq:            999,
	})
	if err := bobWS.Write(ctx, websocket.MessageText, bobReadFrame); err != nil {
		t.Fatalf("bob write read: %v", err)
	}
	recRaw3 := readUntilEventType(t, ctx, aliceWS, realtime.TypeReceiptUpdated)
	var rec3 realtime.ReceiptUpdatedEvent
	_ = json.Unmarshal(recRaw3, &rec3)
	if rec3.UserID != bob.ID || rec3.LastReadSeq != 1 || rec3.LastDeliveredSeq != 1 {
		t.Fatalf("expected Bob clamped read=1 delivered=1, got %+v", rec3)
	}

	// 5. Add Dave to the group, verify 4 members, then remove Dave and verify 403 Forbidden
	addPath := fmt.Sprintf("/conversations/%d/members", groupConv.ID)
	status, addRaw := doJSON(http.MethodPost, addPath, aliceToken, fmt.Sprintf(`{"username":%q}`, dave.Username))
	if status != http.StatusOK {
		t.Fatalf("add group member failed: %d %s", status, string(addRaw))
	}
	var memberMutResp struct {
		Conversation chat.Conversation `json:"conversation"`
	}
	_ = json.Unmarshal(addRaw, &memberMutResp)
	if len(memberMutResp.Conversation.Members) != 4 {
		t.Fatalf("expected 4 group members after adding Dave, got %d", len(memberMutResp.Conversation.Members))
	}

	// Dave receives conversation.updated and can read group messages
	_ = readUntilEventType(t, ctx, daveWS, realtime.TypeConversationUpdated)
	status, _ = doJSON(http.MethodGet, fmt.Sprintf("/conversations/%d/messages", groupConv.ID), daveToken, "")
	if status != http.StatusOK {
		t.Fatalf("expected added member Dave to access group messages (200), got %d", status)
	}

	// Remove Dave from the group
	delPath := fmt.Sprintf("/conversations/%d/members/%d", groupConv.ID, dave.ID)
	status, delRaw := doJSON(http.MethodDelete, delPath, aliceToken, "")
	if status != http.StatusOK {
		t.Fatalf("remove group member failed: %d %s", status, string(delRaw))
	}
	_ = json.Unmarshal(delRaw, &memberMutResp)
	if len(memberMutResp.Conversation.Members) != 3 {
		t.Fatalf("expected 3 group members after removing Dave, got %d", len(memberMutResp.Conversation.Members))
	}

	// Dave receives conversation.removed and can no longer access group messages (403)
	removedRaw := readUntilEventType(t, ctx, daveWS, realtime.TypeConversationRemoved)
	var removedEvt realtime.ConversationRemovedEvent
	_ = json.Unmarshal(removedRaw, &removedEvt)
	if removedEvt.ConversationID != groupConv.ID || removedEvt.RemovedUserID != dave.ID {
		t.Fatalf("unexpected conversation.removed event: %+v", removedEvt)
	}

	status, _ = doJSON(http.MethodGet, fmt.Sprintf("/conversations/%d/messages", groupConv.ID), daveToken, "")
	if status != http.StatusForbidden {
		t.Fatalf("expected removed member Dave to get 403 Forbidden, got %d", status)
	}

	// Removed member Dave attempting to send a WebSocket message to the group gets message.error
	daveSendFrame, _ := json.Marshal(realtime.ClientEnvelope{
		Type:           realtime.TypeMessageSend,
		ConversationID: groupConv.ID,
		ClientMsgID:    "990e8400-e29b-41d4-a716-446655440099",
		Content:        "Sneaky post-removal message",
	})
	if err := daveWS.Write(ctx, websocket.MessageText, daveSendFrame); err != nil {
		t.Fatalf("dave write ws: %v", err)
	}
	daveErrRaw := readUntilEventType(t, ctx, daveWS, realtime.TypeMessageError)
	var daveErrEvt realtime.MessageErrorEvent
	_ = json.Unmarshal(daveErrRaw, &daveErrEvt)
	if daveErrEvt.ClientMsgID != "990e8400-e29b-41d4-a716-446655440099" {
		t.Fatalf("expected message.error for removed member Dave, got %+v", daveErrEvt)
	}

	// Direct 1:1 conversations reject adding/removing members with 400 Bad Request
	status, _ = doJSON(http.MethodPost, fmt.Sprintf("/conversations/%d/members", directConvID), aliceToken, fmt.Sprintf(`{"user_id":%d}`, charlie.ID))
	if status != http.StatusBadRequest {
		t.Fatalf("expected 400 adding member to direct conversation, got %d", status)
	}
}
