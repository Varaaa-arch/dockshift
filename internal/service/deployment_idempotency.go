package service

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"dockshift/internal/deployment"
	"dockshift/internal/repository"
	"dockshift/internal/task"
)

const maxIdempotentAttempts = 3

var (
	ErrInvalidActorID            = errors.New("actor ID is required")
	ErrRollbackTargetNotEligible = errors.New(
		"rollback target has not reached active",
	)
	ErrRollbackTargetIsCurrent = errors.New(
		"rollback target is the current active deployment",
	)
	ErrNoActiveDeployment = errors.New(
		"project has no active deployment",
	)
	ErrDeploymentOperationFailed = errors.New(
		"deployment operation failed",
	)
	ErrDeploymentServiceNotConfigured = errors.New(
		"deployment idempotency repositories are not configured",
	)
)

// RollbackTargetNotEligibleError identifies a target deployment that
// has not reached the active lifecycle state (directly or historically
// via rolled_back).
type RollbackTargetNotEligibleError struct {
	TargetID string
	State    deployment.State
}

func (e *RollbackTargetNotEligibleError) Error() string {
	return fmt.Sprintf(
		"rollback target %q in state %q has not reached active",
		e.TargetID,
		e.State,
	)
}

func (e *RollbackTargetNotEligibleError) Unwrap() error {
	return ErrRollbackTargetNotEligible
}

// RollbackTargetIsCurrentError identifies a rollback request whose
// target is already the project's current active deployment.
type RollbackTargetIsCurrentError struct {
	ProjectID string
	TargetID  string
}

func (e *RollbackTargetIsCurrentError) Error() string {
	return fmt.Sprintf(
		"rollback target %q is already the current active deployment for project %q",
		e.TargetID,
		e.ProjectID,
	)
}

func (e *RollbackTargetIsCurrentError) Unwrap() error {
	return ErrRollbackTargetIsCurrent
}

// NoActiveDeploymentError identifies a rollback request for a project
// that has no current active deployment pointer.
type NoActiveDeploymentError struct {
	ProjectID string
}

func (e *NoActiveDeploymentError) Error() string {
	return fmt.Sprintf(
		"project %q has no active deployment",
		e.ProjectID,
	)
}

func (e *NoActiveDeploymentError) Unwrap() error {
	return ErrNoActiveDeployment
}

// DeploymentOperationError is returned for unexpected persistence
// failures. Its message is intentionally sanitized so raw SQLite errors
// are not exposed to callers; the underlying error remains available
// through Unwrap.
type DeploymentOperationError struct {
	Operation string
	Err       error
}

func (e *DeploymentOperationError) Error() string {
	if e.Operation == "" {
		return ErrDeploymentOperationFailed.Error()
	}

	return fmt.Sprintf(
		"%s: %s",
		e.Operation,
		ErrDeploymentOperationFailed,
	)
}

func (e *DeploymentOperationError) Unwrap() error {
	return e.Err
}

func (e *DeploymentOperationError) Is(target error) bool {
	return target == ErrDeploymentOperationFailed
}

type DeployInput struct {
	ProjectID      string
	ActorID        string
	IdempotencyKey string
	ImageTag       string
}

type RollbackInput struct {
	ProjectID          string
	ActorID            string
	IdempotencyKey     string
	TargetDeploymentID string
}

type DeploymentOperationResult struct {
	Deployment repository.Deployment
	Request    repository.DeploymentRequest
	Task       *repository.AgentTask
	Replay     bool
}

// NewDeploymentServiceWithIdempotency constructs the idempotent deploy and
// rollback service. When no explicit task repository is supplied, one is
// derived from the deployment repository's database handle so deployment,
// request, and initial agent task creation stay in one transaction.
func NewDeploymentServiceWithIdempotency(
	deployments *repository.DeploymentRepository,
	projects *repository.ProjectRepository,
	requests *repository.DeploymentRequestRepository,
	taskRepositories ...*repository.AgentTaskRepository,
) *DeploymentService {
	var tasks *repository.AgentTaskRepository

	if len(taskRepositories) > 0 && taskRepositories[0] != nil {
		tasks = taskRepositories[0]
	} else if deployments != nil {
		tasks = deployments.AgentTaskRepository()
	}

	return &DeploymentService{
		deployments: deployments,
		projects:    projects,
		requests:    requests,
		tasks:       tasks,
	}
}

