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
	Replay     bool
}

func NewDeploymentServiceWithIdempotency(
	deployments *repository.DeploymentRepository,
	projects *repository.ProjectRepository,
	requests *repository.DeploymentRequestRepository,
) *DeploymentService {
	return &DeploymentService{
		deployments: deployments,
		projects:    projects,
		requests:    requests,
	}
}

func (s *DeploymentService) Deploy(
	ctx context.Context,
	input DeployInput,
) (*DeploymentOperationResult, error) {
	if s == nil ||
		s.deployments == nil ||
		s.projects == nil ||
		s.requests == nil {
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
		) (repository.Deployment, error) {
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
		s.requests == nil {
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
		) (repository.Deployment, error) {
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
) (repository.Deployment, error) {
	if _, err := repos.projects.FindByID(ctx, projectID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return repository.Deployment{}, &repository.ProjectNotFoundError{
				ID: projectID,
			}
		}

		return repository.Deployment{}, err
	}

	inProgress, err := repos.deployments.FindInProgressByProjectID(
		ctx,
		projectID,
	)
	if err == nil {
		return repository.Deployment{}, &repository.DeploymentInProgressError{
			ProjectID:    projectID,
			DeploymentID: inProgress.ID,
		}
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return repository.Deployment{}, err
	}

	deploymentID, err := generateOperationID("dep")
	if err != nil {
		return repository.Deployment{}, err
	}

	return repository.Deployment{
		ID:        deploymentID,
		ProjectID: projectID,
		ImageTag:  imageTag,
		Kind:      deployment.KindDeploy,
		State:     deployment.StateQueued,
	}, nil
}

func buildRollbackRecord(
	ctx context.Context,
	repos idempotentRepositories,
	projectID string,
	targetDeploymentID string,
) (repository.Deployment, error) {
	if _, err := repos.projects.FindByID(ctx, projectID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return repository.Deployment{}, &repository.ProjectNotFoundError{
				ID: projectID,
			}
		}

		return repository.Deployment{}, err
	}

	target, err := repos.deployments.FindByID(ctx, targetDeploymentID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return repository.Deployment{}, &repository.DeploymentNotFoundError{
				ID: targetDeploymentID,
			}
		}

		return repository.Deployment{}, err
	}

	if target.ProjectID != projectID {
		return repository.Deployment{}, &repository.CrossProjectDeploymentError{
			ProjectID:    projectID,
			DeploymentID: targetDeploymentID,
			Field:        "rollback_target_deployment_id",
		}
	}

	if target.State != deployment.StateActive &&
		target.State != deployment.StateRolledBack {
		return repository.Deployment{}, &RollbackTargetNotEligibleError{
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
			return repository.Deployment{}, &NoActiveDeploymentError{
				ProjectID: projectID,
			}
		}

		return repository.Deployment{}, err
	}

	if currentActive.State != deployment.StateActive {
		return repository.Deployment{}, &NoActiveDeploymentError{
			ProjectID: projectID,
		}
	}

	if target.ID == currentActive.ID {
		return repository.Deployment{}, &RollbackTargetIsCurrentError{
			ProjectID: projectID,
			TargetID:  target.ID,
		}
	}

	inProgress, err := repos.deployments.FindInProgressByProjectID(
		ctx,
		projectID,
	)
	if err == nil {
		return repository.Deployment{}, &repository.DeploymentInProgressError{
			ProjectID:    projectID,
			DeploymentID: inProgress.ID,
		}
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return repository.Deployment{}, err
	}

	deploymentID, err := generateOperationID("dep")
	if err != nil {
		return repository.Deployment{}, err
	}

	return repository.Deployment{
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
	}, nil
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
}

type buildDeploymentFunc func(
	ctx context.Context,
	repos idempotentRepositories,
) (repository.Deployment, error)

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
		errors.Is(lastErr, repository.ErrIdempotencyConflict) {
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

			deploymentRecord, err := build(ctx, repos)
			if err != nil {
				return err
			}

			requestID, err := generateOperationID("req")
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

			result = &DeploymentOperationResult{
				Deployment: *storedDeployment,
				Request:    *storedRequest,
				Replay:     false,
			}

			return nil
		},
	)
	if err != nil {
		if insertPhase &&
			(errors.Is(err, repository.ErrIdempotencyConflict) ||
				errors.Is(err, repository.ErrDeploymentInProgress) ||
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

	return &DeploymentOperationResult{
		Deployment: *record,
		Request:    *existing,
		Replay:     true,
	}, nil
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
