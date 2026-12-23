package main

import (
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

const (
	pbkdf2Iterations = 210000
	pbkdf2KeyLen     = 32
	pbkdf2SaltLen    = 16
	tokenTTL         = 24 * time.Hour
)

var (
	fallbackSecretOnce sync.Once
	fallbackSecret     []byte
)

type User struct {
	ID        int64     `json:"id"`
	Username  string    `json:"username"`
	AvatarURL string    `json:"avatar_url,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

type registerRequest struct {
	Username  string `json:"username"`
	Password  string `json:"password"`
	AvatarURL string `json:"avatar_url,omitempty"`
}

type loginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

type tokenClaims struct {
	UserID   int64  `json:"uid"`
	Username string `json:"usr"`
	Exp      int64  `json:"exp"`
}

func getAuthSecret() []byte {
	if secret := os.Getenv("AUTH_SECRET"); secret != "" {
		return []byte(secret)
	}
	fallbackSecretOnce.Do(func() {
		fallbackSecret = make([]byte, 32)
		_, _ = rand.Read(fallbackSecret)
	})
	return fallbackSecret
}

func hashPassword(password string) (string, error) {
	salt := make([]byte, pbkdf2SaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("failed to generate salt: %w", err)
	}
	derived, err := pbkdf2.Key(sha256.New, password, salt, pbkdf2Iterations, pbkdf2KeyLen)
	if err != nil {
		return "", fmt.Errorf("failed to derive password hash: %w", err)
	}
	return fmt.Sprintf("pbkdf2$%d$%s$%s", pbkdf2Iterations, hex.EncodeToString(salt), hex.EncodeToString(derived)), nil
}

func verifyPassword(password, encodedHash string) bool {
	parts := strings.Split(encodedHash, "$")
	if len(parts) != 4 || parts[0] != "pbkdf2" {
		return false
	}
	iter, err := strconv.Atoi(parts[1])
	if err != nil || iter <= 0 {
		return false
	}
	salt, err := hex.DecodeString(parts[2])
	if err != nil || len(salt) == 0 {
		return false
	}
	expectedKey, err := hex.DecodeString(parts[3])
	if err != nil || len(expectedKey) == 0 {
		return false
	}
	derived, err := pbkdf2.Key(sha256.New, password, salt, iter, len(expectedKey))
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(derived, expectedKey) == 1
}

func issueToken(userID int64, username string) (string, error) {
	claims := tokenClaims{
		UserID:   userID,
		Username: username,
		Exp:      time.Now().Add(tokenTTL).Unix(),
	}
	payloadBytes, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	payloadEnc := base64.RawURLEncoding.EncodeToString(payloadBytes)

	mac := hmac.New(sha256.New, getAuthSecret())
	mac.Write([]byte(payloadEnc))
	sigEnc := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return payloadEnc + "." + sigEnc, nil
}

func verifyToken(token string) (*tokenClaims, error) {
	payloadEnc, sigEnc, ok := strings.Cut(token, ".")
	if !ok || payloadEnc == "" || sigEnc == "" {
		return nil, errors.New("malformed token")
	}

	gotSig, err := base64.RawURLEncoding.DecodeString(sigEnc)
	if err != nil {
		return nil, errors.New("invalid token signature encoding")
	}

	mac := hmac.New(sha256.New, getAuthSecret())
	mac.Write([]byte(payloadEnc))
	expectedSig := mac.Sum(nil)
	if !hmac.Equal(gotSig, expectedSig) {
		return nil, errors.New("invalid token signature")
	}

	payloadBytes, err := base64.RawURLEncoding.DecodeString(payloadEnc)
	if err != nil {
		return nil, errors.New("invalid token payload")
	}

	var claims tokenClaims
	if err := json.Unmarshal(payloadBytes, &claims); err != nil {
		return nil, errors.New("invalid token claims")
	}
	if claims.UserID <= 0 || time.Now().Unix() > claims.Exp {
		return nil, errors.New("token expired or invalid")
	}
	return &claims, nil
}

func requireAuth(next func(w http.ResponseWriter, r *http.Request, userID int64)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		authHeader := strings.TrimSpace(r.Header.Get("Authorization"))
		token, ok := strings.CutPrefix(authHeader, "Bearer ")
		if !ok || strings.TrimSpace(token) == "" {
			writeError(w, http.StatusUnauthorized, "missing or invalid Authorization header")
			return
		}
		claims, err := verifyToken(strings.TrimSpace(token))
		if err != nil {
			writeError(w, http.StatusUnauthorized, "unauthorized: "+err.Error())
			return
		}
		next(w, r, claims.UserID)
	}
}

func validateCredentialsInput(username, password string) (string, error) {
	trimmed := strings.TrimSpace(username)
	if len(trimmed) < 3 || len(trimmed) > 50 {
		return "", errors.New("username must be between 3 and 50 characters")
	}
	if strings.ContainsAny(trimmed, " \t\r\n") {
		return "", errors.New("username cannot contain spaces")
	}
	if len(password) < 6 {
		return "", errors.New("password must be at least 6 characters")
	}
	if len(password) > 128 {
		return "", errors.New("password must be 128 characters or fewer")
	}
	return trimmed, nil
}

func registerHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var req registerRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON request body")
		return
	}

	username, err := validateCredentialsInput(req.Username, req.Password)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	avatarURL := strings.TrimSpace(req.AvatarURL)

	pwHash, err := hashPassword(req.Password)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to process password")
		return
	}

	var user User
	err = DB.QueryRowContext(
		r.Context(),
		`INSERT INTO users (username, password_hash, avatar_url)
		 VALUES ($1, $2, NULLIF($3, ''))
		 RETURNING id, username, COALESCE(avatar_url, ''), created_at`,
		username, pwHash, avatarURL,
	).Scan(&user.ID, &user.Username, &user.AvatarURL, &user.CreatedAt)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			writeError(w, http.StatusConflict, "username is already taken")
			return
		}
		writeError(w, http.StatusInternalServerError, "failed to create user")
		return
	}

	writeJSON(w, http.StatusCreated, map[string]any{
		"message": "user registered successfully",
		"user":    user,
	})
}

func loginHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var req loginRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON request body")
		return
	}

	username := strings.TrimSpace(req.Username)
	if username == "" || req.Password == "" {
		writeError(w, http.StatusBadRequest, "username and password are required")
		return
	}

	var user User
	var storedHash string
	err := DB.QueryRowContext(
		r.Context(),
		`SELECT id, username, password_hash, COALESCE(avatar_url, ''), created_at
		 FROM users
		 WHERE username = $1`,
		username,
	).Scan(&user.ID, &user.Username, &storedHash, &user.AvatarURL, &user.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) || !verifyPassword(req.Password, storedHash) {
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusInternalServerError, "failed to query user")
			return
		}
		writeError(w, http.StatusUnauthorized, "invalid username or password")
		return
	}

	token, err := issueToken(user.ID, user.Username)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to generate session token")
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"message": "login successful",
		"token":   token,
		"user":    user,
	})
}