func (s *DeploymentService) Deploy(
	ctx context.Context,
	input DeployInput,
) (*DeploymentOperationResult, error) {
	if s == nil ||
		s.deployments == nil ||
		s.projects == nil ||
		s.requests == nil ||
		s.tasks == nil {
		return nil, ErrDeploymentServiceNotConfigured
	}

	projectID := strings.TrimSpace(input.ProjectID)
	if projectID == "" {
		return nil, ErrInvalidProjectID
	}

	actorID := strings.TrimSpace(input.ActorID)
	if actorID == "" {
		return nil, ErrInvalidActorID
	}

	imageTag := strings.TrimSpace(input.ImageTag)
	if imageTag == "" {
		return nil, ErrInvalidImageTag
	}

	keyHash, err := deployment.HashIdempotencyKey(
		input.IdempotencyKey,
	)
	if err != nil {
		return nil, err
	}

	requestHash, err := deployment.HashDeployRequest(
		projectID,
		imageTag,
	)
	if err != nil {
		return nil, err
	}

	params := idempotentOperationParams{
		operation:   "deploy deployment",
		kind:        deployment.KindDeploy,
		projectID:   projectID,
		actorID:     actorID,
		keyHash:     keyHash,
		requestHash: requestHash,
	}

	return s.executeIdempotent(
		ctx,
		params,
		func(
			ctx context.Context,
			repos idempotentRepositories,
		) (builtDeployment, error) {
			return buildDeployRecord(
				ctx,
				repos,
				projectID,
				imageTag,
			)
		},
	)
}

func (s *DeploymentService) Rollback(
	ctx context.Context,
	input RollbackInput,
) (*DeploymentOperationResult, error) {
	if s == nil ||
		s.deployments == nil ||
		s.projects == nil ||
		s.requests == nil ||
		s.tasks == nil {
		return nil, ErrDeploymentServiceNotConfigured
	}

	projectID := strings.TrimSpace(input.ProjectID)
	if projectID == "" {
		return nil, ErrInvalidProjectID
	}

	actorID := strings.TrimSpace(input.ActorID)
	if actorID == "" {
		return nil, ErrInvalidActorID
	}

	targetDeploymentID := strings.TrimSpace(
		input.TargetDeploymentID,
	)
	if targetDeploymentID == "" {
		return nil, ErrInvalidDeploymentID
	}

	keyHash, err := deployment.HashIdempotencyKey(
		input.IdempotencyKey,
	)
	if err != nil {
		return nil, err
	}

	requestHash, err := deployment.HashRollbackRequest(
		projectID,
		targetDeploymentID,
	)
	if err != nil {
		return nil, err
	}

	params := idempotentOperationParams{
		operation:   "rollback deployment",
		kind:        deployment.KindRollback,
		projectID:   projectID,
		actorID:     actorID,
		keyHash:     keyHash,
		requestHash: requestHash,
	}

	return s.executeIdempotent(
		ctx,
		params,
		func(
			ctx context.Context,
			repos idempotentRepositories,
		) (builtDeployment, error) {
			return buildRollbackRecord(
				ctx,
				repos,
				projectID,
				targetDeploymentID,
			)
		},
	)
}

func buildDeployRecord(
	ctx context.Context,
	repos idempotentRepositories,
	projectID string,
	imageTag string,
) (builtDeployment, error) {
	project, err := repos.projects.FindByID(ctx, projectID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return builtDeployment{}, &repository.ProjectNotFoundError{
				ID: projectID,
			}
		}

		return builtDeployment{}, err
	}

	nodeID, err := projectNodeID(projectID, project)
	if err != nil {
		return builtDeployment{}, err
	}

	inProgress, err := repos.deployments.FindInProgressByProjectID(
		ctx,
		projectID,
	)
	if err == nil {
		return builtDeployment{}, &repository.DeploymentInProgressError{
			ProjectID:    projectID,
			DeploymentID: inProgress.ID,
		}
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return builtDeployment{}, err
	}

	deploymentID, err := generateOperationID("dep")
	if err != nil {
		return builtDeployment{}, err
	}

	return builtDeployment{
		Deployment: repository.Deployment{
			ID:        deploymentID,
			ProjectID: projectID,
			ImageTag:  imageTag,
			Kind:      deployment.KindDeploy,
			State:     deployment.StateQueued,
		},
		NodeID: nodeID,
	}, nil
}

