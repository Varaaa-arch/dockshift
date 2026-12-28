package integration_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"dockshift/internal/repository"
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
	envSvc := service.NewEnvVarService(envRepo)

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
		ID:             "env-1",
		ProjectID:      "project-1",
		KeyName:        "DATABASE_PASSWORD",
		ValueEncrypted: "encrypted-value",
		Nonce:          "test-nonce",
		IsSecret:       true,
	}

	if err := envSvc.Create(ctx, env); err != nil {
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

	if got.ValueEncrypted != env.ValueEncrypted {
		t.Error("encrypted value mismatch")
	}

	env.ID = "env-2"

	if err := envSvc.Create(ctx, env); err == nil {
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
		ID:             "deploy-1",
		ProjectID:      "project-1",
		ImageTag:       "v1.0.0",
		State:          "pending",
		IdempotencyKey: "request-1",
	}

	if err := deploySvc.Create(ctx, first); err != nil {
		t.Fatalf("create deployment: %v", err)
	}

	second := repository.Deployment{
		ID:        "deploy-2",
		ProjectID: "project-1",
		ImageTag:  "v1.1.0",
		State:     "pending",
		PreviousDeploymentID: sql.NullString{
			String: "deploy-1",
			Valid:  true,
		},
		IdempotencyKey: "request-2",
	}

	if err := deploySvc.Create(ctx, second); err != nil {
		t.Fatalf("create second deployment: %v", err)
	}

	got, err := deploySvc.FindByIdempotencyKey(
		ctx, "request-2",
	)
	if err != nil {
		t.Fatalf("find deployment: %v", err)
	}

	if !got.PreviousDeploymentID.Valid {
		t.Error("previous deployment ID is NULL")
	}

	if got.PreviousDeploymentID.String != "deploy-1" {
		t.Error("previous deployment ID mismatch")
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

	second.ID = "deploy-3"

	if err := deploySvc.Create(ctx, second); err == nil {
		t.Error("expected unique constraint error")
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

	if count := countTables(allTables...); count != 6 {
		t.Errorf(
			"expected 6 tables after reapply, got %d",
			count,
		)
	}
}
