package integration_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"dockshift/internal/deployment"
	"dockshift/internal/repository"
	"dockshift/internal/service"
	"dockshift/internal/storage"
	"dockshift/migrations"
)

func TestDeploymentEventsMigrationFreshSchemaAndDown(t *testing.T) {
	db := setupDatabase(t)
	ctx := context.Background()

	expectedColumns := []string{
		"id",
		"deployment_id",
		"task_id",
		"node_id",
		"from_state",
		"to_state",
		"state_version",
		"lease_token_hash",
		"error_message",
		"created_at",
	}

	rows, err := db.QueryContext(ctx, `
		SELECT name
		FROM pragma_table_info('deployment_events')
		ORDER BY cid
	`)
	if err != nil {
		t.Fatalf("deployment event columns: %v", err)
	}

	var columns []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			t.Fatalf("scan deployment event column: %v", err)
		}
		columns = append(columns, name)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		t.Fatalf("deployment event columns rows: %v", err)
	}
	rows.Close()

	if !reflect.DeepEqual(columns, expectedColumns) {
		t.Errorf(
			"deployment_events columns = %v, want %v",
			columns,
			expectedColumns,
		)
	}

	var migrationVersion int
	if err := db.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM schema_migrations
		WHERE version = 7
	`).Scan(&migrationVersion); err != nil {
		t.Fatalf("read migration version 7: %v", err)
	}
	if migrationVersion != 1 {
		t.Errorf("migration 0007 applied = %d, want 1", migrationVersion)
	}

	type foreignKey struct {
		table    string
		from     string
		to       string
		onDelete string
	}
	fkRows, err := db.QueryContext(ctx, `
		SELECT "table", "from", "to", on_delete
		FROM pragma_foreign_key_list('deployment_events')
		ORDER BY "from"
	`)
	if err != nil {
		t.Fatalf("deployment event foreign keys: %v", err)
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
			t.Fatalf("scan deployment event foreign key: %v", err)
		}
		foreignKeys = append(foreignKeys, fk)
	}
	if err := fkRows.Err(); err != nil {
		fkRows.Close()
		t.Fatalf("deployment event foreign key rows: %v", err)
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
		{
			table:    "agent_tasks",
			from:     "task_id",
			to:       "id",
			onDelete: "RESTRICT",
		},
	}
	if !reflect.DeepEqual(foreignKeys, wantForeignKeys) {
		t.Errorf(
			"deployment_events foreign keys = %+v, want %+v",
			foreignKeys,
			wantForeignKeys,
		)
	}

	indexRows, err := db.QueryContext(ctx, `
		SELECT name
		FROM sqlite_master
		WHERE type = 'index'
			AND tbl_name = 'deployment_events'
			AND sql IS NOT NULL
		ORDER BY name
	`)
	if err != nil {
		t.Fatalf("deployment event indexes: %v", err)
	}
	var indexes []string
	for indexRows.Next() {
		var name string
		if err := indexRows.Scan(&name); err != nil {
			indexRows.Close()
			t.Fatalf("scan deployment event index: %v", err)
		}
		indexes = append(indexes, name)
	}
	if err := indexRows.Err(); err != nil {
		indexRows.Close()
		t.Fatalf("deployment event index rows: %v", err)
	}
	indexRows.Close()

	wantIndexes := []string{
		"idx_deployment_events_deployment_id",
		"idx_deployment_events_deployment_version",
		"idx_deployment_events_task_id",
	}
	if !reflect.DeepEqual(indexes, wantIndexes) {
		t.Errorf(
			"deployment_events indexes = %v, want %v",
			indexes,
			wantIndexes,
		)
	}

	var uniqueFlag int
	if err := db.QueryRowContext(ctx, `
		SELECT "unique"
		FROM pragma_index_list('deployment_events')
		WHERE name = 'idx_deployment_events_deployment_version'
	`).Scan(&uniqueFlag); err != nil {
		t.Fatalf("read deployment version index: %v", err)
	}
	if uniqueFlag != 1 {
		t.Errorf("deployment version index unique = %d, want 1", uniqueFlag)
	}

	indexColumnRows, err := db.QueryContext(ctx, `
		SELECT name
		FROM pragma_index_info('idx_deployment_events_deployment_version')
		ORDER BY seqno
	`)
	if err != nil {
		t.Fatalf("read deployment version index columns: %v", err)
	}
	var indexColumns []string
	for indexColumnRows.Next() {
		var name string
		if err := indexColumnRows.Scan(&name); err != nil {
			indexColumnRows.Close()
			t.Fatalf("scan deployment version index column: %v", err)
		}
		indexColumns = append(indexColumns, name)
	}
	if err := indexColumnRows.Err(); err != nil {
		indexColumnRows.Close()
		t.Fatalf("deployment version index column rows: %v", err)
	}
	indexColumnRows.Close()
	if !reflect.DeepEqual(
		indexColumns,
		[]string{"deployment_id", "state_version"},
	) {
		t.Errorf(
			"deployment version index columns = %v, want [deployment_id state_version]",
			indexColumns,
		)
	}

	createTestNode(t, db, "node-1")
	createTestProject(t, db, "project-1", "node-1", "app-1")
	deployRepo := repository.NewDeploymentRepository(db)
	createTestDeployment(t, deployRepo, repository.Deployment{
		ID:        "deploy-1",
		ProjectID: "project-1",
		ImageTag:  "v1",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateQueued,
	})
	taskRepo := repository.NewAgentTaskRepository(db)
	if err := taskRepo.Create(ctx, repository.AgentTask{
		ID:           "task-1",
		DeploymentID: "deploy-1",
		NodeID:       "node-1",
		Status:       "pending",
		Attempt:      0,
		MaxAttempts:  3,
		CreatedAt:    "2026-01-01 00:00:00",
		UpdatedAt:    "2026-01-01 00:00:00",
	}); err != nil {
		t.Fatalf("create task fixture: %v", err)
	}

	insertEvent := func(
		t *testing.T,
		deploymentID string,
		taskID string,
		nodeID string,
		from string,
		to string,
		version int64,
		hash string,
	) error {
		t.Helper()
		_, err := db.ExecContext(ctx, `
			INSERT INTO deployment_events (
				deployment_id,
				task_id,
				node_id,
				from_state,
				to_state,
				state_version,
				lease_token_hash,
				created_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, '2026-01-01 00:00:01')
		`,
			deploymentID,
			taskID,
			nodeID,
			from,
			to,
			version,
			hash,
		)
		return err
	}

	validHash := strings.Repeat("a", 64)
	if err := insertEvent(
		t,
		"deploy-1",
		"task-1",
		"node-1",
		"queued",
		"pulling",
		1,
		validHash,
	); err != nil {
		t.Fatalf("insert valid deployment event: %v", err)
	}

	constraintCases := []struct {
		name         string
		deploymentID string
		taskID       string
		nodeID       string
		from         string
		to           string
		version      int64
		hash         string
	}{
		{
			name:         "duplicate deployment version",
			deploymentID: "deploy-1",
			taskID:       "task-1",
			nodeID:       "node-1",
			from:         "queued",
			to:           "failed",
			version:      1,
			hash:         validHash,
		},
		{
			name:         "same from and to state",
			deploymentID: "deploy-1",
			taskID:       "task-1",
			nodeID:       "node-1",
			from:         "pulling",
			to:           "pulling",
			version:      2,
			hash:         validHash,
		},
		{
			name:         "invalid from state",
			deploymentID: "deploy-1",
			taskID:       "task-1",
			nodeID:       "node-1",
			from:         "pending",
			to:           "pulling",
			version:      3,
			hash:         validHash,
		},
		{
			name:         "invalid to state",
			deploymentID: "deploy-1",
			taskID:       "task-1",
			nodeID:       "node-1",
			from:         "queued",
			to:           "success",
			version:      4,
			hash:         validHash,
		},
		{
			name:         "zero state version",
			deploymentID: "deploy-1",
			taskID:       "task-1",
			nodeID:       "node-1",
			from:         "queued",
			to:           "pulling",
			version:      0,
			hash:         validHash,
		},
		{
			name:         "short lease token hash",
			deploymentID: "deploy-1",
			taskID:       "task-1",
			nodeID:       "node-1",
			from:         "queued",
			to:           "pulling",
			version:      5,
			hash:         strings.Repeat("a", 63),
		},
		{
			name:         "unknown deployment",
			deploymentID: "missing-deployment",
			taskID:       "task-1",
			nodeID:       "node-1",
			from:         "queued",
			to:           "pulling",
			version:      6,
			hash:         validHash,
		},
		{
			name:         "unknown task",
			deploymentID: "deploy-1",
			taskID:       "missing-task",
			nodeID:       "node-1",
			from:         "queued",
			to:           "pulling",
			version:      7,
			hash:         validHash,
		},
		{
			name:         "unknown node",
			deploymentID: "deploy-1",
			taskID:       "task-1",
			nodeID:       "missing-node",
			from:         "queued",
			to:           "pulling",
			version:      8,
			hash:         validHash,
		},
	}

	for _, tc := range constraintCases {
		t.Run(tc.name, func(t *testing.T) {
			if err := insertEvent(
				t,
				tc.deploymentID,
				tc.taskID,
				tc.nodeID,
				tc.from,
				tc.to,
				tc.version,
				tc.hash,
			); err == nil {
				t.Errorf("expected constraint rejection for %s", tc.name)
			}
		})
	}

	assertForeignKeyCheckEmpty(t, db)

	// Roll back migration 0009 (container configuration) first so the
	// 0008/0007 down migrations run in order.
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

	// Roll back migration 0008 (deployment_logs) so we can test the
	// 0007 down migration in isolation.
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

	var eventTableCount int
	if err := db.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM sqlite_master
		WHERE type = 'table' AND name = 'deployment_events'
	`).Scan(&eventTableCount); err != nil {
		t.Fatalf("check deployment_events after down: %v", err)
	}
	if eventTableCount != 0 {
		t.Errorf("deployment_events table after down = %d, want 0", eventTableCount)
	}

	var eventIndexCount int
	if err := db.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM sqlite_master
		WHERE type = 'index' AND tbl_name = 'deployment_events'
	`).Scan(&eventIndexCount); err != nil {
		t.Fatalf("check deployment_events indexes after down: %v", err)
	}
	if eventIndexCount != 0 {
		t.Errorf("deployment_events indexes after down = %d, want 0", eventIndexCount)
	}

	var latestVersion int
	if err := db.QueryRowContext(ctx, `
		SELECT COALESCE(MAX(version), 0) FROM schema_migrations
	`).Scan(&latestVersion); err != nil {
		t.Fatalf("read latest migration version after down: %v", err)
	}
	if latestVersion != 6 {
		t.Errorf("latest migration version after down = %d, want 6", latestVersion)
	}

	if count := countTestRows(t, db, "deployments"); count != 1 {
		t.Errorf("deployments after down = %d, want 1", count)
	}
	if count := countTestRows(t, db, "agent_tasks"); count != 1 {
		t.Errorf("agent_tasks after down = %d, want 1", count)
	}
	if count := countTestRows(t, db, "nodes"); count != 1 {
		t.Errorf("nodes after down = %d, want 1", count)
	}

	if err := storage.MigrateUp(
		ctx,
		db,
		migrations.Files,
	); err != nil {
		t.Fatalf("reapply all migrations: %v", err)
	}

	if err := db.QueryRowContext(ctx, `
		SELECT COALESCE(MAX(version), 0) FROM schema_migrations
	`).Scan(&latestVersion); err != nil {
		t.Fatalf("read latest migration version after reapply: %v", err)
	}
	// MigrateUp applies all pending migrations, so after reapply the
	// latest version is 10 (the health check configuration migration).
	if latestVersion != 11 {
		t.Errorf("latest migration version after reapply = %d, want 11", latestVersion)
	}
	if count := countTestRows(t, db, "deployment_events"); count != 0 {
		t.Errorf("deployment_events after reapply = %d, want 0", count)
	}
	if err := insertEvent(
		t,
		"deploy-1",
		"task-1",
		"node-1",
		"queued",
		"pulling",
		1,
		validHash,
	); err != nil {
		t.Fatalf("insert event after reapply: %v", err)
	}

	assertForeignKeyCheckEmpty(t, db)
}

func TestDeploymentEventRepositoryContract(t *testing.T) {
	env := newAgentTaskTestEnv(t)
	createTestDeployment(t, env.deployments, repository.Deployment{
		ID:        "deploy-1",
		ProjectID: "project-1",
		ImageTag:  "v1",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateQueued,
	})
	createPendingTaskForDeployment(
		t,
		env,
		"task-1",
		"deploy-1",
		"node-1",
	)

	base := repository.DeploymentEvent{
		DeploymentID:   "deploy-1",
		TaskID:         "task-1",
		NodeID:         "node-1",
		FromState:      deployment.StateQueued,
		ToState:        deployment.StatePulling,
		StateVersion:   1,
		LeaseTokenHash: strings.Repeat("a", 64),
		CreatedAt:      "2026-01-01 00:00:01",
	}

	validationCases := []struct {
		name   string
		mutate func(*repository.DeploymentEvent)
	}{
		{
			name: "missing deployment",
			mutate: func(record *repository.DeploymentEvent) {
				record.DeploymentID = "  "
			},
		},
		{
			name: "missing task",
			mutate: func(record *repository.DeploymentEvent) {
				record.TaskID = ""
			},
		},
		{
			name: "missing node",
			mutate: func(record *repository.DeploymentEvent) {
				record.NodeID = ""
			},
		},
		{
			name: "missing hash",
			mutate: func(record *repository.DeploymentEvent) {
				record.LeaseTokenHash = ""
			},
		},
		{
			name: "invalid from state",
			mutate: func(record *repository.DeploymentEvent) {
				record.FromState = deployment.State("pending")
			},
		},
		{
			name: "invalid to state",
			mutate: func(record *repository.DeploymentEvent) {
				record.ToState = deployment.State("success")
			},
		},
		{
			name: "equal from and to state",
			mutate: func(record *repository.DeploymentEvent) {
				record.ToState = record.FromState
			},
		},
		{
			name: "zero version",
			mutate: func(record *repository.DeploymentEvent) {
				record.StateVersion = 0
			},
		},
		{
			name: "short hash",
			mutate: func(record *repository.DeploymentEvent) {
				record.LeaseTokenHash = strings.Repeat("a", 63)
			},
		},
	}

	for _, tc := range validationCases {
		t.Run(tc.name, func(t *testing.T) {
			record := base
			tc.mutate(&record)

			created, err := env.events.Create(env.ctx, record)
			if created != nil || err == nil {
				t.Fatalf(
					"invalid event create created=%+v err=%v",
					created,
					err,
				)
			}
			if !errors.Is(err, repository.ErrInvalidDeploymentEvent) {
				t.Errorf(
					"invalid event error = %v, want ErrInvalidDeploymentEvent",
					err,
				)
			}
			var invalid *repository.InvalidDeploymentEventError
			if !errors.As(err, &invalid) {
				t.Errorf(
					"invalid event error type = %T, want *InvalidDeploymentEventError",
					err,
				)
			}
		})
	}

	first, err := env.events.Create(env.ctx, base)
	if err != nil {
		t.Fatalf("create first event: %v", err)
	}
	if first == nil || first.ID <= 0 {
		t.Fatalf("created first event mismatch: %+v", first)
	}
	if first.DeploymentID != "deploy-1" ||
		first.TaskID != "task-1" ||
		first.NodeID != "node-1" ||
		first.FromState != deployment.StateQueued ||
		first.ToState != deployment.StatePulling ||
		first.StateVersion != 1 ||
		first.LeaseTokenHash != base.LeaseTokenHash ||
		first.ErrorMessage.Valid ||
		first.CreatedAt != "2026-01-01 00:00:01" {
		t.Errorf("first event fields mismatch: %+v", first)
	}

	duplicate, err := env.events.Create(env.ctx, base)
	if duplicate != nil || !errors.Is(err, repository.ErrDeploymentEventConflict) {
		t.Fatalf(
			"duplicate event created=%+v err=%v, want ErrDeploymentEventConflict",
			duplicate,
			err,
		)
	}
	var conflict *repository.DeploymentEventConflictError
	if !errors.As(err, &conflict) {
		t.Errorf(
			"duplicate event error type = %T, want *DeploymentEventConflictError",
			err,
		)
	}

	second := base
	second.FromState = deployment.StatePulling
	second.ToState = deployment.StateFailed
	second.StateVersion = 2
	second.ErrorMessage = sql.NullString{String: "boom", Valid: true}
	second.CreatedAt = "2026-01-01 00:00:02"
	if _, err := env.events.Create(env.ctx, second); err != nil {
		t.Fatalf("create second event: %v", err)
	}

	third := base
	third.FromState = deployment.StateFailed
	third.ToState = deployment.StateRolledBack
	third.StateVersion = 3
	third.CreatedAt = ""
	if _, err := env.events.Create(env.ctx, third); err != nil {
		t.Fatalf("create third event: %v", err)
	}

	gotSecond, err := env.events.FindByDeploymentAndVersion(
		env.ctx,
		"deploy-1",
		2,
	)
	if err != nil {
		t.Fatalf("find second event: %v", err)
	}
	if gotSecond == nil ||
		gotSecond.FromState != deployment.StatePulling ||
		gotSecond.ToState != deployment.StateFailed ||
		gotSecond.StateVersion != 2 ||
		!gotSecond.ErrorMessage.Valid ||
		gotSecond.ErrorMessage.String != "boom" ||
		gotSecond.CreatedAt != "2026-01-01 00:00:02" {
		t.Errorf("second event mismatch: %+v", gotSecond)
	}

	gotFirst, err := env.events.FindByDeploymentAndVersion(
		env.ctx,
		"deploy-1",
		1,
	)
	if err != nil {
		t.Fatalf("find first event: %v", err)
	}
	if gotFirst.ErrorMessage.Valid {
		t.Errorf(
			"first event error_message = %+v, want NULL",
			gotFirst.ErrorMessage,
		)
	}

	gotThird, err := env.events.FindByDeploymentAndVersion(
		env.ctx,
		"deploy-1",
		3,
	)
	if err != nil {
		t.Fatalf("find third event: %v", err)
	}
	if gotThird.CreatedAt == "" {
		t.Error("third event default created_at is empty")
	}

	for _, tc := range []struct {
		name         string
		deploymentID string
		version      uint64
	}{
		{name: "missing version", deploymentID: "deploy-1", version: 99},
		{name: "zero version", deploymentID: "deploy-1", version: 0},
		{name: "empty deployment", deploymentID: "", version: 1},
	} {
		t.Run("not found "+tc.name, func(t *testing.T) {
			event, err := env.events.FindByDeploymentAndVersion(
				env.ctx,
				tc.deploymentID,
				tc.version,
			)
			if event != nil || err == nil {
				t.Fatalf(
					"missing event returned event=%+v err=%v",
					event,
					err,
				)
			}
			if !errors.Is(err, repository.ErrDeploymentEventNotFound) ||
				!errors.Is(err, sql.ErrNoRows) {
				t.Errorf(
					"missing event error = %v, want ErrDeploymentEventNotFound/sql.ErrNoRows",
					err,
				)
			}
		})
	}

	events, err := env.events.ListByDeploymentID(env.ctx, "deploy-1")
	if err != nil {
		t.Fatalf("list events: %v", err)
	}
	if len(events) != 3 {
		t.Fatalf("listed events = %d, want 3", len(events))
	}
	if events[0].StateVersion != 1 ||
		events[1].StateVersion != 2 ||
		events[2].StateVersion != 3 {
		t.Errorf("event ordering mismatch: %+v", events)
	}

	empty, err := env.events.ListByDeploymentID(env.ctx, "other-deployment")
	if err != nil {
		t.Fatalf("list missing deployment events: %v", err)
	}
	if len(empty) != 0 {
		t.Errorf("missing deployment events = %d, want 0", len(empty))
	}
}

func TestDeploymentEventsMigrationUpgradeExistingDatabaseAndReopen(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "deployment-events-reopen.db")

	db, err := storage.OpenSQLite(ctx, path)
	if err != nil {
		t.Fatalf("open database: %v", err)
	}

	if err := storage.MigrateUp(
		ctx,
		db,
		migrationFilesUpTo(t, 6),
	); err != nil {
		db.Close()
		t.Fatalf("migrate existing database to 0006: %v", err)
	}

	var eventTableCount int
	if err := db.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM sqlite_master
		WHERE type = 'table' AND name = 'deployment_events'
	`).Scan(&eventTableCount); err != nil {
		db.Close()
		t.Fatalf("check event table before upgrade: %v", err)
	}
	if eventTableCount != 0 {
		db.Close()
		t.Fatal("deployment_events exists before migration 0007")
	}

	createTestNode(t, db, "node-1")
	createLegacyMigrationProject(t, db, "project-1", "node-1", "app-1")
	deployments := repository.NewDeploymentRepository(db)
	createLegacyMigrationDeployment(t, db, repository.Deployment{
		ID:        "deploy-1",
		ProjectID: "project-1",
		ImageTag:  "v1",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateQueued,
	})
	tasks := repository.NewAgentTaskRepository(db)
	if err := tasks.Create(ctx, repository.AgentTask{
		ID:           "task-1",
		DeploymentID: "deploy-1",
		NodeID:       "node-1",
		Status:       "pending",
		Attempt:      0,
		MaxAttempts:  3,
		CreatedAt:    "2026-01-01 00:00:01",
		UpdatedAt:    "2026-01-01 00:00:01",
	}); err != nil {
		db.Close()
		t.Fatalf("create existing task: %v", err)
	}

	if err := storage.MigrateUp(
		ctx,
		db,
		migrations.Files,
	); err != nil {
		db.Close()
		t.Fatalf("upgrade existing database to latest: %v", err)
	}

	var latestVersion int
	if err := db.QueryRowContext(ctx, `
		SELECT COALESCE(MAX(version), 0) FROM schema_migrations
	`).Scan(&latestVersion); err != nil {
		db.Close()
		t.Fatalf("read latest migration version: %v", err)
	}
	if latestVersion != 11 {
		db.Close()
		t.Fatalf("latest migration version = %d, want 11", latestVersion)
	}
	if count := countTestRows(t, db, "deployments"); count != 1 {
		db.Close()
		t.Fatalf("deployments after upgrade = %d, want 1", count)
	}
	if count := countTestRows(t, db, "agent_tasks"); count != 1 {
		db.Close()
		t.Fatalf("agent_tasks after upgrade = %d, want 1", count)
	}

	projects := repository.NewProjectRepository(db)
	events := repository.NewDeploymentEventRepository(db)
	clock := newTestClock(time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC))
	taskService := service.NewAgentTaskService(
		tasks,
		deployments,
		projects,
		service.WithAgentTaskClock(clock.Now),
	)
	stateService := service.NewDeploymentStateService(
		events,
		deployments,
		tasks,
		projects,
		service.WithDeploymentStateClock(clock.Now),
	)

	assignment, err := taskService.Poll(ctx, "node-1")
	if err != nil || assignment == nil {
		db.Close()
		t.Fatalf("poll existing task: assignment=%+v err=%v", assignment, err)
	}

	firstResult := mustReportDeploymentState(
		t,
		&agentTaskTestEnv{
			ctx:          ctx,
			stateService: stateService,
		},
		assignment.DeploymentID,
		assignment.TaskID,
		"node-1",
		assignment.LeaseToken,
		deployment.StatePulling,
		0,
		"",
	)
	if !firstResult.Changed || firstResult.StateVersion != 1 {
		db.Close()
		t.Fatalf("first state report result mismatch: %+v", firstResult)
	}

	if err := db.Close(); err != nil {
		t.Fatalf("close database before reopen: %v", err)
	}

	reopened, err := storage.OpenSQLite(ctx, path)
	if err != nil {
		t.Fatalf("reopen database: %v", err)
	}
	t.Cleanup(func() {
		if err := reopened.Close(); err != nil {
			t.Errorf("close reopened database: %v", err)
		}
	})

	if err := storage.MigrateUp(
		ctx,
		reopened,
		migrations.Files,
	); err != nil {
		t.Fatalf("migrate reopened database: %v", err)
	}

	reopenedDeployments := repository.NewDeploymentRepository(reopened)
	reopenedTasks := repository.NewAgentTaskRepository(reopened)
	reopenedProjects := repository.NewProjectRepository(reopened)
	reopenedEvents := repository.NewDeploymentEventRepository(reopened)
	reopenedStateService := service.NewDeploymentStateService(
		reopenedEvents,
		reopenedDeployments,
		reopenedTasks,
		reopenedProjects,
		service.WithDeploymentStateClock(clock.Now),
	)
	reopenedEnv := &agentTaskTestEnv{
		ctx:          ctx,
		stateService: reopenedStateService,
	}

	replay, err := reportDeploymentState(
		reopenedEnv,
		assignment.DeploymentID,
		assignment.TaskID,
		"node-1",
		assignment.LeaseToken,
		deployment.StatePulling,
		0,
		"",
	)
	if err != nil {
		t.Fatalf("replay after reopen: %v", err)
	}
	if replay == nil ||
		!replay.Replay ||
		replay.Changed ||
		replay.StateVersion != 1 {
		t.Errorf("replay after reopen result mismatch: %+v", replay)
	}

	persistedEvents, err := reopenedEvents.ListByDeploymentID(
		ctx,
		assignment.DeploymentID,
	)
	if err != nil {
		t.Fatalf("list persisted events: %v", err)
	}
	if len(persistedEvents) != 1 {
		t.Fatalf("persisted events after replay = %d, want 1", len(persistedEvents))
	}
	if persistedEvents[0].StateVersion != 1 ||
		persistedEvents[0].FromState != deployment.StateQueued ||
		persistedEvents[0].ToState != deployment.StatePulling ||
		persistedEvents[0].TaskID != assignment.TaskID ||
		persistedEvents[0].NodeID != "node-1" ||
		persistedEvents[0].LeaseTokenHash !=
			deploymentEventTokenHash(assignment.LeaseToken) {
		t.Errorf("persisted event mismatch: %+v", persistedEvents[0])
	}

	clock.Advance(10 * time.Second)
	secondResult := mustReportDeploymentState(
		t,
		reopenedEnv,
		assignment.DeploymentID,
		assignment.TaskID,
		"node-1",
		assignment.LeaseToken,
		deployment.StateStarting,
		1,
		"",
	)
	if !secondResult.Changed || secondResult.StateVersion != 2 {
		t.Errorf("second report after reopen mismatch: %+v", secondResult)
	}

	persistedDeployment, err := reopenedDeployments.FindByID(
		ctx,
		assignment.DeploymentID,
	)
	if err != nil {
		t.Fatalf("find deployment after reopen: %v", err)
	}
	if persistedDeployment.State != deployment.StateStarting ||
		persistedDeployment.StateVersion != 2 {
		t.Errorf(
			"deployment after reopen mismatch: %+v",
			persistedDeployment,
		)
	}

	persistedEvents, err = reopenedEvents.ListByDeploymentID(
		ctx,
		assignment.DeploymentID,
	)
	if err != nil {
		t.Fatalf("list events after second report: %v", err)
	}
	if len(persistedEvents) != 2 {
		t.Errorf("persisted events = %d, want 2", len(persistedEvents))
	}
}
