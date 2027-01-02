package integration_test

import (
	"context"
	"database/sql"
	"testing"

	"dockshift/internal/repository"
)

// createLegacyMigrationProject inserts a project using only the columns
// available before migration 0009. Migration tests use it to build
// fixtures while the database is intentionally at an older schema version.
func createLegacyMigrationProject(
	t *testing.T,
	db *sql.DB,
	id string,
	nodeID string,
	name string,
) {
	t.Helper()

	if _, err := db.ExecContext(context.Background(), `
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
		id,
		nodeID,
		name,
		"ghcr.io/example/"+name,
		"latest",
		8080,
		name+".example.com",
		"/health",
		30,
	); err != nil {
		t.Fatalf("create legacy project %s: %v", id, err)
	}
}

// createLegacyMigrationDeployment inserts a deployment using only the
// columns available before migration 0009.
func createLegacyMigrationDeployment(
	t *testing.T,
	db *sql.DB,
	record repository.Deployment,
) {
	t.Helper()

	if _, err := db.ExecContext(context.Background(), `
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
			finished_at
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
	); err != nil {
		t.Fatalf("create legacy deployment %s: %v", record.ID, err)
	}
}
