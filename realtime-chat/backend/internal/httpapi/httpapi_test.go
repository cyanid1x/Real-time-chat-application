package httpapi

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"realtime-chat/backend/internal/auth"
	"realtime-chat/backend/internal/chat"
	"realtime-chat/backend/internal/config"
	"realtime-chat/backend/internal/realtime"
	"realtime-chat/backend/internal/store"
)

const (
	testAllowedOrigin = "http://localhost:5173"
	testAuthSecret    = "test-only-auth-secret-with-at-least-32-chars!"
)

func setupTestAPI(t *testing.T) (*sql.DB, http.Handler, string) {
	t.Helper()
	db, handler, _, prefix := setupTestAPIWithHub(t)
	return db, handler, prefix
}

func setupTestAPIWithHub(t *testing.T) (*sql.DB, http.Handler, *realtime.Hub, string) {
	t.Helper()

	dsn, err := config.TestDatabaseURL()
	if err != nil {
		t.Fatalf("TestDatabaseURL() failed: %v", err)
	}

	ctx := context.Background()
	db, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("store.Open() failed: %v", err)
	}
	if err := store.Migrate(ctx, db); err != nil {
		_ = db.Close()
		t.Fatalf("store.Migrate() failed: %v", err)
	}

	var dbName string
	if err := db.QueryRowContext(ctx, "SELECT current_database()").Scan(&dbName); err != nil || dbName != "chat_test" {
		_ = db.Close()
		t.Fatalf("expected chat_test database, got %q (err=%v)", dbName, err)
	}

	tokens, err := auth.NewTokenManager(testAuthSecret, time.Hour)
	if err != nil {
		_ = db.Close()
		t.Fatalf("NewTokenManager failed: %v", err)
	}

	pgStore := store.NewPostgresStore(db)
	chatSvc := chat.NewService(pgStore)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	hub := realtime.NewHub(logger)

	handler := NewHandler(Options{
		Logger:        logger,
		DB:            db,
		Chat:          chatSvc,
		Tokens:        tokens,
		Hub:           hub,
		AllowedOrigin: testAllowedOrigin,
	})

	prefix := fmt.Sprintf("t_%d_", time.Now().UnixNano()%100000000)
	t.Cleanup(func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = hub.Shutdown(shutdownCtx)
		cleanupPrefix(t, db, prefix)
		_ = db.Close()
	})

	return db, handler, hub, prefix
}

func cleanupPrefix(t *testing.T, db *sql.DB, prefix string) {
	t.Helper()
	// ON DELETE CASCADE in 00001_init.sql cleans up memberships and messages,
	// and we also delete any conversations touched by these test users.
	_, _ = db.Exec(
		`DELETE FROM conversations
		 WHERE id IN (
			SELECT conversation_id FROM conversation_members
			WHERE user_id IN (SELECT id FROM users WHERE username LIKE $1)
		 )`,
		prefix+"%",
	)
	_, _ = db.Exec(`DELETE FROM users WHERE username LIKE $1`, prefix+"%")
}

func registerAndLogin(t *testing.T, handler http.Handler, username, password string) (chat.User, string) {
	t.Helper()
	payload := fmt.Sprintf(`{"username":%q,"password":%q}`, username, password)

	regRec := httptest.NewRecorder()
	handler.ServeHTTP(regRec, httptest.NewRequest(http.MethodPost, "/register", bytes.NewBufferString(payload)))
	if regRec.Code != http.StatusCreated {
		t.Fatalf("register %s failed: %d %s", username, regRec.Code, regRec.Body.String())
	}

	loginRec := httptest.NewRecorder()
	handler.ServeHTTP(loginRec, httptest.NewRequest(http.MethodPost, "/login", bytes.NewBufferString(payload)))
	if loginRec.Code != http.StatusOK {
		t.Fatalf("login %s failed: %d %s", username, loginRec.Code, loginRec.Body.String())
	}

	var resp struct {
		Token string    `json:"token"`
		User  chat.User `json:"user"`
	}
	if err := json.Unmarshal(loginRec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal login failed: %v", err)
	}
	return resp.User, resp.Token
}

