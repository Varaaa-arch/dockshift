package security

import (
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
