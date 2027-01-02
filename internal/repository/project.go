package repository

import (
	"context"
	"database/sql"
	"strings"

	"dockshift/internal/containerconfig"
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
	HealthcheckJSON       string
	CreatedAt             string
	ActiveDeploymentID    sql.NullString
	VolumesJSON           string
	PortsJSON             string
	CPULimitNano          int64
	MemoryLimitBytes      int64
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
	ports, err := containerconfig.ParsePortsJSON(project.PortsJSON)
	if err != nil {
		return err
	}
	portsJSON, err := containerconfig.MarshalPortsJSON(ports)
	if err != nil {
		return err
	}

	volumes, err := containerconfig.ParseVolumesJSON(project.VolumesJSON)
	if err != nil {
		return err
	}
	volumesJSON, err := containerconfig.MarshalVolumesJSON(volumes)
	if err != nil {
		return err
	}

	if err := containerconfig.ValidateLimits(
		project.CPULimitNano,
		project.MemoryLimitBytes,
	); err != nil {
		return err
	}

	healthcheck, err := containerconfig.ResolveProjectHealthcheck(
		project.HealthcheckJSON,
		project.HealthcheckPath,
		project.HealthcheckTimeoutSec,
		project.ContainerPort,
	)
	if err != nil {
		return err
	}
	healthcheckJSON, err := containerconfig.MarshalHealthcheckJSON(healthcheck)
	if err != nil {
		return err
	}

	_, err = r.db.ExecContext(ctx, `
		INSERT INTO projects (
			id,
			node_id,
			name,
			image_repo,
			default_tag,
			container_port,
			domain,
			healthcheck_path,
			healthcheck_timeout_sec,
			healthcheck_json,
			volumes_json,
			ports_json,
			cpu_limit_nano,
			memory_limit_bytes
		)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`,
		strings.TrimSpace(project.ID),
		strings.TrimSpace(project.NodeID),
		strings.TrimSpace(project.Name),
		strings.TrimSpace(project.ImageRepo),
		strings.TrimSpace(project.DefaultTag),
		project.ContainerPort,
		strings.TrimSpace(project.Domain),
		project.HealthcheckPath,
		project.HealthcheckTimeoutSec,
		healthcheckJSON,
		volumesJSON,
		portsJSON,
		project.CPULimitNano,
		project.MemoryLimitBytes,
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
			healthcheck_json,
			created_at,
			active_deployment_id,
			volumes_json,
			ports_json,
			cpu_limit_nano,
			memory_limit_bytes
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
			healthcheck_json,
			created_at,
			active_deployment_id,
			volumes_json,
			ports_json,
			cpu_limit_nano,
			memory_limit_bytes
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
			healthcheck_json,
			created_at,
			active_deployment_id,
			volumes_json,
			ports_json,
			cpu_limit_nano,
			memory_limit_bytes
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
		&project.HealthcheckJSON,
		&project.CreatedAt,
		&project.ActiveDeploymentID,
		&project.VolumesJSON,
		&project.PortsJSON,
		&project.CPULimitNano,
		&project.MemoryLimitBytes,
	)
	if err != nil {
		return nil, err
	}

	return &project, nil
}
