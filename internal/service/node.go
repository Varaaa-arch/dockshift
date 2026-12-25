package service

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"dockshift/internal/repository"
)

var (
	ErrInvalidNodeID         = errors.New("node ID is required")
	ErrInvalidNodeName       = errors.New("node name is required")
	ErrInvalidAgentTokenHash = errors.New("agent token hash is required")
	ErrInvalidNodeStatus     = errors.New("node status is required")
)

type NodeService struct {
	nodes *repository.NodeRepository
}

func NewNodeService(
	nodes *repository.NodeRepository,
) *NodeService {
	return &NodeService{nodes: nodes}
}

func (s *NodeService) Create(
	ctx context.Context,
	node repository.Node,
) error {
	node.ID = strings.TrimSpace(node.ID)
	node.Name = strings.TrimSpace(node.Name)
	node.Status = strings.TrimSpace(node.Status)

	if node.ID == "" {
		return ErrInvalidNodeID
	}

	if node.Name == "" {
		return ErrInvalidNodeName
	}

	if strings.TrimSpace(node.AgentTokenHash) == "" {
		return ErrInvalidAgentTokenHash
	}

	if node.Status == "" {
		return ErrInvalidNodeStatus
	}

	if err := s.nodes.Create(ctx, node); err != nil {
		return fmt.Errorf("create node: %w", err)
	}

	return nil
}

func (s *NodeService) FindByID(
	ctx context.Context,
	id string,
) (*repository.Node, error) {
	id = strings.TrimSpace(id)

	if id == "" {
		return nil, ErrInvalidNodeID
	}

	node, err := s.nodes.FindByID(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("find node: %w", err)
	}

	return node, nil
}

func (s *NodeService) FindByTokenHash(
	ctx context.Context,
	tokenHash string,
) (*repository.Node, error) {
	if strings.TrimSpace(tokenHash) == "" {
		return nil, ErrInvalidAgentTokenHash
	}

	node, err := s.nodes.FindByTokenHash(ctx, tokenHash)
	if err != nil {
		return nil, fmt.Errorf("find node by token: %w", err)
	}

	return node, nil
}

func (s *NodeService) UpdateHeartbeat(
	ctx context.Context,
	id string,
	status string,
) error {
	id = strings.TrimSpace(id)
	status = strings.TrimSpace(status)

	if id == "" {
		return ErrInvalidNodeID
	}

	if status == "" {
		return ErrInvalidNodeStatus
	}

	if err := s.nodes.UpdateHeartbeat(
		ctx,
		id,
		status,
	); err != nil {
		return fmt.Errorf("update heartbeat: %w", err)
	}

	return nil
}
