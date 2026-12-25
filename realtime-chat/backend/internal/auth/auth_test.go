package auth

import (
	"testing"
	"time"
)

func TestPasswordHashingAndTokens(t *testing.T) {
	hash, err := HashPassword("correctHorseBattery7")
	if err != nil {
		t.Fatalf("HashPassword failed: %v", err)
	}
	if !VerifyPassword("correctHorseBattery7", hash) {
		t.Fatal("expected VerifyPassword to succeed for matching password")
	}
	if VerifyPassword("wrongPassword", hash) {
		t.Fatal("expected VerifyPassword to fail for wrong password")
	}

	if _, err := NewTokenManager("short", time.Hour); err == nil {
		t.Fatal("expected NewTokenManager to reject short secret")
	}

	tm, err := NewTokenManager("0123456789abcdef0123456789abcdef", time.Hour)
	if err != nil {
		t.Fatalf("NewTokenManager failed: %v", err)
	}
	tok, err := tm.Issue(42, "alice")
	if err != nil {
		t.Fatalf("Issue failed: %v", err)
	}
	claims, err := tm.Verify(tok)
	if err != nil {
		t.Fatalf("Verify failed: %v", err)
	}
	if claims.UserID != 42 || claims.Username != "alice" {
		t.Fatalf("unexpected claims: %+v", claims)
	}
	if _, err := tm.Verify(tok + "tamper"); err == nil {
		t.Fatal("expected tampered token to fail verification")
	}
}
