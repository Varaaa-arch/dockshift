package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"dockshift/internal/deployment"
)

var (
	ErrDeploymentRequestNotFound = errors.New(
		"deployment request not found",
	)
	ErrInvalidDeploymentRequest = errors.New(
		"invalid deployment request",
	)
	ErrIdempotencyConflict  = errors.New("idempotency conflict")
	ErrDeploymentInProgress = errors.New(
		"deployment already in progress",
	)
	// ErrConcurrentDeployment is an alias for callers that describe the
	// in-progress deployment conflict as a concurrent deployment conflict.
	ErrConcurrentDeployment = ErrDeploymentInProgress
	ErrDatabaseBusy         = errors.New("database is busy")
)

// DeploymentRequestNotFoundError identifies a missing idempotency
// request while also matching sql.ErrNoRows for callers that use the
// standard sentinel.
type DeploymentRequestNotFoundError struct {
	ProjectID     string
	ActorID       string
	OperationKind deployment.Kind
	DeploymentID  string
}

func (e *DeploymentRequestNotFoundError) Error() string {
	if e.DeploymentID != "" {
		return fmt.Sprintf(
			"deployment request for deployment %q not found",
			e.DeploymentID,
		)
	}

	return fmt.Sprintf(
		"deployment request not found for project %q actor %q operation %q",
		e.ProjectID,
		e.ActorID,
		e.OperationKind,
	)
}

func (e *DeploymentRequestNotFoundError) Unwrap() error {
	return ErrDeploymentRequestNotFound
}

func (e *DeploymentRequestNotFoundError) Is(target error) bool {
	return target == sql.ErrNoRows
}

// InvalidDeploymentRequestError identifies a malformed persisted
// request record or repository input. It never contains raw
// idempotency keys.
type InvalidDeploymentRequestError struct {
	Field  string
	Reason string
}

func (e *InvalidDeploymentRequestError) Error() string {
	if e.Field == "" {
		return fmt.Sprintf("%s: %s", ErrInvalidDeploymentRequest, e.Reason)
	}

	return fmt.Sprintf(
		"%s: %s: %s",
		ErrInvalidDeploymentRequest,
		e.Field,
		e.Reason,
	)
}

func (e *InvalidDeploymentRequestError) Unwrap() error {
	return ErrInvalidDeploymentRequest
}

// IdempotencyConflictError identifies a scope/key that was already used
// with a different request fingerprint or that lost a concurrent insert
// race. It never contains the raw idempotency key.
type IdempotencyConflictError struct {
	ProjectID     string
	ActorID       string
	OperationKind deployment.Kind
	DeploymentID  string
}

func (e *IdempotencyConflictError) Error() string {
	if e.DeploymentID != "" {
		return fmt.Sprintf(
			"idempotency key conflict for project %q: existing deployment %q",
			e.ProjectID,
			e.DeploymentID,
		)
	}

	return fmt.Sprintf(
		"idempotency key conflict for project %q actor %q operation %q",
		e.ProjectID,
		e.ActorID,
		e.OperationKind,
	)
}

func (e *IdempotencyConflictError) Unwrap() error {
	return ErrIdempotencyConflict
}

// DeploymentInProgressError identifies that a project already has an
// in-progress deployment or lost a concurrent-deployment insert race.
type DeploymentInProgressError struct {
	ProjectID    string
	DeploymentID string
}

// ConcurrentDeploymentError is a descriptive alias for
// DeploymentInProgressError.
type ConcurrentDeploymentError = DeploymentInProgressError

func (e *DeploymentInProgressError) Error() string {
	if e.DeploymentID != "" {
		return fmt.Sprintf(
			"project %q already has deployment %q in progress",
			e.ProjectID,
			e.DeploymentID,
		)
	}

	return fmt.Sprintf(
		"project %q already has a deployment in progress",
		e.ProjectID,
	)
}

func (e *DeploymentInProgressError) Unwrap() error {
	return ErrDeploymentInProgress
}

// DatabaseBusyError surfaces SQLite BUSY/LOCKED errors with a safe
// message. The underlying error remains available through Unwrap.
type DatabaseBusyError struct {
	Operation string
	Err       error
}

