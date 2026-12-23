package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func cleanupTestUsers(t *testing.T, prefix string) {
	t.Helper()
	_, err := DB.Exec(
		`DELETE FROM messages
		 WHERE conversation_id IN (
			SELECT conversation_id FROM conversation_members
			WHERE user_id IN (SELECT id FROM users WHERE username LIKE $1)
		 ) OR sender_id IN (SELECT id FROM users WHERE username LIKE $1)`,
		prefix+"%",
	)
	if err != nil {
		t.Logf("cleanup messages warning: %v", err)
	}

	var convIDs []int64
	rows, err := DB.Query(
		`SELECT DISTINCT conversation_id FROM conversation_members
		 WHERE user_id IN (SELECT id FROM users WHERE username LIKE $1)`,
		prefix+"%",
	)
	if err == nil {
		for rows.Next() {
			var cid int64
			if err := rows.Scan(&cid); err == nil {
				convIDs = append(convIDs, cid)
			}
		}
		rows.Close()
	}

	for _, cid := range convIDs {
		_, _ = DB.Exec(`DELETE FROM conversation_members WHERE conversation_id = $1`, cid)
		_, _ = DB.Exec(`DELETE FROM conversations WHERE id = $1`, cid)
	}

	_, err = DB.Exec(`DELETE FROM users WHERE username LIKE $1`, prefix+"%")
	if err != nil {
		t.Logf("cleanup users warning: %v", err)
	}
}

func TestRegisterEndpoint(t *testing.T) {
	db, err := connectDB()
	if err != nil {
		t.Fatalf("connectDB() failed: %v", err)
	}
	defer db.Close()

	prefix := fmt.Sprintf("test_reg_%d_", time.Now().UnixNano())
	defer cleanupTestUsers(t, prefix)

	router := newRouter()
	username := prefix + "alice"

	// 1. Successful registration
	body := fmt.Sprintf(`{"username":%q,"password":"secretPassword123"}`, username)
	req := httptest.NewRequest(http.MethodPost, "/register", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201 Created, got %d: %s", rec.Code, rec.Body.String())
	}

	var resp struct {
		Message string `json:"message"`
		User    User   `json:"user"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal response failed: %v", err)
	}
	if resp.User.ID == 0 || resp.User.Username != username {
		t.Fatalf("unexpected user in response: %+v", resp.User)
	}

	// Verify password hash stored securely in PostgreSQL (never plaintext)
	var storedHash string
	if err := DB.QueryRow(`SELECT password_hash FROM users WHERE id = $1`, resp.User.ID).Scan(&storedHash); err != nil {
		t.Fatalf("failed to query stored password_hash: %v", err)
	}
	if !strings.HasPrefix(storedHash, "pbkdf2$") || strings.Contains(storedHash, "secretPassword123") {
		t.Fatalf("password_hash was not properly hashed: %q", storedHash)
	}

	// 2. Duplicate username rejected with 409 Conflict
	reqDup := httptest.NewRequest(http.MethodPost, "/register", bytes.NewBufferString(body))
	reqDup.Header.Set("Content-Type", "application/json")
	recDup := httptest.NewRecorder()
	router.ServeHTTP(recDup, reqDup)
	if recDup.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict for duplicate username, got %d: %s", recDup.Code, recDup.Body.String())
	}

	// 3. Invalid inputs rejected with 400 Bad Request
	invalidPayloads := []string{
		`{"username":"ab","password":"secretPassword123"}`,
		`{"username":"valid_user_name","password":"123"}`,
		`{"username":"bad space","password":"secretPassword123"}`,
		`{invalid-json}`,
	}
	for _, payload := range invalidPayloads {
		r := httptest.NewRequest(http.MethodPost, "/register", bytes.NewBufferString(payload))
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("payload %s: expected 400 Bad Request, got %d (%s)", payload, w.Code, w.Body.String())
		}
	}

	// 4. Wrong method rejected with 405 Method Not Allowed
	reqGet := httptest.NewRequest(http.MethodGet, "/register", nil)
	recGet := httptest.NewRecorder()
	router.ServeHTTP(recGet, reqGet)
	if recGet.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 Method Not Allowed, got %d", recGet.Code)
	}
}

func TestLoginEndpoint(t *testing.T) {
	db, err := connectDB()
	if err != nil {
		t.Fatalf("connectDB() failed: %v", err)
	}
	defer db.Close()

	prefix := fmt.Sprintf("test_login_%d_", time.Now().UnixNano())
	defer cleanupTestUsers(t, prefix)

	router := newRouter()
	username := prefix + "bob"
	password := "correctHorseBattery7"

	// Register test user first
	regBody := fmt.Sprintf(`{"username":%q,"password":%q}`, username, password)
	regReq := httptest.NewRequest(http.MethodPost, "/register", bytes.NewBufferString(regBody))
	regRec := httptest.NewRecorder()
	router.ServeHTTP(regRec, regReq)
	if regRec.Code != http.StatusCreated {
		t.Fatalf("setup register failed: %d %s", regRec.Code, regRec.Body.String())
	}

	// 1. Successful login returns token & user
	loginReq := httptest.NewRequest(http.MethodPost, "/login", bytes.NewBufferString(regBody))
	loginRec := httptest.NewRecorder()
	router.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d: %s", loginRec.Code, loginRec.Body.String())
	}

	var loginResp struct {
		Message string `json:"message"`
		Token   string `json:"token"`
		User    User   `json:"user"`
	}
	if err := json.Unmarshal(loginRec.Body.Bytes(), &loginResp); err != nil {
		t.Fatalf("unmarshal login response failed: %v", err)
	}
	if loginResp.Token == "" || loginResp.User.Username != username {
		t.Fatalf("unexpected login response: %+v", loginResp)
	}

	claims, err := verifyToken(loginResp.Token)
	if err != nil {
		t.Fatalf("verifyToken failed on issued token: %v", err)
	}
	if claims.UserID != loginResp.User.ID || claims.Username != username {
		t.Fatalf("claims mismatch: got %+v, want user %d (%s)", claims, loginResp.User.ID, username)
	}

	// 2. Tampered token must fail verification
	if _, err := verifyToken(loginResp.Token + "tampered"); err == nil {
		t.Fatal("expected tampered token to fail verification")
	}

	// 3. Wrong password returns 401 Unauthorized
	wrongPw := fmt.Sprintf(`{"username":%q,"password":"wrongPassword99"}`, username)
	recWrongPw := httptest.NewRecorder()
	router.ServeHTTP(recWrongPw, httptest.NewRequest(http.MethodPost, "/login", bytes.NewBufferString(wrongPw)))
	if recWrongPw.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 Unauthorized for wrong password, got %d", recWrongPw.Code)
	}

	// 4. Non-existent user returns 401 Unauthorized
	noUser := fmt.Sprintf(`{"username":%q,"password":%q}`, prefix+"nobody", password)
	recNoUser := httptest.NewRecorder()
	router.ServeHTTP(recNoUser, httptest.NewRequest(http.MethodPost, "/login", bytes.NewBufferString(noUser)))
	if recNoUser.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 Unauthorized for unknown user, got %d", recNoUser.Code)
	}

	// 5. Missing credentials returns 400 Bad Request
	recEmpty := httptest.NewRecorder()
	router.ServeHTTP(recEmpty, httptest.NewRequest(http.MethodPost, "/login", bytes.NewBufferString(`{"username":"","password":""}`)))
	if recEmpty.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 Bad Request for empty credentials, got %d", recEmpty.Code)
	}
}
