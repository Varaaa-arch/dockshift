package service

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"dockshift/internal/deployment"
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
)

type DeploymentService struct {
	deployments *repository.DeploymentRepository
	projects    *repository.ProjectRepository
	requests    *repository.DeploymentRequestRepository
	tasks       *repository.AgentTaskRepository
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
	record repository.Deployment,
) error {
	record.ID = strings.TrimSpace(record.ID)
	record.ProjectID = strings.TrimSpace(
		record.ProjectID,
	)
	record.ImageTag = strings.TrimSpace(
		record.ImageTag,
	)
	record.Kind = deployment.Kind(
		strings.TrimSpace(string(record.Kind)),
	)
	record.State = deployment.State(
		strings.TrimSpace(string(record.State)),
	)

	if record.ID == "" {
		return ErrInvalidDeploymentID
	}

	if record.ProjectID == "" {
		return ErrInvalidProjectID
	}

	if record.ImageTag == "" {
		return ErrInvalidImageTag
	}

	if record.Kind == "" {
		record.Kind = deployment.KindDeploy
	}

	kind, err := deployment.ParseKind(string(record.Kind))
	if err != nil {
		return fmt.Errorf("invalid deployment kind: %w", err)
	}

	if record.State == "" {
		return ErrInvalidDeploymentState
	}

	state, err := deployment.ParseState(string(record.State))
	if err != nil {
		return fmt.Errorf("invalid deployment state: %w", err)
	}

	record.Kind = kind
	record.State = state

	if err := s.deployments.Create(ctx, record); err != nil {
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

	record, err := s.deployments.FindByID(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("find deployment: %w", err)
	}

	return record, nil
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

func (s *DeploymentService) FindActiveByProjectID(
	ctx context.Context,
	projectID string,
) (*repository.Deployment, error) {
	projectID = strings.TrimSpace(projectID)

	if projectID == "" {
		return nil, ErrInvalidProjectID
	}

	record, err := s.deployments.FindActiveByProjectID(
		ctx,
		projectID,
	)
	if err != nil {
		return nil, fmt.Errorf("find active deployment: %w", err)
	}

	return record, nil
}

func (s *DeploymentService) UpdateState(
	ctx context.Context,
	id string,
	next deployment.State,
	source deployment.Source,
	expectedVersion uint64,
) (*repository.Deployment, deployment.TransitionResult, error) {
	id = strings.TrimSpace(id)

	if id == "" {
		return nil, deployment.TransitionResult{}, ErrInvalidDeploymentID
	}

	record, result, err := s.deployments.UpdateState(
		ctx,
		id,
		next,
		source,
		expectedVersion,
	)
	if err != nil {
		return nil, deployment.TransitionResult{}, fmt.Errorf(
			"update deployment state: %w",
			err,
		)
	}

	return record, result, nil
}

func (s *DeploymentService) SetActiveDeployment(
	ctx context.Context,
	projectID string,
	deploymentID string,
) error {
	projectID = strings.TrimSpace(projectID)
	deploymentID = strings.TrimSpace(deploymentID)

	if projectID == "" {
		return ErrInvalidProjectID
	}

	if deploymentID == "" {
		return ErrInvalidDeploymentID
	}

	if err := s.deployments.SetActiveDeployment(
		ctx,
		projectID,
		deploymentID,
	); err != nil {
		return fmt.Errorf("set active deployment: %w", err)
	}

	return nil
}
