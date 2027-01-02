package integration_test

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"dockshift/internal/deployment"
	"dockshift/internal/repository"
	"dockshift/internal/security"
	"dockshift/internal/service"
	"dockshift/internal/storage"
	"dockshift/migrations"
)

func setupDatabase(t *testing.T) *sql.DB {
	t.Helper()

	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "dockshift.db")

	db, err := storage.OpenSQLite(ctx, path)
	if err != nil {
		t.Fatalf("open database: %v", err)
	}

	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close database: %v", err)
		}
	})

	if err := storage.MigrateUp(ctx, db, migrations.Files); err != nil {
		t.Fatalf("migrate database: %v", err)
	}

	return db
}

func TestUserIntegration(t *testing.T) {
	db := setupDatabase(t)
	ctx := context.Background()

	repo := repository.NewUserRepository(db)
	svc := service.NewUserService(repo)

	user := repository.User{
		ID:           "user-1",
		Email:        "admin@dockshift.local",
		PasswordHash: "hashed-password",
		Role:         "admin",
	}

	if err := svc.Create(ctx, user); err != nil {
		t.Fatalf("create user: %v", err)
	}

	got, err := svc.FindByEmail(ctx, user.Email)
	if err != nil {
		t.Fatalf("find user: %v", err)
	}

	if got.ID != user.ID {
		t.Errorf("expected ID %s, got %s", user.ID, got.ID)
	}

	if got.CreatedAt == "" {
		t.Error("created_at is empty")
	}

	if err := svc.Create(ctx, user); err == nil {
		t.Error("expected duplicate user error")
	}

	_, err = svc.FindByID(ctx, "unknown")
	if !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("expected sql.ErrNoRows, got %v", err)
	}
}

func TestNodeIntegration(t *testing.T) {
	db := setupDatabase(t)
	ctx := context.Background()

	repo := repository.NewNodeRepository(db)
	svc := service.NewNodeService(repo)

	node := repository.Node{
		ID:             "node-1",
		Name:           "Production Node",
		AgentTokenHash: "hashed-agent-token",
		Status:         "offline",
	}

	if err := svc.Create(ctx, node); err != nil {
		t.Fatalf("create node: %v", err)
	}

	if err := svc.UpdateHeartbeat(
		ctx, node.ID, "online",
	); err != nil {
		t.Fatalf("update heartbeat: %v", err)
	}

	got, err := svc.FindByID(ctx, node.ID)
	if err != nil {
		t.Fatalf("find node: %v", err)
	}

	if got.Status != "online" {
		t.Errorf("expected online, got %s", got.Status)
	}

	if !got.LastSeenAt.Valid {
		t.Error("last_seen_at is NULL")
	}

	_, err = svc.FindByTokenHash(ctx, node.AgentTokenHash)
	if err != nil {
		t.Errorf("find by token hash: %v", err)
	}

	err = svc.UpdateHeartbeat(ctx, "unknown", "online")
	if !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("expected sql.ErrNoRows, got %v", err)
	}
}

func TestProjectIntegration(t *testing.T) {
	db := setupDatabase(t)
	ctx := context.Background()

	nodeRepo := repository.NewNodeRepository(db)
	projectRepo := repository.NewProjectRepository(db)
	projectSvc := service.NewProjectService(projectRepo)

	if err := nodeRepo.Create(ctx, repository.Node{
		ID:             "node-1",
		Name:           "Test Node",
		AgentTokenHash: "token-hash",
		Status:         "online",
	}); err != nil {
		t.Fatalf("create node: %v", err)
	}

	project := repository.Project{
		ID:                    "project-1",
		NodeID:                "node-1",
		Name:                  "my-app",
		ImageRepo:             "ghcr.io/dockshift/my-app",
		DefaultTag:            "latest",
		ContainerPort:         8080,
		Domain:                "app.example.com",
		HealthcheckPath:       "/health",
		HealthcheckTimeoutSec: 30,
	}

	if err := projectSvc.Create(ctx, project); err != nil {
		t.Fatalf("create project: %v", err)
	}

	got, err := projectSvc.FindByID(ctx, project.ID)
	if err != nil {
		t.Fatalf("find project: %v", err)
	}

	if got.ContainerPort != 8080 {
		t.Errorf("expected port 8080, got %d", got.ContainerPort)
	}

	if got.CreatedAt == "" {
		t.Error("created_at is empty")
	}

	projects, err := projectSvc.ListByNodeID(ctx, "node-1")
	if err != nil {
		t.Fatalf("list projects: %v", err)
	}

	if len(projects) != 1 {
		t.Errorf("expected 1 project, got %d", len(projects))
	}

	project.ID = "project-2"
	project.Name = "another-app"
	project.NodeID = "unknown"

	if err := projectSvc.Create(ctx, project); err == nil {
		t.Error("expected foreign key error")
	}
}

