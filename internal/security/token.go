package security

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"sync"
	"time"
)

var ErrInvalidToken = errors.New("invalid or expired token")

type Session struct {
	UserID    string
	ExpiresAt time.Time
}

type TokenManager struct {
	mu       sync.RWMutex
	sessions map[[32]byte]Session
	ttl      time.Duration
}

func NewTokenManager(ttl time.Duration) *TokenManager {
	return &TokenManager{
		sessions: make(map[[32]byte]Session),
		ttl:      ttl,
	}
}

func (m *TokenManager) Issue(userID string) (string, error) {
	raw := make([]byte, 32)

	if _, err := rand.Read(raw); err != nil {
		return "", err
	}

	token := hex.EncodeToString(raw)
	hash := sha256.Sum256([]byte(token))

	m.mu.Lock()
	defer m.mu.Unlock()

	m.sessions[hash] = Session{
		UserID:    userID,
		ExpiresAt: time.Now().Add(m.ttl),
	}

	return token, nil
}

func (m *TokenManager) Verify(token string) (Session, error) {
	raw, err := hex.DecodeString(token)
	if err != nil || len(raw) != 32 {
		return Session{}, ErrInvalidToken
	}

	hash := sha256.Sum256([]byte(token))

	m.mu.RLock()
	session, ok := m.sessions[hash]
	m.mu.RUnlock()

	if !ok {
		return Session{}, ErrInvalidToken
	}

	if !time.Now().Before(session.ExpiresAt) {
		m.mu.Lock()
		delete(m.sessions, hash)
		m.mu.Unlock()

		return Session{}, ErrInvalidToken
	}

	return session, nil
}
