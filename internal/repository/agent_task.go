package repository

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"dockshift/internal/deployment"
	"dockshift/internal/task"
)

const taskTimestampLayout = "2006-01-02 15:04:05"

var (
	ErrTaskNotFound = errors.New("agent task not found")
	// ErrAgentTaskNotFound is a descriptive alias for ErrTaskNotFound.
	ErrAgentTaskNotFound = ErrTaskNotFound

	ErrTaskAlreadyLeased = errors.New("agent task already leased")
	ErrAlreadyLeased     = ErrTaskAlreadyLeased

	ErrInvalidLease = errors.New("invalid agent task lease")
	ErrLeaseExpired = errors.New("agent task lease expired")

	ErrTaskMaxAttemptsExceeded = errors.New(
		"agent task max attempts exceeded",
	)
	ErrMaxAttemptsExceeded = ErrTaskMaxAttemptsExceeded

	ErrNoTaskAvailable = errors.New("no agent task available")

	ErrConcurrentTaskConflict = errors.New(
		"concurrent agent task conflict",
	)
	ErrTaskConflict = ErrConcurrentTaskConflict

	ErrInvalidAgentTask = errors.New("invalid agent task")

	ErrInvalidProjectNode = errors.New(
		"project node is missing or invalid",
	)

	ErrTaskDeploymentState = errors.New(
		"agent task deployment state is not valid for operation",
	)
)

// TaskDeploymentStateError identifies an operation rejected because the
// task's deployment is not in the state required by that operation.
type TaskDeploymentStateError struct {
	Operation    string
	TaskID       string
	DeploymentID string
	State        deployment.State
	Required     deployment.State
}

func (e *TaskDeploymentStateError) Error() string {
	if e.Required != "" {
		return fmt.Sprintf(
			"cannot %s agent task %q: deployment %q is %q, require %q",
			e.Operation,
			e.TaskID,
			e.DeploymentID,
			e.State,
			e.Required,
		)
	}

	return fmt.Sprintf(
		"cannot %s agent task %q: deployment %q is %q",
		e.Operation,
		e.TaskID,
		e.DeploymentID,
		e.State,
	)
}

func (e *TaskDeploymentStateError) Unwrap() error {
	return ErrTaskDeploymentState
}

// TaskNotFoundError identifies a missing agent task while also matching
// sql.ErrNoRows for callers that use the standard sentinel.
type TaskNotFoundError struct {
	ID           string
	DeploymentID string
}

func (e *TaskNotFoundError) Error() string {
	if e.ID != "" {
		return fmt.Sprintf("agent task %q not found", e.ID)
	}

	if e.DeploymentID != "" {
		return fmt.Sprintf(
			"agent task for deployment %q not found",
			e.DeploymentID,
		)
	}

	return ErrTaskNotFound.Error()
}

func (e *TaskNotFoundError) Unwrap() error {
	return ErrTaskNotFound
}

func (e *TaskNotFoundError) Is(target error) bool {
	return target == sql.ErrNoRows
}

// TaskAlreadyLeasedError identifies that a node already owns an active,
// unexpired task lease and therefore cannot claim another task yet.
type TaskAlreadyLeasedError struct {
	TaskID string
	NodeID string
}

func (e *TaskAlreadyLeasedError) Error() string {
	return fmt.Sprintf(
		"node %q already has leased task %q",
		e.NodeID,
		e.TaskID,
	)
}

func (e *TaskAlreadyLeasedError) Unwrap() error {
	return ErrTaskAlreadyLeased
}

// InvalidLeaseError identifies a lease credential that does not match
// the task, authenticated node, or current leased state.
type InvalidLeaseError struct {
	TaskID string
	NodeID string
	Reason string
}

func (e *InvalidLeaseError) Error() string {
	if e.Reason == "" {
		return fmt.Sprintf(
			"invalid lease for agent task %q",
			e.TaskID,
		)
	}

	return fmt.Sprintf(
		"invalid lease for agent task %q: %s",
		e.TaskID,
		e.Reason,
	)
}

func (e *InvalidLeaseError) Unwrap() error {
	return ErrInvalidLease
}

// LeaseExpiredError identifies a matching lease whose expiry has passed.
type LeaseExpiredError struct {
	TaskID    string
	NodeID    string
	ExpiresAt string
}

func (e *LeaseExpiredError) Error() string {
	return fmt.Sprintf(
		"lease for agent task %q has expired",
		e.TaskID,
	)
}

func (e *LeaseExpiredError) Unwrap() error {
	return ErrLeaseExpired
}

// MaxAttemptsExceededError identifies a task that has no remaining
// execution attempts.
type MaxAttemptsExceededError struct {
	TaskID      string
	Attempt     int
	MaxAttempts int
}

func (e *MaxAttemptsExceededError) Error() string {
	return fmt.Sprintf(
		"agent task %q reached max attempts (%d/%d)",
		e.TaskID,
		e.Attempt,
		e.MaxAttempts,
	)
}