func TestEnvVarIntegration(t *testing.T) {
	db := setupDatabase(t)
	ctx := context.Background()

	nodeRepo := repository.NewNodeRepository(db)
	projectRepo := repository.NewProjectRepository(db)
	envRepo := repository.NewEnvVarRepository(db)
	// Test-only dummy AES-256 key (32 zero bytes); never use outside tests.
	encryptor, err := security.NewEncryptor(
		"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=",
	)
	if err != nil {
		t.Fatal(err)
	}

	envSvc := service.NewEnvVarService(envRepo, encryptor)

	if err := nodeRepo.Create(ctx, repository.Node{
		ID:             "node-1",
		Name:           "Test Node",
		AgentTokenHash: "token-hash",
		Status:         "online",
	}); err != nil {
		t.Fatal(err)
	}

	if err := projectRepo.Create(ctx, repository.Project{
		ID:                    "project-1",
		NodeID:                "node-1",
		Name:                  "my-app",
		ImageRepo:             "ghcr.io/dockshift/my-app",
		DefaultTag:            "latest",
		ContainerPort:         8080,
		Domain:                "app.example.com",
		HealthcheckPath:       "/health",
		HealthcheckTimeoutSec: 30,
	}); err != nil {
		t.Fatal(err)
	}

	env := repository.EnvVar{
		ID:        "env-1",
		ProjectID: "project-1",
		KeyName:   "DATABASE_PASSWORD",
		IsSecret:  true,
	}

	plaintext := "super-secret-password"

	if err := envSvc.Create(ctx, env, plaintext); err != nil {
		t.Fatalf("create env: %v", err)
	}

	got, err := envSvc.FindByProjectAndKey(
		ctx, env.ProjectID, env.KeyName,
	)
	if err != nil {
		t.Fatalf("find env: %v", err)
	}

	if !got.IsSecret {
		t.Error("expected is_secret = true")
	}

	if got.ValueEncrypted == plaintext {
		t.Fatal("plaintext stored in database")
	}

	if got.ValueEncrypted == "" {
		t.Fatal("encrypted value is empty")
	}

	decrypted, err := encryptor.Decrypt(got.ValueEncrypted)
	if err != nil {
		t.Fatalf("decrypt value: %v", err)
	}

	if decrypted != plaintext {
		t.Fatal("decrypted value mismatch")
	}

	stored, err := envRepo.FindByID(ctx, "env-1")
	if err != nil {
		t.Fatalf("read stored env: %v", err)
	}

	if stored.ValueEncrypted == plaintext {
		t.Fatal("database contains plaintext")
	}

	if stored.ValueEncrypted != got.ValueEncrypted {
		t.Fatal("repository ciphertext mismatch")
	}

	var rawCiphertext string
	err = db.QueryRowContext(ctx, `
		SELECT value_encrypted
		FROM env_vars
		WHERE id = ?
	`, env.ID).Scan(&rawCiphertext)
	if err != nil {
		t.Fatalf("read raw env var value: %v", err)
	}

	if !strings.HasPrefix(rawCiphertext, "v1:") {
		t.Fatalf("unexpected encryption version prefix: %q", rawCiphertext)
	}

	if strings.Contains(rawCiphertext, plaintext) {
		t.Fatal("raw SQLite value contains plaintext secret")
	}

	if rawCiphertext != got.ValueEncrypted {
		t.Fatal("raw SQLite value differs from service ciphertext")
	}

	decryptedRaw, err := encryptor.Decrypt(rawCiphertext)
	if err != nil {
		t.Fatalf("decrypt raw SQLite value: %v", err)
	}

	if decryptedRaw != plaintext {
		t.Fatal("raw SQLite ciphertext decrypts to wrong value")
	}

	wrongKey := make([]byte, 32)
	if _, err := rand.Read(wrongKey); err != nil {
		t.Fatal(err)
	}

	wrongEncryptor, err := security.NewEncryptor(
		base64.StdEncoding.EncodeToString(wrongKey),
	)
	if err != nil {
		t.Fatalf("create wrong encryptor: %v", err)
	}

	if _, err := wrongEncryptor.Decrypt(rawCiphertext); !errors.Is(
		err,
		security.ErrInvalidCiphertext,
	) {
		t.Fatalf("expected wrong key rejection, got %v", err)
	}

	tamperedData, err := base64.StdEncoding.DecodeString(
		strings.TrimPrefix(rawCiphertext, "v1:"),
	)
	if err != nil {
		t.Fatalf("decode ciphertext: %v", err)
	}

	tamperedData[len(tamperedData)-1] ^= 0x01
	tampered := "v1:" + base64.StdEncoding.EncodeToString(tamperedData)

	if _, err := encryptor.Decrypt(tampered); !errors.Is(
		err,
		security.ErrInvalidCiphertext,
	) {
		t.Fatalf("expected tampered ciphertext rejection, got %v", err)
	}

	env.ID = "env-2"

	if err := envSvc.Create(ctx, env, plaintext); err == nil {
		t.Error("expected duplicate env key error")
	}

	if err := envSvc.Delete(ctx, "env-1"); err != nil {
		t.Fatalf("delete env: %v", err)
	}

	_, err = envSvc.FindByID(ctx, "env-1")
	if !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("expected sql.ErrNoRows, got %v", err)
	}
}

