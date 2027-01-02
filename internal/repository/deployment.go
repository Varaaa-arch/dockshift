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
	ErrDeploymentNotFound     = errors.New("deployment not found")
	ErrProjectNotFound        = errors.New("project not found")
	ErrCrossProjectDeployment = errors.New(
		"deployment does not belong to project",
	)
	ErrDeploymentNotActive = errors.New(
		"deployment is not active",
	)
	ErrInvalidActiveDeployment = errors.New(
		"project ID and deployment ID are required",
	)
	ErrDeploymentIdentityConflict = errors.New(
		"deployment container identity conflict",
	)
)

// DeploymentIdentityConflictError identifies an attempt to overwrite a
// deployment's already-persisted Docker container identity.
type DeploymentIdentityConflictError struct {
	ID string
}

func (e *DeploymentIdentityConflictError) Error() string {
	return fmt.Sprintf(
		"%s: deployment %q already has a different container identity",
		ErrDeploymentIdentityConflict,
		e.ID,
	)
}

func (e *DeploymentIdentityConflictError) Unwrap() error {
	return ErrDeploymentIdentityConflict
}

// DeploymentNotFoundError identifies a missing deployment while also
// matching sql.ErrNoRows for callers that use the standard sentinel.
type DeploymentNotFoundError struct {
	ID string
}

func (e *DeploymentNotFoundError) Error() string {
	return fmt.Sprintf("deployment %q not found", e.ID)
}

func (e *DeploymentNotFoundError) Unwrap() error {
	return ErrDeploymentNotFound
}

func (e *DeploymentNotFoundError) Is(target error) bool {
	return target == sql.ErrNoRows
}

// ProjectNotFoundError identifies a missing project while also matching
// sql.ErrNoRows for callers that use the standard sentinel.
type ProjectNotFoundError struct {
	ID string
}

func (e *ProjectNotFoundError) Error() string {
	return fmt.Sprintf("project %q not found", e.ID)
}

func (e *ProjectNotFoundError) Unwrap() error {
	return ErrProjectNotFound
}

func (e *ProjectNotFoundError) Is(target error) bool {
	return target == sql.ErrNoRows
}

// CrossProjectDeploymentError identifies a deployment reference that
// points at a deployment owned by another project.
type CrossProjectDeploymentError struct {
	ProjectID    string
	DeploymentID string
	Field        string
}

func (e *CrossProjectDeploymentError) Error() string {
	if e.Field == "" {
		return fmt.Sprintf(
			"deployment %q does not belong to project %q",
			e.DeploymentID,
			e.ProjectID,
		)
	}

	return fmt.Sprintf(
		"%s references deployment %q from another project, expected project %q",
		e.Field,
		e.DeploymentID,
		e.ProjectID,
	)
}

func (e *CrossProjectDeploymentError) Unwrap() error {
	return ErrCrossProjectDeployment
}

// MissingDeploymentReferenceError identifies a deployment relationship
// whose target deployment does not exist.
type MissingDeploymentReferenceError struct {
	Field        string
	DeploymentID string
}

func (e *MissingDeploymentReferenceError) Error() string {
	return fmt.Sprintf(
		"%s references missing deployment %q",
		e.Field,
		e.DeploymentID,
	)
}

func (e *MissingDeploymentReferenceError) Unwrap() error {
	return &DeploymentNotFoundError{ID: e.DeploymentID}
}

type Deployment struct {
	ID                         string
	ProjectID                  string
	ImageTag                   string
	Kind                       deployment.Kind
	State                      deployment.State
	StateVersion               uint64
	ReplacesDeploymentID       sql.NullString
	RollbackTargetDeploymentID sql.NullString
	ErrorMessage               sql.NullString
	CreatedAt                  string
	// StartedAt marks the beginning of deployment execution. It is set
	// when the deployment enters the pulling state.
	StartedAt sql.NullString
	// FinishedAt marks completion of the original deployment execution
	// (activation or failure). The active -> rolled_back cutover does
	// not overwrite an existing FinishedAt; future deployment events
	// will record the rollback cutover time separately.
	FinishedAt sql.NullString
	// ContainerID and ContainerName persist the Docker container identity
	// reported by the agent after a successful container creation/start.
	// They remain NULL until the agent reports the resulting identity.
	ContainerID   sql.NullString
	ContainerName sql.NullString
}

