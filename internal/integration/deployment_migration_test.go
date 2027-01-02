package integration_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"dockshift/internal/deployment"
	"dockshift/internal/repository"
	"dockshift/internal/storage"
	"dockshift/migrations"
)

func migrationFilesUpTo(t *testing.T, maxVersion int) fstest.MapFS {
	t.Helper()

	entries, err := migrations.Files.ReadDir(".")
	if err != nil {
		t.Fatalf("read migrations: %v", err)
	}

	files := make(fstest.MapFS)

	for _, entry := range entries {
		name := entry.Name()
		prefix := strings.SplitN(name, "_", 2)[0]

		version, err := strconv.Atoi(prefix)
		if err != nil || version > maxVersion {
			continue
		}

		data, err := migrations.Files.ReadFile(name)
		if err != nil {
			t.Fatalf("read migration %s: %v", name, err)
		}

		files[name] = &fstest.MapFile{Data: data}
	}

	return files
}

func assertForeignKeyCheckEmpty(t *testing.T, db *sql.DB) {
	t.Helper()

	rows, err := db.Query(`PRAGMA foreign_key_check`)
	if err != nil {
		t.Fatalf("foreign key check: %v", err)
	}
	defer rows.Close()

	for rows.Next() {
		var (
			table  string
			rowid  sql.NullInt64
			parent string
			fkid   int
		)

		if err := rows.Scan(&table, &rowid, &parent, &fkid); err != nil {
			t.Fatalf("scan foreign key violation: %v", err)
		}

		t.Errorf(
			"foreign key violation: table=%s rowid=%v parent=%s fkid=%d",
			table,
			rowid,
			parent,
			fkid,
		)
	}

	if err := rows.Err(); err != nil {
		t.Fatalf("foreign key check rows: %v", err)
	}
}

func TestDeploymentLifecycleMigrationFreshSchema(t *testing.T) {
	db := setupDatabase(t)
	ctx := context.Background()

	expectedColumns := []string{
		"id",
		"project_id",
		"image_tag",
		"kind",
		"state",
		"state_version",
		"replaces_deployment_id",
		"rollback_target_deployment_id",
		"error_message",
		"created_at",
		"started_at",
		"finished_at",
		"container_id",
		"container_name",
	}

	rows, err := db.QueryContext(ctx, `
		SELECT name
		FROM pragma_table_info('deployments')
		ORDER BY cid
	`)
	if err != nil {
		t.Fatalf("deployment columns: %v", err)
	}

	var columns []string

	for rows.Next() {
		var name string

		if err := rows.Scan(&name); err != nil {
			rows.Close()
			t.Fatalf("scan deployment column: %v", err)
		}

		columns = append(columns, name)
	}

	if err := rows.Err(); err != nil {
		rows.Close()
		t.Fatalf("deployment columns rows: %v", err)
	}

	rows.Close()

	if !reflect.DeepEqual(columns, expectedColumns) {
		t.Errorf(
			"deployment columns = %v, want %v",
			columns,
			expectedColumns,
		)
	}

	var (
		columnType string
		notNull    int
	)

	err = db.QueryRowContext(ctx, `
		SELECT type, "notnull"
		FROM pragma_table_info('projects')
		WHERE name = 'active_deployment_id'
	`).Scan(&columnType, &notNull)
	if err != nil {
		t.Fatalf("project active column: %v", err)
	}

	if columnType != "TEXT" || notNull != 0 {
		t.Errorf(
			"active_deployment_id type=%q notnull=%d, want TEXT/0",
			columnType,
			notNull,
		)
	}

	expectedIndexes := []string{
		"idx_deployments_one_in_progress_per_project",
		"idx_deployments_project_created_at",
		"idx_deployments_project_id",
		"idx_deployments_replaces_deployment_id",
		"idx_deployments_rollback_target_deployment_id",
	}

	indexRows, err := db.QueryContext(ctx, `
		SELECT name
		FROM sqlite_master
		WHERE type = 'index'
		  AND tbl_name = 'deployments'
		  AND sql IS NOT NULL
		ORDER BY name
	`)
	if err != nil {
		t.Fatalf("deployment indexes: %v", err)
	}

	var indexes []string

	for indexRows.Next() {
		var name string

		if err := indexRows.Scan(&name); err != nil {
			indexRows.Close()
			t.Fatalf("scan deployment index: %v", err)
		}

		indexes = append(indexes, name)
	}

	if err := indexRows.Err(); err != nil {
		indexRows.Close()
		t.Fatalf("deployment index rows: %v", err)
	}

	indexRows.Close()

	if !reflect.DeepEqual(indexes, expectedIndexes) {
		t.Errorf(
			"deployment indexes = %v, want %v",
			indexes,
			expectedIndexes,
		)
	}

	var projectIndexCount int

	err = db.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM sqlite_master
		WHERE type = 'index'
		  AND tbl_name = 'projects'
		  AND name = 'idx_projects_active_deployment_id'
	`).Scan(&projectIndexCount)
	if err != nil {
		t.Fatalf("project active index: %v", err)
	}

	if projectIndexCount != 1 {
		t.Errorf(
			"project active index count = %d, want 1",
			projectIndexCount,
		)
	}

	var migrationCount int

	err = db.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM schema_migrations
		WHERE version = 4
	`).Scan(&migrationCount)
	if err != nil {
		t.Fatalf("migration 0004 version: %v", err)
	}

	if migrationCount != 1 {
		t.Errorf("migration 0004 applied = %d, want 1", migrationCount)
	}

	var foreignKeysEnabled int

	if err := db.QueryRowContext(
		ctx,
		`PRAGMA foreign_keys`,
	).Scan(&foreignKeysEnabled); err != nil {
		t.Fatalf("read foreign_keys: %v", err)
	}

	if foreignKeysEnabled != 1 {
		t.Errorf("foreign_keys = %d, want 1", foreignKeysEnabled)
	}

	assertForeignKeyCheckEmpty(t, db)

	// Constraint checks are enforced by the fresh schema.
	if _, err := db.ExecContext(ctx, `
		INSERT INTO nodes (id, name, agent_token_hash, status)
		VALUES ('node-fresh', 'Fresh Node', 'fresh-hash', 'online')
	`); err != nil {
		t.Fatalf("insert node: %v", err)
	}

	if _, err := db.ExecContext(ctx, `
		INSERT INTO projects (
			id, node_id, name, image_repo, default_tag,
			container_port, healthcheck_path,
			healthcheck_timeout_sec
		) VALUES (
			'project-fresh', 'node-fresh', 'fresh-app',
			'ghcr.io/example/fresh', 'latest', 8080, '/health', 10
		)
	`); err != nil {
		t.Fatalf("insert project: %v", err)
	}

	if _, err := db.ExecContext(ctx, `
		INSERT INTO deployments (
			id, project_id, image_tag, kind, state
		) VALUES (
			'deploy-invalid-state', 'project-fresh', 'v1',
			'deploy', 'pending'
		)
	`); err == nil {
		t.Error("expected legacy state to be rejected by CHECK")
	}

	if _, err := db.ExecContext(ctx, `
		INSERT INTO deployments (
			id, project_id, image_tag, kind, state
		) VALUES (
			'deploy-invalid-kind', 'project-fresh', 'v1',
			'release', 'queued'
		)
	`); err == nil {
		t.Error("expected unknown kind to be rejected by CHECK")
	}
}

