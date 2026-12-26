package httpapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"realtime-chat/backend/internal/chat"
)

type paginatedMessagesResponse struct {
	Created      bool              `json:"created"`
	Conversation chat.Conversation `json:"conversation"`
	Messages     []chat.Message    `json:"messages"`
	HasMore      bool              `json:"has_more"`
}

func TestMessagesPaginationNewest50BeforeAndAfter(t *testing.T) {
	db, handler, _, prefix := setupTestAPIWithHub(t)
	srv := httptest.NewServer(handler)
	defer srv.Close()

	alice, aliceToken := registerAndLogin(t, handler, prefix+"page_alice", "strongPass123")
	bob, _ := registerAndLogin(t, handler, prefix+"page_bob", "strongPass123")

	convID := createConversationViaHTTP(t, srv, aliceToken, bob.ID)

	// Seed 120 messages (seq 1..120) directly in chat_test
	_, err := db.Exec(
		`INSERT INTO messages (conversation_id, seq, sender_id, content, created_at)
		 SELECT $1, gs, $2, 'Message #' || gs, NOW() + (gs || ' milliseconds')::interval
		 FROM generate_series(1, 120) AS gs`,
		convID, alice.ID,
	)
	if err != nil {
		t.Fatalf("seed 120 messages failed: %v", err)
	}
	if _, err := db.Exec(`UPDATE conversations SET last_seq = 120 WHERE id = $1`, convID); err != nil {
		t.Fatalf("update last_seq failed: %v", err)
	}

	doAuthReq := func(method, path, body string) (int, paginatedMessagesResponse) {
		t.Helper()
		var reader io.Reader
		if body != "" {
			reader = bytes.NewBufferString(body)
		}
		req, err := http.NewRequest(method, srv.URL+path, reader)
		if err != nil {
			t.Fatalf("new request: %v", err)
		}
		req.Header.Set("Authorization", "Bearer "+aliceToken)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatalf("do %s %s: %v", method, path, err)
		}
		defer resp.Body.Close()
		var out paginatedMessagesResponse
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}

	assertSeqRange := func(label string, msgs []chat.Message, wantFirst, wantLast int64) {
		t.Helper()
		wantLen := int(wantLast - wantFirst + 1)
		if len(msgs) != wantLen {
			t.Fatalf("%s: expected %d messages (%d..%d), got %d", label, wantLen, wantFirst, wantLast, len(msgs))
		}
		for i, m := range msgs {
			wantSeq := wantFirst + int64(i)
			if m.Seq != wantSeq {
				t.Fatalf("%s: msgs[%d].Seq = %d, want %d", label, i, m.Seq, wantSeq)
			}
		}
	}

	// 1. POST /conversations returns only the newest 50 (seq 71..120) with has_more=true
	status, openPage := doAuthReq(http.MethodPost, "/conversations", fmt.Sprintf(`{"target_user_id":%d}`, bob.ID))
	if status != http.StatusOK || !openPage.HasMore {
		t.Fatalf("POST /conversations expected 200 & has_more=true, got status=%d has_more=%v", status, openPage.HasMore)
	}
	assertSeqRange("POST /conversations newest 50", openPage.Messages, 71, 120)

	// 2. Default GET /conversations/{id}/messages returns newest 50 (seq 71..120)
	basePath := fmt.Sprintf("/conversations/%d/messages", convID)
	status, defaultPage := doAuthReq(http.MethodGet, basePath, "")
	if status != http.StatusOK || !defaultPage.HasMore {
		t.Fatalf("GET default expected 200 & has_more=true, got status=%d has_more=%v", status, defaultPage.HasMore)
	}
	assertSeqRange("GET default newest 50", defaultPage.Messages, 71, 120)

	// 3. Backward pagination: ?before=71&limit=50 -> seq 21..70 (has_more=true)
	status, olderPage1 := doAuthReq(http.MethodGet, basePath+"?before=71&limit=50", "")
	if status != http.StatusOK || !olderPage1.HasMore {
		t.Fatalf("GET ?before=71&limit=50 expected 200 & has_more=true, got status=%d has_more=%v", status, olderPage1.HasMore)
	}
	assertSeqRange("GET ?before=71&limit=50", olderPage1.Messages, 21, 70)

	// 4. Backward pagination final page: ?before=21&limit=50 -> seq 1..20 (has_more=false)
	status, olderPage2 := doAuthReq(http.MethodGet, basePath+"?before=21&limit=50", "")
	if status != http.StatusOK || olderPage2.HasMore {
		t.Fatalf("GET ?before=21&limit=50 expected 200 & has_more=false, got status=%d has_more=%v", status, olderPage2.HasMore)
	}
	assertSeqRange("GET ?before=21&limit=50", olderPage2.Messages, 1, 20)

	// 5. Forward pagination: ?after=95&limit=20 -> seq 96..115 (has_more=true), then ?after=115&limit=50 -> seq 116..120 (has_more=false)
	status, afterPage1 := doAuthReq(http.MethodGet, basePath+"?after=95&limit=20", "")
	if status != http.StatusOK || !afterPage1.HasMore {
		t.Fatalf("GET ?after=95&limit=20 expected 200 & has_more=true, got status=%d has_more=%v", status, afterPage1.HasMore)
	}
	assertSeqRange("GET ?after=95&limit=20", afterPage1.Messages, 96, 115)

	status, afterPage2 := doAuthReq(http.MethodGet, basePath+"?after=115&limit=50", "")
	if status != http.StatusOK || afterPage2.HasMore {
		t.Fatalf("GET ?after=115&limit=50 expected 200 & has_more=false, got status=%d has_more=%v", status, afterPage2.HasMore)
	}
	assertSeqRange("GET ?after=115&limit=50", afterPage2.Messages, 116, 120)

	// 6. Invalid cursor/limit combinations rejected with 400 Bad Request
	for _, badQuery := range []string{
		"?before=50&after=10",
		"?before=0&limit=50",
		"?after=-1&limit=50",
		"?limit=0",
		"?limit=500",
	} {
		code, _ := doAuthReq(http.MethodGet, basePath+badQuery, "")
		if code != http.StatusBadRequest {
			t.Fatalf("GET %s: expected 400 Bad Request, got %d", badQuery, code)
		}
	}
}

