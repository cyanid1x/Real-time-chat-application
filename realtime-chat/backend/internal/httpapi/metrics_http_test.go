package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"realtime-chat/backend/internal/metrics"
	"realtime-chat/backend/internal/realtime"
)

func TestMetricsEndpointRecordsOpenConnectionsDeliveryTimeAndErrors(t *testing.T) {
	_, handler, _, prefix := setupTestAPIWithHub(t)
	srv := httptest.NewServer(handler)
	defer srv.Close()

	_, aliceToken := registerAndLogin(t, handler, prefix+"met_alice", "strongPass123")
	bob, bobToken := registerAndLogin(t, handler, prefix+"met_bob", "strongPass123")

	convID := createConversationViaHTTP(t, srv, aliceToken, bob.ID)

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	aliceWS := dialAuthenticatedWS(t, ctx, srv.URL, testAllowedOrigin, aliceToken)
	bobWS := dialAuthenticatedWS(t, ctx, srv.URL, testAllowedOrigin, bobToken)

	// Trigger one ws_auth error with an invalid token so error recording is exercised too.
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws"
	badConn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Origin": []string{testAllowedOrigin}},
	})
	if err != nil {
		t.Fatalf("dial badConn: %v", err)
	}
	_ = badConn.Write(ctx, websocket.MessageText, []byte(`{"type":"auth","token":"bad"}`))
	_, _, _ = badConn.Read(ctx)
	_ = badConn.CloseNow()

	// Alice sends a real message to Bob so delivery_time_ms is recorded on both sockets.
	sendFrame, _ := json.Marshal(realtime.ClientEnvelope{
		Type:           realtime.TypeMessageSend,
		ConversationID: convID,
		ClientMsgID:    "cc0e8400-e29b-41d4-a716-446655440001",
		Content:        "Measuring real-time delivery!",
	})
	if err := aliceWS.Write(ctx, websocket.MessageText, sendFrame); err != nil {
		t.Fatalf("alice write: %v", err)
	}
	_ = readUntilEventType(t, ctx, aliceWS, realtime.TypeMessageAck)
	_ = readUntilEventType(t, ctx, aliceWS, realtime.TypeMessageNew)
	_ = readUntilEventType(t, ctx, bobWS, realtime.TypeMessageNew)

	fetchSnap := func() metrics.Snapshot {
		t.Helper()
		resp, reqErr := srv.Client().Get(srv.URL + "/metrics?format=json")
		if reqErr != nil {
			t.Fatalf("GET /metrics?format=json: %v", reqErr)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("expected 200 from /metrics, got %d", resp.StatusCode)
		}
		var snap metrics.Snapshot
		if decErr := json.NewDecoder(resp.Body).Decode(&snap); decErr != nil {
			t.Fatalf("decode metrics snapshot: %v", decErr)
		}
		return snap
	}

	snapOpen := fetchSnap()
	if snapOpen.OpenConnections != 2 || snapOpen.PeakOpenConnections < 2 {
		t.Fatalf("expected 2 open_connections while Alice & Bob are connected, got %+v", snapOpen)
	}
	if snapOpen.MessagesPublishedTotal < 1 || snapOpen.MessagesDeliveredTotal < 2 || snapOpen.DeliveryTime.Count < 2 {
		t.Fatalf("expected recorded message delivery metrics, got %+v", snapOpen)
	}
	if snapOpen.ErrorsByKind[metrics.ErrWSAuth] < 1 || snapOpen.ErrorsTotal < 1 {
		t.Fatalf("expected ws_auth error to be recorded, got %+v", snapOpen.ErrorsByKind)
	}

	// Verify Prometheus exposition format on GET /metrics
	promResp, err := srv.Client().Get(srv.URL + "/metrics")
	if err != nil {
		t.Fatalf("GET /metrics: %v", err)
	}
	promBytes, _ := io.ReadAll(promResp.Body)
	_ = promResp.Body.Close()
	promText := string(promBytes)
	for _, want := range []string{
		"chat_open_connections 2",
		"chat_message_delivery_duration_ms_bucket",
		`chat_errors_total{kind="ws_auth"} 1`,
	} {
		if !strings.Contains(promText, want) {
			t.Fatalf("expected /metrics Prometheus output to contain %q, got:\n%s", want, promText)
		}
	}

	// Close both sockets and confirm open_connections drops back to 0.
	_ = aliceWS.Close(websocket.StatusNormalClosure, "done")
	_ = bobWS.Close(websocket.StatusNormalClosure, "done")

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if fetchSnap().OpenConnections == 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("expected open_connections to return to 0 after disconnect, got %d", fetchSnap().OpenConnections)
}