func (e *MaxAttemptsExceededError) Unwrap() error {
	return ErrTaskMaxAttemptsExceeded
}

// NoTaskAvailableError identifies that a node has no claimable pending
// task.
type NoTaskAvailableError struct {
	NodeID string
}

func (e *NoTaskAvailableError) Error() string {
	return fmt.Sprintf("no agent task available for node %q", e.NodeID)
}

func (e *NoTaskAvailableError) Unwrap() error {
	return ErrNoTaskAvailable
}

// ConcurrentTaskConflictError identifies a task write that lost a
// database uniqueness or conditional-update race.
type ConcurrentTaskConflictError struct {
	Operation    string
	TaskID       string
	DeploymentID string
	NodeID       string
	Err          error
}

func (e *ConcurrentTaskConflictError) Error() string {
	if e.Operation == "" {
		return ErrConcurrentTaskConflict.Error()
	}

	return fmt.Sprintf("%s: %s", e.Operation, ErrConcurrentTaskConflict)
}

func (e *ConcurrentTaskConflictError) Unwrap() error {
	if e.Err != nil {
		return e.Err
	}

	return ErrConcurrentTaskConflict
}

func (e *ConcurrentTaskConflictError) Is(target error) bool {
	return target == ErrConcurrentTaskConflict
}

// InvalidAgentTaskError identifies malformed repository input or a
// malformed persisted task row.
type InvalidAgentTaskError struct {
	Field  string
	Reason string
}

func (e *InvalidAgentTaskError) Error() string {
	if e.Field == "" {
		return fmt.Sprintf("%s: %s", ErrInvalidAgentTask, e.Reason)
	}

	return fmt.Sprintf(
		"%s: %s: %s",
		ErrInvalidAgentTask,
		e.Field,
		e.Reason,
	)
}

func (e *InvalidAgentTaskError) Unwrap() error {
	return ErrInvalidAgentTask
}

// InvalidProjectNodeError identifies a project whose node relation is
// absent or does not reference a node.
type InvalidProjectNodeError struct {
	ProjectID string
	NodeID    string
	Reason    string
}

func (e *InvalidProjectNodeError) Error() string {
	if e.Reason != "" {
		return fmt.Sprintf(
			"%s: project %q node %q: %s",
			ErrInvalidProjectNode,
			e.ProjectID,
			e.NodeID,
			e.Reason,
		)
	}

	return fmt.Sprintf(
		"%s: project %q node %q",
		ErrInvalidProjectNode,
		e.ProjectID,
		e.NodeID,
	)
}

func (e *InvalidProjectNodeError) Unwrap() error {
	return ErrInvalidProjectNode
}

type AgentTask struct {
	ID             string
	DeploymentID   string
	NodeID         string
	Status         task.Status
	Attempt        int
	MaxAttempts    int
	LeaseToken     sql.NullString
	LeasedAt       sql.NullString
	LeaseExpiresAt sql.NullString
	CreatedAt      string
	UpdatedAt      string
}

type AgentTaskRepository struct {
	db DBTX
}

func NewAgentTaskRepository(db *sql.DB) *AgentTaskRepository {
	return &AgentTaskRepository{db: db}
}

func NewAgentTaskRepositoryWithDBTX(
	db DBTX,
) *AgentTaskRepository {
	return &AgentTaskRepository{db: db}
}

// WithTx returns a repository bound to the supplied transaction so
// callers can combine task operations with other persistence work.
func (r *AgentTaskRepository) WithTx(tx *sql.Tx) *AgentTaskRepository {
	return &AgentTaskRepository{db: tx}
}

// WithTransaction runs fn inside a transaction using the repository's
// database handle. If already bound to a transaction, it is reused.
func (r *AgentTaskRepository) WithTransaction(
	ctx context.Context,
	fn func(tx *sql.Tx) error,
) error {
	return withTransaction(ctx, r.db, func(db DBTX) error {
		tx, ok := db.(*sql.Tx)
		if !ok {
			return errUnsupportedDBHandle
		}

		return fn(tx)
	})
}

