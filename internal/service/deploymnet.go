package service

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"dockshift/internal/repository"
)

var (
	ErrInvalidDeploymentID = errors.New(
		"deployment ID is required",
	)
	ErrInvalidImageTag = errors.New(
		"image tag is required",
	)
	ErrInvalidDeploymentState = errors.New(
		"deployment state is required",
	)
	ErrInvalidIdempotencyKey = errors.New(
		"idempotency key is required",
	)
)

type DeploymentService struct {
	deployments *repository.DeploymentRepository
}

func NewDeploymentService(
	deployments *repository.DeploymentRepository,
) *DeploymentService {
	return &DeploymentService{
		deployments: deployments,
	}
}

func (s *DeploymentService) Create(
	ctx context.Context,
	deployment repository.Deployment,
) error {
	deployment.ID = strings.TrimSpace(deployment.ID)
	deployment.ProjectID = strings.TrimSpace(
		deployment.ProjectID,
	)
	deployment.ImageTag = strings.TrimSpace(
		deployment.ImageTag,
	)
	deployment.State = strings.TrimSpace(
		deployment.State,
	)
	deployment.IdempotencyKey = strings.TrimSpace(
		deployment.IdempotencyKey,
	)

	if deployment.ID == "" {
		return ErrInvalidDeploymentID
	}

	if deployment.ProjectID == "" {
		return ErrInvalidProjectID
	}

	if deployment.ImageTag == "" {
		return ErrInvalidImageTag
	}

	if deployment.State == "" {
		return ErrInvalidDeploymentState
	}

	if deployment.IdempotencyKey == "" {
		return ErrInvalidIdempotencyKey
	}

	if err := s.deployments.Create(ctx, deployment); err != nil {
		return fmt.Errorf("create deployment: %w", err)
	}

	return nil
}

func (s *DeploymentService) FindByID(
	ctx context.Context,
	id string,
) (*repository.Deployment, error) {
	id = strings.TrimSpace(id)

	if id == "" {
		return nil, ErrInvalidDeploymentID
	}

	deployment, err := s.deployments.FindByID(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("find deployment: %w", err)
	}

	return deployment, nil
}

func (s *DeploymentService) FindByIdempotencyKey(
	ctx context.Context,
	key string,
) (*repository.Deployment, error) {
	key = strings.TrimSpace(key)

	if key == "" {
		return nil, ErrInvalidIdempotencyKey
	}

	deployment, err := s.deployments.FindByIdempotencyKey(
		ctx,
		key,
	)
	if err != nil {
		return nil, fmt.Errorf(
			"find deployment by idempotency key: %w",
			err,
		)
	}

	return deployment, nil
}

func (s *DeploymentService) ListByProjectID(
	ctx context.Context,
	projectID string,
) ([]repository.Deployment, error) {
	projectID = strings.TrimSpace(projectID)

	if projectID == "" {
		return nil, ErrInvalidProjectID
	}

	deployments, err := s.deployments.ListByProjectID(
		ctx,
		projectID,
	)
	if err != nil {
		return nil, fmt.Errorf("list deployments: %w", err)
	}

	return deployments, nil
}