func buildRollbackRecord(
	ctx context.Context,
	repos idempotentRepositories,
	projectID string,
	targetDeploymentID string,
) (builtDeployment, error) {
	project, err := repos.projects.FindByID(ctx, projectID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return builtDeployment{}, &repository.ProjectNotFoundError{
				ID: projectID,
			}
		}

		return builtDeployment{}, err
	}

	nodeID, err := projectNodeID(projectID, project)
	if err != nil {
		return builtDeployment{}, err
	}

	target, err := repos.deployments.FindByID(ctx, targetDeploymentID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return builtDeployment{}, &repository.DeploymentNotFoundError{
				ID: targetDeploymentID,
			}
		}

		return builtDeployment{}, err
	}

	if target.ProjectID != projectID {
		return builtDeployment{}, &repository.CrossProjectDeploymentError{
			ProjectID:    projectID,
			DeploymentID: targetDeploymentID,
			Field:        "rollback_target_deployment_id",
		}
	}

	if target.State != deployment.StateActive &&
		target.State != deployment.StateRolledBack {
		return builtDeployment{}, &RollbackTargetNotEligibleError{
			TargetID: target.ID,
			State:    target.State,
		}
	}

	currentActive, err := repos.deployments.FindActiveByProjectID(
		ctx,
		projectID,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return builtDeployment{}, &NoActiveDeploymentError{
				ProjectID: projectID,
			}
		}

		return builtDeployment{}, err
	}

	if currentActive.State != deployment.StateActive {
		return builtDeployment{}, &NoActiveDeploymentError{
			ProjectID: projectID,
		}
	}

	if target.ID == currentActive.ID {
		return builtDeployment{}, &RollbackTargetIsCurrentError{
			ProjectID: projectID,
			TargetID:  target.ID,
		}
	}

	inProgress, err := repos.deployments.FindInProgressByProjectID(
		ctx,
		projectID,
	)
	if err == nil {
		return builtDeployment{}, &repository.DeploymentInProgressError{
			ProjectID:    projectID,
			DeploymentID: inProgress.ID,
		}
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return builtDeployment{}, err
	}

	deploymentID, err := generateOperationID("dep")
	if err != nil {
		return builtDeployment{}, err
	}

	return builtDeployment{
		Deployment: repository.Deployment{
			ID:        deploymentID,
			ProjectID: projectID,
			ImageTag:  target.ImageTag,
			Kind:      deployment.KindRollback,
			State:     deployment.StateQueued,
			ReplacesDeploymentID: sql.NullString{
				String: currentActive.ID,
				Valid:  true,
			},
			RollbackTargetDeploymentID: sql.NullString{
				String: target.ID,
				Valid:  true,
			},
		},
		NodeID: nodeID,
	}, nil
}

type builtDeployment struct {
	Deployment repository.Deployment
	NodeID     string
}

func projectNodeID(
	projectID string,
	project *repository.Project,
) (string, error) {
	if project == nil {
		return "", &repository.InvalidProjectNodeError{
			ProjectID: projectID,
			Reason:    "project is missing",
		}
	}

	nodeID := strings.TrimSpace(project.NodeID)
	if nodeID == "" {
		return "", &repository.InvalidProjectNodeError{
			ProjectID: projectID,
			NodeID:    project.NodeID,
			Reason:    "project has no node",
		}
	}

	return nodeID, nil
}

type idempotentOperationParams struct {
	operation   string
	kind        deployment.Kind
	projectID   string
	actorID     string
	keyHash     string
	requestHash string
}

type idempotentRepositories struct {
	deployments *repository.DeploymentRepository
	projects    *repository.ProjectRepository
	requests    *repository.DeploymentRequestRepository
	tasks       *repository.AgentTaskRepository
}

type buildDeploymentFunc func(
	ctx context.Context,
	repos idempotentRepositories,
) (builtDeployment, error)