// Create inserts a new pending agent task. If status is empty it defaults
// to pending; MaxAttempts defaults to task.DefaultMaxAttempts when zero.
func (r *AgentTaskRepository) Create(
	ctx context.Context,
	record AgentTask,
) error {
	record.ID = strings.TrimSpace(record.ID)
	record.DeploymentID = strings.TrimSpace(record.DeploymentID)
	record.NodeID = strings.TrimSpace(record.NodeID)

	for _, field := range []struct {
		name  string
		value string
	}{
		{name: "id", value: record.ID},
		{name: "deployment_id", value: record.DeploymentID},
		{name: "node_id", value: record.NodeID},
	} {
		if field.value == "" {
			return &InvalidAgentTaskError{
				Field:  field.name,
				Reason: "is required",
			}
		}
	}

	if record.Status == "" {
		record.Status = task.StatusPending
	}

	status, err := task.ParseStatus(string(record.Status))
	if err != nil {
		return err
	}

	record.Status = status

	if record.Attempt < 0 {
		return &InvalidAgentTaskError{
			Field:  "attempt",
			Reason: "must be non-negative",
		}
	}

	if record.MaxAttempts == 0 {
		record.MaxAttempts = task.DefaultMaxAttempts
	}
	if record.MaxAttempts < 1 {
		return &InvalidAgentTaskError{
			Field:  "max_attempts",
			Reason: "must be positive",
		}
	}

	return withTransaction(ctx, r.db, func(tx DBTX) error {
		if err := ensureNodeExists(
			ctx,
			tx,
			record.NodeID,
		); err != nil {
			return err
		}

		_, err := tx.ExecContext(ctx, `
			INSERT INTO agent_tasks (
				id,
				deployment_id,
				node_id,
				status,
				attempt,
				max_attempts,
				lease_token,
				leased_at,
				lease_expires_at,
				created_at,
				updated_at
			)
			VALUES (
				?,
				?,
				?,
				?,
				?,
				?,
				?,
				?,
				?,
				COALESCE(NULLIF(?, ''), CURRENT_TIMESTAMP),
				COALESCE(NULLIF(?, ''), CURRENT_TIMESTAMP)
			)
		`,
			record.ID,
			record.DeploymentID,
			record.NodeID,
			record.Status,
			record.Attempt,
			record.MaxAttempts,
			record.LeaseToken,
			record.LeasedAt,
			record.LeaseExpiresAt,
			record.CreatedAt,
			record.UpdatedAt,
		)
		if err != nil {
			if isAgentTaskUniqueError(err) {
				return &ConcurrentTaskConflictError{
					Operation:    "create agent task",
					TaskID:       record.ID,
					DeploymentID: record.DeploymentID,
					NodeID:       record.NodeID,
					Err:          err,
				}
			}

			if IsBusyError(err) {
				return &DatabaseBusyError{
					Operation: "create agent task",
					Err:       err,
				}
			}

			return fmt.Errorf("create agent task: %w", err)
		}

		return nil
	})
}

func (r *AgentTaskRepository) FindByID(
	ctx context.Context,
	id string,
) (*AgentTask, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, &TaskNotFoundError{}
	}

	record, err := findAgentTaskByID(ctx, r.db, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, &TaskNotFoundError{ID: id}
	}
	if err != nil {
		if IsBusyError(err) {
			return nil, &DatabaseBusyError{
				Operation: "find agent task",
				Err:       err,
			}
		}

		return nil, fmt.Errorf("find agent task: %w", err)
	}

	return record, nil
}

func (r *AgentTaskRepository) FindByDeploymentID(
	ctx context.Context,
	deploymentID string,
) (*AgentTask, error) {
	deploymentID = strings.TrimSpace(deploymentID)
	if deploymentID == "" {
		return nil, &TaskNotFoundError{}
	}

	row := r.db.QueryRowContext(ctx, `
		SELECT
			id,
			deployment_id,
			node_id,
			status,
			attempt,
			max_attempts,
			lease_token,
			leased_at,
			lease_expires_at,
			created_at,
			updated_at
		FROM agent_tasks
		WHERE deployment_id = ?
	`, deploymentID)

	record, err := scanAgentTask(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, &TaskNotFoundError{
			DeploymentID: deploymentID,
		}
	}
	if err != nil {
		if IsBusyError(err) {
			return nil, &DatabaseBusyError{
				Operation: "find agent task by deployment",
				Err:       err,
			}
		}

		return nil, fmt.Errorf(
			"find agent task by deployment: %w",
			err,
		)
	}

	return record, nil
}

