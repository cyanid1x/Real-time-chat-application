package auth

import (
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

const (
	pbkdf2Iterations = 210000
	pbkdf2KeyLen     = 32
	pbkdf2SaltLen    = 16
	DefaultTokenTTL  = 24 * time.Hour
	minSecretBytes   = 32
)

// Claims represents the authenticated user claims embedded in a signed bearer token.
type Claims struct {
	UserID   int64  `json:"uid"`
	Username string `json:"usr"`
	Exp      int64  `json:"exp"`
}

// TokenManager signs and verifies stateless HMAC-SHA256 bearer tokens.
type TokenManager struct {
	secret []byte
	ttl    time.Duration
}

// NewTokenManager constructs a TokenManager and refuses weak or empty secrets.
func NewTokenManager(secret string, ttl time.Duration) (*TokenManager, error) {
	trimmed := strings.TrimSpace(secret)
	if len(trimmed) < minSecretBytes {
		return nil, fmt.Errorf("token secret must be at least %d bytes", minSecretBytes)
	}
	if ttl <= 0 {
		ttl = DefaultTokenTTL
	}
	return &TokenManager{
		secret: []byte(trimmed),
		ttl:    ttl,
	}, nil
}

// Issue signs a bearer token for the given user.
func (m *TokenManager) Issue(userID int64, username string) (string, error) {
	if userID <= 0 || strings.TrimSpace(username) == "" {
		return "", errors.New("valid userID and username are required")
	}
	claims := Claims{
		UserID:   userID,
		Username: username,
		Exp:      time.Now().Add(m.ttl).Unix(),
	}
	payloadBytes, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	payloadEnc := base64.RawURLEncoding.EncodeToString(payloadBytes)

	mac := hmac.New(sha256.New, m.secret)
	mac.Write([]byte(payloadEnc))
	sigEnc := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return payloadEnc + "." + sigEnc, nil
}

// Verify checks the HMAC signature and expiration of a bearer token.
func (m *TokenManager) Verify(token string) (*Claims, error) {
	payloadEnc, sigEnc, ok := strings.Cut(token, ".")
	if !ok || payloadEnc == "" || sigEnc == "" {
		return nil, errors.New("malformed token")
	}

	gotSig, err := base64.RawURLEncoding.DecodeString(sigEnc)
	if err != nil {
		return nil, errors.New("invalid token signature encoding")
	}

	mac := hmac.New(sha256.New, m.secret)
	mac.Write([]byte(payloadEnc))
	if !hmac.Equal(gotSig, mac.Sum(nil)) {
		return nil, errors.New("invalid token signature")
	}

	payloadBytes, err := base64.RawURLEncoding.DecodeString(payloadEnc)
	if err != nil {
		return nil, errors.New("invalid token payload")
	}

	var claims Claims
	if err := json.Unmarshal(payloadBytes, &claims); err != nil {
		return nil, errors.New("invalid token claims")
	}
	if claims.UserID <= 0 || time.Now().Unix() > claims.Exp {
		return nil, errors.New("token expired or invalid")
	}
	return &claims, nil
}

// HashPassword derives a salted PBKDF2-HMAC-SHA256 password hash.
func HashPassword(password string) (string, error) {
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

// VerifyPassword compares a plaintext password against an encoded PBKDF2 hash in constant time.
func VerifyPassword(password, encodedHash string) bool {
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