func (s *DeploymentService) executeIdempotent(
	ctx context.Context,
	params idempotentOperationParams,
	build buildDeploymentFunc,
) (*DeploymentOperationResult, error) {
	var lastErr error

	for attempt := 0; attempt < maxIdempotentAttempts; attempt++ {
		result, retryable, err := s.tryIdempotent(
			ctx,
			params,
			build,
		)
		if err == nil {
			return result, nil
		}

		if busyErr := busyErrorFor(params.operation, err); busyErr != nil {
			return nil, busyErr
		}

		if !retryable {
			return nil, sanitizeServiceError(params.operation, err)
		}

		lastErr = err

		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}

	result, found, err := s.lookupExisting(ctx, params)
	if err != nil {
		if busyErr := busyErrorFor(
			params.operation,
			err,
		); busyErr != nil {
			return nil, busyErr
		}

		return nil, sanitizeServiceError(params.operation, err)
	}
	if found {
		return result, nil
	}

	if errors.Is(lastErr, repository.ErrDeploymentInProgress) ||
		errors.Is(lastErr, repository.ErrIdempotencyConflict) ||
		errors.Is(lastErr, repository.ErrConcurrentTaskConflict) {
		return nil, lastErr
	}

	return nil, sanitizeServiceError(params.operation, lastErr)
}

func (s *DeploymentService) tryIdempotent(
	ctx context.Context,
	params idempotentOperationParams,
	build buildDeploymentFunc,
) (*DeploymentOperationResult, bool, error) {
	var result *DeploymentOperationResult
	var insertPhase bool

	err := s.deployments.WithTransaction(
		ctx,
		func(tx *sql.Tx) error {
			repos := idempotentRepositories{
				deployments: s.deployments.WithTx(tx),
				projects:    s.projects.WithTx(tx),
				requests:    s.requests.WithTx(tx),
				tasks:       s.tasks.WithTx(tx),
			}

			existing, err := repos.requests.FindByScopeAndKey(
				ctx,
				params.projectID,
				params.actorID,
				params.kind,
				params.keyHash,
			)
			if err == nil {
				resolved, resolveErr := resolveExistingRequest(
					ctx,
					repos.deployments,
					repos.tasks,
					existing,
					params,
				)
				if resolveErr != nil {
					return resolveErr
				}

				result = resolved

				return nil
			}
			if !errors.Is(err, sql.ErrNoRows) &&
				!errors.Is(err, repository.ErrDeploymentRequestNotFound) {
				return err
			}

			built, err := build(ctx, repos)
			if err != nil {
				return err
			}
			deploymentRecord := built.Deployment

			requestID, err := generateOperationID("req")
			if err != nil {
				return err
			}

			taskID, err := generateOperationID("task")
			if err != nil {
				return err
			}

			requestRecord := repository.DeploymentRequest{
				ID:                 requestID,
				ProjectID:          params.projectID,
				DeploymentID:       deploymentRecord.ID,
				ActorID:            params.actorID,
				OperationKind:      params.kind,
				IdempotencyKeyHash: params.keyHash,
				RequestHash:        params.requestHash,
			}

			insertPhase = true

			if err := repos.deployments.Create(
				ctx,
				deploymentRecord,
			); err != nil {
				return err
			}

			if err := repos.requests.Create(
				ctx,
				requestRecord,
			); err != nil {
				return err
			}

			taskRecord := repository.AgentTask{
				ID:           taskID,
				DeploymentID: deploymentRecord.ID,
				NodeID:       built.NodeID,
				Status:       task.StatusPending,
				Attempt:      0,
				MaxAttempts:  task.DefaultMaxAttempts,
			}
			if err := repos.tasks.Create(ctx, taskRecord); err != nil {
				return err
			}

			storedDeployment, err := repos.deployments.FindByID(
				ctx,
				deploymentRecord.ID,
			)
			if err != nil {
				return err
			}

			storedRequest, err := repos.requests.FindByScopeAndKey(
				ctx,
				params.projectID,
				params.actorID,
				params.kind,
				params.keyHash,
			)
			if err != nil {
				return err
			}

			storedTask, err := repos.tasks.FindByDeploymentID(
				ctx,
				deploymentRecord.ID,
			)
			if err != nil {
				return err
			}

			result = &DeploymentOperationResult{
				Deployment: *storedDeployment,
				Request:    *storedRequest,
				Task:       storedTask,
				Replay:     false,
			}

			return nil
		},
	)
	if err != nil {
		if insertPhase &&
			(errors.Is(err, repository.ErrIdempotencyConflict) ||
				errors.Is(err, repository.ErrDeploymentInProgress) ||
				errors.Is(err, repository.ErrConcurrentTaskConflict) ||
				repository.IsUniqueConstraintError(err)) {
			return nil, true, err
		}

		return nil, false, err
	}

	return result, false, nil
}

