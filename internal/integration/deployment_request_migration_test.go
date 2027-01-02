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

func TestDeploymentRequestsMigrationFreshSchemaAndDown(t *testing.T) {
	db := setupDatabase(t)
	ctx := context.Background()

	expectedColumns := []string{
		"id",
		"project_id",
		"deployment_id",
		"actor_id",
		"operation_kind",
		"idempotency_key_hash",
		"request_hash",
		"created_at",
	}

	rows, err := db.QueryContext(ctx, `
		SELECT name
		FROM pragma_table_info('deployment_requests')
		ORDER BY cid
	`)
	if err != nil {
		t.Fatalf("deployment request columns: %v", err)
	}

	var columns []string

	for rows.Next() {
		var name string

		if err := rows.Scan(&name); err != nil {
			rows.Close()
			t.Fatalf("scan deployment request column: %v", err)
		}

		columns = append(columns, name)
	}

	if err := rows.Err(); err != nil {
		rows.Close()
		t.Fatalf("deployment request columns rows: %v", err)
	}

	rows.Close()

	if !reflect.DeepEqual(columns, expectedColumns) {
		t.Errorf(
			"deployment_requests columns = %v, want %v",
			columns,
			expectedColumns,
		)
	}

	var migrationCount int

	if err := db.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM schema_migrations
		WHERE version = 5
	`).Scan(&migrationCount); err != nil {
		t.Fatalf("read migration 0005 version: %v", err)
	}

	if migrationCount != 1 {
		t.Errorf("migration 0005 applied = %d, want 1", migrationCount)
	}

	type foreignKey struct {
		table    string
		from     string
		to       string
		onDelete string
	}

	fkRows, err := db.QueryContext(ctx, `
		SELECT "table", "from", "to", on_delete
		FROM pragma_foreign_key_list('deployment_requests')
		ORDER BY "from"
	`)
	if err != nil {
		t.Fatalf("read deployment request foreign keys: %v", err)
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
			t.Fatalf("scan deployment request foreign key: %v", err)
		}

		foreignKeys = append(foreignKeys, fk)
	}

	if err := fkRows.Err(); err != nil {
		fkRows.Close()
		t.Fatalf("deployment request foreign key rows: %v", err)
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
			table:    "projects",
			from:     "project_id",
			to:       "id",
			onDelete: "RESTRICT",
		},
	}

	if !reflect.DeepEqual(foreignKeys, wantForeignKeys) {
		t.Errorf(
			"deployment_requests foreign keys = %+v, want %+v",
			foreignKeys,
			wantForeignKeys,
		)
	}

	var deploymentIndexCount int

	if err := db.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM pragma_index_info('idx_deployment_requests_deployment_id')
		WHERE name = 'deployment_id'
	`).Scan(&deploymentIndexCount); err != nil {
		t.Fatalf("read deployment request index: %v", err)
	}

	if deploymentIndexCount != 1 {
		t.Errorf(
			"deployment_id index column count = %d, want 1",
			deploymentIndexCount,
		)
	}

	createTestNode(t, db, "node-1")
	createTestProject(t, db, "project-1", "node-1", "app-1")
	createTestProject(t, db, "project-2", "node-1", "app-2")

	deployRepo := repository.NewDeploymentRepository(db)

	createTestDeployment(t, deployRepo, repository.Deployment{
		ID:        "deploy-1",
		ProjectID: "project-1",
		ImageTag:  "v1",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateActive,
	})

	createTestDeployment(t, deployRepo, repository.Deployment{
		ID:        "deploy-2",
		ProjectID: "project-2",
		ImageTag:  "v1",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateActive,
	})

	hashA := strings.Repeat("a", 64)
	hashB := strings.Repeat("b", 64)
	hashC := strings.Repeat("c", 64)

	insertRequest := func(
		id string,
		projectID string,
		deploymentID string,
		actorID string,
		operationKind string,
		keyHash string,
		requestHash string,
	) error {
		_, err := db.ExecContext(ctx, `
			INSERT INTO deployment_requests (
				id,
				project_id,
				deployment_id,
				actor_id,
				operation_kind,
				idempotency_key_hash,
				request_hash
			) VALUES (?, ?, ?, ?, ?, ?, ?)
		`,
			id,
			projectID,
			deploymentID,
			actorID,
			operationKind,
			keyHash,
			requestHash,
		)

		return err
	}

	if err := insertRequest(
		"request-1",
		"project-1",
		"deploy-1",
		"user-1",
		"deploy",
		hashA,
		hashB,
	); err != nil {
		t.Fatalf("insert valid request: %v", err)
	}

	if err := insertRequest(
		"request-invalid-op",
		"project-1",
		"deploy-1",
		"user-1",
		"promote",
		hashA,
		hashB,
	); err == nil {
		t.Error("expected invalid operation_kind to be rejected")
	}

	if err := insertRequest(
		"request-dup-scope",
		"project-1",
		"deploy-1",
		"user-1",
		"deploy",
		hashA,
		hashC,
	); err == nil {
		t.Error("expected duplicate idempotency scope to be rejected")
	}

	if err := insertRequest(
		"request-raw-key",
		"project-1",
		"deploy-1",
		"user-1",
		"deploy",
		"raw-key",
		hashC,
	); err == nil {
		t.Error("expected short raw key hash to be rejected by CHECK")
	}

	if err := insertRequest(
		"request-bad-project",
		"missing-project",
		"deploy-1",
		"user-1",
		"deploy",
		hashB,
		hashC,
	); err == nil {
		t.Error("expected missing project foreign key to be rejected")
	}

	if err := insertRequest(
		"request-bad-deployment",
		"project-1",
		"missing-deployment",
		"user-1",
		"deploy",
		hashB,
		hashC,
	); err == nil {
		t.Error("expected missing deployment foreign key to be rejected")
	}

	// Different actor, operation kind, and project extend the scope.
	for _, request := range []struct {
		id           string
		projectID    string
		deploymentID string
		actorID      string
		operation    string
	}{
		{
			id:           "request-other-actor",
			projectID:    "project-1",
			deploymentID: "deploy-1",
			actorID:      "user-2",
			operation:    "deploy",
		},
		{
			id:           "request-other-op",
			projectID:    "project-1",
			deploymentID: "deploy-1",
			actorID:      "user-1",
			operation:    "rollback",
		},
		{
			id:           "request-other-project",
			projectID:    "project-2",
			deploymentID: "deploy-2",
			actorID:      "user-1",
			operation:    "deploy",
		},
	} {
		if err := insertRequest(
			request.id,
			request.projectID,
			request.deploymentID,
			request.actorID,
			request.operation,
			hashA,
			hashC,
		); err != nil {
			t.Fatalf("insert scoped request %s: %v", request.id, err)
		}
	}

	assertForeignKeyCheckEmpty(t, db)

	var requestsBefore int

	if err := db.QueryRowContext(
		ctx,
		`SELECT COUNT(*) FROM deployment_requests`,
	).Scan(&requestsBefore); err != nil {
		t.Fatalf("count requests before down: %v", err)
	}

	if requestsBefore != 4 {
		t.Fatalf("request count before down = %d, want 4", requestsBefore)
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
		t.Fatalf("migrate down 0008 before 0007: %v", err)
	}

	if err := storage.MigrateDown(
		ctx,
		db,
		migrations.Files,
	); err != nil {
		t.Fatalf("migrate down 0007 before 0006: %v", err)
	}

	if err := storage.MigrateDown(
		ctx,
		db,
		migrations.Files,
	); err != nil {
		t.Fatalf("migrate down 0006 before 0005: %v", err)
	}

	if err := storage.MigrateDown(
		ctx,
		db,
		migrations.Files,
	); err != nil {
		t.Fatalf("migrate down 0005: %v", err)
	}

	var (
		requestTable int
		requestIndex int
		latest       int
	)
	if err := db.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM sqlite_master
		WHERE type = 'table' AND name = 'deployment_requests'
	`).Scan(&requestTable); err != nil {
		t.Fatalf("check deployment_requests after down: %v", err)
	}

	if requestTable != 0 {
		t.Errorf("deployment_requests remains after down: %d", requestTable)
	}

	if err := db.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM sqlite_master
		WHERE type = 'index'
			AND name = 'idx_deployment_requests_deployment_id'
	`).Scan(&requestIndex); err != nil {
		t.Fatalf("check deployment request index after down: %v", err)
	}

	if requestIndex != 0 {
		t.Errorf(
			"deployment request index remains after down: %d",
			requestIndex,
		)
	}

	if err := db.QueryRowContext(ctx, `
		SELECT COALESCE(MAX(version), 0)
		FROM schema_migrations
	`).Scan(&latest); err != nil {
		t.Fatalf("read migration version after down: %v", err)
	}

	if latest != 4 {
		t.Errorf("migration version after down = %d, want 4", latest)
	}

	var deploymentCount int
	if err := db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM deployments WHERE id = 'deploy-1'
	`).Scan(&deploymentCount); err != nil {
		t.Fatalf("check deployment after down: %v", err)
	}
	if deploymentCount != 1 {
		t.Fatalf("deployment lost after down: %d", deploymentCount)
	}

	assertForeignKeyCheckEmpty(t, db)

	if err := storage.MigrateUp(
		ctx,
		db,
		migrations.Files,
	); err != nil {
		t.Fatalf("reapply 0005 after down: %v", err)
	}

	if err := db.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM sqlite_master
		WHERE type = 'table' AND name = 'deployment_requests'
	`).Scan(&requestTable); err != nil {
		t.Fatalf("check deployment_requests after reapply: %v", err)
	}

	if requestTable != 1 {
		t.Errorf(
			"deployment_requests after reapply = %d, want 1",
			requestTable,
		)
	}

	var requestsAfter int

	if err := db.QueryRowContext(
		ctx,
		`SELECT COUNT(*) FROM deployment_requests`,
	).Scan(&requestsAfter); err != nil {
		t.Fatalf("count requests after reapply: %v", err)
	}

	if requestsAfter != 0 {
		t.Errorf(
			"request count after reapply = %d, want 0 (down drops requests)",
			requestsAfter,
		)
	}

	assertForeignKeyCheckEmpty(t, db)
}