func (e *DatabaseBusyError) Error() string {
	if e.Operation == "" {
		return ErrDatabaseBusy.Error()
	}

	return fmt.Sprintf("%s: %s", e.Operation, ErrDatabaseBusy)
}

func (e *DatabaseBusyError) Unwrap() error {
	return e.Err
}

func (e *DatabaseBusyError) Is(target error) bool {
	return target == ErrDatabaseBusy
}

type DeploymentRequest struct {
	ID                 string
	ProjectID          string
	DeploymentID       string
	ActorID            string
	OperationKind      deployment.Kind
	IdempotencyKeyHash string
	RequestHash        string
	CreatedAt          string
}

type DeploymentRequestRepository struct {
	db DBTX
}

func NewDeploymentRequestRepository(
	db *sql.DB,
) *DeploymentRequestRepository {
	return &DeploymentRequestRepository{db: db}
}

// WithTx returns a repository bound to the supplied transaction so
// callers can combine request persistence with deployment creation in
// one atomic unit.
func (r *DeploymentRequestRepository) WithTx(
	tx *sql.Tx,
) *DeploymentRequestRepository {
	return &DeploymentRequestRepository{db: tx}
}

// Create inserts a deployment request. Only SHA-256 hashes are stored;
// callers must hash raw keys before calling this method.
func (r *DeploymentRequestRepository) Create(
	ctx context.Context,
	request DeploymentRequest,
) error {
	operationKind, err := validateDeploymentRequest(request)
	if err != nil {
		return err
	}

	_, err = r.db.ExecContext(ctx, `
		INSERT INTO deployment_requests (
			id,
			project_id,
			deployment_id,
			actor_id,
			operation_kind,
			idempotency_key_hash,
			request_hash,
			created_at
		)
		VALUES (
			?,
			?,
			?,
			?,
			?,
			?,
			?,
			COALESCE(NULLIF(?, ''), CURRENT_TIMESTAMP)
		)
	`,
		request.ID,
		request.ProjectID,
		request.DeploymentID,
		request.ActorID,
		operationKind,
		request.IdempotencyKeyHash,
		request.RequestHash,
		request.CreatedAt,
	)
	if err != nil {
		if isDeploymentRequestScopeUniqueError(err) {
			return &IdempotencyConflictError{
				ProjectID:     request.ProjectID,
				ActorID:       request.ActorID,
				OperationKind: operationKind,
				DeploymentID:  request.DeploymentID,
			}
		}

		if IsBusyError(err) {
			return &DatabaseBusyError{
				Operation: "insert deployment request",
				Err:       err,
			}
		}

		return fmt.Errorf("insert deployment request: %w", err)
	}

	return nil
}

func (r *DeploymentRequestRepository) FindByScopeAndKey(
	ctx context.Context,
	projectID string,
	actorID string,
	operationKind deployment.Kind,
	idempotencyKeyHash string,
) (*DeploymentRequest, error) {
	projectID = strings.TrimSpace(projectID)
	actorID = strings.TrimSpace(actorID)

	if projectID == "" {
		return nil, &InvalidDeploymentRequestError{
			Field:  "project_id",
			Reason: "is required",
		}
	}

	if actorID == "" {
		return nil, &InvalidDeploymentRequestError{
			Field:  "actor_id",
			Reason: "is required",
		}
	}

	parsedKind, err := deployment.ParseKind(string(operationKind))
	if err != nil {
		return nil, err
	}

	if !isLowerSHA256Hex(idempotencyKeyHash) {
		return nil, &deployment.InvalidIdempotencyKeyError{
			Reason: "idempotency key hash must be a 64-character lowercase SHA-256 hex digest",
		}
	}

	row := r.db.QueryRowContext(ctx, `
		SELECT
			id,
			project_id,
			deployment_id,
			actor_id,
			operation_kind,
			idempotency_key_hash,
			request_hash,
			created_at
		FROM deployment_requests
		WHERE project_id = ?
			AND actor_id = ?
			AND operation_kind = ?
			AND idempotency_key_hash = ?
	`,
		projectID,
		actorID,
		parsedKind,
		idempotencyKeyHash,
	)

	request, err := scanDeploymentRequest(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, &DeploymentRequestNotFoundError{
			ProjectID:     projectID,
			ActorID:       actorID,
			OperationKind: parsedKind,
		}
	}
	if err != nil {
		if IsBusyError(err) {
			return nil, &DatabaseBusyError{
				Operation: "find deployment request",
				Err:       err,
			}
		}

		return nil, fmt.Errorf("find deployment request: %w", err)
	}

	return request, nil
}

