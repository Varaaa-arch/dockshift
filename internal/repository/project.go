package repository

import (
	"context"
	"database/sql"
)

type Project struct {
	ID                    string
	NodeID                string
	Name                  string
	ImageRepo             string
	DefaultTag            string
	ContainerPort         int
	Domain                string
	HealthcheckPath       string
	HealthcheckTimeoutSec int
	CreatedAt             string
	ActiveDeploymentID    sql.NullString
}

type ProjectRepository struct {
	db DBTX
}

func NewProjectRepository(db *sql.DB) *ProjectRepository {
	return &ProjectRepository{db: db}
}

// WithTx returns a repository bound to the supplied transaction so
// callers can combine project persistence with other repositories.
func (r *ProjectRepository) WithTx(tx *sql.Tx) *ProjectRepository {
	return &ProjectRepository{db: tx}
}

func (r *ProjectRepository) Create(
	ctx context.Context,
	project Project,
) error {
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO projects (
			id,
			node_id,
			name,
			image_repo,
			default_tag,
			container_port,
			domain,
			healthcheck_path,
			healthcheck_timeout_sec
		)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
	`,
		project.ID,
		project.NodeID,
		project.Name,
		project.ImageRepo,
		project.DefaultTag,
		project.ContainerPort,
		project.Domain,
		project.HealthcheckPath,
		project.HealthcheckTimeoutSec,
	)

	return err
}

func (r *ProjectRepository) FindByID(
	ctx context.Context,
	id string,
) (*Project, error) {
	row := r.db.QueryRowContext(ctx, `
		SELECT
			id,
			node_id,
			name,
			image_repo,
			default_tag,
			container_port,
			domain,
			healthcheck_path,
			healthcheck_timeout_sec,
			created_at,
			active_deployment_id
		FROM projects
		WHERE id = ?
	`, id)

	return scanProject(row)
}

func (r *ProjectRepository) FindByName(
	ctx context.Context,
	name string,
) (*Project, error) {
	row := r.db.QueryRowContext(ctx, `
		SELECT
			id,
			node_id,
			name,
			image_repo,
			default_tag,
			container_port,
			domain,
			healthcheck_path,
			healthcheck_timeout_sec,
			created_at,
			active_deployment_id
		FROM projects
		WHERE name = ?
	`, name)

	return scanProject(row)
}

func (r *ProjectRepository) ListByNodeID(
	ctx context.Context,
	nodeID string,
) ([]Project, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT
			id,
			node_id,
			name,
			image_repo,
			default_tag,
			container_port,
			domain,
			healthcheck_path,
			healthcheck_timeout_sec,
			created_at,
			active_deployment_id
		FROM projects
		WHERE node_id = ?
		ORDER BY created_at DESC, id DESC
	`, nodeID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	projects := make([]Project, 0)

	for rows.Next() {
		project, err := scanProject(rows)
		if err != nil {
			return nil, err
		}

		projects = append(projects, *project)
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}

	return projects, nil
}

func scanProject(row interface {
	Scan(dest ...any) error
}) (*Project, error) {
	var project Project

	err := row.Scan(
		&project.ID,
		&project.NodeID,
		&project.Name,
		&project.ImageRepo,
		&project.DefaultTag,
		&project.ContainerPort,
		&project.Domain,
		&project.HealthcheckPath,
		&project.HealthcheckTimeoutSec,
		&project.CreatedAt,
		&project.ActiveDeploymentID,
	)
	if err != nil {
		return nil, err
	}

	return &project, nil
}