func TestStrictCORSAllowsOnlyFrontendOrigin(t *testing.T) {
	_, handler, _ := setupTestAPI(t)

	// Allowed frontend origin receives CORS header on preflight and normal requests.
	allowedOpt := httptest.NewRequest(http.MethodOptions, "/login", nil)
	allowedOpt.Header.Set("Origin", testAllowedOrigin)
	allowedRec := httptest.NewRecorder()
	handler.ServeHTTP(allowedRec, allowedOpt)
	if allowedRec.Code != http.StatusNoContent {
		t.Fatalf("expected 204 for allowed origin preflight, got %d", allowedRec.Code)
	}
	if got := allowedRec.Header().Get("Access-Control-Allow-Origin"); got != testAllowedOrigin {
		t.Fatalf("expected Access-Control-Allow-Origin=%q, got %q", testAllowedOrigin, got)
	}

	// Disallowed origin preflight is rejected with 403 and no allow-origin header.
	evilOpt := httptest.NewRequest(http.MethodOptions, "/login", nil)
	evilOpt.Header.Set("Origin", "https://evil.example.com")
	evilRec := httptest.NewRecorder()
	handler.ServeHTTP(evilRec, evilOpt)
	if evilRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for disallowed origin preflight, got %d", evilRec.Code)
	}
	if got := evilRec.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("expected empty Access-Control-Allow-Origin for disallowed origin, got %q", got)
	}

	// Disallowed origin GET does not receive Access-Control-Allow-Origin.
	evilGet := httptest.NewRequest(http.MethodGet, "/health", nil)
	evilGet.Header.Set("Origin", "https://evil.example.com")
	evilGetRec := httptest.NewRecorder()
	handler.ServeHTTP(evilGetRec, evilGet)
	if got := evilGetRec.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("expected no CORS allow header on disallowed origin GET, got %q", got)
	}
}