func (r *DeploymentRequestRepository) FindByDeploymentID(
	ctx context.Context,
	deploymentID string,
) (*DeploymentRequest, error) {
	deploymentID = strings.TrimSpace(deploymentID)
	if deploymentID == "" {
		return nil, &InvalidDeploymentRequestError{
			Field:  "deployment_id",
			Reason: "is required",
		}
	}

	row := r.db.QueryRowContext(ctx, `
		SELECT
			id,
			project_id,
			deployment_id,
			actor_id,
			operation_kind,
			idempotency_key_hash,
			request_hash,
			created_at
		FROM deployment_requests
		WHERE deployment_id = ?
		ORDER BY created_at ASC, id ASC
		LIMIT 1
	`, deploymentID)

	request, err := scanDeploymentRequest(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, &DeploymentRequestNotFoundError{
			DeploymentID: deploymentID,
		}
	}
	if err != nil {
		if IsBusyError(err) {
			return nil, &DatabaseBusyError{
				Operation: "find deployment request by deployment",
				Err:       err,
			}
		}

		return nil, fmt.Errorf(
			"find deployment request by deployment: %w",
			err,
		)
	}

	return request, nil
}

func validateDeploymentRequest(
	request DeploymentRequest,
) (deployment.Kind, error) {
	for _, field := range []struct {
		name  string
		value string
	}{
		{name: "id", value: request.ID},
		{name: "project_id", value: request.ProjectID},
		{name: "deployment_id", value: request.DeploymentID},
		{name: "actor_id", value: request.ActorID},
	} {
		if strings.TrimSpace(field.value) == "" {
			return "", &InvalidDeploymentRequestError{
				Field:  field.name,
				Reason: "is required",
			}
		}
	}

	operationKind, err := deployment.ParseKind(
		string(request.OperationKind),
	)
	if err != nil {
		return "", err
	}

	if !isLowerSHA256Hex(request.IdempotencyKeyHash) {
		return "", &deployment.InvalidIdempotencyKeyError{
			Reason: "idempotency key hash must be a 64-character lowercase SHA-256 hex digest",
		}
	}

	if !isLowerSHA256Hex(request.RequestHash) {
		return "", &deployment.InvalidRequestFingerprintError{
			Operation: operationKind,
			Reason:    "request hash must be a 64-character lowercase SHA-256 hex digest",
		}
	}

	return operationKind, nil
}

func isLowerSHA256Hex(value string) bool {
	if len(value) != 64 {
		return false
	}

	for _, ch := range value {
		switch {
		case ch >= '0' && ch <= '9':
		case ch >= 'a' && ch <= 'f':
		default:
			return false
		}
	}

	return true
}

func isDeploymentRequestScopeUniqueError(err error) bool {
	if !isSQLiteUniqueError(err) {
		return false
	}

	message := err.Error()

	return strings.Contains(message, "deployment_requests.project_id") ||
		strings.Contains(message, "deployment_requests.actor_id") ||
		strings.Contains(message, "deployment_requests.operation_kind") ||
		strings.Contains(message, "deployment_requests.idempotency_key_hash")
}

func scanDeploymentRequest(row interface {
	Scan(dest ...any) error
}) (*DeploymentRequest, error) {
	var request DeploymentRequest
	var operationKind string

	err := row.Scan(
		&request.ID,
		&request.ProjectID,
		&request.DeploymentID,
		&request.ActorID,
		&operationKind,
		&request.IdempotencyKeyHash,
		&request.RequestHash,
		&request.CreatedAt,
	)
	if err != nil {
		return nil, err
	}

	parsedKind, err := deployment.ParseKind(operationKind)
	if err != nil {
		return nil, err
	}

	request.OperationKind = parsedKind

	return &request, nil
}
