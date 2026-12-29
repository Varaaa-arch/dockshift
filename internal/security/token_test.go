package security

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"testing"
	"time"
)

func TestIssueAndVerifyToken(t *testing.T) {
	manager := NewTokenManager(time.Hour)

	token, err := manager.Issue("user-123")
	if err != nil {
		t.Fatal(err)
	}

	session, err := manager.Verify(token)
	if err != nil {
		t.Fatal(err)
	}

	if session.UserID != "user-123" {
		t.Fatalf("unexpected user ID: %s", session.UserID)
	}
}

func TestRejectInvalidToken(t *testing.T) {
	manager := NewTokenManager(time.Hour)

	_, err := manager.Verify("invalid-token")

	if !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("expected invalid token error, got %v", err)
	}
}

func TestRejectExpiredToken(t *testing.T) {
	manager := NewTokenManager(0)

	token, err := manager.Issue("user-123")
	if err != nil {
		t.Fatal(err)
	}

	_, err = manager.Verify(token)

	if !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("expected expired token error, got %v", err)
	}
}

func TestSessionTokensStoredHashed(t *testing.T) {
	manager := NewTokenManager(time.Hour)

	token, err := manager.Issue("user-123")
	if err != nil {
		t.Fatal(err)
	}

	hash := sha256.Sum256([]byte(token))

	manager.mu.RLock()
	defer manager.mu.RUnlock()

	if len(manager.sessions) != 1 {
		t.Fatalf("expected 1 session, got %d", len(manager.sessions))
	}

	session, ok := manager.sessions[hash]
	if !ok {
		t.Fatal("session map is not keyed by SHA-256 hash of token")
	}

	if session.UserID != "user-123" {
		t.Fatalf("unexpected user ID: %s", session.UserID)
	}

	rawToken, err := hex.DecodeString(token)
	if err != nil || len(rawToken) != 32 {
		t.Fatalf("unexpected token format: %v", err)
	}

	var rawKey [32]byte
	copy(rawKey[:], rawToken)

	if rawKey == hash {
		t.Fatal("raw token bytes match stored session key")
	}

	if _, ok := manager.sessions[rawKey]; ok {
		t.Fatal("session map uses raw token as key")
	}
}

func TestIssuedTokensAreUnique(t *testing.T) {
	manager := NewTokenManager(time.Hour)

	first, err := manager.Issue("user-123")
	if err != nil {
		t.Fatal(err)
	}

	second, err := manager.Issue("user-123")
	if err != nil {
		t.Fatal(err)
	}

	if first == second {
		t.Fatal("issued tokens must be unique")
	}
}
