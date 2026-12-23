package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestOneToOneConversationsAndMessages(t *testing.T) {
	db, err := connectDB()
	if err != nil {
		t.Fatalf("connectDB() failed: %v", err)
	}
	defer db.Close()

	prefix := fmt.Sprintf("tconv_%d_", time.Now().UnixNano()%1000000)
	defer cleanupTestUsers(t, prefix)

	router := newRouter()
	alice, aliceToken := registerAndLoginTestUser(t, router, prefix+"alice", "convPass123")
	bob, bobToken := registerAndLoginTestUser(t, router, prefix+"bob", "convPass123")
	_, eveToken := registerAndLoginTestUser(t, router, prefix+"eve", "convPass123")

	// 1. Cannot create conversation with oneself
	selfReq := httptest.NewRequest(http.MethodPost, "/conversations", bytes.NewBufferString(fmt.Sprintf(`{"target_user_id":%d}`, alice.ID)))
	selfReq.Header.Set("Authorization", "Bearer "+aliceToken)
	selfRec := httptest.NewRecorder()
	router.ServeHTTP(selfRec, selfReq)
	if selfRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 Bad Request for self conversation, got %d", selfRec.Code)
	}

	// 2. Non-existent target user returns 404 Not Found
	missingReq := httptest.NewRequest(http.MethodPost, "/conversations", bytes.NewBufferString(`{"target_user_id":999999999}`))
	missingReq.Header.Set("Authorization", "Bearer "+aliceToken)
	missingRec := httptest.NewRecorder()
	router.ServeHTTP(missingRec, missingReq)
	if missingRec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 Not Found for missing user, got %d", missingRec.Code)
	}

	// 3. Alice clicks Bob -> creates new 1:1 conversation (201 Created)
	createReq := httptest.NewRequest(http.MethodPost, "/conversations", bytes.NewBufferString(fmt.Sprintf(`{"target_user_id":%d}`, bob.ID)))
	createReq.Header.Set("Authorization", "Bearer "+aliceToken)
	createRec := httptest.NewRecorder()
	router.ServeHTTP(createRec, createReq)
	if createRec.Code != http.StatusCreated {
		t.Fatalf("expected 201 Created, got %d: %s", createRec.Code, createRec.Body.String())
	}

	var convResp struct {
		Created      bool         `json:"created"`
		Conversation Conversation `json:"conversation"`
		Messages     []Message    `json:"messages"`
	}
	if err := json.Unmarshal(createRec.Body.Bytes(), &convResp); err != nil {
		t.Fatalf("unmarshal create conversation failed: %v", err)
	}
	if !convResp.Created || convResp.Conversation.ID == 0 || len(convResp.Messages) != 0 {
		t.Fatalf("unexpected created conversation response: %+v", convResp)
	}
	convID := convResp.Conversation.ID

	// 4. Alice clicks Bob again -> returns existing conversation (200 OK, created=false, same ID)
	reuseReq := httptest.NewRequest(http.MethodPost, "/conversations", bytes.NewBufferString(fmt.Sprintf(`{"target_user_id":%d}`, bob.ID)))
	reuseReq.Header.Set("Authorization", "Bearer "+aliceToken)
	reuseRec := httptest.NewRecorder()
	router.ServeHTTP(reuseRec, reuseReq)
	if reuseRec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK reusing conversation, got %d", reuseRec.Code)
	}
	if err := json.Unmarshal(reuseRec.Body.Bytes(), &convResp); err != nil {
		t.Fatalf("unmarshal reused conversation failed: %v", err)
	}
	if convResp.Created || convResp.Conversation.ID != convID {
		t.Fatalf("expected existing conversation %d with created=false, got %+v", convID, convResp)
	}

	// 5. Bob clicks Alice (reverse direction) -> ALSO returns exact same conversation
	bobOpenReq := httptest.NewRequest(http.MethodPost, "/conversations", bytes.NewBufferString(fmt.Sprintf(`{"target_user_id":%d}`, alice.ID)))
	bobOpenReq.Header.Set("Authorization", "Bearer "+bobToken)
	bobOpenRec := httptest.NewRecorder()
	router.ServeHTTP(bobOpenRec, bobOpenReq)
	if bobOpenRec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK for Bob opening conversation, got %d", bobOpenRec.Code)
	}
	if err := json.Unmarshal(bobOpenRec.Body.Bytes(), &convResp); err != nil {
		t.Fatalf("unmarshal Bob conversation failed: %v", err)
	}
	if convResp.Created || convResp.Conversation.ID != convID {
		t.Fatalf("expected Bob to get same conversation %d, got %+v", convID, convResp)
	}

	// 6. Alice & Bob exchange messages; message history returned in order
	msgURL := fmt.Sprintf("/conversations/%d/messages", convID)
	sendMsg1 := httptest.NewRequest(http.MethodPost, msgURL, bytes.NewBufferString(`{"content":"Hi Bob!"}`))
	sendMsg1.Header.Set("Authorization", "Bearer "+aliceToken)
	sendRec1 := httptest.NewRecorder()
	router.ServeHTTP(sendRec1, sendMsg1)
	if sendRec1.Code != http.StatusCreated {
		t.Fatalf("Alice send message failed: %d %s", sendRec1.Code, sendRec1.Body.String())
	}

	sendMsg2 := httptest.NewRequest(http.MethodPost, msgURL, bytes.NewBufferString(`{"content":"Hey Alice, loud and clear!"}`))
	sendMsg2.Header.Set("Authorization", "Bearer "+bobToken)
	sendRec2 := httptest.NewRecorder()
	router.ServeHTTP(sendRec2, sendMsg2)
	if sendRec2.Code != http.StatusCreated {
		t.Fatalf("Bob send message failed: %d %s", sendRec2.Code, sendRec2.Body.String())
	}

	// Re-opening via POST /conversations returns full message history
	reopenReq := httptest.NewRequest(http.MethodPost, "/conversations", bytes.NewBufferString(fmt.Sprintf(`{"target_user_id":%d}`, bob.ID)))
	reopenReq.Header.Set("Authorization", "Bearer "+aliceToken)
	reopenRec := httptest.NewRecorder()
	router.ServeHTTP(reopenRec, reopenReq)
	if err := json.Unmarshal(reopenRec.Body.Bytes(), &convResp); err != nil {
		t.Fatalf("unmarshal reopen failed: %v", err)
	}
	if len(convResp.Messages) != 2 || convResp.Messages[0].Content != "Hi Bob!" || convResp.Messages[1].Content != "Hey Alice, loud and clear!" {
		t.Fatalf("unexpected message history: %+v", convResp.Messages)
	}

	// 7. Non-member Eve is forbidden from reading or posting to Alice-Bob conversation
	eveGetReq := httptest.NewRequest(http.MethodGet, msgURL, nil)
	eveGetReq.Header.Set("Authorization", "Bearer "+eveToken)
	eveGetRec := httptest.NewRecorder()
	router.ServeHTTP(eveGetRec, eveGetReq)
	if eveGetRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 Forbidden for non-member Eve, got %d", eveGetRec.Code)
	}

	// 8. GET /conversations lists the conversation with last_message
	listReq := httptest.NewRequest(http.MethodGet, "/conversations", nil)
	listReq.Header.Set("Authorization", "Bearer "+aliceToken)
	listRec := httptest.NewRecorder()
	router.ServeHTTP(listRec, listReq)
	if listRec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK listing conversations, got %d: %s", listRec.Code, listRec.Body.String())
	}
	var listResp struct {
		Conversations []Conversation `json:"conversations"`
	}
	if err := json.Unmarshal(listRec.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("unmarshal list conversations failed: %v", err)
	}
	if len(listResp.Conversations) != 1 || listResp.Conversations[0].ID != convID || listResp.Conversations[0].LastMessage == nil {
		t.Fatalf("unexpected conversations list: %+v", listResp.Conversations)
	}
}