func TestDeploymentRequestsMigrationExistingDatabaseUpDown(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "existing.db")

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
		migrationFilesUpTo(t, 4),
	); err != nil {
		t.Fatalf("migrate existing database to 0004: %v", err)
	}

	var requestTable int

	if err := db.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM sqlite_master
		WHERE type = 'table' AND name = 'deployment_requests'
	`).Scan(&requestTable); err != nil {
		t.Fatalf("check deployment_requests at 0004: %v", err)
	}

	if requestTable != 0 {
		t.Fatalf(
			"deployment_requests exists before 0005: %d",
			requestTable,
		)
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

	createLegacyMigrationDeployment(t, db, repository.Deployment{
		ID:        "deploy-active",
		ProjectID: "project-existing",
		ImageTag:  "v1.2.3",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateActive,
		ErrorMessage: sql.NullString{
			String: "preserved",
			Valid:  true,
		},
		StartedAt: sql.NullString{
			String: "2026-01-01 00:00:01",
			Valid:  true,
		},
		FinishedAt: sql.NullString{
			String: "2026-01-01 00:00:05",
			Valid:  true,
		},
	})

	createLegacyMigrationDeployment(t, db, repository.Deployment{
		ID:        "deploy-failed",
		ProjectID: "project-existing",
		ImageTag:  "v1.2.4",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateFailed,
		ReplacesDeploymentID: sql.NullString{
			String: "deploy-active",
			Valid:  true,
		},
	})

	if err := deployRepo.SetActiveDeployment(
		ctx,
		"project-existing",
		"deploy-active",
	); err != nil {
		t.Fatalf("set active deployment before 0005: %v", err)
	}

	if err := storage.MigrateUp(
		ctx,
		db,
		migrations.Files,
	); err != nil {
		t.Fatalf("migrate existing database to latest: %v", err)
	}

	var latestVersion int

	if err := db.QueryRowContext(ctx, `
		SELECT MAX(version)
		FROM schema_migrations
	`).Scan(&latestVersion); err != nil {
		t.Fatalf("read latest migration version: %v", err)
	}

	if latestVersion != 11 {
		t.Errorf("latest migration version = %d, want 11", latestVersion)
	}

	verifyExistingLifecycleData := func(t *testing.T) {
		t.Helper()

		var (
			imageTag     string
			kind         string
			state        string
			stateVersion int64
			errorValue   sql.NullString
			startedAt    sql.NullString
			finishedAt   sql.NullString
		)
		if err := db.QueryRowContext(ctx, `
			SELECT image_tag, kind, state, state_version, error_message, started_at, finished_at
			FROM deployments
			WHERE id = 'deploy-active'
		`).Scan(
			&imageTag,
			&kind,
			&state,
			&stateVersion,
			&errorValue,
			&startedAt,
			&finishedAt,
		); err != nil {
			t.Fatalf("find existing active deployment: %v", err)
		}

		if imageTag != "v1.2.3" ||
			kind != string(deployment.KindDeploy) ||
			state != string(deployment.StateActive) ||
			stateVersion != 0 ||
			!errorValue.Valid ||
			errorValue.String != "preserved" ||
			!startedAt.Valid ||
			startedAt.String != "2026-01-01 00:00:01" ||
			!finishedAt.Valid ||
			finishedAt.String != "2026-01-01 00:00:05" {
			t.Errorf("existing active deployment changed: image=%q kind=%q state=%q version=%d error=%+v started=%+v finished=%+v", imageTag, kind, state, stateVersion, errorValue, startedAt, finishedAt)
		}

		var (
			failedState   string
			replacesValue sql.NullString
		)
		if err := db.QueryRowContext(ctx, `
			SELECT state, replaces_deployment_id
			FROM deployments
			WHERE id = 'deploy-failed'
		`).Scan(&failedState, &replacesValue); err != nil {
			t.Fatalf("find existing failed deployment: %v", err)
		}

		if failedState != string(deployment.StateFailed) ||
			!replacesValue.Valid ||
			replacesValue.String != "deploy-active" {
			t.Errorf("existing failed deployment changed: state=%q replaces=%+v", failedState, replacesValue)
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
			activeDeploymentID.String != "deploy-active" ||
			projectName != "existing-app" {
			t.Errorf("existing project changed: name=%q active=%+v", projectName, activeDeploymentID)
		}

		assertForeignKeyCheckEmpty(t, db)
	}

	verifyExistingLifecycleData(t)

	requestRepo := repository.NewDeploymentRequestRepository(db)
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

	request := repository.DeploymentRequest{
		ID:                 "request-existing",
		ProjectID:          "project-existing",
		DeploymentID:       "deploy-active",
		ActorID:            "user-existing",
		OperationKind:      deployment.KindDeploy,
		IdempotencyKeyHash: keyHash,
		RequestHash:        requestHash,
	}

	if err := requestRepo.Create(ctx, request); err != nil {
		t.Fatalf("create request on migrated database: %v", err)
	}

	gotRequest, err := requestRepo.FindByScopeAndKey(
		ctx,
		"project-existing",
		"user-existing",
		deployment.KindDeploy,
		keyHash,
	)
	if err != nil {
		t.Fatalf("find request after migration: %v", err)
	}

	if gotRequest.ID != "request-existing" ||
		gotRequest.RequestHash != requestHash {
		t.Errorf("unexpected request after migration: %+v", gotRequest)
	}

	if err := storage.MigrateDown(
		ctx,
		db,
		migrations.Files,
	); err != nil {
		t.Fatalf("migrate down 0011 on existing database: %v", err)
	}

	if err := storage.MigrateDown(
		ctx,
		db,
		migrations.Files,
	); err != nil {
		t.Fatalf("migrate down 0010 on existing database: %v", err)
	}

	if err := storage.MigrateDown(
		ctx,
		db,
		migrations.Files,
	); err != nil {
		t.Fatalf("migrate down 0009 on existing database: %v", err)
	}

	if err := storage.MigrateDown(
		ctx,
		db,
		migrations.Files,
	); err != nil {
		t.Fatalf("migrate down 0008 on existing database: %v", err)
	}

	if err := storage.MigrateDown(
		ctx,
		db,
		migrations.Files,
	); err != nil {
		t.Fatalf("migrate down 0007 on existing database: %v", err)
	}

	if err := storage.MigrateDown(
		ctx,
		db,
		migrations.Files,
	); err != nil {
		t.Fatalf("migrate down 0006 on existing database: %v", err)
	}

	if err := storage.MigrateDown(
		ctx,
		db,
		migrations.Files,
	); err != nil {
		t.Fatalf("migrate down 0005 on existing database: %v", err)
	}

	if err := db.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM sqlite_master
		WHERE type = 'table' AND name = 'deployment_requests'
	`).Scan(&requestTable); err != nil {
		t.Fatalf("check deployment_requests after down: %v", err)
	}

	if requestTable != 0 {
		t.Errorf("deployment_requests remains after down: %d", requestTable)
	}

	verifyExistingLifecycleData(t)

	if err := storage.MigrateUp(
		ctx,
		db,
		migrations.Files,
	); err != nil {
		t.Fatalf("reapply 0005 on existing database: %v", err)
	}

	verifyExistingLifecycleData(t)

	var requestCount int

	if err := db.QueryRowContext(
		ctx,
		`SELECT COUNT(*) FROM deployment_requests`,
	).Scan(&requestCount); err != nil {
		t.Fatalf("count requests after reapply: %v", err)
	}

	if requestCount != 0 {
		t.Errorf("request count after down/up = %d, want 0", requestCount)
	}
}
