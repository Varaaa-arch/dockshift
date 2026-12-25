package repository

import (
	"context"
	"database/sql"
)

type Deployment struct {
	ID                   string
	ProjectID            string
	ImageTag             string
	State                string
	PreviousDeploymentID sql.NullString
	IdempotencyKey       string
	ErrorMessage         sql.NullString
	StartedAt            sql.NullString
	FinishedAt           sql.NullString
}

type DeploymentRepository struct {
	db *sql.DB
}

func NewDeploymentRepository(
	db *sql.DB,
) *DeploymentRepository {
	return &DeploymentRepository{db: db}
}

func (r *DeploymentRepository) Create(
	ctx context.Context,
	deployment Deployment,
) error {
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO deployments (
			id,
			project_id,
			image_tag,
			state,
			previous_deployment_id,
			idempotency_key
		)
		VALUES (?, ?, ?, ?, ?, ?)
	`,
		deployment.ID,
		deployment.ProjectID,
		deployment.ImageTag,
		deployment.State,
		deployment.PreviousDeploymentID,
		deployment.IdempotencyKey,
	)

	return err
}

func (r *DeploymentRepository) FindByID(
	ctx context.Context,
	id string,
) (*Deployment, error) {
	row := r.db.QueryRowContext(ctx, `
		SELECT
			id,
			project_id,
			image_tag,
			state,
			previous_deployment_id,
			idempotency_key,
			error_message,
			started_at,
			finished_at
		FROM deployments
		WHERE id = ?
	`, id)

	return scanDeployment(row)
}

func (r *DeploymentRepository) FindByIdempotencyKey(
	ctx context.Context,
	key string,
) (*Deployment, error) {
	row := r.db.QueryRowContext(ctx, `
		SELECT
			id,
			project_id,
			image_tag,
			state,
			previous_deployment_id,
			idempotency_key,
			error_message,
			started_at,
			finished_at
		FROM deployments
		WHERE idempotency_key = ?
	`, key)

	return scanDeployment(row)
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
			state,
			previous_deployment_id,
			idempotency_key,
			error_message,
			started_at,
			finished_at
		FROM deployments
		WHERE project_id = ?
		ORDER BY started_at DESC, id DESC
	`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	deployments := make([]Deployment, 0)

	for rows.Next() {
		deployment, err := scanDeployment(rows)
		if err != nil {
			return nil, err
		}

		deployments = append(deployments, *deployment)
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}

	return deployments, nil
}

func scanDeployment(row interface {
	Scan(dest ...any) error
}) (*Deployment, error) {
	var deployment Deployment

	err := row.Scan(
		&deployment.ID,
		&deployment.ProjectID,
		&deployment.ImageTag,
		&deployment.State,
		&deployment.PreviousDeploymentID,
		&deployment.IdempotencyKey,
		&deployment.ErrorMessage,
		&deployment.StartedAt,
		&deployment.FinishedAt,
	)
	if err != nil {
		return nil, err
	}

	return &deployment, nil
}