func TestDeploymentIntegration(t *testing.T) {
	db := setupDatabase(t)
	ctx := context.Background()

	nodeRepo := repository.NewNodeRepository(db)
	projectRepo := repository.NewProjectRepository(db)
	deployRepo := repository.NewDeploymentRepository(db)
	deploySvc := service.NewDeploymentService(deployRepo)

	if err := nodeRepo.Create(ctx, repository.Node{
		ID:             "node-1",
		Name:           "Test Node",
		AgentTokenHash: "token-hash",
		Status:         "online",
	}); err != nil {
		t.Fatal(err)
	}

	if err := projectRepo.Create(ctx, repository.Project{
		ID:                    "project-1",
		NodeID:                "node-1",
		Name:                  "my-app",
		ImageRepo:             "ghcr.io/dockshift/my-app",
		DefaultTag:            "latest",
		ContainerPort:         8080,
		Domain:                "app.example.com",
		HealthcheckPath:       "/health",
		HealthcheckTimeoutSec: 30,
	}); err != nil {
		t.Fatal(err)
	}

	first := repository.Deployment{
		ID:        "deploy-1",
		ProjectID: "project-1",
		ImageTag:  "v1.0.0",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateActive,
	}

	if err := deploySvc.Create(ctx, first); err != nil {
		t.Fatalf("create deployment: %v", err)
	}

	second := repository.Deployment{
		ID:        "deploy-2",
		ProjectID: "project-1",
		ImageTag:  "v1.1.0",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateQueued,
		ReplacesDeploymentID: sql.NullString{
			String: "deploy-1",
			Valid:  true,
		},
	}

	if err := deploySvc.Create(ctx, second); err != nil {
		t.Fatalf("create second deployment: %v", err)
	}

	got, err := deploySvc.FindByID(ctx, "deploy-2")
	if err != nil {
		t.Fatalf("find deployment: %v", err)
	}

	if !got.ReplacesDeploymentID.Valid {
		t.Error("replaces deployment ID is NULL")
	}

	if got.ReplacesDeploymentID.String != "deploy-1" {
		t.Error("replaces deployment ID mismatch")
	}

	if got.Kind != deployment.KindDeploy {
		t.Errorf("unexpected deployment kind: %q", got.Kind)
	}

	if got.State != deployment.StateQueued {
		t.Errorf("unexpected deployment state: %q", got.State)
	}

	deployments, err := deploySvc.ListByProjectID(
		ctx, "project-1",
	)
	if err != nil {
		t.Fatalf("list deployments: %v", err)
	}

	if len(deployments) != 2 {
		t.Errorf("expected 2 deployments, got %d", len(deployments))
	}

	second.ID = "deploy-1"

	if err := deploySvc.Create(ctx, second); err == nil {
		t.Error("expected duplicate primary key error")
	}
}

