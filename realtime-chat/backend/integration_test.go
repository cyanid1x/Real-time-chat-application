package main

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
)

// TestFullBrowserToPostgresFlow simulates the React frontend (Origin: http://localhost:5173)
// executing CORS preflights and live HTTP requests through Go into PostgreSQL (chat_db).
func TestFullBrowserToPostgresFlow(t *testing.T) {
	db, err := connectDB()
	if err != nil {
		t.Fatalf("connectDB() failed: %v", err)
	}
	defer db.Close()

	prefix := fmt.Sprintf("te2e_%d_", time.Now().UnixNano()%1000000)
	defer cleanupTestUsers(t, prefix)

	srv := httptest.NewServer(newRouter())
	defer srv.Close()

	client := srv.Client()
	reactOrigin := "http://localhost:5173"

	doBrowserReq := func(method, path, token, body string) (*http.Response, []byte) {
		t.Helper()
		var reader io.Reader
		if body != "" {
			reader = bytes.NewBufferString(body)
		}
		req, err := http.NewRequest(method, srv.URL+path, reader)
		if err != nil {
			t.Fatalf("new request %s %s: %v", method, path, err)
		}
		req.Header.Set("Origin", reactOrigin)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("do request %s %s: %v", method, path, err)
		}
		defer resp.Body.Close()
		raw, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read body %s %s: %v", method, path, err)
		}
		if gotOrigin := resp.Header.Get("Access-Control-Allow-Origin"); gotOrigin != reactOrigin {
			t.Fatalf("%s %s: expected CORS origin %q, got %q", method, path, reactOrigin, gotOrigin)
		}
		return resp, raw
	}

	// 1. Browser CORS preflight (OPTIONS /register)
	optReq, _ := http.NewRequest(http.MethodOptions, srv.URL+"/register", nil)
	optReq.Header.Set("Origin", reactOrigin)
	optReq.Header.Set("Access-Control-Request-Method", "POST")
	optReq.Header.Set("Access-Control-Request-Headers", "Content-Type, Authorization")
	optResp, err := client.Do(optReq)
	if err != nil {
		t.Fatalf("CORS preflight failed: %v", err)
	}
	optResp.Body.Close()
	if optResp.StatusCode != http.StatusNoContent {
		t.Fatalf("expected 204 No Content on OPTIONS preflight, got %d", optResp.StatusCode)
	}
	if !strings.Contains(optResp.Header.Get("Access-Control-Allow-Headers"), "Authorization") {
		t.Fatalf("missing Authorization in Access-Control-Allow-Headers: %q", optResp.Header.Get("Access-Control-Allow-Headers"))
	}

	// 2. Register two users over live TCP HTTP
	aliceName := prefix + "alice"
	bobName := prefix + "bob"
	resp, raw := doBrowserReq(http.MethodPost, "/register", "", fmt.Sprintf(`{"username":%q,"password":"e2ePassword1"}`, aliceName))
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("register alice failed: %d %s", resp.StatusCode, string(raw))
	}
	resp, raw = doBrowserReq(http.MethodPost, "/register", "", fmt.Sprintf(`{"username":%q,"password":"e2ePassword2"}`, bobName))
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("register bob failed: %d %s", resp.StatusCode, string(raw))
	}

	// 3. Login both users
	var aliceLogin, bobLogin struct {
		Token string `json:"token"`
		User  User   `json:"user"`
	}
	resp, raw = doBrowserReq(http.MethodPost, "/login", "", fmt.Sprintf(`{"username":%q,"password":"e2ePassword1"}`, aliceName))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("login alice failed: %d %s", resp.StatusCode, string(raw))
	}
	_ = json.Unmarshal(raw, &aliceLogin)

	resp, raw = doBrowserReq(http.MethodPost, "/login", "", fmt.Sprintf(`{"username":%q,"password":"e2ePassword2"}`, bobName))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("login bob failed: %d %s", resp.StatusCode, string(raw))
	}
	_ = json.Unmarshal(raw, &bobLogin)

	// 4. Alice fetches her profile
	resp, raw = doBrowserReq(http.MethodGet, "/profile", aliceLogin.Token, "")
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), aliceName) {
		t.Fatalf("GET /profile failed: %d %s", resp.StatusCode, string(raw))
	}

	// 5. Alice searches for Bob via GET /users?search=...
	resp, raw = doBrowserReq(http.MethodGet, "/users?search="+bobName, aliceLogin.Token, "")
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), bobName) {
		t.Fatalf("GET /users?search failed: %d %s", resp.StatusCode, string(raw))
	}

	// 6. Alice clicks Bob -> POST /conversations -> sends message -> Bob reads message history
	resp, raw = doBrowserReq(http.MethodPost, "/conversations", aliceLogin.Token, fmt.Sprintf(`{"target_user_id":%d}`, bobLogin.User.ID))
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /conversations failed: %d %s", resp.StatusCode, string(raw))
	}
	var convData struct {
		Conversation Conversation `json:"conversation"`
	}
	_ = json.Unmarshal(raw, &convData)

	msgPath := fmt.Sprintf("/conversations/%d/messages", convData.Conversation.ID)
	resp, raw = doBrowserReq(http.MethodPost, msgPath, aliceLogin.Token, `{"content":"End-to-end React to Go to Postgres!"}`)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("send message failed: %d %s", resp.StatusCode, string(raw))
	}

	resp, raw = doBrowserReq(http.MethodGet, msgPath, bobLogin.Token, "")
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), "End-to-end React to Go to Postgres!") {
		t.Fatalf("bob fetch messages failed: %d %s", resp.StatusCode, string(raw))
	}

	// 7. Existing routes (/ and /health) remain unbroken
	resp, raw = doBrowserReq(http.MethodGet, "/", "", "")
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), "Welcome") {
		t.Fatalf("GET / broken: %d %s", resp.StatusCode, string(raw))
	}
	resp, raw = doBrowserReq(http.MethodGet, "/health", "", "")
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"database":"connected"`) {
		t.Fatalf("GET /health broken: %d %s", resp.StatusCode, string(raw))
	}
}