func (s *DeploymentService) lookupExisting(
	ctx context.Context,
	params idempotentOperationParams,
) (*DeploymentOperationResult, bool, error) {
	existing, err := s.requests.FindByScopeAndKey(
		ctx,
		params.projectID,
		params.actorID,
		params.kind,
		params.keyHash,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) ||
			errors.Is(err, repository.ErrDeploymentRequestNotFound) {
			return nil, false, nil
		}

		return nil, false, err
	}

	result, err := resolveExistingRequest(
		ctx,
		s.deployments,
		s.tasks,
		existing,
		params,
	)
	if err != nil {
		return nil, false, err
	}

	return result, true, nil
}

func resolveExistingRequest(
	ctx context.Context,
	deployments *repository.DeploymentRepository,
	tasks *repository.AgentTaskRepository,
	existing *repository.DeploymentRequest,
	params idempotentOperationParams,
) (*DeploymentOperationResult, error) {
	if existing.RequestHash != params.requestHash {
		return nil, &repository.IdempotencyConflictError{
			ProjectID:     params.projectID,
			ActorID:       params.actorID,
			OperationKind: params.kind,
			DeploymentID:  existing.DeploymentID,
		}
	}

	record, err := deployments.FindByID(ctx, existing.DeploymentID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, &repository.DeploymentNotFoundError{
				ID: existing.DeploymentID,
			}
		}

		return nil, err
	}

	result := &DeploymentOperationResult{
		Deployment: *record,
		Request:    *existing,
		Replay:     true,
	}

	if tasks != nil {
		taskRecord, err := tasks.FindByDeploymentID(
			ctx,
			existing.DeploymentID,
		)
		if err == nil {
			result.Task = taskRecord
		} else if !errors.Is(err, repository.ErrTaskNotFound) {
			return nil, err
		}
	}

	return result, nil
}

func busyErrorFor(
	operation string,
	err error,
) *repository.DatabaseBusyError {
	if err == nil {
		return nil
	}

	if !errors.Is(err, repository.ErrDatabaseBusy) &&
		!repository.IsBusyError(err) {
		return nil
	}

	return &repository.DatabaseBusyError{
		Operation: operation,
		Err:       err,
	}
}

func sanitizeServiceError(operation string, err error) error {
	if err == nil {
		return nil
	}

	if isSafeServiceError(err) {
		return err
	}

	return &DeploymentOperationError{
		Operation: operation,
		Err:       err,
	}
}

func isSafeServiceError(err error) bool {
	switch {
	case errors.Is(err, deployment.ErrInvalidIdempotencyKey),
		errors.Is(err, deployment.ErrInvalidRequestFingerprint),
		errors.Is(err, deployment.ErrUnknownKind),
		errors.Is(err, deployment.ErrUnknownState),
		errors.Is(err, repository.ErrInvalidDeploymentRequest),
		errors.Is(err, repository.ErrProjectNotFound),
		errors.Is(err, repository.ErrDeploymentNotFound),
		errors.Is(err, repository.ErrCrossProjectDeployment),
		errors.Is(err, repository.ErrDeploymentInProgress),
		errors.Is(err, repository.ErrIdempotencyConflict),
		errors.Is(err, repository.ErrDatabaseBusy),
		errors.Is(err, repository.ErrInvalidAgentTask),
		errors.Is(err, repository.ErrInvalidProjectNode),
		errors.Is(err, repository.ErrConcurrentTaskConflict),
		errors.Is(err, task.ErrUnknownStatus),
		errors.Is(err, ErrInvalidProjectID),
		errors.Is(err, ErrInvalidDeploymentID),
		errors.Is(err, ErrInvalidImageTag),
		errors.Is(err, ErrInvalidActorID),
		errors.Is(err, ErrRollbackTargetNotEligible),
		errors.Is(err, ErrRollbackTargetIsCurrent),
		errors.Is(err, ErrNoActiveDeployment),
		errors.Is(err, context.Canceled),
		errors.Is(err, context.DeadlineExceeded):
		return true
	default:
		return false
	}
}

func generateOperationID(prefix string) (string, error) {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}

	return prefix + "_" + hex.EncodeToString(raw), nil
}