// ClaimNext atomically recovers expired leases and claims the oldest
// pending task for nodeID in strict FIFO order (created_at, then the
// stable SQLite rowid insertion order for equal timestamps). A node with
// an active unexpired lease cannot claim another task.
func (r *AgentTaskRepository) ClaimNext(
	ctx context.Context,
	nodeID string,
	now time.Time,
	leaseDuration time.Duration,
) (*AgentTask, error) {
	nodeID = strings.TrimSpace(nodeID)
	if nodeID == "" {
		return nil, &InvalidAgentTaskError{
			Field:  "node_id",
			Reason: "is required",
		}
	}

	if now.IsZero() {
		now = time.Now()
	}
	now = now.UTC()
	if leaseDuration <= 0 {
		leaseDuration = task.DefaultLeaseDuration
	}

	var claimed *AgentTask

	err := withTransaction(ctx, r.db, func(tx DBTX) error {
		if _, err := recoverExpiredLeasesTx(
			ctx,
			tx,
			now,
		); err != nil {
			return err
		}

		leased, err := findUnexpiredLeaseByNode(
			ctx,
			tx,
			nodeID,
			now,
		)
		if err == nil {
			return &TaskAlreadyLeasedError{
				TaskID: leased.ID,
				NodeID: nodeID,
			}
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}

		candidate, err := findOldestPendingTaskForNode(
			ctx,
			tx,
			nodeID,
		)
		if errors.Is(err, sql.ErrNoRows) {
			return &NoTaskAvailableError{NodeID: nodeID}
		}
		if err != nil {
			return err
		}

		if candidate.Attempt >= candidate.MaxAttempts {
			return &MaxAttemptsExceededError{
				TaskID:      candidate.ID,
				Attempt:     candidate.Attempt,
				MaxAttempts: candidate.MaxAttempts,
			}
		}

		token, err := generateLeaseToken()
		if err != nil {
			return fmt.Errorf("generate lease token: %w", err)
		}

		leasedAt := formatTaskTimestamp(now)
		expiresAt := formatTaskTimestamp(now.Add(leaseDuration))

		res, err := tx.ExecContext(ctx, `
			UPDATE agent_tasks
			SET
				status = 'leased',
				attempt = attempt + 1,
				lease_token = ?,
				leased_at = ?,
				lease_expires_at = ?,
				updated_at = ?
			WHERE id = ?
				AND node_id = ?
				AND status = 'pending'
				AND attempt = ?
		`,
			token,
			leasedAt,
			expiresAt,
			leasedAt,
			candidate.ID,
			nodeID,
			candidate.Attempt,
		)
		if err != nil {
			if isAgentTaskUniqueError(err) {
				return &ConcurrentTaskConflictError{
					Operation:    "claim agent task",
					TaskID:       candidate.ID,
					DeploymentID: candidate.DeploymentID,
					NodeID:       nodeID,
					Err:          err,
				}
			}
			if IsBusyError(err) {
				return &DatabaseBusyError{
					Operation: "claim agent task",
					Err:       err,
				}
			}

			return fmt.Errorf("claim agent task: %w", err)
		}

		affected, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("claim agent task rows affected: %w", err)
		}
		if affected != 1 {
			return &ConcurrentTaskConflictError{
				Operation:    "claim agent task",
				TaskID:       candidate.ID,
				DeploymentID: candidate.DeploymentID,
				NodeID:       nodeID,
			}
		}

		claimed, err = findAgentTaskByID(ctx, tx, candidate.ID)
		if err != nil {
			return fmt.Errorf("read claimed agent task: %w", err)
		}

		return nil
	})
	if err != nil {
		return nil, err
	}

	return claimed, nil
}

// ValidateLease performs the fencing validation for a task lease without
// mutating it: task ID, authenticated node ID, lease token, leased status,
// and expiry must all be valid.
func (r *AgentTaskRepository) ValidateLease(
	ctx context.Context,
	taskID string,
	nodeID string,
	leaseToken string,
	now time.Time,
) (*AgentTask, error) {
	taskID = strings.TrimSpace(taskID)
	nodeID = strings.TrimSpace(nodeID)
	if now.IsZero() {
		now = time.Now()
	}
	now = now.UTC()

	record, err := findAgentTaskByID(ctx, r.db, taskID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, &TaskNotFoundError{ID: taskID}
	}
	if err != nil {
		if IsBusyError(err) {
			return nil, &DatabaseBusyError{
				Operation: "validate agent task lease",
				Err:       err,
			}
		}

		return nil, fmt.Errorf("validate agent task lease: %w", err)
	}

	if err := validateTaskLease(
		record,
		nodeID,
		leaseToken,
		now,
	); err != nil {
		return nil, err
	}

	return record, nil
}

// RenewLease atomically extends an active, unexpired lease after fencing
// validation. A stale, wrong, other-node, expired, or non-leased token is
// rejected without extending the lease.
func (r *AgentTaskRepository) RenewLease(
	ctx context.Context,
	taskID string,
	nodeID string,
	leaseToken string,
	now time.Time,
	leaseDuration time.Duration,
) (*AgentTask, error) {
	taskID = strings.TrimSpace(taskID)
	nodeID = strings.TrimSpace(nodeID)
	if now.IsZero() {
		now = time.Now()
	}
	now = now.UTC()
	if leaseDuration <= 0 {
		leaseDuration = task.DefaultLeaseDuration
	}

	var renewed *AgentTask

	err := withTransaction(ctx, r.db, func(tx DBTX) error {
		record, err := findAgentTaskByID(ctx, tx, taskID)
		if errors.Is(err, sql.ErrNoRows) {
			return &TaskNotFoundError{ID: taskID}
		}
		if err != nil {
			return err
		}

		if err := validateTaskLease(
			record,
			nodeID,
			leaseToken,
			now,
		); err != nil {
			return err
		}

		expiresAt := formatTaskTimestamp(now.Add(leaseDuration))
		updatedAt := formatTaskTimestamp(now)
		nowString := formatTaskTimestamp(now)

		res, err := tx.ExecContext(ctx, `
			UPDATE agent_tasks
			SET
				lease_expires_at = ?,
				updated_at = ?
			WHERE id = ?
				AND node_id = ?
				AND status = 'leased'
				AND lease_token = ?
				AND julianday(lease_expires_at) > julianday(?)
		`,
			expiresAt,
			updatedAt,
			taskID,
			nodeID,
			leaseToken,
			nowString,
		)
		if err != nil {
			if IsBusyError(err) {
				return &DatabaseBusyError{
					Operation: "renew agent task lease",
					Err:       err,
				}
			}

			return fmt.Errorf("renew agent task lease: %w", err)
		}

		affected, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf(
				"renew agent task lease rows affected: %w",
				err,
			)
		}
		if affected != 1 {
			return &ConcurrentTaskConflictError{
				Operation:    "renew agent task lease",
				TaskID:       taskID,
				DeploymentID: record.DeploymentID,
				NodeID:       nodeID,
			}
		}

		renewed, err = findAgentTaskByID(ctx, tx, taskID)
		if err != nil {
			return fmt.Errorf("read renewed agent task: %w", err)
		}

		return nil
	})
	if err != nil {
		return nil, err
	}

	return renewed, nil
}