func TestMigrationRollback(t *testing.T) {
	db := setupDatabase(t)
	ctx := context.Background()

	countTables := func(names ...string) int {
		t.Helper()

		var count int

		query := `
			SELECT COUNT(*)
			FROM sqlite_master
			WHERE type = 'table'
			AND name IN (`

		args := make([]any, len(names))

		for i, name := range names {
			if i > 0 {
				query += ","
			}

			query += "?"
			args[i] = name
		}

		query += ")"

		if err := db.QueryRowContext(
			ctx, query, args...,
		).Scan(&count); err != nil {
			t.Fatalf("count tables: %v", err)
		}

		return count
	}

	baseTables := []string{
		"users",
		"nodes",
		"projects",
		"env_vars",
		"deployments",
	}

	allTables := []string{
		"users",
		"nodes",
		"projects",
		"env_vars",
		"deployments",
		"agent_pairings",
		"deployment_requests",
		"agent_tasks",
		"deployment_events",
	}

	// Rollback migration 0011_deployment_healthy_state.
	if err := storage.MigrateDown(
		ctx, db, migrations.Files,
	); err != nil {
		t.Fatalf("rollback healthy state migration: %v", err)
	}

	var versionAfter0011Down int
	if err := db.QueryRowContext(ctx, `
		SELECT COALESCE(MAX(version), 0) FROM schema_migrations
	`).Scan(&versionAfter0011Down); err != nil {
		t.Fatalf("read version after down 0011: %v", err)
	}
	if versionAfter0011Down != 10 {
		t.Errorf("version after down 0011 = %d, want 10", versionAfter0011Down)
	}

	// Rollback migration 0010_health_check_configuration.
	if err := storage.MigrateDown(
		ctx, db, migrations.Files,
	); err != nil {
		t.Fatalf(
			"rollback health check configuration migration: %v", err,
		)
	}

	var versionAfter0010Down int
	if err := db.QueryRowContext(ctx, `
		SELECT COALESCE(MAX(version), 0) FROM schema_migrations
	`).Scan(&versionAfter0010Down); err != nil {
		t.Fatalf("read version after down 0010: %v", err)
	}
	if versionAfter0010Down != 9 {
		t.Errorf("version after down 0010 = %d, want 9", versionAfter0010Down)
	}

	var healthcheckColumn int
	if err := db.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM pragma_table_info('projects')
		WHERE name = 'healthcheck_json'
	`).Scan(&healthcheckColumn); err != nil {
		t.Fatalf("check projects.healthcheck_json after down: %v", err)
	}
	if healthcheckColumn != 0 {
		t.Errorf("expected projects.healthcheck_json removed after rolling back 0010, got %d", healthcheckColumn)
	}

	// Rollback migration 0009_container_configuration.
	if err := storage.MigrateDown(
		ctx, db, migrations.Files,
	); err != nil {
		t.Fatalf(
			"rollback container configuration migration: %v", err,
		)
	}

	for _, tc := range []struct {
		table  string
		column string
	}{
		{"projects", "volumes_json"},
		{"projects", "ports_json"},
		{"projects", "cpu_limit_nano"},
		{"projects", "memory_limit_bytes"},
		{"deployments", "container_id"},
		{"deployments", "container_name"},
	} {
		var count int
		if err := db.QueryRowContext(ctx, `
			SELECT COUNT(*)
			FROM pragma_table_info(?)
			WHERE name = ?
		`, tc.table, tc.column).Scan(&count); err != nil {
			t.Fatalf("check %s.%s after down: %v", tc.table, tc.column, err)
		}
		if count != 0 {
			t.Errorf("expected %s.%s removed after rolling back 0009, got %d", tc.table, tc.column, count)
		}
	}

	var versionAfter0009Down int
	if err := db.QueryRowContext(ctx, `
		SELECT COALESCE(MAX(version), 0) FROM schema_migrations
	`).Scan(&versionAfter0009Down); err != nil {
		t.Fatalf("read version after down 0009: %v", err)
	}
	if versionAfter0009Down != 8 {
		t.Errorf("version after down 0009 = %d, want 8", versionAfter0009Down)
	}

	// Rollback migration 0008_deployment_logs.
	if err := storage.MigrateDown(
		ctx, db, migrations.Files,
	); err != nil {
		t.Fatalf(
			"rollback deployment logs migration: %v", err,
		)
	}

	if count := countTables("deployment_logs"); count != 0 {
		t.Errorf(
			"expected deployment_logs table removed after rolling back 0008, got %d",
			count,
		)
	}

	// Rollback migration 0007_deployment_events.
	if err := storage.MigrateDown(
		ctx, db, migrations.Files,
	); err != nil {
		t.Fatalf(
			"rollback deployment events migration: %v", err,
		)
	}

	if count := countTables("deployment_events"); count != 0 {
		t.Errorf(
			"expected deployment_events table removed after rolling back 0007, got %d",
			count,
		)
	}

	if count := countTables(allTables...); count != 8 {
		t.Errorf(
			"expected 8 tables after rolling back 0007, got %d",
			count,
		)
	}

	// Rollback migration 0006_agent_tasks.
	if err := storage.MigrateDown(
		ctx, db, migrations.Files,
	); err != nil {
		t.Fatalf(
			"rollback agent tasks migration: %v", err,
		)
	}

	if count := countTables("agent_tasks"); count != 0 {
		t.Errorf(
			"expected agent_tasks table removed after rolling back 0006, got %d",
			count,
		)
	}

	if count := countTables(allTables...); count != 7 {
		t.Errorf(
			"expected 7 tables after rolling back 0006, got %d",
			count,
		)
	}

	// Rollback migration 0005_deployment_requests.
	if err := storage.MigrateDown(
		ctx, db, migrations.Files,
	); err != nil {
		t.Fatalf(
			"rollback deployment requests migration: %v", err,
		)
	}

	if count := countTables("deployment_requests"); count != 0 {
		t.Errorf(
			"expected deployment_requests table removed after rolling back 0005, got %d",
			count,
		)
	}

	if count := countTables(allTables...); count != 6 {
		t.Errorf(
			"expected 6 tables after rolling back 0005, got %d",
			count,
		)
	}

	// Rollback migration 0004_deployment_lifecycle.
	if err := storage.MigrateDown(
		ctx, db, migrations.Files,
	); err != nil {
		t.Fatalf(
			"rollback deployment lifecycle migration: %v", err,
		)
	}

	if count := countTables(allTables...); count != 6 {
		t.Errorf(
			"expected 6 tables after rolling back 0004, got %d",
			count,
		)
	}

	var legacyColumn int

	err := db.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM pragma_table_info('deployments')
		WHERE name = 'previous_deployment_id'
	`).Scan(&legacyColumn)
	if err != nil {
		t.Fatalf("check legacy deployment column: %v", err)
	}

	if legacyColumn != 1 {
		t.Errorf(
			"expected previous_deployment_id restored, got %d",
			legacyColumn,
		)
	}

	err = db.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM pragma_table_info('projects')
		WHERE name = 'active_deployment_id'
	`).Scan(&legacyColumn)
	if err != nil {
		t.Fatalf("check project active column: %v", err)
	}

	if legacyColumn != 0 {
		t.Errorf(
			"expected active_deployment_id removed, got %d",
			legacyColumn,
		)
	}

	// Rollback migration 0003_env_var_encryption.
	if err := storage.MigrateDown(
		ctx, db, migrations.Files,
	); err != nil {
		t.Fatalf(
			"rollback env var encryption migration: %v", err,
		)
	}

	if count := countTables(allTables...); count != 6 {
		t.Errorf(
			"expected 6 tables after rolling back 0003, got %d",
			count,
		)
	}

	var nonceColumn int

	err = db.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM pragma_table_info('env_vars')
		WHERE name = 'nonce'
	`).Scan(&nonceColumn)
	if err != nil {
		t.Fatalf("check nonce column: %v", err)
	}

	if nonceColumn != 1 {
		t.Errorf(
			"expected nonce column restored, got %d",
			nonceColumn,
		)
	}

	// Rollback migration 0002_agent_pairing.
	if err := storage.MigrateDown(
		ctx, db, migrations.Files,
	); err != nil {
		t.Fatalf(
			"rollback pairing migration: %v", err,
		)
	}

	if count := countTables("agent_pairings"); count != 0 {
		t.Errorf(
			"expected pairing table removed, got %d",
			count,
		)
	}

	if count := countTables(baseTables...); count != 5 {
		t.Errorf(
			"expected 5 base tables, got %d",
			count,
		)
	}

	// Rollback migration 0001_init.
	if err := storage.MigrateDown(
		ctx, db, migrations.Files,
	); err != nil {
		t.Fatalf(
			"rollback base migration: %v", err,
		)
	}

	if count := countTables(allTables...); count != 0 {
		t.Errorf(
			"expected 0 tables, got %d", count,
		)
	}

	// Terapkan kembali seluruh migration.
	if err := storage.MigrateUp(
		ctx, db, migrations.Files,
	); err != nil {
		t.Fatalf(
			"reapply migration: %v", err,
		)
	}

	// Now 10 tables: 9 original + deployment_logs.
	allTablesWithLogs := append(allTables, "deployment_logs")
	if count := countTables(allTablesWithLogs...); count != 10 {
		t.Errorf(
			"expected 10 tables after reapply, got %d",
			count,
		)
	}

	var deploymentEventTableCount int

	if err := db.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM sqlite_master
		WHERE type = 'table' AND name = 'deployment_events'
	`).Scan(&deploymentEventTableCount); err != nil {
		t.Fatalf("check re-applied deployment_events table: %v", err)
	}

	if deploymentEventTableCount != 1 {
		t.Errorf(
			"expected deployment_events table restored after reapply, got %d",
			deploymentEventTableCount,
		)
	}

	var agentTaskTableCount int

	if err := db.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM sqlite_master
		WHERE type = 'table' AND name = 'agent_tasks'
	`).Scan(&agentTaskTableCount); err != nil {
		t.Fatalf("check re-applied agent_tasks table: %v", err)
	}

	if agentTaskTableCount != 1 {
		t.Errorf(
			"expected agent_tasks table restored after reapply, got %d",
			agentTaskTableCount,
		)
	}

	err = db.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM pragma_table_info('deployments')
		WHERE name = 'state_version'
	`).Scan(&legacyColumn)
	if err != nil {
		t.Fatalf("check re-applied deployment column: %v", err)
	}

	if legacyColumn != 1 {
		t.Errorf(
			"expected state_version restored, got %d",
			legacyColumn,
		)
	}

	var requestTableCount int

	if err := db.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM sqlite_master
		WHERE type = 'table' AND name = 'deployment_requests'
	`).Scan(&requestTableCount); err != nil {
		t.Fatalf("check re-applied deployment_requests table: %v", err)
	}

	if requestTableCount != 1 {
		t.Errorf(
			"expected deployment_requests table restored after reapply, got %d",
			requestTableCount,
		)
	}
}
