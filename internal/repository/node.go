package repository

import (
	"context"
	"database/sql"
)

type Node struct {
	ID             string
	Name           string
	AgentTokenHash string
	Status         string
	LastSeenAt     sql.NullString
}

type NodeRepository struct {
	db *sql.DB
}

func NewNodeRepository(db *sql.DB) *NodeRepository {
	return &NodeRepository{db: db}
}

func (r *NodeRepository) Create(
	ctx context.Context,
	node Node,
) error {
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO nodes (
			id,
			name,
			agent_token_hash,
			status
		)
		VALUES (?, ?, ?, ?)
	`,
		node.ID,
		node.Name,
		node.AgentTokenHash,
		node.Status,
	)

	return err
}

func (r *NodeRepository) FindByID(
	ctx context.Context,
	id string,
) (*Node, error) {
	row := r.db.QueryRowContext(ctx, `
		SELECT
			id,
			name,
			agent_token_hash,
			status,
			last_seen_at
		FROM nodes
		WHERE id = ?
	`, id)

	return scanNode(row)
}

func (r *NodeRepository) FindByTokenHash(
	ctx context.Context,
	tokenHash string,
) (*Node, error) {
	row := r.db.QueryRowContext(ctx, `
		SELECT
			id,
			name,
			agent_token_hash,
			status,
			last_seen_at
		FROM nodes
		WHERE agent_token_hash = ?
	`, tokenHash)

	return scanNode(row)
}

func (r *NodeRepository) UpdateHeartbeat(
	ctx context.Context,
	id string,
	status string,
) error {
	result, err := r.db.ExecContext(ctx, `
		UPDATE nodes
		SET
			status = ?,
			last_seen_at = CURRENT_TIMESTAMP
		WHERE id = ?
	`, status, id)
	if err != nil {
		return err
	}

	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}

	if affected == 0 {
		return sql.ErrNoRows
	}

	return nil
}

func scanNode(row *sql.Row) (*Node, error) {
	var node Node

	err := row.Scan(
		&node.ID,
		&node.Name,
		&node.AgentTokenHash,
		&node.Status,
		&node.LastSeenAt,
	)
	if err != nil {
		return nil, err
	}

	return &node, nil
}