func TestDeploymentLifecycleMigrationPreservesValidLegacyData(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "legacy.db")

	db, err := storage.OpenSQLite(ctx, path)
	if err != nil {
		t.Fatalf("open legacy database: %v", err)
	}

	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close legacy database: %v", err)
		}
	})

	if err := storage.MigrateUp(
		ctx,
		db,
		migrationFilesUpTo(t, 3),
	); err != nil {
		t.Fatalf("migrate to 0003: %v", err)
	}

	legacyStatements := []string{
		`INSERT INTO nodes (id, name, agent_token_hash, status)
		 VALUES ('node-legacy', 'Legacy Node', 'legacy-hash', 'online')`,
		`INSERT INTO projects (
			id, node_id, name, image_repo, default_tag,
			container_port, domain, healthcheck_path,
			healthcheck_timeout_sec, created_at
		 ) VALUES (
			'project-legacy', 'node-legacy', 'legacy-app',
			'ghcr.io/example/legacy', 'latest', 8080,
			'legacy.example.com', '/health', 30,
			'2025-12-01 10:00:00'
		 )`,
		`INSERT INTO deployments (
			id, project_id, image_tag, state,
			previous_deployment_id, idempotency_key,
			error_message, started_at, finished_at
		 ) VALUES (
			'legacy-1', 'project-legacy', 'v1.0.0', 'active',
			NULL, 'legacy-key-1', NULL,
			'2025-12-01 10:01:00', '2025-12-01 10:02:00'
		 )`,
		`INSERT INTO deployments (
			id, project_id, image_tag, state,
			previous_deployment_id, idempotency_key,
			error_message, started_at, finished_at
		 ) VALUES (
			'legacy-2', 'project-legacy', 'v1.1.0', 'failed',
			'legacy-1', 'legacy-key-2', 'pull failed',
			'2025-12-02 11:01:00', '2025-12-02 11:03:00'
		 )`,
	}

	for _, statement := range legacyStatements {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			t.Fatalf("insert legacy fixture: %v", err)
		}
	}

	if err := storage.MigrateUp(
		ctx,
		db,
		migrations.Files,
	); err != nil {
		t.Fatalf("migrate legacy database to latest: %v", err)
	}

	assertForeignKeyCheckEmpty(t, db)

	got, err := repository.NewDeploymentRepository(db).
		FindByID(ctx, "legacy-1")
	if err != nil {
		t.Fatalf("find migrated legacy-1: %v", err)
	}

	if got.ProjectID != "project-legacy" ||
		got.ImageTag != "v1.0.0" ||
		string(got.Kind) != "deploy" ||
		string(got.State) != "active" ||
		got.StateVersion != 0 {
		t.Errorf("legacy-1 migrated fields mismatch: %+v", got)
	}

	if got.ReplacesDeploymentID.Valid ||
		got.RollbackTargetDeploymentID.Valid ||
		got.ErrorMessage.Valid {
		t.Errorf("legacy-1 nullable fields mismatch: %+v", got)
	}

	if got.CreatedAt != "2025-12-01 10:01:00" ||
		!got.StartedAt.Valid ||
		got.StartedAt.String != "2025-12-01 10:01:00" ||
		!got.FinishedAt.Valid ||
		got.FinishedAt.String != "2025-12-01 10:02:00" {
		t.Errorf("legacy-1 timestamps mismatch: %+v", got)
	}

	got, err = repository.NewDeploymentRepository(db).
		FindByID(ctx, "legacy-2")
	if err != nil {
		t.Fatalf("find migrated legacy-2: %v", err)
	}

	if string(got.Kind) != "deploy" ||
		string(got.State) != "failed" ||
		got.StateVersion != 0 ||
		!got.ReplacesDeploymentID.Valid ||
		got.ReplacesDeploymentID.String != "legacy-1" ||
		!got.ErrorMessage.Valid ||
		got.ErrorMessage.String != "pull failed" {
		t.Errorf("legacy-2 migrated fields mismatch: %+v", got)
	}

	if got.CreatedAt != "2025-12-02 11:01:00" {
		t.Errorf("legacy-2 created_at = %q", got.CreatedAt)
	}

	project, err := repository.NewProjectRepository(db).
		FindByID(ctx, "project-legacy")
	if err != nil {
		t.Fatalf("find migrated project: %v", err)
	}

	if project.Name != "legacy-app" ||
		project.Domain != "legacy.example.com" ||
		project.CreatedAt != "2025-12-01 10:00:00" {
		t.Errorf("project data was not preserved: %+v", project)
	}

	if project.ActiveDeploymentID.Valid {
		t.Errorf(
			"legacy project active_deployment_id = %q, want NULL",
			project.ActiveDeploymentID.String,
		)
	}

	// The old previous_deployment_id UNIQUE constraint must be gone:
	// multiple deployments may now replace the same predecessor.
	for _, id := range []string{"legacy-3", "legacy-4"} {
		if _, err := db.ExecContext(ctx, `
			INSERT INTO deployments (
				id, project_id, image_tag, kind, state,
				replaces_deployment_id
			) VALUES (
				?, 'project-legacy', 'v1.0.0', 'deploy',
				'active', 'legacy-1'
			)
		`, id); err != nil {
			t.Fatalf("insert %s sharing predecessor: %v", id, err)
		}
	}

	assertForeignKeyCheckEmpty(t, db)
}

