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
	ErrDeploymentEventNotFound = errors.New(
		"deployment event not found",
	)
	ErrDeploymentEventConflict = errors.New(
		"deployment event conflicts with an existing event",
	)
	ErrInvalidDeploymentEvent = errors.New(
		"invalid deployment event",
	)
)

// DeploymentEventNotFoundError identifies a missing deployment event.
type DeploymentEventNotFoundError struct {
	DeploymentID string
	StateVersion uint64
}

func (e *DeploymentEventNotFoundError) Error() string {
	if e.DeploymentID != "" {
		return fmt.Sprintf(
			"deployment event for deployment %q version %d not found",
			e.DeploymentID,
			e.StateVersion,
		)
	}

	return ErrDeploymentEventNotFound.Error()
}

func (e *DeploymentEventNotFoundError) Unwrap() error {
	return ErrDeploymentEventNotFound
}

func (e *DeploymentEventNotFoundError) Is(target error) bool {
	return target == sql.ErrNoRows
}

// DeploymentEventConflictError identifies a duplicate event for a
// deployment state version.
type DeploymentEventConflictError struct {
	DeploymentID string
	StateVersion uint64
	Err          error
}

func (e *DeploymentEventConflictError) Error() string {
	return fmt.Sprintf(
		"deployment event for deployment %q version %d already exists",
		e.DeploymentID,
		e.StateVersion,
	)
}

func (e *DeploymentEventConflictError) Unwrap() error {
	if e.Err != nil {
		return e.Err
	}

	return ErrDeploymentEventConflict
}

func (e *DeploymentEventConflictError) Is(target error) bool {
	return target == ErrDeploymentEventConflict
}

// InvalidDeploymentEventError identifies malformed repository input or
// a malformed persisted event row.
type InvalidDeploymentEventError struct {
	Field  string
	Reason string
}

func (e *InvalidDeploymentEventError) Error() string {
	if e.Field == "" {
		return fmt.Sprintf(
			"%s: %s",
			ErrInvalidDeploymentEvent,
			e.Reason,
		)
	}

	return fmt.Sprintf(
		"%s: %s: %s",
		ErrInvalidDeploymentEvent,
		e.Field,
		e.Reason,
	)
}

func (e *InvalidDeploymentEventError) Unwrap() error {
	return ErrInvalidDeploymentEvent
}

// DeploymentEvent is an append-only audit record for a deployment state
// change. LeaseTokenHash is a SHA-256 hex digest and never the raw token.
type DeploymentEvent struct {
	ID             int64
	DeploymentID   string
	TaskID         string
	NodeID         string
	FromState      deployment.State
	ToState        deployment.State
	StateVersion   uint64
	LeaseTokenHash string
	ErrorMessage   sql.NullString
	CreatedAt      string
}

type DeploymentEventRepository struct {
	db DBTX
}

func NewDeploymentEventRepository(
	db *sql.DB,
) *DeploymentEventRepository {
	return &DeploymentEventRepository{db: db}
}

// WithTx returns an event repository bound to the supplied transaction.
func (r *DeploymentEventRepository) WithTx(
	tx *sql.Tx,
) *DeploymentEventRepository {
	return &DeploymentEventRepository{db: tx}
}

