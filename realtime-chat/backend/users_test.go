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

func registerAndLoginTestUser(t *testing.T, router http.Handler, username, password string) (User, string) {
	t.Helper()
	payload := fmt.Sprintf(`{"username":%q,"password":%q}`, username, password)

	regRec := httptest.NewRecorder()
	router.ServeHTTP(regRec, httptest.NewRequest(http.MethodPost, "/register", bytes.NewBufferString(payload)))
	if regRec.Code != http.StatusCreated {
		t.Fatalf("register %s failed: %d %s", username, regRec.Code, regRec.Body.String())
	}

	loginRec := httptest.NewRecorder()
	router.ServeHTTP(loginRec, httptest.NewRequest(http.MethodPost, "/login", bytes.NewBufferString(payload)))
	if loginRec.Code != http.StatusOK {
		t.Fatalf("login %s failed: %d %s", username, loginRec.Code, loginRec.Body.String())
	}

	var resp struct {
		Token string `json:"token"`
		User  User   `json:"user"`
	}
	if err := json.Unmarshal(loginRec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal login failed: %v", err)
	}
	return resp.User, resp.Token
}

func TestProfileEndpoint(t *testing.T) {
	db, err := connectDB()
	if err != nil {
		t.Fatalf("connectDB() failed: %v", err)
	}
	defer db.Close()

	prefix := fmt.Sprintf("test_prof_%d_", time.Now().UnixNano())
	defer cleanupTestUsers(t, prefix)

	router := newRouter()
	createdUser, token := registerAndLoginTestUser(t, router, prefix+"carol", "profilePass123")

	// 1. Unauthenticated request rejected with 401
	unauthRec := httptest.NewRecorder()
	router.ServeHTTP(unauthRec, httptest.NewRequest(http.MethodGet, "/profile", nil))
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 Unauthorized without token, got %d", unauthRec.Code)
	}

	// 2. Authenticated GET /profile returns user ID & username
	getReq := httptest.NewRequest(http.MethodGet, "/profile", nil)
	getReq.Header.Set("Authorization", "Bearer "+token)
	getRec := httptest.NewRecorder()
	router.ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d: %s", getRec.Code, getRec.Body.String())
	}

	var profResp struct {
		User User `json:"user"`
	}
	if err := json.Unmarshal(getRec.Body.Bytes(), &profResp); err != nil {
		t.Fatalf("unmarshal profile failed: %v", err)
	}
	if profResp.User.ID != createdUser.ID || profResp.User.Username != createdUser.Username {
		t.Fatalf("profile mismatch: got %+v, want %+v", profResp.User, createdUser)
	}

	// 3. PUT /profile updates optional avatar_url and persists in PostgreSQL
	avatar := "https://example.com/avatars/carol.png"
	putReq := httptest.NewRequest(http.MethodPut, "/profile", bytes.NewBufferString(fmt.Sprintf(`{"avatar_url":%q}`, avatar)))
	putReq.Header.Set("Authorization", "Bearer "+token)
	putRec := httptest.NewRecorder()
	router.ServeHTTP(putRec, putReq)
	if putRec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK updating avatar, got %d: %s", putRec.Code, putRec.Body.String())
	}

	verifyReq := httptest.NewRequest(http.MethodGet, "/profile", nil)
	verifyReq.Header.Set("Authorization", "Bearer "+token)
	verifyRec := httptest.NewRecorder()
	router.ServeHTTP(verifyRec, verifyReq)
	if err := json.Unmarshal(verifyRec.Body.Bytes(), &profResp); err != nil {
		t.Fatalf("unmarshal updated profile failed: %v", err)
	}
	if profResp.User.AvatarURL != avatar {
		t.Fatalf("expected avatar_url %q, got %q", avatar, profResp.User.AvatarURL)
	}

	// 4. Unsafe avatar URL rejected with 400 Bad Request
	badAvatarReq := httptest.NewRequest(http.MethodPut, "/profile", bytes.NewBufferString(`{"avatar_url":"javascript:alert(1)"}`))
	badAvatarReq.Header.Set("Authorization", "Bearer "+token)
	badAvatarRec := httptest.NewRecorder()
	router.ServeHTTP(badAvatarRec, badAvatarReq)
	if badAvatarRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 Bad Request for unsafe avatar URL, got %d", badAvatarRec.Code)
	}
}

func TestUserSearchEndpoint(t *testing.T) {
	db, err := connectDB()
	if err != nil {
		t.Fatalf("connectDB() failed: %v", err)
	}
	defer db.Close()

	prefix := fmt.Sprintf("tsrch_%d_", time.Now().UnixNano()%1000000)
	defer cleanupTestUsers(t, prefix)

	router := newRouter()
	// Requester also has "alice" in username to verify self-exclusion
	_, token := registerAndLoginTestUser(t, router, prefix+"alice_self", "searchPass123")
	u1, _ := registerAndLoginTestUser(t, router, prefix+"alice_one", "searchPass123")
	u2, _ := registerAndLoginTestUser(t, router, prefix+"ALICE_two", "searchPass123")
	_, _ = registerAndLoginTestUser(t, router, prefix+"david", "searchPass123")

	// 1. Unauthenticated search rejected
	unauthRec := httptest.NewRecorder()
	router.ServeHTTP(unauthRec, httptest.NewRequest(http.MethodGet, "/users?search=alice", nil))
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 Unauthorized, got %d", unauthRec.Code)
	}

	// 2. Case-insensitive search matches alice_one and ALICE_two, excluding self & david
	searchTerm := prefix + "alice"
	req := httptest.NewRequest(http.MethodGet, "/users?search="+searchTerm, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d: %s", rec.Code, rec.Body.String())
	}

	var resp struct {
		Users []User `json:"users"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal search response failed: %v", err)
	}
	if len(resp.Users) != 2 {
		t.Fatalf("expected 2 matching users, got %d: %+v", len(resp.Users), resp.Users)
	}
	foundIDs := map[int64]bool{resp.Users[0].ID: true, resp.Users[1].ID: true}
	if !foundIDs[u1.ID] || !foundIDs[u2.ID] {
		t.Fatalf("unexpected matched users: %+v", resp.Users)
	}

	// 3. Wildcard % is escaped rather than matching all users
	wildReq := httptest.NewRequest(http.MethodGet, "/users?search=%25", nil)
	wildReq.Header.Set("Authorization", "Bearer "+token)
	wildRec := httptest.NewRecorder()
	router.ServeHTTP(wildRec, wildReq)
	if wildRec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK for wildcard search, got %d", wildRec.Code)
	}
	if err := json.Unmarshal(wildRec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal wildcard search failed: %v", err)
	}
	if len(resp.Users) != 0 {
		t.Fatalf("expected 0 users for literal %% search, got %d", len(resp.Users))
	}
}