func TestRegisterAndLoginFlow(t *testing.T) {
	db, handler, prefix := setupTestAPI(t)
	username := prefix + "alice"

	body := fmt.Sprintf(`{"username":%q,"password":"secretPassword123"}`, username)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/register", bytes.NewBufferString(body)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201 Created, got %d: %s", rec.Code, rec.Body.String())
	}

	var regResp struct {
		User chat.User `json:"user"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &regResp)

	var storedHash string
	if err := db.QueryRow(`SELECT password_hash FROM users WHERE id = $1`, regResp.User.ID).Scan(&storedHash); err != nil {
		t.Fatalf("query stored hash: %v", err)
	}
	if !strings.HasPrefix(storedHash, "pbkdf2$") || strings.Contains(storedHash, "secretPassword123") {
		t.Fatalf("password hash unsafe: %q", storedHash)
	}

	// Duplicate rejected with 409
	dupRec := httptest.NewRecorder()
	handler.ServeHTTP(dupRec, httptest.NewRequest(http.MethodPost, "/register", bytes.NewBufferString(body)))
	if dupRec.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict, got %d", dupRec.Code)
	}

	// Wrong password rejected with 401
	badLogin := fmt.Sprintf(`{"username":%q,"password":"wrongPassword"}`, username)
	badRec := httptest.NewRecorder()
	handler.ServeHTTP(badRec, httptest.NewRequest(http.MethodPost, "/login", bytes.NewBufferString(badLogin)))
	if badRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 Unauthorized, got %d", badRec.Code)
	}
}

func TestProfileSearchAndDirectConversations(t *testing.T) {
	_, handler, prefix := setupTestAPI(t)
	srv := httptest.NewServer(handler)
	defer srv.Close()

	alice, aliceToken := registerAndLogin(t, handler, prefix+"alice_one", "strongPass123")
	bob, bobToken := registerAndLogin(t, handler, prefix+"bob_two", "strongPass123")
	_, eveToken := registerAndLogin(t, handler, prefix+"eve_three", "strongPass123")

	doReq := func(method, path, token, body string) (*http.Response, []byte) {
		t.Helper()
		var reader io.Reader
		if body != "" {
			reader = bytes.NewBufferString(body)
		}
		req, err := http.NewRequest(method, srv.URL+path, reader)
		if err != nil {
			t.Fatalf("new req: %v", err)
		}
		req.Header.Set("Origin", testAllowedOrigin)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatalf("do req: %v", err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		return resp, raw
	}

	// Profile GET + PUT
	resp, raw := doReq(http.MethodGet, "/profile", aliceToken, "")
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), alice.Username) {
		t.Fatalf("GET /profile failed: %d %s", resp.StatusCode, string(raw))
	}
	resp, _ = doReq(http.MethodPut, "/profile", aliceToken, `{"avatar_url":"javascript:alert(1)"}`)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for unsafe avatar_url, got %d", resp.StatusCode)
	}
	resp, raw = doReq(http.MethodPut, "/profile", aliceToken, `{"avatar_url":"https://example.com/a.png"}`)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), "https://example.com/a.png") {
		t.Fatalf("PUT /profile failed: %d %s", resp.StatusCode, string(raw))
	}

	// User search excludes self and escapes wildcards
	resp, raw = doReq(http.MethodGet, "/users?search="+prefix+"bob", aliceToken, "")
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), bob.Username) {
		t.Fatalf("GET /users?search failed: %d %s", resp.StatusCode, string(raw))
	}
	resp, raw = doReq(http.MethodGet, "/users?search=%25", aliceToken, "")
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"users":[]`) {
		t.Fatalf("wildcard search failed: %d %s", resp.StatusCode, string(raw))
	}

	// Direct conversation find-or-create in both directions
	resp, raw = doReq(http.MethodPost, "/conversations", aliceToken, fmt.Sprintf(`{"target_user_id":%d}`, bob.ID))
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 creating conversation, got %d %s", resp.StatusCode, string(raw))
	}
	var convPayload struct {
		Created      bool              `json:"created"`
		Conversation chat.Conversation `json:"conversation"`
		Messages     []chat.Message    `json:"messages"`
	}
	_ = json.Unmarshal(raw, &convPayload)
	convID := convPayload.Conversation.ID

	resp, raw = doReq(http.MethodPost, "/conversations", bobToken, fmt.Sprintf(`{"target_user_id":%d}`, alice.ID))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 reusing conversation, got %d %s", resp.StatusCode, string(raw))
	}
	_ = json.Unmarshal(raw, &convPayload)
	if convPayload.Created || convPayload.Conversation.ID != convID {
		t.Fatalf("expected reuse of conversation %d, got %+v", convID, convPayload)
	}

	// Messages + non-member 403 check
	msgPath := fmt.Sprintf("/conversations/%d/messages", convID)
	resp, raw = doReq(http.MethodPost, msgPath, aliceToken, `{"content":"Hello from Step 1 architecture!"}`)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("send message failed: %d %s", resp.StatusCode, string(raw))
	}

	resp, raw = doReq(http.MethodGet, msgPath, bobToken, "")
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), "Hello from Step 1 architecture!") {
		t.Fatalf("get messages failed: %d %s", resp.StatusCode, string(raw))
	}

	resp, _ = doReq(http.MethodGet, msgPath, eveToken, "")
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 Forbidden for Eve, got %d", resp.StatusCode)
	}

	// Health check
	resp, raw = doReq(http.MethodGet, "/health", "", "")
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"database":"connected"`) {
		t.Fatalf("GET /health failed: %d %s", resp.StatusCode, string(raw))
	}
}