func TestDeploymentLifecycleMigrationRejectsUnknownLegacyStates(t *testing.T) {
	legacyStates := []string{"pending", "success", "ACTIVE"}

	for _, legacyState := range legacyStates {
		t.Run(legacyState, func(t *testing.T) {
			ctx := context.Background()
			path := filepath.Join(t.TempDir(), "legacy-invalid.db")

			db, err := storage.OpenSQLite(ctx, path)
			if err != nil {
				t.Fatalf("open legacy database: %v", err)
			}

			t.Cleanup(func() {
				if err := db.Close(); err != nil {
					t.Errorf("close legacy database: %v", err)
				}
			})

			if err := storage.MigrateUp(
				ctx,
				db,
				migrationFilesUpTo(t, 3),
			); err != nil {
				t.Fatalf("migrate to 0003: %v", err)
			}

			statements := []string{
				`INSERT INTO nodes (id, name, agent_token_hash, status)
				 VALUES ('node-legacy', 'Legacy Node', 'legacy-hash', 'online')`,
				`INSERT INTO projects (
					id, node_id, name, image_repo, default_tag,
					container_port, healthcheck_path,
					healthcheck_timeout_sec
				 ) VALUES (
					'project-legacy', 'node-legacy', 'legacy-app',
					'ghcr.io/example/legacy', 'latest', 8080,
					'/health', 30
				 )`,
				`INSERT INTO deployments (
					id, project_id, image_tag, state, idempotency_key
				 ) VALUES (
					'legacy-invalid', 'project-legacy', 'v1',
					?, 'legacy-key'
				 )`,
			}

			for i, statement := range statements {
				var err error

				if i == len(statements)-1 {
					_, err = db.ExecContext(ctx, statement, legacyState)
				} else {
					_, err = db.ExecContext(ctx, statement)
				}

				if err != nil {
					t.Fatalf("insert legacy fixture: %v", err)
				}
			}

			if err := storage.MigrateUp(
				ctx,
				db,
				migrations.Files,
			); err == nil {
				t.Fatal("expected migration to reject unknown legacy state")
			}

			var latestVersion int

			if err := db.QueryRowContext(ctx, `
				SELECT COALESCE(MAX(version), 0)
				FROM schema_migrations
			`).Scan(&latestVersion); err != nil {
				t.Fatalf("read latest migration version: %v", err)
			}

			if latestVersion != 3 {
				t.Errorf(
					"latest migration version = %d, want 3",
					latestVersion,
				)
			}

			var newKindColumn int

			if err := db.QueryRowContext(ctx, `
				SELECT COUNT(*)
				FROM pragma_table_info('deployments')
				WHERE name = 'kind'
			`).Scan(&newKindColumn); err != nil {
				t.Fatalf("check deployments.kind: %v", err)
			}

			if newKindColumn != 0 {
				t.Errorf(
					"deployments.kind exists after failed migration: %d",
					newKindColumn,
				)
			}

			var oldPreviousColumn int

			if err := db.QueryRowContext(ctx, `
				SELECT COUNT(*)
				FROM pragma_table_info('deployments')
				WHERE name = 'previous_deployment_id'
			`).Scan(&oldPreviousColumn); err != nil {
				t.Fatalf("check deployments.previous_deployment_id: %v", err)
			}

			if oldPreviousColumn != 1 {
				t.Errorf(
					"legacy previous_deployment_id column = %d, want 1",
					oldPreviousColumn,
				)
			}

			var storedState string

			if err := db.QueryRowContext(ctx, `
				SELECT state
				FROM deployments
				WHERE id = 'legacy-invalid'
			`).Scan(&storedState); err != nil {
				t.Fatalf("read legacy row after failed migration: %v", err)
			}

			if storedState != legacyState {
				t.Errorf(
					"legacy state = %q, want %q",
					storedState,
					legacyState,
				)
			}

			var legacyProjectCount int

			if err := db.QueryRowContext(ctx, `
				SELECT COUNT(*)
				FROM projects
				WHERE id = 'project-legacy'
			`).Scan(&legacyProjectCount); err != nil {
				t.Fatalf("read legacy project after failed migration: %v", err)
			}

			if legacyProjectCount != 1 {
				t.Errorf(
					"legacy project count = %d, want 1",
					legacyProjectCount,
				)
			}

			var activeColumn int

			if err := db.QueryRowContext(ctx, `
				SELECT COUNT(*)
				FROM pragma_table_info('projects')
				WHERE name = 'active_deployment_id'
			`).Scan(&activeColumn); err != nil {
				t.Fatalf("check projects.active_deployment_id: %v", err)
			}

			if activeColumn != 0 {
				t.Errorf(
					"projects.active_deployment_id exists after failed migration: %d",
					activeColumn,
				)
			}
		})
	}
}