// WithTransaction runs fn inside a transaction using the repository's
// database handle. If already bound to a transaction, that transaction
// is reused without nesting.
func (r *DeploymentEventRepository) WithTransaction(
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

// Create inserts a deployment event. When the repository is bound to a
// transaction the insertion participates in that transaction.
func (r *DeploymentEventRepository) Create(
	ctx context.Context,
	record DeploymentEvent,
) (*DeploymentEvent, error) {
	record.DeploymentID = strings.TrimSpace(record.DeploymentID)
	record.TaskID = strings.TrimSpace(record.TaskID)
	record.NodeID = strings.TrimSpace(record.NodeID)
	record.LeaseTokenHash = strings.TrimSpace(record.LeaseTokenHash)

	for _, field := range []struct {
		name  string
		value string
	}{
		{name: "deployment_id", value: record.DeploymentID},
		{name: "task_id", value: record.TaskID},
		{name: "node_id", value: record.NodeID},
		{name: "lease_token_hash", value: record.LeaseTokenHash},
	} {
		if field.value == "" {
			return nil, &InvalidDeploymentEventError{
				Field:  field.name,
				Reason: "is required",
			}
		}
	}

	fromState, err := deployment.ParseState(string(record.FromState))
	if err != nil {
		return nil, &InvalidDeploymentEventError{
			Field:  "from_state",
			Reason: err.Error(),
		}
	}

	toState, err := deployment.ParseState(string(record.ToState))
	if err != nil {
		return nil, &InvalidDeploymentEventError{
			Field:  "to_state",
			Reason: err.Error(),
		}
	}

	if fromState == toState {
		return nil, &InvalidDeploymentEventError{
			Field:  "to_state",
			Reason: "must differ from from_state",
		}
	}

	if record.StateVersion == 0 {
		return nil, &InvalidDeploymentEventError{
			Field:  "state_version",
			Reason: "must be positive",
		}
	}

	if len(record.LeaseTokenHash) != 64 {
		return nil, &InvalidDeploymentEventError{
			Field:  "lease_token_hash",
			Reason: "must be a 64 character SHA-256 hex digest",
		}
	}

	record.FromState = fromState
	record.ToState = toState

	err = withTransaction(ctx, r.db, func(tx DBTX) error {
		res, err := tx.ExecContext(ctx, `
			INSERT INTO deployment_events (
				deployment_id,
				task_id,
				node_id,
				from_state,
				to_state,
				state_version,
				lease_token_hash,
				error_message,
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
				NULLIF(?, ''),
				COALESCE(NULLIF(?, ''), CURRENT_TIMESTAMP)
			)
		`,
			record.DeploymentID,
			record.TaskID,
			record.NodeID,
			record.FromState,
			record.ToState,
			record.StateVersion,
			record.LeaseTokenHash,
			record.ErrorMessage.String,
			record.CreatedAt,
		)
		if err != nil {
			if isDeploymentEventUniqueError(err) {
				return &DeploymentEventConflictError{
					DeploymentID: record.DeploymentID,
					StateVersion: record.StateVersion,
					Err:          err,
				}
			}

			if IsBusyError(err) {
				return &DatabaseBusyError{
					Operation: "create deployment event",
					Err:       err,
				}
			}

			return fmt.Errorf("create deployment event: %w", err)
		}

		id, err := res.LastInsertId()
		if err != nil {
			return fmt.Errorf(
				"read deployment event ID: %w",
				err,
			)
		}

		record.ID = id

		return nil
	})
	if err != nil {
		return nil, err
	}

	return &record, nil
}

// FindByDeploymentAndVersion returns the event recorded for a deployment
// state version. Deployment state versions strictly increase, so at most
// one event can exist for a given deployment and version.
func (r *DeploymentEventRepository) FindByDeploymentAndVersion(
	ctx context.Context,
	deploymentID string,
	stateVersion uint64,
) (*DeploymentEvent, error) {
	deploymentID = strings.TrimSpace(deploymentID)
	if deploymentID == "" || stateVersion == 0 {
		return nil, &DeploymentEventNotFoundError{
			DeploymentID: deploymentID,
			StateVersion: stateVersion,
		}
	}

	row := r.db.QueryRowContext(ctx, `
		SELECT
			id,
			deployment_id,
			task_id,
			node_id,
			from_state,
			to_state,
			state_version,
			lease_token_hash,
			error_message,
			created_at
		FROM deployment_events
		WHERE deployment_id = ?
			AND state_version = ?
	`, deploymentID, stateVersion)

	record, err := scanDeploymentEvent(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, &DeploymentEventNotFoundError{
			DeploymentID: deploymentID,
			StateVersion: stateVersion,
		}
	}
	if err != nil {
		if IsBusyError(err) {
			return nil, &DatabaseBusyError{
				Operation: "find deployment event",
				Err:       err,
			}
		}

		return nil, fmt.Errorf("find deployment event: %w", err)
	}

	return record, nil
}

// ListByDeploymentID returns a deployment's events in chronological
// (id ascending) order.
func (r *DeploymentEventRepository) ListByDeploymentID(
	ctx context.Context,
	deploymentID string,
) ([]DeploymentEvent, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT
			id,
			deployment_id,
			task_id,
			node_id,
			from_state,
			to_state,
			state_version,
			lease_token_hash,
			error_message,
			created_at
		FROM deployment_events
		WHERE deployment_id = ?
		ORDER BY id ASC
	`, deploymentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	events := make([]DeploymentEvent, 0)

	for rows.Next() {
		record, err := scanDeploymentEvent(rows)
		if err != nil {
			return nil, err
		}

		events = append(events, *record)
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}

	return events, nil
}

func scanDeploymentEvent(row interface {
	Scan(dest ...any) error
}) (*DeploymentEvent, error) {
	var record DeploymentEvent
	var fromState string
	var toState string
	var version int64

	err := row.Scan(
		&record.ID,
		&record.DeploymentID,
		&record.TaskID,
		&record.NodeID,
		&fromState,
		&toState,
		&version,
		&record.LeaseTokenHash,
		&record.ErrorMessage,
		&record.CreatedAt,
	)
	if err != nil {
		return nil, err
	}

	parsedFrom, err := deployment.ParseState(fromState)
	if err != nil {
		return nil, err
	}

	parsedTo, err := deployment.ParseState(toState)
	if err != nil {
		return nil, err
	}

	if version < 1 {
		return nil, &InvalidDeploymentEventError{
			Field:  "state_version",
			Reason: "stored state version is not positive",
		}
	}

	record.FromState = parsedFrom
	record.ToState = parsedTo
	record.StateVersion = uint64(version)

	return &record, nil
}

func isDeploymentEventUniqueError(err error) bool {
	if !isSQLiteUniqueError(err) {
		return false
	}

	message := err.Error()

	return strings.Contains(
		message,
		"deployment_events.deployment_id",
	) || strings.Contains(
		message,
		"idx_deployment_events_deployment_version",
	)
}