// Complete marks a validly leased task as completed and clears its lease
// credential. The lease must still be active and unexpired, and the
// deployment must already be healthy or active: a task cannot be completed
// while its deployment is still queued or otherwise in progress.
func (r *AgentTaskRepository) Complete(
	ctx context.Context,
	taskID string,
	nodeID string,
	leaseToken string,
	now time.Time,
) (*AgentTask, error) {
	return r.finishLease(
		ctx,
		taskID,
		nodeID,
		leaseToken,
		now,
		task.StatusCompleted,
	)
}

// Fail is a terminal operation for a validly leased task. It marks the
// task failed, clears its lease credential, and atomically transitions
// an in-progress deployment to failed according to the Phase 3.3 state
// machine. If the deployment cannot legally transition to failed (for
// example active or rolled_back), Fail rejects the whole operation and
// leaves both task and deployment unchanged.
func (r *AgentTaskRepository) Fail(
	ctx context.Context,
	taskID string,
	nodeID string,
	leaseToken string,
	now time.Time,
) (*AgentTask, error) {
	return r.finishLease(
		ctx,
		taskID,
		nodeID,
		leaseToken,
		now,
		task.StatusFailed,
	)
}

func (r *AgentTaskRepository) finishLease(
	ctx context.Context,
	taskID string,
	nodeID string,
	leaseToken string,
	now time.Time,
	nextStatus task.Status,
) (*AgentTask, error) {
	taskID = strings.TrimSpace(taskID)
	nodeID = strings.TrimSpace(nodeID)
	if now.IsZero() {
		now = time.Now()
	}
	now = now.UTC()

	var finished *AgentTask

	err := withTransaction(ctx, r.db, func(tx DBTX) error {
		record, err := findAgentTaskByID(ctx, tx, taskID)
		if errors.Is(err, sql.ErrNoRows) {
			return &TaskNotFoundError{ID: taskID}
		}
		if err != nil {
			return err
		}

		if err := validateTaskLease(
			record,
			nodeID,
			leaseToken,
			now,
		); err != nil {
			return err
		}

		nowString := formatTaskTimestamp(now)

		deploymentRecord, err := findDeploymentByID(
			ctx,
			tx,
			record.DeploymentID,
		)
		if errors.Is(err, sql.ErrNoRows) {
			return &DeploymentNotFoundError{
				ID: record.DeploymentID,
			}
		}
		if err != nil {
			if IsBusyError(err) {
				return &DatabaseBusyError{
					Operation: "find deployment for agent task",
					Err:       err,
				}
			}

			return fmt.Errorf(
				"find deployment for agent task: %w",
				err,
			)
		}

		switch nextStatus {
		case task.StatusCompleted:
			if deploymentRecord.State != deployment.StateActive && deploymentRecord.State != deployment.StateHealthy {
				return &TaskDeploymentStateError{
					Operation:    "complete",
					TaskID:       taskID,
					DeploymentID: deploymentRecord.ID,
					State:        deploymentRecord.State,
					Required:     deployment.StateHealthy,
				}
			}
		case task.StatusFailed:
			if err := transitionDeploymentFailedTx(
				ctx,
				tx,
				deploymentRecord,
				deployment.SourceAgent,
				"agent task failed",
				nowString,
			); err != nil {
				return err
			}
		default:
			return fmt.Errorf(
				"unsupported agent task terminal status %q",
				nextStatus,
			)
		}

		res, err := tx.ExecContext(ctx, `
			UPDATE agent_tasks
			SET
				status = ?,
				lease_token = NULL,
				leased_at = NULL,
				lease_expires_at = NULL,
				updated_at = ?
			WHERE id = ?
				AND node_id = ?
				AND status = 'leased'
				AND lease_token = ?
				AND julianday(lease_expires_at) > julianday(?)
		`,
			nextStatus,
			nowString,
			taskID,
			nodeID,
			leaseToken,
			nowString,
		)
		if err != nil {
			if IsBusyError(err) {
				return &DatabaseBusyError{
					Operation: "finish agent task lease",
					Err:       err,
				}
			}

			return fmt.Errorf("finish agent task lease: %w", err)
		}

		affected, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf(
				"finish agent task lease rows affected: %w",
				err,
			)
		}
		if affected != 1 {
			return &ConcurrentTaskConflictError{
				Operation:    "finish agent task lease",
				TaskID:       taskID,
				DeploymentID: record.DeploymentID,
				NodeID:       nodeID,
			}
		}

		finished, err = findAgentTaskByID(ctx, tx, taskID)
		if err != nil {
			return fmt.Errorf("read finished agent task: %w", err)
		}

		return nil
	})
	if err != nil {
		return nil, err
	}

	return finished, nil
}