func TestDeploymentForeignKeyIntegrity(t *testing.T) {
	db := setupDatabase(t)
	ctx := context.Background()

	nodeRepo := repository.NewNodeRepository(db)
	projectRepo := repository.NewProjectRepository(db)
	deployRepo := repository.NewDeploymentRepository(db)

	if err := nodeRepo.Create(ctx, repository.Node{
		ID:             "node-1",
		Name:           "Node 1",
		AgentTokenHash: "node-1-hash",
		Status:         "online",
	}); err != nil {
		t.Fatalf("create node: %v", err)
	}

	for _, project := range []repository.Project{
		{
			ID:                    "project-1",
			NodeID:                "node-1",
			Name:                  "app-1",
			ImageRepo:             "ghcr.io/example/app-1",
			DefaultTag:            "latest",
			ContainerPort:         8080,
			HealthcheckPath:       "/health",
			HealthcheckTimeoutSec: 30,
		},
		{
			ID:                    "project-2",
			NodeID:                "node-1",
			Name:                  "app-2",
			ImageRepo:             "ghcr.io/example/app-2",
			DefaultTag:            "latest",
			ContainerPort:         8081,
			HealthcheckPath:       "/health",
			HealthcheckTimeoutSec: 30,
		},
	} {
		if err := projectRepo.Create(ctx, project); err != nil {
			t.Fatalf("create project %s: %v", project.ID, err)
		}
	}

	create := func(record repository.Deployment) {
		t.Helper()

		if err := deployRepo.Create(ctx, record); err != nil {
			t.Fatalf("create deployment %s: %v", record.ID, err)
		}
	}

	create(repository.Deployment{
		ID:        "deploy-1",
		ProjectID: "project-1",
		ImageTag:  "v1",
		Kind:      "deploy",
		State:     "active",
	})
	create(repository.Deployment{
		ID:        "deploy-2",
		ProjectID: "project-1",
		ImageTag:  "v2",
		Kind:      "deploy",
		State:     "active",
		ReplacesDeploymentID: sql.NullString{
			String: "deploy-1",
			Valid:  true,
		},
	})
	create(repository.Deployment{
		ID:        "deploy-3",
		ProjectID: "project-1",
		ImageTag:  "v1",
		Kind:      "rollback",
		State:     "queued",
		ReplacesDeploymentID: sql.NullString{
			String: "deploy-2",
			Valid:  true,
		},
		RollbackTargetDeploymentID: sql.NullString{
			String: "deploy-1",
			Valid:  true,
		},
	})
	create(repository.Deployment{
		ID:        "deploy-4",
		ProjectID: "project-2",
		ImageTag:  "v1",
		Kind:      "deploy",
		State:     "active",
	})

	assertForeignKeyCheckEmpty(t, db)

	if _, err := db.ExecContext(ctx, `
		INSERT INTO deployments (
			id, project_id, image_tag, kind, state
		) VALUES ('bad-project', 'unknown-project', 'v1', 'deploy', 'failed')
	`); err == nil {
		t.Error("expected unknown project foreign key error")
	}

	if _, err := db.ExecContext(ctx, `
		INSERT INTO deployments (
			id, project_id, image_tag, kind, state,
			replaces_deployment_id
		) VALUES (
			'bad-replaces', 'project-2', 'v1', 'deploy',
			'failed', 'unknown-deployment'
		)
	`); err == nil {
		t.Error("expected unknown replaces foreign key error")
	}

	if _, err := db.ExecContext(ctx, `
		INSERT INTO deployments (
			id, project_id, image_tag, kind, state,
			rollback_target_deployment_id
		) VALUES (
			'bad-target', 'project-2', 'v1', 'rollback',
			'failed', 'unknown-deployment'
		)
	`); err == nil {
		t.Error("expected unknown rollback target foreign key error")
	}

	if _, err := db.ExecContext(ctx, `
		UPDATE projects
		SET active_deployment_id = 'unknown-deployment'
		WHERE id = 'project-1'
	`); err == nil {
		t.Error("expected unknown active deployment foreign key error")
	}

	if _, err := db.ExecContext(ctx, `
		DELETE FROM deployments WHERE id = 'deploy-1'
	`); err == nil {
		t.Error("expected RESTRICT when deleting referenced deployment")
	}

	if _, err := db.ExecContext(ctx, `
		DELETE FROM projects WHERE id = 'project-1'
	`); err == nil {
		t.Error("expected RESTRICT when deleting project with deployments")
	}

	create(repository.Deployment{
		ID:        "deploy-5",
		ProjectID: "project-2",
		ImageTag:  "v2",
		Kind:      "deploy",
		State:     "active",
	})

	if err := deployRepo.SetActiveDeployment(
		ctx,
		"project-2",
		"deploy-5",
	); err != nil {
		t.Fatalf("set project-2 active deployment: %v", err)
	}

	if _, err := db.ExecContext(ctx, `
		DELETE FROM deployments WHERE id = 'deploy-5'
	`); err != nil {
		t.Fatalf("delete unreferenced active deployment: %v", err)
	}

	var active sql.NullString

	if err := db.QueryRowContext(ctx, `
		SELECT active_deployment_id
		FROM projects
		WHERE id = 'project-2'
	`).Scan(&active); err != nil {
		t.Fatalf("read project-2 active pointer: %v", err)
	}

	if active.Valid {
		t.Errorf(
			"active_deployment_id = %q, want NULL after delete",
			active.String,
		)
	}

	assertForeignKeyCheckEmpty(t, db)
}