type DeploymentRepository struct {
	db DBTX
}

func NewDeploymentRepository(
	db *sql.DB,
) *DeploymentRepository {
	return &DeploymentRepository{db: db}
}

// WithTx returns a repository bound to the supplied transaction so
// callers can combine deployment persistence with other repositories.
func (r *DeploymentRepository) WithTx(
	tx *sql.Tx,
) *DeploymentRepository {
	return &DeploymentRepository{db: tx}
}

// AgentTaskRepository returns a task repository bound to the same
// database handle (or transaction) as this deployment repository.
func (r *DeploymentRepository) AgentTaskRepository() *AgentTaskRepository {
	return &AgentTaskRepository{db: r.db}
}

// WithTransaction runs fn inside a transaction using the repository's
// database handle. If the repository is already bound to a transaction,
// that transaction is reused without nesting.
func (r *DeploymentRepository) WithTransaction(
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

// Create validates deployment relationships and inserts the record in
// one transaction. replaces_deployment_id and rollback_target_deployment_id
// must reference existing deployments in the same project. When bound
// through WithTx, validation and insertion use the caller's transaction.
func (r *DeploymentRepository) Create(
	ctx context.Context,
	record Deployment,
) error {
	kind := record.Kind
	if kind == "" {
		kind = deployment.KindDeploy
	}

	parsedKind, err := deployment.ParseKind(string(kind))
	if err != nil {
		return err
	}

	parsedState, err := deployment.ParseState(string(record.State))
	if err != nil {
		return err
	}

	record.Kind = parsedKind
	record.State = parsedState

	return withTransaction(ctx, r.db, func(tx DBTX) error {
		if err := validateDeploymentReferences(
			ctx,
			tx,
			record,
		); err != nil {
			return err
		}

		_, err := tx.ExecContext(ctx, `
			INSERT INTO deployments (
				id,
				project_id,
				image_tag,
				kind,
				state,
				state_version,
				replaces_deployment_id,
				rollback_target_deployment_id,
				error_message,
				created_at,
				started_at,
				finished_at,
				container_id,
				container_name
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
				?,
				?,
				?,
				?
			)
		`,
			record.ID,
			record.ProjectID,
			record.ImageTag,
			record.Kind,
			record.State,
			record.StateVersion,
			record.ReplacesDeploymentID,
			record.RollbackTargetDeploymentID,
			record.ErrorMessage,
			record.CreatedAt,
			record.StartedAt,
			record.FinishedAt,
			record.ContainerID,
			record.ContainerName,
		)
		if err != nil {
			if isDeploymentInProgressUniqueError(err) {
				return &DeploymentInProgressError{
					ProjectID: record.ProjectID,
				}
			}

			if IsBusyError(err) {
				return &DatabaseBusyError{
					Operation: "insert deployment",
					Err:       err,
				}
			}

			return fmt.Errorf("insert deployment: %w", err)
		}

		return nil
	})
}

func (r *DeploymentRepository) FindByID(
	ctx context.Context,
	id string,
) (*Deployment, error) {
	return findDeploymentByID(ctx, r.db, id)
}

func (r *DeploymentRepository) ListByProjectID(
	ctx context.Context,
	projectID string,
) ([]Deployment, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT
			id,
			project_id,
			image_tag,
			kind,
			state,
			state_version,
			replaces_deployment_id,
			rollback_target_deployment_id,
			error_message,
			created_at,
			started_at,
			finished_at,
			container_id,
			container_name
		FROM deployments
		WHERE project_id = ?
		ORDER BY created_at DESC, id DESC
	`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	deployments := make([]Deployment, 0)

	for rows.Next() {
		record, err := scanDeployment(rows)
		if err != nil {
			return nil, err
		}

		deployments = append(deployments, *record)
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}

	return deployments, nil
}

// ListByProjectIDPaged returns at most limit deployments for projectID,
// ordered by (created_at DESC, id DESC). The afterCreatedAt and afterID
// parameters define the exclusive cursor: only rows strictly older than
// the cursor are returned. Pass empty strings to start from the most
// recent deployment.
func (r *DeploymentRepository) ListByProjectIDPaged(
	ctx context.Context,
	projectID string,
	afterCreatedAt string,
	afterID string,
	limit int,
) ([]Deployment, error) {
	var rows *sql.Rows
	var err error

	if afterCreatedAt == "" || afterID == "" {
		rows, err = r.db.QueryContext(ctx, `
			SELECT
				id,
				project_id,
				image_tag,
				kind,
				state,
				state_version,
				replaces_deployment_id,
				rollback_target_deployment_id,
				error_message,
				created_at,
				started_at,
				finished_at,
				container_id,
				container_name
			FROM deployments
			WHERE project_id = ?
			ORDER BY created_at DESC, id DESC
			LIMIT ?
		`, projectID, limit)
	} else {
		// Keyset pagination: rows that are strictly older than the
		// cursor, using (created_at DESC, id DESC) ordering.
		rows, err = r.db.QueryContext(ctx, `
			SELECT
				id,
				project_id,
				image_tag,
				kind,
				state,
				state_version,
				replaces_deployment_id,
				rollback_target_deployment_id,
				error_message,
				created_at,
				started_at,
				finished_at,
				container_id,
				container_name
			FROM deployments
			WHERE project_id = ?
				AND (
					created_at < ?
					OR (created_at = ? AND id < ?)
				)
			ORDER BY created_at DESC, id DESC
			LIMIT ?
		`, projectID, afterCreatedAt, afterCreatedAt, afterID, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	deployments := make([]Deployment, 0, limit)

	for rows.Next() {
		record, err := scanDeployment(rows)
		if err != nil {
			return nil, err
		}

		deployments = append(deployments, *record)
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}

	return deployments, nil
}

// DeploymentTransitionParams describes a deployment state transition
// applied by ApplyStateTransition. OccurredAt and ErrorMessage are
// optional; when OccurredAt is empty SQLite CURRENT_TIMESTAMP is used
// for newly populated lifecycle timestamps.
type DeploymentTransitionParams struct {
	ID              string
	NextState       deployment.State
	Source          deployment.Source
	ExpectedVersion uint64
	OccurredAt      string
	ErrorMessage    string

	// ContainerID and ContainerName optionally persist the Docker
	// container identity associated with the reported state. Empty values
	// leave any previously stored identity unchanged.
	ContainerID   string
	ContainerName string
}

// UpdateState applies a state transition using optimistic concurrency.
// The read, transition validation, and conditional write run in one
// transaction. A same-state retry is accepted as an idempotent no-op
// and does not increment state_version.
func (r *DeploymentRepository) UpdateState(
	ctx context.Context,
	id string,
	next deployment.State,
	source deployment.Source,
	expectedVersion uint64,
) (*Deployment, deployment.TransitionResult, error) {
	return r.ApplyStateTransition(ctx, DeploymentTransitionParams{
		ID:              id,
		NextState:       next,
		Source:          source,
		ExpectedVersion: expectedVersion,
	})
}

// ApplyStateTransition applies a state transition using the shared
// deployment state machine and optimistic concurrency. When OccurredAt
// is supplied it is used for started_at/finished_at timestamps so state
// reporting can use the service clock. ErrorMessage is stored only for
// transitions to failed.
func (r *DeploymentRepository) ApplyStateTransition(
	ctx context.Context,
	params DeploymentTransitionParams,
) (*Deployment, deployment.TransitionResult, error) {
	var updated *Deployment
	var result deployment.TransitionResult

	err := withTransaction(ctx, r.db, func(tx DBTX) error {
		current, err := findDeploymentByID(ctx, tx, params.ID)
		if errors.Is(err, sql.ErrNoRows) {
			return &DeploymentNotFoundError{ID: params.ID}
		}
		if err != nil {
			return fmt.Errorf("read deployment for state update: %w", err)
		}

		snapshot := deployment.Snapshot{
			State:   current.State,
			Version: current.StateVersion,
		}

		transition, err := snapshot.Apply(
			params.NextState,
			params.Source,
			params.ExpectedVersion,
		)
		if err != nil {
			return err
		}

		if !transition.Changed {
			if params.ContainerID != "" || params.ContainerName != "" {
				if err := updateDeploymentIdentityTx(
					ctx,
					tx,
					current,
					params.ContainerID,
					params.ContainerName,
				); err != nil {
					return err
				}
				updated, err = findDeploymentByID(ctx, tx, params.ID)
				if err != nil {
					return fmt.Errorf("read updated deployment identity: %w", err)
				}
			} else {
				updated = current
			}
			result = transition

			return nil
		}

		occurredAt := strings.TrimSpace(params.OccurredAt)
		errorMessage := strings.TrimSpace(params.ErrorMessage)

		res, err := tx.ExecContext(ctx, `
			UPDATE deployments
			SET
				state = ?,
				state_version = ?,
				error_message = CASE
					WHEN ? = 'failed' AND ? <> ''
						THEN ?
					ELSE error_message
				END,
				started_at = CASE
					WHEN ? = 'pulling' AND started_at IS NULL
						THEN COALESCE(NULLIF(?, ''), CURRENT_TIMESTAMP)
					ELSE started_at
				END,
				finished_at = CASE
					WHEN ? IN ('active', 'failed')
						AND finished_at IS NULL
						THEN COALESCE(NULLIF(?, ''), CURRENT_TIMESTAMP)
					ELSE finished_at
				END,
				container_id = CASE
					WHEN ? <> '' THEN ?
					ELSE container_id
				END,
				container_name = CASE
					WHEN ? <> '' THEN ?
					ELSE container_name
				END
			WHERE id = ?
				AND state = ?
				AND state_version = ?
		`,
			transition.State,
			transition.Version,
			transition.State,
			errorMessage,
			errorMessage,
			transition.State,
			occurredAt,
			transition.State,
			occurredAt,
			strings.TrimSpace(params.ContainerID),
			strings.TrimSpace(params.ContainerID),
			strings.TrimSpace(params.ContainerName),
			strings.TrimSpace(params.ContainerName),
			params.ID,
			current.State,
			current.StateVersion,
		)
		if err != nil {
			if IsBusyError(err) {
				return &DatabaseBusyError{
					Operation: "update deployment state",
					Err:       err,
				}
			}

			return fmt.Errorf("update deployment state: %w", err)
		}

		affected, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("deployment state rows affected: %w", err)
		}

		if affected != 1 {
			var actual sql.NullInt64

			err := tx.QueryRowContext(ctx, `
				SELECT state_version
				FROM deployments
				WHERE id = ?
			`, params.ID).Scan(&actual)
			if errors.Is(err, sql.ErrNoRows) {
				return &DeploymentNotFoundError{ID: params.ID}
			}
			if err != nil {
				return fmt.Errorf("read deployment conflict: %w", err)
			}

			return &deployment.VersionConflictError{
				Expected: params.ExpectedVersion,
				Actual:   uint64(actual.Int64),
			}
		}

		updated, err = findDeploymentByID(ctx, tx, params.ID)
		if err != nil {
			return fmt.Errorf("read updated deployment: %w", err)
		}

		result = transition

		return nil
	})
	if err != nil {
		return nil, deployment.TransitionResult{}, err
	}

	return updated, result, nil
}

func updateDeploymentIdentityTx(
	ctx context.Context,
	tx DBTX,
	current *Deployment,
	containerID string,
	containerName string,
) error {
	containerID = strings.TrimSpace(containerID)
	containerName = strings.TrimSpace(containerName)

	if existing := strings.TrimSpace(current.ContainerID.String); current.ContainerID.Valid &&
		existing != "" && containerID != "" && existing != containerID {
		return &DeploymentIdentityConflictError{ID: current.ID}
	}
	if existing := strings.TrimSpace(current.ContainerName.String); current.ContainerName.Valid &&
		existing != "" && containerName != "" && existing != containerName {
		return &DeploymentIdentityConflictError{ID: current.ID}
	}

	res, err := tx.ExecContext(ctx, `
		UPDATE deployments
		SET
			container_id = CASE
				WHEN ? <> '' THEN ?
				ELSE container_id
			END,
			container_name = CASE
				WHEN ? <> '' THEN ?
				ELSE container_name
			END
		WHERE id = ?
			AND state = ?
			AND state_version = ?
	`,
		containerID,
		containerID,
		containerName,
		containerName,
		current.ID,
		current.State,
		current.StateVersion,
	)
	if err != nil {
		if IsBusyError(err) {
			return &DatabaseBusyError{
				Operation: "update deployment container identity",
				Err:       err,
			}
		}
		return fmt.Errorf("update deployment container identity: %w", err)
	}

	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("deployment identity rows affected: %w", err)
	}
	if affected != 1 {
		return &deployment.VersionConflictError{
			Expected: current.StateVersion,
			Actual:   current.StateVersion,
		}
	}

	return nil
}

// FindInProgressByProjectID returns the project's in-progress
// deployment, if any. The partial unique index guarantees at most one.
func (r *DeploymentRepository) FindInProgressByProjectID(
	ctx context.Context,
	projectID string,
) (*Deployment, error) {
	row := r.db.QueryRowContext(ctx, `
		SELECT
			id,
			project_id,
			image_tag,
			kind,
			state,
			state_version,
			replaces_deployment_id,
			rollback_target_deployment_id,
			error_message,
			created_at,
			started_at,
			finished_at,
			container_id,
			container_name
		FROM deployments
		WHERE project_id = ?
			AND state IN ('queued', 'pulling', 'starting', 'healthcheck')
		ORDER BY created_at DESC, id DESC
		LIMIT 1
	`, projectID)

	return scanDeployment(row)
}

// FindActiveByProjectID returns the deployment currently referenced by
// projects.active_deployment_id. Historical active deployments remain
// queryable with FindByID and ListByProjectID.
func (r *DeploymentRepository) FindActiveByProjectID(
	ctx context.Context,
	projectID string,
) (*Deployment, error) {
	row := r.db.QueryRowContext(ctx, `
		SELECT
			d.id,
			d.project_id,
			d.image_tag,
			d.kind,
			d.state,
			d.state_version,
			d.replaces_deployment_id,
			d.rollback_target_deployment_id,
			d.error_message,
			d.created_at,
			d.started_at,
			d.finished_at,
			d.container_id,
			d.container_name
		FROM projects AS p
		INNER JOIN deployments AS d
			ON d.id = p.active_deployment_id
		WHERE p.id = ?
	`, projectID)

	return scanDeployment(row)
}

// SetActiveDeployment atomically points a project at one of its own
// active deployments. Cross-project assignments and non-active
// deployments are rejected.
func (r *DeploymentRepository) SetActiveDeployment(
	ctx context.Context,
	projectID string,
	deploymentID string,
) error {
	if projectID == "" || deploymentID == "" {
		return ErrInvalidActiveDeployment
	}

	return withTransaction(ctx, r.db, func(tx DBTX) error {
		res, err := tx.ExecContext(ctx, `
			UPDATE projects
			SET active_deployment_id = ?
			WHERE id = ?
				AND EXISTS (
					SELECT 1
					FROM deployments
					WHERE id = ?
						AND project_id = projects.id
						AND state = 'active'
				)
		`, deploymentID, projectID, deploymentID)
		if err != nil {
			return fmt.Errorf("set active deployment: %w", err)
		}

		affected, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("active deployment rows affected: %w", err)
		}

		if affected == 1 {
			return nil
		}

		record, err := findDeploymentByID(ctx, tx, deploymentID)
		if errors.Is(err, sql.ErrNoRows) {
			return &DeploymentNotFoundError{ID: deploymentID}
		}
		if err != nil {
			return fmt.Errorf("read active deployment candidate: %w", err)
		}

		var projectExists bool

		err = tx.QueryRowContext(ctx, `
			SELECT EXISTS(
				SELECT 1 FROM projects WHERE id = ?
			)
		`, projectID).Scan(&projectExists)
		if err != nil {
			return fmt.Errorf("check project existence: %w", err)
		}

		if !projectExists {
			return &ProjectNotFoundError{ID: projectID}
		}

		if record.ProjectID != projectID {
			return &CrossProjectDeploymentError{
				ProjectID:    projectID,
				DeploymentID: deploymentID,
				Field:        "active_deployment_id",
			}
		}

		if record.State != deployment.StateActive {
			return fmt.Errorf(
				"%w: deployment %q is %q",
				ErrDeploymentNotActive,
				deploymentID,
				record.State,
			)
		}

		var current sql.NullString

		err = tx.QueryRowContext(ctx, `
			SELECT active_deployment_id
			FROM projects
			WHERE id = ?
		`, projectID).Scan(&current)
		if err != nil {
			return fmt.Errorf("read project active deployment: %w", err)
		}

		if current.Valid && current.String == deploymentID {
			return nil
		}

		return fmt.Errorf(
			"failed to set active deployment %q for project %q",
			deploymentID,
			projectID,
		)
	})
}

func validateDeploymentReferences(
	ctx context.Context,
	db DBTX,
	record Deployment,
) error {
	if record.ReplacesDeploymentID.Valid {
		if err := validateDeploymentReference(
			ctx,
			db,
			record.ProjectID,
			record.ReplacesDeploymentID.String,
			"replaces_deployment_id",
		); err != nil {
			return err
		}
	}

	if record.RollbackTargetDeploymentID.Valid {
		if err := validateDeploymentReference(
			ctx,
			db,
			record.ProjectID,
			record.RollbackTargetDeploymentID.String,
			"rollback_target_deployment_id",
		); err != nil {
			return err
		}
	}

	return nil
}

func validateDeploymentReference(
	ctx context.Context,
	db DBTX,
	projectID string,
	deploymentID string,
	field string,
) error {
	var referencedProjectID string

	err := db.QueryRowContext(ctx, `
		SELECT project_id
		FROM deployments
		WHERE id = ?
	`, deploymentID).Scan(&referencedProjectID)

	if errors.Is(err, sql.ErrNoRows) {
		return &MissingDeploymentReferenceError{
			Field:        field,
			DeploymentID: deploymentID,
		}
	}

	if err != nil {
		return fmt.Errorf(
			"validate %s reference %q: %w",
			field,
			deploymentID,
			err,
		)
	}

	if referencedProjectID != projectID {
		return &CrossProjectDeploymentError{
			ProjectID:    projectID,
			DeploymentID: deploymentID,
			Field:        field,
		}
	}

	return nil
}

func findDeploymentByID(
	ctx context.Context,
	db DBTX,
	id string,
) (*Deployment, error) {
	row := db.QueryRowContext(ctx, `
		SELECT
			id,
			project_id,
			image_tag,
			kind,
			state,
			state_version,
			replaces_deployment_id,
			rollback_target_deployment_id,
			error_message,
			created_at,
			started_at,
			finished_at,
			container_id,
			container_name
		FROM deployments
		WHERE id = ?
	`, id)

	return scanDeployment(row)
}

func isDeploymentInProgressUniqueError(err error) bool {
	if !isSQLiteUniqueError(err) {
		return false
	}

	message := err.Error()

	return strings.Contains(message, "deployments.project_id") ||
		strings.Contains(message, "deployments.project") ||
		strings.Contains(
			message,
			"idx_deployments_one_in_progress_per_project",
		)
}

func scanDeployment(row interface {
	Scan(dest ...any) error
}) (*Deployment, error) {
	var record Deployment
	var kind string
	var state string
	var version int64

	err := row.Scan(
		&record.ID,
		&record.ProjectID,
		&record.ImageTag,
		&kind,
		&state,
		&version,
		&record.ReplacesDeploymentID,
		&record.RollbackTargetDeploymentID,
		&record.ErrorMessage,
		&record.CreatedAt,
		&record.StartedAt,
		&record.FinishedAt,
		&record.ContainerID,
		&record.ContainerName,
	)
	if err != nil {
		return nil, err
	}

	parsedKind, err := deployment.ParseKind(kind)
	if err != nil {
		return nil, err
	}

	parsedState, err := deployment.ParseState(state)
	if err != nil {
		return nil, err
	}

	if version < 0 {
		return nil, fmt.Errorf(
			"deployment %q has negative state version %d",
			record.ID,
			version,
		)
	}

	record.Kind = parsedKind
	record.State = parsedState
	record.StateVersion = uint64(version)

	return &record, nil
}