// RecoveryResult describes tasks affected by expired-lease recovery.
type RecoveryResult struct {
	Requeued []AgentTask
	Failed   []AgentTask
}

// RecoverExpiredLeases returns expired leased tasks to pending when they
// still have attempts left, or fails them when max_attempts has been
// reached. Exhausted tasks also transition their in-progress deployment to
// failed in the same transaction.
func (r *AgentTaskRepository) RecoverExpiredLeases(
	ctx context.Context,
	now time.Time,
) (*RecoveryResult, error) {
	if now.IsZero() {
		now = time.Now()
	}
	now = now.UTC()

	var result *RecoveryResult

	err := withTransaction(ctx, r.db, func(tx DBTX) error {
		var err error
		result, err = recoverExpiredLeasesTx(ctx, tx, now)

		return err
	})
	if err != nil {
		return nil, err
	}

	return result, nil
}

func recoverExpiredLeasesTx(
	ctx context.Context,
	db DBTX,
	now time.Time,
) (*RecoveryResult, error) {
	nowString := formatTaskTimestamp(now)
	result := &RecoveryResult{
		Requeued: make([]AgentTask, 0),
		Failed:   make([]AgentTask, 0),
	}

	rows, err := db.QueryContext(ctx, `
		SELECT
			id,
			deployment_id,
			node_id,
			status,
			attempt,
			max_attempts,
			lease_token,
			leased_at,
			lease_expires_at,
			created_at,
			updated_at
		FROM agent_tasks
		WHERE status = 'leased'
			AND lease_expires_at IS NOT NULL
			AND julianday(lease_expires_at) <= julianday(?)
		ORDER BY lease_expires_at ASC, id ASC
	`, nowString)
	if err != nil {
		if IsBusyError(err) {
			return nil, &DatabaseBusyError{
				Operation: "find expired agent task leases",
				Err:       err,
			}
		}

		return nil, fmt.Errorf(
			"find expired agent task leases: %w",
			err,
		)
	}

	expired := make([]AgentTask, 0)

	for rows.Next() {
		record, err := scanAgentTask(rows)
		if err != nil {
			rows.Close()
			return nil, fmt.Errorf(
				"scan expired agent task: %w",
				err,
			)
		}

		expired = append(expired, *record)
	}

	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, fmt.Errorf(
			"iterate expired agent tasks: %w",
			err,
		)
	}

	rows.Close()

	for _, record := range expired {
		nextStatus := task.StatusPending
		exhausted := record.Attempt >= record.MaxAttempts
		if exhausted {
			nextStatus = task.StatusFailed
		}

		res, err := db.ExecContext(ctx, `
			UPDATE agent_tasks
			SET
				status = ?,
				lease_token = NULL,
				leased_at = NULL,
				lease_expires_at = NULL,
				updated_at = ?
			WHERE id = ?
				AND status = 'leased'
				AND attempt = ?
				AND lease_expires_at IS NOT NULL
				AND julianday(lease_expires_at) <= julianday(?)
		`,
			nextStatus,
			nowString,
			record.ID,
			record.Attempt,
			nowString,
		)
		if err != nil {
			if IsBusyError(err) {
				return nil, &DatabaseBusyError{
					Operation: "recover expired agent task lease",
					Err:       err,
				}
			}

			return nil, fmt.Errorf(
				"recover expired agent task lease: %w",
				err,
			)
		}

		affected, err := res.RowsAffected()
		if err != nil {
			return nil, fmt.Errorf(
				"recover agent task rows affected: %w",
				err,
			)
		}
		if affected != 1 {
			continue
		}

		updated, err := findAgentTaskByID(ctx, db, record.ID)
		if err != nil {
			return nil, fmt.Errorf(
				"read recovered agent task: %w",
				err,
			)
		}

		if exhausted {
			if err := failExhaustedDeploymentTx(
				ctx,
				db,
				record.DeploymentID,
				nowString,
			); err != nil {
				return nil, err
			}

			result.Failed = append(result.Failed, *updated)
			continue
		}

		result.Requeued = append(result.Requeued, *updated)
	}

	return result, nil
}