func TestDeploymentLifecycleMigrationDownFromPopulatedDatabase(t *testing.T) {
	db := setupDatabase(t)
	ctx := context.Background()

	createTestNode(t, db, "node-1")
	createTestProject(t, db, "project-1", "node-1", "app-1")

	deployRepo := repository.NewDeploymentRepository(db)

	createTestDeployment(t, deployRepo, repository.Deployment{
		ID:        "deploy-1",
		ProjectID: "project-1",
		ImageTag:  "v1",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateActive,
		StartedAt: sql.NullString{
			String: "2026-01-01 00:00:01",
			Valid:  true,
		},
		FinishedAt: sql.NullString{
			String: "2026-01-01 00:00:05",
			Valid:  true,
		},
	})

	createTestDeployment(t, deployRepo, repository.Deployment{
		ID:        "deploy-2",
		ProjectID: "project-1",
		ImageTag:  "v2",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateFailed,
		ReplacesDeploymentID: sql.NullString{
			String: "deploy-1",
			Valid:  true,
		},
		ErrorMessage: sql.NullString{
			String: "pull failed",
			Valid:  true,
		},
		StartedAt: sql.NullString{
			String: "2026-01-02 00:00:01",
			Valid:  true,
		},
		FinishedAt: sql.NullString{
			String: "2026-01-02 00:00:05",
			Valid:  true,
		},
	})

	createTestDeployment(t, deployRepo, repository.Deployment{
		ID:        "rollback-1",
		ProjectID: "project-1",
		ImageTag:  "v1",
		Kind:      deployment.KindRollback,
		State:     deployment.StateQueued,
		ReplacesDeploymentID: sql.NullString{
			String: "deploy-2",
			Valid:  true,
		},
		RollbackTargetDeploymentID: sql.NullString{
			String: "deploy-1",
			Valid:  true,
		},
	})

	if err := deployRepo.SetActiveDeployment(
		ctx,
		"project-1",
		"deploy-1",
	); err != nil {
		t.Fatalf("set active deployment: %v", err)
	}

	if err := storage.MigrateDown(
		ctx,
		db,
		migrations.Files,
	); err != nil {
		t.Fatalf("migrate down 0011: %v", err)
	}

	if err := storage.MigrateDown(
		ctx,
		db,
		migrations.Files,
	); err != nil {
		t.Fatalf("migrate down 0010: %v", err)
	}

	if err := storage.MigrateDown(
		ctx,
		db,
		migrations.Files,
	); err != nil {
		t.Fatalf("migrate down 0009: %v", err)
	}

	if err := storage.MigrateDown(
		ctx,
		db,
		migrations.Files,
	); err != nil {
		t.Fatalf("migrate down 0008: %v", err)
	}

	if err := storage.MigrateDown(
		ctx,
		db,
		migrations.Files,
	); err != nil {
		t.Fatalf("migrate down 0007: %v", err)
	}

	if err := storage.MigrateDown(
		ctx,
		db,
		migrations.Files,
	); err != nil {
		t.Fatalf("migrate down 0006: %v", err)
	}

	if err := storage.MigrateDown(
		ctx,
		db,
		migrations.Files,
	); err != nil {
		t.Fatalf("migrate down 0005: %v", err)
	}

	if err := storage.MigrateDown(
		ctx,
		db,
		migrations.Files,
	); err != nil {
		t.Fatalf("migrate down 0004: %v", err)
	}

	// The down migration restores the legacy 0001 deployments schema
	// and removes the project active pointer column.
	columnCounts := map[string]int{}
	rows, err := db.QueryContext(ctx, `
		SELECT name
		FROM pragma_table_info('deployments')
	`)
	if err != nil {
		t.Fatalf("read legacy deployment columns: %v", err)
	}

	for rows.Next() {
		var name string

		if err := rows.Scan(&name); err != nil {
			rows.Close()
			t.Fatalf("scan legacy deployment column: %v", err)
		}

		columnCounts[name]++
	}

	if err := rows.Err(); err != nil {
		rows.Close()
		t.Fatalf("legacy deployment column rows: %v", err)
	}

	rows.Close()

	for _, name := range []string{"previous_deployment_id", "idempotency_key"} {
		if columnCounts[name] != 1 {
			t.Errorf("legacy column %s count = %d, want 1", name, columnCounts[name])
		}
	}

	for _, name := range []string{
		"kind",
		"state_version",
		"replaces_deployment_id",
		"rollback_target_deployment_id",
	} {
		if columnCounts[name] != 0 {
			t.Errorf("new column %s remains after down: %d", name, columnCounts[name])
		}
	}

	var activeColumn int

	err = db.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM pragma_table_info('projects')
		WHERE name = 'active_deployment_id'
	`).Scan(&activeColumn)
	if err != nil {
		t.Fatalf("check project active column after down: %v", err)
	}

	if activeColumn != 0 {
		t.Errorf("projects.active_deployment_id remains after down: %d", activeColumn)
	}

	var (
		legacyTable     int
		latestVersion   int
		deploymentCount int
	)

	if err := db.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM sqlite_master
		WHERE type = 'table' AND name = 'deployments_legacy'
	`).Scan(&legacyTable); err != nil {
		t.Fatalf("check legacy temp table: %v", err)
	}

	if legacyTable != 0 {
		t.Errorf("deployments_legacy temp table remains: %d", legacyTable)
	}

	if err := db.QueryRowContext(ctx, `
		SELECT COALESCE(MAX(version), 0)
		FROM schema_migrations
	`).Scan(&latestVersion); err != nil {
		t.Fatalf("read migration version after down: %v", err)
	}

	if latestVersion != 3 {
		t.Errorf("migration version after down = %d, want 3", latestVersion)
	}

	type legacyDeployment struct {
		state          string
		previousID     sql.NullString
		idempotencyKey string
		errorMessage   sql.NullString
		startedAt      sql.NullString
		finishedAt     sql.NullString
	}

	readLegacy := func(id string) legacyDeployment {
		t.Helper()

		var record legacyDeployment

		err := db.QueryRowContext(ctx, `
			SELECT
				state,
				previous_deployment_id,
				idempotency_key,
				error_message,
				started_at,
				finished_at
			FROM deployments
			WHERE id = ?
		`, id).Scan(
			&record.state,
			&record.previousID,
			&record.idempotencyKey,
			&record.errorMessage,
			&record.startedAt,
			&record.finishedAt,
		)
		if err != nil {
			t.Fatalf("read legacy deployment %s: %v", id, err)
		}

		return record
	}

	first := readLegacy("deploy-1")
	if first.state != "active" ||
		first.previousID.Valid ||
		first.idempotencyKey != "legacy:deploy-1" ||
		first.errorMessage.Valid ||
		!first.startedAt.Valid ||
		first.startedAt.String != "2026-01-01 00:00:01" ||
		!first.finishedAt.Valid ||
		first.finishedAt.String != "2026-01-01 00:00:05" {
		t.Errorf("legacy deploy-1 mismatch: %+v", first)
	}

	second := readLegacy("deploy-2")
	if second.state != "failed" ||
		!second.previousID.Valid ||
		second.previousID.String != "deploy-1" ||
		second.idempotencyKey != "legacy:deploy-2" ||
		!second.errorMessage.Valid ||
		second.errorMessage.String != "pull failed" ||
		!second.startedAt.Valid ||
		!second.finishedAt.Valid {
		t.Errorf("legacy deploy-2 mismatch: %+v", second)
	}

	rollback := readLegacy("rollback-1")
	if rollback.state != "queued" ||
		!rollback.previousID.Valid ||
		rollback.previousID.String != "deploy-2" ||
		rollback.idempotencyKey != "legacy:rollback-1" {
		t.Errorf("legacy rollback-1 mismatch: %+v", rollback)
	}

	if err := db.QueryRowContext(
		ctx,
		`SELECT COUNT(*) FROM deployments`,
	).Scan(&deploymentCount); err != nil {
		t.Fatalf("count legacy deployments: %v", err)
	}

	if deploymentCount != 3 {
		t.Errorf("legacy deployment count = %d, want 3", deploymentCount)
	}

	assertForeignKeyCheckEmpty(t, db)

	// Reapplying 0004 succeeds, but the down migration was lossy:
	// rollback kind/target and the project active pointer are gone.
	if err := storage.MigrateUp(
		ctx,
		db,
		migrations.Files,
	); err != nil {
		t.Fatalf("reapply 0004 after down: %v", err)
	}

	var (
		kind   string
		target sql.NullString
	)

	err = db.QueryRowContext(ctx, `
		SELECT kind, rollback_target_deployment_id
		FROM deployments
		WHERE id = 'rollback-1'
	`).Scan(&kind, &target)
	if err != nil {
		t.Fatalf("read rollback-1 after reapplying 0004: %v", err)
	}

	if kind != "deploy" || target.Valid {
		t.Errorf(
			"rollback-1 after down/up = kind %q target %+v, want deploy/NULL",
			kind,
			target,
		)
	}

	var active sql.NullString

	if err := db.QueryRowContext(ctx, `
		SELECT active_deployment_id
		FROM projects
		WHERE id = 'project-1'
	`).Scan(&active); err != nil {
		t.Fatalf("read project pointer after down/up: %v", err)
	}

	if active.Valid {
		t.Errorf("project active pointer after down/up = %q, want NULL", active.String)
	}

	assertForeignKeyCheckEmpty(t, db)
}

