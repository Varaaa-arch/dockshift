package service

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"dockshift/internal/repository"
	"dockshift/internal/security"
)

var ErrInvalidPairingCode = errors.New("invalid pairing code")

const pairingTTL = 10 * time.Minute

type PairingService struct {
	pairings *repository.PairingRepository
}

type PairingCode struct {
	Code      string
	ExpiresAt time.Time
}

type PairedAgent struct {
	NodeID string
	Token  string
}

func NewPairingService(
	pairings *repository.PairingRepository,
) *PairingService {
	return &PairingService{pairings: pairings}
}

func (s *PairingService) Create(
	ctx context.Context,
	nodeName string,
) (*PairingCode, error) {
	nodeName = strings.TrimSpace(nodeName)

	if nodeName == "" || len(nodeName) > 100 {
		return nil, ErrInvalidNodeName
	}

	code, err := security.GenerateAgentToken()
	if err != nil {
		return nil, fmt.Errorf("generate pairing code: %w", err)
	}

	codeHash, err := security.HashAgentToken(code)
	if err != nil {
		return nil, fmt.Errorf("hash pairing code: %w", err)
	}

	now := time.Now().UTC()
	expiresAt := now.Add(pairingTTL)

	if err := s.pairings.Create(
		ctx,
		codeHash,
		nodeName,
		now.Unix(),
		expiresAt.Unix(),
	); err != nil {
		return nil, fmt.Errorf("create pairing: %w", err)
	}

	return &PairingCode{
		Code:      code,
		ExpiresAt: expiresAt.Truncate(time.Second),
	}, nil
}

func (s *PairingService) Pair(
	ctx context.Context,
	code string,
) (*PairedAgent, error) {
	codeHash, err := security.HashAgentToken(code)
	if err != nil {
		return nil, ErrInvalidPairingCode
	}

	token, err := security.GenerateAgentToken()
	if err != nil {
		return nil, fmt.Errorf("generate agent token: %w", err)
	}

	tokenHash, err := security.HashAgentToken(token)
	if err != nil {
		return nil, fmt.Errorf("hash agent token: %w", err)
	}

	idBytes := make([]byte, 16)

	if _, err := rand.Read(idBytes); err != nil {
		return nil, fmt.Errorf("generate node ID: %w", err)
	}

	nodeID := hex.EncodeToString(idBytes)

	_, err = s.pairings.Consume(
		ctx,
		codeHash,
		nodeID,
		tokenHash,
		time.Now().UTC().Unix(),
	)

	if errors.Is(err, repository.ErrInvalidPairing) {
		return nil, ErrInvalidPairingCode
	}

	if err != nil {
		return nil, fmt.Errorf("pair agent: %w", err)
	}

	return &PairedAgent{
		NodeID: nodeID,
		Token:  token,
	}, nil
}