// failExhaustedDeploymentTx applies the Phase 3.3 server-controlled
// in-progress -> failed transition atomically with task failure. A
// deployment that is already active, failed, or rolled_back cannot
// legally transition to failed and is left untouched while the exhausted
// task is still marked failed.
func failExhaustedDeploymentTx(
	ctx context.Context,
	db DBTX,
	deploymentID string,
	now string,
) error {
	deploymentRecord, err := findDeploymentByID(
		ctx,
		db,
		deploymentID,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return &DeploymentNotFoundError{ID: deploymentID}
	}
	if err != nil {
		if IsBusyError(err) {
			return &DatabaseBusyError{
				Operation: "find deployment for exhausted agent task",
				Err:       err,
			}
		}

		return fmt.Errorf(
			"find deployment for exhausted agent task: %w",
			err,
		)
	}

	if !deploymentRecord.State.IsInProgress() {
		return nil
	}

	return transitionDeploymentFailedTx(
		ctx,
		db,
		deploymentRecord,
		deployment.SourceServer,
		"agent task exhausted max attempts",
		now,
	)
}

// transitionDeploymentFailedTx validates the deployment transition with
// the Phase 3.3 state machine and applies it with an optimistic version
// check. Same-state failed retries are idempotent no-ops.
func transitionDeploymentFailedTx(
	ctx context.Context,
	db DBTX,
	deploymentRecord *Deployment,
	source deployment.Source,
	errorMessage string,
	now string,
) error {
	snapshot := deployment.Snapshot{
		State:   deploymentRecord.State,
		Version: deploymentRecord.StateVersion,
	}

	transition, err := snapshot.Apply(
		deployment.StateFailed,
		source,
		deploymentRecord.StateVersion,
	)
	if err != nil {
		return err
	}

	if !transition.Changed {
		return nil
	}

	res, err := db.ExecContext(ctx, `
		UPDATE deployments
		SET
			state = ?,
			state_version = ?,
			error_message = COALESCE(NULLIF(error_message, ''), ?),
			finished_at = COALESCE(finished_at, ?)
		WHERE id = ?
			AND state = ?
			AND state_version = ?
	`,
		transition.State,
		transition.Version,
		errorMessage,
		now,
		deploymentRecord.ID,
		deploymentRecord.State,
		deploymentRecord.StateVersion,
	)
	if err != nil {
		if IsBusyError(err) {
			return &DatabaseBusyError{
				Operation: "fail deployment for agent task",
				Err:       err,
			}
		}

		return fmt.Errorf("fail deployment for agent task: %w", err)
	}

	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf(
			"fail deployment for agent task rows affected: %w",
			err,
		)
	}
	if affected != 1 {
		var actual int64

		err := db.QueryRowContext(ctx, `
			SELECT state_version
			FROM deployments
			WHERE id = ?
		`, deploymentRecord.ID).Scan(&actual)
		if errors.Is(err, sql.ErrNoRows) {
			return &DeploymentNotFoundError{ID: deploymentRecord.ID}
		}
		if err != nil {
			return fmt.Errorf(
				"read deployment version conflict: %w",
				err,
			)
		}

		return &deployment.VersionConflictError{
			Expected: deploymentRecord.StateVersion,
			Actual:   uint64(actual),
		}
	}

	return nil
}

func validateTaskLease(
	record *AgentTask,
	nodeID string,
	leaseToken string,
	now time.Time,
) error {
	if record.NodeID != nodeID {
		return &InvalidLeaseError{
			TaskID: record.ID,
			NodeID: nodeID,
			Reason: "lease does not belong to authenticated node",
		}
	}

	if record.Status != task.StatusLeased {
		return &InvalidLeaseError{
			TaskID: record.ID,
			NodeID: nodeID,
			Reason: "task is not leased",
		}
	}

	if strings.TrimSpace(leaseToken) == "" ||
		!record.LeaseToken.Valid ||
		subtle.ConstantTimeCompare(
			[]byte(record.LeaseToken.String),
			[]byte(leaseToken),
		) != 1 {
		return &InvalidLeaseError{
			TaskID: record.ID,
			NodeID: nodeID,
			Reason: "lease token does not match",
		}
	}

	if !record.LeaseExpiresAt.Valid ||
		strings.TrimSpace(record.LeaseExpiresAt.String) == "" {
		return &InvalidLeaseError{
			TaskID: record.ID,
			NodeID: nodeID,
			Reason: "lease expiry is missing",
		}
	}

	expiresAt, err := parseTaskTimestamp(record.LeaseExpiresAt.String)
	if err != nil {
		return &InvalidLeaseError{
			TaskID: record.ID,
			NodeID: nodeID,
			Reason: "lease expiry is invalid",
		}
	}

	if !expiresAt.After(now) {
		return &LeaseExpiredError{
			TaskID:    record.ID,
			NodeID:    nodeID,
			ExpiresAt: record.LeaseExpiresAt.String,
		}
	}

	return nil
}

