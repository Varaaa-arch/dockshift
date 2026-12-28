package security

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
)

var ErrInvalidAgentToken = errors.New("invalid agent token")

func GenerateAgentToken() (string, error) {
	raw := make([]byte, 32)

	if _, err := rand.Read(raw); err != nil {
		return "", err
	}

	return hex.EncodeToString(raw), nil
}

func HashAgentToken(token string) (string, error) {
	raw, err := hex.DecodeString(token)
	if err != nil || len(raw) != 32 {
		return "", ErrInvalidAgentToken
	}

	hash := sha256.Sum256(raw)

	return hex.EncodeToString(hash[:]), nil
}