func TestTenThousandMessageChatOpensAsFastAsShortChat(t *testing.T) {
	db, handler, _, prefix := setupTestAPIWithHub(t)
	srv := httptest.NewServer(handler)
	defer srv.Close()

	alice, aliceToken := registerAndLogin(t, handler, prefix+"perf_alice", "strongPass123")
	bobShort, _ := registerAndLogin(t, handler, prefix+"perf_bob_short", "strongPass123")
	bobLarge, _ := registerAndLogin(t, handler, prefix+"perf_bob_10k", "strongPass123")

	shortConvID := createConversationViaHTTP(t, srv, aliceToken, bobShort.ID)
	largeConvID := createConversationViaHTTP(t, srv, aliceToken, bobLarge.ID)

	// Seed 10 messages in shortConv and 10,000 messages in largeConv
	if _, err := db.Exec(
		`INSERT INTO messages (conversation_id, seq, sender_id, content)
		 SELECT $1, gs, $2, 'Short chat message #' || gs
		 FROM generate_series(1, 10) AS gs`,
		shortConvID, alice.ID,
	); err != nil {
		t.Fatalf("seed 10 messages: %v", err)
	}
	_, _ = db.Exec(`UPDATE conversations SET last_seq = 10 WHERE id = $1`, shortConvID)

	if _, err := db.Exec(
		`INSERT INTO messages (conversation_id, seq, sender_id, content)
		 SELECT $1, gs, $2, '10k chat message payload #' || gs
		 FROM generate_series(1, 10000) AS gs`,
		largeConvID, alice.ID,
	); err != nil {
		t.Fatalf("seed 10,000 messages: %v", err)
	}
	_, _ = db.Exec(`UPDATE conversations SET last_seq = 10000 WHERE id = $1`, largeConvID)
	_, _ = db.Exec(`ANALYZE messages`)

	// Verify PostgreSQL uses an Index Scan (not Seq Scan) on the 10,000-message query
	planRows, err := db.Query(
		`EXPLAIN SELECT m.id, m.seq FROM messages m
		 WHERE m.conversation_id = $1 ORDER BY m.seq DESC LIMIT 51`,
		largeConvID,
	)
	if err != nil {
		t.Fatalf("EXPLAIN newest-50 failed: %v", err)
	}
	defer planRows.Close()

	var planBuilder strings.Builder
	for planRows.Next() {
		var line string
		if err := planRows.Scan(&line); err != nil {
			t.Fatalf("scan EXPLAIN row: %v", err)
		}
		planBuilder.WriteString(line)
		planBuilder.WriteByte('\n')
	}
	if err := planRows.Err(); err != nil {
		t.Fatalf("iterate EXPLAIN rows: %v", err)
	}
	planText := planBuilder.String()
	if !strings.Contains(planText, "Index") {
		t.Fatalf("expected newest-50 query on 10k chat to use an Index Scan, got plan:\n%s", planText)
	}

	openChat := func(targetUserID int64) (paginatedMessagesResponse, time.Duration) {
		t.Helper()
		body := fmt.Sprintf(`{"target_user_id":%d}`, targetUserID)
		start := time.Now()
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/conversations", bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+aliceToken)
		req.Header.Set("Content-Type", "application/json")
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatalf("POST /conversations: %v", err)
		}
		defer resp.Body.Close()
		var page paginatedMessagesResponse
		if err := json.NewDecoder(resp.Body).Decode(&page); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		return page, time.Since(start)
	}

	// Warm up both endpoints once
	_, _ = openChat(bobShort.ID)
	largeWarmPage, _ := openChat(bobLarge.ID)
	if len(largeWarmPage.Messages) != 50 ||
		largeWarmPage.Messages[0].Seq != 9951 ||
		largeWarmPage.Messages[49].Seq != 10000 ||
		!largeWarmPage.HasMore {
		t.Fatalf("expected newest 50 (seq 9951..10000, has_more=true) on 10k chat, got len=%d first=%d last=%d has_more=%v",
			len(largeWarmPage.Messages),
			largeWarmPage.Messages[0].Seq,
			largeWarmPage.Messages[len(largeWarmPage.Messages)-1].Seq,
			largeWarmPage.HasMore,
		)
	}

	// Measure average open time across 10 opens each
	const runs = 10
	var shortTotal, largeTotal time.Duration
	for range runs {
		_, dShort := openChat(bobShort.ID)
		shortTotal += dShort
		_, dLarge := openChat(bobLarge.ID)
		largeTotal += dLarge
	}
	shortAvg := shortTotal / runs
	largeAvg := largeTotal / runs
	t.Logf("Average open latency — 10-message chat: %v | 10,000-message chat: %v", shortAvg, largeAvg)

	// Opening 10,000 messages must remain O(log N + 50) (well under 50ms even with -race enabled)
	if largeAvg > 50*time.Millisecond && largeAvg > shortAvg*4 {
		t.Fatalf("10,000-message chat opened too slowly: largeAvg=%v vs shortAvg=%v", largeAvg, shortAvg)
	}
}