func ensureNodeExists(
	ctx context.Context,
	db DBTX,
	nodeID string,
) error {
	var exists bool

	err := db.QueryRowContext(ctx, `
		SELECT EXISTS(
			SELECT 1 FROM nodes WHERE id = ?
		)
	`, nodeID).Scan(&exists)
	if err != nil {
		if IsBusyError(err) {
			return &DatabaseBusyError{
				Operation: "validate agent task node",
				Err:       err,
			}
		}

		return fmt.Errorf("validate agent task node: %w", err)
	}

	if !exists {
		return &InvalidProjectNodeError{
			NodeID: nodeID,
			Reason: "node not found",
		}
	}

	return nil
}

func findAgentTaskByID(
	ctx context.Context,
	db DBTX,
	id string,
) (*AgentTask, error) {
	row := db.QueryRowContext(ctx, `
		SELECT
			id,
			deployment_id,
			node_id,
			status,
			attempt,
			max_attempts,
			lease_token,
			leased_at,
			lease_expires_at,
			created_at,
			updated_at
		FROM agent_tasks
		WHERE id = ?
	`, id)

	return scanAgentTask(row)
}

func findUnexpiredLeaseByNode(
	ctx context.Context,
	db DBTX,
	nodeID string,
	now time.Time,
) (*AgentTask, error) {
	row := db.QueryRowContext(ctx, `
		SELECT
			id,
			deployment_id,
			node_id,
			status,
			attempt,
			max_attempts,
			lease_token,
			leased_at,
			lease_expires_at,
			created_at,
			updated_at
		FROM agent_tasks
		WHERE node_id = ?
			AND status = 'leased'
			AND lease_expires_at IS NOT NULL
			AND julianday(lease_expires_at) > julianday(?)
		ORDER BY lease_expires_at DESC, id DESC
		LIMIT 1
	`, nodeID, formatTaskTimestamp(now))

	return scanAgentTask(row)
}

func findOldestPendingTaskForNode(
	ctx context.Context,
	db DBTX,
	nodeID string,
) (*AgentTask, error) {
	row := db.QueryRowContext(ctx, `
		SELECT
			id,
			deployment_id,
			node_id,
			status,
			attempt,
			max_attempts,
			lease_token,
			leased_at,
			lease_expires_at,
			created_at,
			updated_at
		FROM agent_tasks
		WHERE node_id = ?
			AND status = 'pending'
		ORDER BY created_at ASC, rowid ASC
		LIMIT 1
	`, nodeID)

	return scanAgentTask(row)
}

func scanAgentTask(row interface {
	Scan(dest ...any) error
}) (*AgentTask, error) {
	var record AgentTask
	var status string

	err := row.Scan(
		&record.ID,
		&record.DeploymentID,
		&record.NodeID,
		&status,
		&record.Attempt,
		&record.MaxAttempts,
		&record.LeaseToken,
		&record.LeasedAt,
		&record.LeaseExpiresAt,
		&record.CreatedAt,
		&record.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}

	parsedStatus, err := task.ParseStatus(status)
	if err != nil {
		return nil, err
	}

	record.Status = parsedStatus

	if record.Attempt < 0 {
		return nil, &InvalidAgentTaskError{
			Field:  "attempt",
			Reason: "stored attempt is negative",
		}
	}

	if record.MaxAttempts < 1 {
		return nil, &InvalidAgentTaskError{
			Field:  "max_attempts",
			Reason: "stored max_attempts is not positive",
		}
	}

	return &record, nil
}

func generateLeaseToken() (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}

	return hex.EncodeToString(raw), nil
}

func formatTaskTimestamp(t time.Time) string {
	return t.UTC().Format(taskTimestampLayout)
}

func parseTaskTimestamp(raw string) (time.Time, error) {
	layouts := []string{
		taskTimestampLayout,
		time.RFC3339,
		time.RFC3339Nano,
	}

	var lastErr error
	for _, layout := range layouts {
		parsed, err := time.ParseInLocation(layout, raw, time.UTC)
		if err == nil {
			return parsed.UTC(), nil
		}
		lastErr = err
	}

	return time.Time{}, lastErr
}

func isAgentTaskUniqueError(err error) bool {
	if !isSQLiteUniqueError(err) {
		return false
	}

	message := err.Error()

	return strings.Contains(message, "agent_tasks.id") ||
		strings.Contains(message, "agent_tasks.deployment_id") ||
		strings.Contains(message, "agent_tasks.node_id") ||
		strings.Contains(
			message,
			"idx_agent_tasks_one_leased_per_node",
		)
}
