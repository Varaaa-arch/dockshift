package integration_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"dockshift/internal/deployment"
	"dockshift/internal/repository"
	"dockshift/internal/storage"
	"dockshift/migrations"
)

func TestAgentTasksMigrationFreshSchemaAndDown(t *testing.T) {
	db := setupDatabase(t)
	ctx := context.Background()

	expectedColumns := []string{
		"id",
		"deployment_id",
		"node_id",
		"status",
		"attempt",
		"max_attempts",
		"lease_token",
		"leased_at",
		"lease_expires_at",
		"created_at",
		"updated_at",
	}

	rows, err := db.QueryContext(ctx, `
		SELECT name
		FROM pragma_table_info('agent_tasks')
		ORDER BY cid
	`)
	if err != nil {
		t.Fatalf("agent task columns: %v", err)
	}

	var columns []string

	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			t.Fatalf("scan agent task column: %v", err)
		}
		columns = append(columns, name)
	}

	if err := rows.Err(); err != nil {
		rows.Close()
		t.Fatalf("agent task columns rows: %v", err)
	}

	rows.Close()

	if !reflect.DeepEqual(columns, expectedColumns) {
		t.Errorf(
			"agent_tasks columns = %v, want %v",
			columns,
			expectedColumns,
		)
	}

	var migrationCount int

	if err := db.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM schema_migrations
		WHERE version = 6
	`).Scan(&migrationCount); err != nil {
		t.Fatalf("read migration 0006 version: %v", err)
	}

	if migrationCount != 1 {
		t.Errorf("migration 0006 applied = %d, want 1", migrationCount)
	}

	type foreignKey struct {
		table    string
		from     string
		to       string
		onDelete string
	}

	fkRows, err := db.QueryContext(ctx, `
		SELECT "table", "from", "to", on_delete
		FROM pragma_foreign_key_list('agent_tasks')
		ORDER BY "from"
	`)
	if err != nil {
		t.Fatalf("read agent task foreign keys: %v", err)
	}

	var foreignKeys []foreignKey

	for fkRows.Next() {
		var fk foreignKey
		if err := fkRows.Scan(
			&fk.table,
			&fk.from,
			&fk.to,
			&fk.onDelete,
		); err != nil {
			fkRows.Close()
			t.Fatalf("scan agent task foreign key: %v", err)
		}
		foreignKeys = append(foreignKeys, fk)
	}

	if err := fkRows.Err(); err != nil {
		fkRows.Close()
		t.Fatalf("agent task foreign key rows: %v", err)
	}

	fkRows.Close()

	wantForeignKeys := []foreignKey{
		{
			table:    "deployments",
			from:     "deployment_id",
			to:       "id",
			onDelete: "RESTRICT",
		},
		{
			table:    "nodes",
			from:     "node_id",
			to:       "id",
			onDelete: "RESTRICT",
		},
	}

	if !reflect.DeepEqual(foreignKeys, wantForeignKeys) {
		t.Errorf(
			"agent_tasks foreign keys = %+v, want %+v",
			foreignKeys,
			wantForeignKeys,
		)
	}

	expectedIndexes := []string{
		"idx_agent_tasks_node_status",
		"idx_agent_tasks_one_leased_per_node",
	}

	indexRows, err := db.QueryContext(ctx, `
		SELECT name
		FROM sqlite_master
		WHERE type = 'index'
			AND tbl_name = 'agent_tasks'
			AND sql IS NOT NULL
		ORDER BY name
	`)
	if err != nil {
		t.Fatalf("agent task indexes: %v", err)
	}

	var indexes []string

	for indexRows.Next() {
		var name string
		if err := indexRows.Scan(&name); err != nil {
			indexRows.Close()
			t.Fatalf("scan agent task index: %v", err)
		}
		indexes = append(indexes, name)
	}

	if err := indexRows.Err(); err != nil {
		indexRows.Close()
		t.Fatalf("agent task index rows: %v", err)
	}

	indexRows.Close()

	if !reflect.DeepEqual(indexes, expectedIndexes) {
		t.Errorf(
			"agent_tasks indexes = %v, want %v",
			indexes,
			expectedIndexes,
		)
	}

	var partialSQL string

	if err := db.QueryRowContext(ctx, `
		SELECT sql
		FROM sqlite_master
		WHERE type = 'index'
			AND name = 'idx_agent_tasks_one_leased_per_node'
	`).Scan(&partialSQL); err != nil {
		t.Fatalf("read partial unique index SQL: %v", err)
	}

	if !strings.Contains(partialSQL, "WHERE status = 'leased'") {
		t.Errorf("partial unique index SQL missing predicate: %s", partialSQL)
	}

	var maxAttemptsDefault sql.NullString

	if err := db.QueryRowContext(ctx, `
		SELECT dflt_value
		FROM pragma_table_info('agent_tasks')
		WHERE name = 'max_attempts'
	`).Scan(&maxAttemptsDefault); err != nil {
		t.Fatalf("read max_attempts default: %v", err)
	}

	if !maxAttemptsDefault.Valid || maxAttemptsDefault.String != "3" {
		t.Errorf(
			"max_attempts default = %v, want 3",
			maxAttemptsDefault,
		)
	}

	createTestNode(t, db, "node-1")
	createTestNode(t, db, "node-2")
	createTestProject(t, db, "project-1", "node-1", "app-1")

	deployRepo := repository.NewDeploymentRepository(db)

	for _, id := range []string{"deploy-1", "deploy-2", "deploy-3", "deploy-4"} {
		createTestDeployment(t, deployRepo, repository.Deployment{
			ID:        id,
			ProjectID: "project-1",
			ImageTag:  "v1",
			Kind:      deployment.KindDeploy,
			State:     deployment.StateActive,
		})
	}

	type taskInsert struct {
		id           string
		deploymentID string
		nodeID       string
		status       string
		attempt      int
		maxAttempts  int
	}

	insertTask := func(task taskInsert) error {
		_, err := db.ExecContext(ctx, `
			INSERT INTO agent_tasks (
				id,
				deployment_id,
				node_id,
				status,
				attempt,
				max_attempts
			) VALUES (?, ?, ?, ?, ?, ?)
		`,
			task.id,
			task.deploymentID,
			task.nodeID,
			task.status,
			task.attempt,
			task.maxAttempts,
		)
		return err
	}

	valid := taskInsert{
		id:           "task-1",
		deploymentID: "deploy-1",
		nodeID:       "node-1",
		status:       "leased",
		attempt:      1,
		maxAttempts:  3,
	}

	if err := insertTask(valid); err != nil {
		t.Fatalf("insert valid task: %v", err)
	}

	if err := insertTask(taskInsert{
		id:           "task-default-attempt",
		deploymentID: "deploy-2",
		nodeID:       "node-1",
		status:       "pending",
		attempt:      0,
		maxAttempts:  3,
	}); err != nil {
		t.Fatalf("insert pending task on same node: %v", err)
	}

	if err := insertTask(taskInsert{
		id:           "task-other-node",
		deploymentID: "deploy-3",
		nodeID:       "node-2",
		status:       "leased",
		attempt:      1,
		maxAttempts:  3,
	}); err != nil {
		t.Fatalf("insert leased task on other node: %v", err)
	}

	invalidCases := []struct {
		name string
		task taskInsert
	}{
		{
			name: "one leased task per node",
			task: taskInsert{
				id:           "task-second-leased-node-1",
				deploymentID: "deploy-4",
				nodeID:       "node-1",
				status:       "leased",
				attempt:      1,
				maxAttempts:  3,
			},
		},
		{
			name: "unique deployment id",
			task: taskInsert{
				id:           "task-duplicate-deploy",
				deploymentID: "deploy-1",
				nodeID:       "node-2",
				status:       "pending",
				attempt:      0,
				maxAttempts:  3,
			},
		},
		{
			name: "status check",
			task: taskInsert{
				id:           "task-bad-status",
				deploymentID: "deploy-4",
				nodeID:       "node-2",
				status:       "running",
				attempt:      0,
				maxAttempts:  3,
			},
		},
		{
			name: "attempt check",
			task: taskInsert{
				id:           "task-bad-attempt",
				deploymentID: "deploy-4",
				nodeID:       "node-2",
				status:       "pending",
				attempt:      -1,
				maxAttempts:  3,
			},
		},
		{
			name: "max attempts check",
			task: taskInsert{
				id:           "task-bad-max",
				deploymentID: "deploy-4",
				nodeID:       "node-2",
				status:       "pending",
				attempt:      0,
				maxAttempts:  0,
			},
		},
		{
			name: "deployment foreign key",
			task: taskInsert{
				id:           "task-missing-deployment",
				deploymentID: "missing-deployment",
				nodeID:       "node-2",
				status:       "pending",
				attempt:      0,
				maxAttempts:  3,
			},
		},
		{
			name: "node foreign key",
			task: taskInsert{
				id:           "task-missing-node",
				deploymentID: "deploy-4",
				nodeID:       "missing-node",
				status:       "pending",
				attempt:      0,
				maxAttempts:  3,
			},
		},
	}

	for _, tc := range invalidCases {
		if err := insertTask(tc.task); err == nil {
			t.Errorf("%s: expected insert to fail", tc.name)
		}
	}

	if _, err := db.ExecContext(ctx, `
		UPDATE agent_tasks
		SET status = 'completed'
		WHERE id = 'task-1'
	`); err != nil {
		t.Fatalf("complete first leased task: %v", err)
	}

	if err := insertTask(taskInsert{
		id:           "task-now-leased-node-1",
		deploymentID: "deploy-4",
		nodeID:       "node-1",
		status:       "leased",
		attempt:      1,
		maxAttempts:  3,
	}); err != nil {
		t.Fatalf("lease second task after previous lease ended: %v", err)
	}

	// Defaults apply when columns are omitted.
	if _, err := db.ExecContext(ctx, `
		INSERT INTO agent_tasks (id, deployment_id, node_id)
		VALUES ('task-defaults', 'deploy-2', 'node-2')
	`); err == nil {
		// deploy-2 already has task-default-attempt, so this must hit the
		// unique deployment constraint rather than insert a duplicate.
		t.Error("expected duplicate deployment_id to be rejected")
	}

	assertForeignKeyCheckEmpty(t, db)

	var tasksBeforeDown int
	if err := db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM agent_tasks
	`).Scan(&tasksBeforeDown); err != nil {
		t.Fatalf("count tasks before down: %v", err)
	}
	if tasksBeforeDown != 4 {
		t.Fatalf("task count before down = %d, want 4", tasksBeforeDown)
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

	var (
		taskTable   int
		taskIndex   int
		latest      int
		deployments int
	)
	if err := db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM sqlite_master
		WHERE type = 'table' AND name = 'agent_tasks'
	`).Scan(&taskTable); err != nil {
		t.Fatalf("check agent_tasks after down: %v", err)
	}
	if taskTable != 0 {
		t.Errorf("agent_tasks table remains after down: %d", taskTable)
	}

	if err := db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM sqlite_master
		WHERE type = 'index'
			AND name IN (
				'idx_agent_tasks_node_status',
				'idx_agent_tasks_one_leased_per_node'
			)
	`).Scan(&taskIndex); err != nil {
		t.Fatalf("check agent task indexes after down: %v", err)
	}
	if taskIndex != 0 {
		t.Errorf("agent task indexes remain after down: %d", taskIndex)
	}

	if err := db.QueryRowContext(ctx, `
		SELECT COALESCE(MAX(version), 0) FROM schema_migrations
	`).Scan(&latest); err != nil {
		t.Fatalf("read migration version after down: %v", err)
	}
	if latest != 5 {
		t.Errorf("migration version after down = %d, want 5", latest)
	}

	if err := db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM deployments
	`).Scan(&deployments); err != nil {
		t.Fatalf("count deployments after down: %v", err)
	}
	if deployments != 4 {
		t.Errorf("deployments after down = %d, want 4", deployments)
	}

	var deploymentCountAfterDown int
	if err := db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM deployments WHERE id = 'deploy-1'
	`).Scan(&deploymentCountAfterDown); err != nil {
		t.Fatalf("check deployment after down: %v", err)
	}
	if deploymentCountAfterDown != 1 {
		t.Fatalf("deployment lost after down: %d", deploymentCountAfterDown)
	}

	assertForeignKeyCheckEmpty(t, db)

	if err := storage.MigrateUp(ctx, db, migrations.Files); err != nil {
		t.Fatalf("reapply 0006: %v", err)
	}

	var tasksAfterUp int
	if err := db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM agent_tasks
	`).Scan(&tasksAfterUp); err != nil {
		t.Fatalf("count tasks after reapply: %v", err)
	}
	if tasksAfterUp != 0 {
		t.Errorf("task count after reapply = %d, want 0", tasksAfterUp)
	}
}

func TestAgentTasksMigrationExistingDatabaseUpDown(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "existing-agent-tasks.db")

	db, err := storage.OpenSQLite(ctx, path)
	if err != nil {
		t.Fatalf("open database: %v", err)
	}

	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close database: %v", err)
		}
	})

	if err := storage.MigrateUp(
		ctx,
		db,
		migrationFilesUpTo(t, 5),
	); err != nil {
		t.Fatalf("migrate existing database to 0005: %v", err)
	}

	var taskTable int
	if err := db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM sqlite_master
		WHERE type = 'table' AND name = 'agent_tasks'
	`).Scan(&taskTable); err != nil {
		t.Fatalf("check agent_tasks at 0005: %v", err)
	}
	if taskTable != 0 {
		t.Fatalf("agent_tasks exists before 0006: %d", taskTable)
	}

	createTestNode(t, db, "node-existing")
	createLegacyMigrationProject(
		t,
		db,
		"project-existing",
		"node-existing",
		"existing-app",
	)

	deployRepo := repository.NewDeploymentRepository(db)
	requestRepo := repository.NewDeploymentRequestRepository(db)

	createLegacyMigrationDeployment(t, db, repository.Deployment{
		ID:        "deploy-existing",
		ProjectID: "project-existing",
		ImageTag:  "v1.2.3",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateActive,
		ErrorMessage: sql.NullString{
			String: "preserved",
			Valid:  true,
		},
	})

	if err := deployRepo.SetActiveDeployment(
		ctx,
		"project-existing",
		"deploy-existing",
	); err != nil {
		t.Fatalf("set active deployment before 0006: %v", err)
	}

	keyHash, err := deployment.HashIdempotencyKey("existing-key")
	if err != nil {
		t.Fatalf("hash key: %v", err)
	}

	requestHash, err := deployment.HashDeployRequest(
		"project-existing",
		"v1.2.3",
	)
	if err != nil {
		t.Fatalf("hash request: %v", err)
	}

	if err := requestRepo.Create(ctx, repository.DeploymentRequest{
		ID:                 "request-existing",
		ProjectID:          "project-existing",
		DeploymentID:       "deploy-existing",
		ActorID:            "user-existing",
		OperationKind:      deployment.KindDeploy,
		IdempotencyKeyHash: keyHash,
		RequestHash:        requestHash,
	}); err != nil {
		t.Fatalf("create existing request: %v", err)
	}

	if err := storage.MigrateUp(ctx, db, migrations.Files); err != nil {
		t.Fatalf("migrate existing database to latest: %v", err)
	}

	var latestVersion int
	if err := db.QueryRowContext(ctx, `
		SELECT MAX(version) FROM schema_migrations
	`).Scan(&latestVersion); err != nil {
		t.Fatalf("read latest migration version: %v", err)
	}
	if latestVersion != 11 {
		t.Errorf("latest migration version = %d, want 11", latestVersion)
	}

	verifyExistingData := func(t *testing.T) {
		t.Helper()

		var (
			imageTag   string
			kind       string
			state      string
			errorValue sql.NullString
		)
		if err := db.QueryRowContext(ctx, `
			SELECT image_tag, kind, state, error_message
			FROM deployments
			WHERE id = 'deploy-existing'
		`).Scan(&imageTag, &kind, &state, &errorValue); err != nil {
			t.Fatalf("find existing deployment: %v", err)
		}

		if imageTag != "v1.2.3" ||
			kind != string(deployment.KindDeploy) ||
			state != string(deployment.StateActive) ||
			!errorValue.Valid ||
			errorValue.String != "preserved" {
			t.Errorf("existing deployment changed: image=%q kind=%q state=%q error=%+v", imageTag, kind, state, errorValue)
		}

		var (
			activeDeploymentID sql.NullString
			projectName        string
		)
		if err := db.QueryRowContext(ctx, `
			SELECT name, active_deployment_id
			FROM projects
			WHERE id = 'project-existing'
		`).Scan(&projectName, &activeDeploymentID); err != nil {
			t.Fatalf("find existing project: %v", err)
		}

		if !activeDeploymentID.Valid ||
			activeDeploymentID.String != "deploy-existing" ||
			projectName != "existing-app" {
			t.Errorf("existing project changed: name=%q active=%+v", projectName, activeDeploymentID)
		}

		request, err := requestRepo.FindByDeploymentID(ctx, "deploy-existing")
		if err != nil {
			t.Fatalf("find existing request: %v", err)
		}

		if request.ID != "request-existing" {
			t.Errorf("existing request changed: %+v", request)
		}

		assertForeignKeyCheckEmpty(t, db)
	}

	verifyExistingData(t)

	migratedDeployment, err := deployRepo.FindByID(ctx, "deploy-existing")
	if err != nil {
		t.Fatalf("find migrated deployment: %v", err)
	}
	if migratedDeployment.ContainerID.Valid || migratedDeployment.ContainerName.Valid {
		t.Errorf("migrated deployment unexpected container identity: %+v", migratedDeployment)
	}

	migratedProject, err := repository.NewProjectRepository(db).
		FindByID(ctx, "project-existing")
	if err != nil {
		t.Fatalf("find migrated project: %v", err)
	}
	if migratedProject.VolumesJSON != "[]" ||
		migratedProject.PortsJSON != "[]" ||
		migratedProject.CPULimitNano != 0 ||
		migratedProject.MemoryLimitBytes != 0 {
		t.Errorf("migrated project configuration defaults mismatch: %+v", migratedProject)
	}

	taskRepo := repository.NewAgentTaskRepository(db)

	if err := taskRepo.Create(ctx, repository.AgentTask{
		ID:           "task-existing",
		DeploymentID: "deploy-existing",
		NodeID:       "node-existing",
	}); err != nil {
		t.Fatalf("create task on migrated database: %v", err)
	}

	got, err := taskRepo.FindByDeploymentID(ctx, "deploy-existing")
	if err != nil {
		t.Fatalf("find task after migration: %v", err)
	}

	if got.ID != "task-existing" ||
		got.Status != "pending" ||
		got.Attempt != 0 ||
		got.MaxAttempts != 3 {
		t.Errorf("unexpected task after migration: %+v", got)
	}

	if err := storage.MigrateDown(ctx, db, migrations.Files); err != nil {
		t.Fatalf("migrate down 0011 on existing database: %v", err)
	}

	if err := storage.MigrateDown(ctx, db, migrations.Files); err != nil {
		t.Fatalf("migrate down 0010 on existing database: %v", err)
	}

	if err := storage.MigrateDown(ctx, db, migrations.Files); err != nil {
		t.Fatalf("migrate down 0009 on existing database: %v", err)
	}

	if err := storage.MigrateDown(ctx, db, migrations.Files); err != nil {
		t.Fatalf("migrate down 0008 on existing database: %v", err)
	}

	if err := storage.MigrateDown(ctx, db, migrations.Files); err != nil {
		t.Fatalf("migrate down 0007 on existing database: %v", err)
	}

	if err := storage.MigrateDown(ctx, db, migrations.Files); err != nil {
		t.Fatalf("migrate down 0006 on existing database: %v", err)
	}

	if err := db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM sqlite_master
		WHERE type = 'table' AND name = 'agent_tasks'
	`).Scan(&taskTable); err != nil {
		t.Fatalf("check agent_tasks after down: %v", err)
	}
	if taskTable != 0 {
		t.Errorf("agent_tasks remains after down: %d", taskTable)
	}

	verifyExistingData(t)

	if _, err := taskRepo.FindByID(ctx, "task-existing"); err == nil {
		t.Error("expected task lookup to fail after down")
	}

	if err := storage.MigrateUp(ctx, db, migrations.Files); err != nil {
		t.Fatalf("reapply 0006 on existing database: %v", err)
	}

	verifyExistingData(t)

	var taskCount int
	if err := db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM agent_tasks
	`).Scan(&taskCount); err != nil {
		t.Fatalf("count tasks after reapply: %v", err)
	}
	if taskCount != 0 {
		t.Errorf("task count after down/up = %d, want 0", taskCount)
	}
}