func TestDeploymentLifecycleMigrationDownFailsSafelyOnSharedPredecessor(
	t *testing.T,
) {
	db := setupDatabase(t)
	ctx := context.Background()

	createTestNode(t, db, "node-1")
	createTestProject(t, db, "project-1", "node-1", "app-1")

	deployRepo := repository.NewDeploymentRepository(db)

	createTestDeployment(t, deployRepo, repository.Deployment{
		ID:        "deploy-1",
		ProjectID: "project-1",
		ImageTag:  "v1",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateActive,
	})

	for _, id := range []string{"deploy-2", "deploy-3"} {
		createTestDeployment(t, deployRepo, repository.Deployment{
			ID:        id,
			ProjectID: "project-1",
			ImageTag:  "v2",
			Kind:      deployment.KindDeploy,
			State:     deployment.StateActive,
			ReplacesDeploymentID: sql.NullString{
				String: "deploy-1",
				Valid:  true,
			},
		})
	}

	if err := deployRepo.SetActiveDeployment(
		ctx,
		"project-1",
		"deploy-2",
	); err != nil {
		t.Fatalf("set active deployment: %v", err)
	}

	if err := storage.MigrateDown(ctx, db, migrations.Files); err != nil {
		t.Fatalf("migrate down 0011: %v", err)
	}

	if err := storage.MigrateDown(ctx, db, migrations.Files); err != nil {
		t.Fatalf("migrate down 0010: %v", err)
	}

	if err := storage.MigrateDown(ctx, db, migrations.Files); err != nil {
		t.Fatalf("migrate down 0009: %v", err)
	}

	if err := storage.MigrateDown(ctx, db, migrations.Files); err != nil {
		t.Fatalf("migrate down 0008: %v", err)
	}

	if err := storage.MigrateDown(ctx, db, migrations.Files); err != nil {
		t.Fatalf("migrate down 0007: %v", err)
	}

	if err := storage.MigrateDown(ctx, db, migrations.Files); err != nil {
		t.Fatalf("migrate down 0006: %v", err)
	}

	if err := storage.MigrateDown(ctx, db, migrations.Files); err != nil {
		t.Fatalf("migrate down 0005: %v", err)
	}

	err := storage.MigrateDown(ctx, db, migrations.Files)
	if err == nil {
		t.Fatal("expected down migration to fail on shared predecessor")
	}

	var (
		latestVersion int
		kindColumn    int
		activeColumn  int
		legacyTable   int
		rowCount      int
	)

	if err := db.QueryRowContext(ctx, `
		SELECT COALESCE(MAX(version), 0)
		FROM schema_migrations
	`).Scan(&latestVersion); err != nil {
		t.Fatalf("read migration version after failed down: %v", err)
	}

	if latestVersion != 4 {
		t.Errorf("migration version after failed down = %d, want 4", latestVersion)
	}

	if err := db.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM pragma_table_info('deployments')
		WHERE name = 'kind'
	`).Scan(&kindColumn); err != nil {
		t.Fatalf("check deployments.kind after failed down: %v", err)
	}

	if kindColumn != 1 {
		t.Errorf("deployments.kind after failed down = %d, want 1", kindColumn)
	}

	if err := db.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM pragma_table_info('projects')
		WHERE name = 'active_deployment_id'
	`).Scan(&activeColumn); err != nil {
		t.Fatalf("check active_deployment_id after failed down: %v", err)
	}

	if activeColumn != 1 {
		t.Errorf(
			"projects.active_deployment_id after failed down = %d, want 1",
			activeColumn,
		)
	}

	if err := db.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM sqlite_master
		WHERE type = 'table' AND name = 'deployments_legacy'
	`).Scan(&legacyTable); err != nil {
		t.Fatalf("check deployments_legacy after failed down: %v", err)
	}

	if legacyTable != 0 {
		t.Errorf("deployments_legacy after failed down = %d, want 0", legacyTable)
	}

	if err := db.QueryRowContext(
		ctx,
		`SELECT COUNT(*) FROM deployments`,
	).Scan(&rowCount); err != nil {
		t.Fatalf("count deployments after failed down: %v", err)
	}

	if rowCount != 3 {
		t.Errorf("deployment count after failed down = %d, want 3", rowCount)
	}

	var activeDeploymentID sql.NullString
	if err := db.QueryRowContext(ctx, `
		SELECT active_deployment_id
		FROM projects
		WHERE id = 'project-1'
	`).Scan(&activeDeploymentID); err != nil {
		t.Fatalf("read project active pointer after failed down: %v", err)
	}

	if !activeDeploymentID.Valid ||
		activeDeploymentID.String != "deploy-2" {
		t.Errorf(
			"project active pointer after failed down = %+v, want deploy-2",
			activeDeploymentID,
		)
	}

	assertForeignKeyCheckEmpty(t, db)
}
