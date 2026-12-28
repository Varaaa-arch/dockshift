package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

var ErrInvalidPairing = errors.New(
	"invalid, expired, or consumed pairing code",
)

type PairingRepository struct {
	db *sql.DB
}

func NewPairingRepository(db *sql.DB) *PairingRepository {
	return &PairingRepository{db: db}
}

func (r *PairingRepository) Create(
	ctx context.Context,
	codeHash string,
	nodeName string,
	createdAt int64,
	expiresAt int64,
) error {
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO agent_pairings (
			code_hash,
			node_name,
			created_at,
			expires_at
		)
		VALUES (?, ?, ?, ?)
	`, codeHash, nodeName, createdAt, expiresAt)

	return err
}

func (r *PairingRepository) Consume(
	ctx context.Context,
	codeHash string,
	nodeID string,
	tokenHash string,
	now int64,
) (*Node, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin pairing: %w", err)
	}
	defer tx.Rollback()

	var nodeName string

	err = tx.QueryRowContext(ctx, `
		UPDATE agent_pairings
		SET consumed_at = ?
		WHERE code_hash = ?
		  AND consumed_at IS NULL
		  AND expires_at > ?
		RETURNING node_name
	`, now, codeHash, now).Scan(&nodeName)

	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrInvalidPairing
	}

	if err != nil {
		return nil, fmt.Errorf("consume pairing code: %w", err)
	}

	_, err = tx.ExecContext(ctx, `
		INSERT INTO nodes (
			id,
			name,
			agent_token_hash,
			status
		)
		VALUES (?, ?, ?, ?)
	`, nodeID, nodeName, tokenHash, "OFFLINE")

	if err != nil {
		return nil, fmt.Errorf("create paired node: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit pairing: %w", err)
	}

	return &Node{
		ID:             nodeID,
		Name:           nodeName,
		AgentTokenHash: tokenHash,
		Status:         "OFFLINE",
	}, nil
}
