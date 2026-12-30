package integration_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"dockshift/internal/deployment"
	"dockshift/internal/repository"
	"dockshift/internal/service"
	"dockshift/internal/storage"
	"dockshift/migrations"
)

func createTestNode(
	t *testing.T,
	db *sql.DB,
	id string,
) {
	t.Helper()

	if err := repository.NewNodeRepository(db).Create(
		context.Background(),
		repository.Node{
			ID:             id,
			Name:           "Test Node " + id,
			AgentTokenHash: "token-hash-" + id,
			Status:         "online",
		},
	); err != nil {
		t.Fatalf("create node %s: %v", id, err)
	}
}

func createTestProject(
	t *testing.T,
	db *sql.DB,
	id string,
	nodeID string,
	name string,
) {
	t.Helper()

	if err := repository.NewProjectRepository(db).Create(
		context.Background(),
		repository.Project{
			ID:                    id,
			NodeID:                nodeID,
			Name:                  name,
			ImageRepo:             "ghcr.io/example/" + name,
			DefaultTag:            "latest",
			ContainerPort:         8080,
			Domain:                name + ".example.com",
			HealthcheckPath:       "/health",
			HealthcheckTimeoutSec: 30,
		},
	); err != nil {
		t.Fatalf("create project %s: %v", id, err)
	}
}

func createTestDeployment(
	t *testing.T,
	repo *repository.DeploymentRepository,
	record repository.Deployment,
) {
	t.Helper()

	if err := repo.Create(context.Background(), record); err != nil {
		t.Fatalf("create deployment %s: %v", record.ID, err)
	}
}

func TestDeploymentRepositoryCreateFindAndHistory(t *testing.T) {
	db := setupDatabase(t)
	ctx := context.Background()

	createTestNode(t, db, "node-1")
	createTestProject(t, db, "project-1", "node-1", "app-1")

	repo := repository.NewDeploymentRepository(db)

	createTestDeployment(t, repo, repository.Deployment{
		ID:        "deploy-0",
		ProjectID: "project-1",
		ImageTag:  "v0",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateFailed,
		ErrorMessage: sql.NullString{
			String: "pull failed",
			Valid:  true,
		},
		CreatedAt: "2026-01-01 00:00:00",
		StartedAt: sql.NullString{
			String: "2026-01-01 00:00:01",
			Valid:  true,
		},
		FinishedAt: sql.NullString{
			String: "2026-01-01 00:00:05",
			Valid:  true,
		},
	})

	createTestDeployment(t, repo, repository.Deployment{
		ID:        "deploy-1",
		ProjectID: "project-1",
		ImageTag:  "v1",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateActive,
		ReplacesDeploymentID: sql.NullString{
			String: "deploy-0",
			Valid:  true,
		},
	})

	createTestDeployment(t, repo, repository.Deployment{
		ID:        "deploy-2",
		ProjectID: "project-1",
		ImageTag:  "v2",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateActive,
		ReplacesDeploymentID: sql.NullString{
			String: "deploy-1",
			Valid:  true,
		},
	})

	createTestDeployment(t, repo, repository.Deployment{
		ID:        "deploy-3",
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

	failed, err := repo.FindByID(ctx, "deploy-0")
	if err != nil {
		t.Fatalf("find deploy-0: %v", err)
	}

	if failed.CreatedAt != "2026-01-01 00:00:00" ||
		!failed.ErrorMessage.Valid ||
		failed.ErrorMessage.String != "pull failed" ||
		!failed.StartedAt.Valid ||
		failed.StartedAt.String != "2026-01-01 00:00:01" ||
		!failed.FinishedAt.Valid ||
		failed.FinishedAt.String != "2026-01-01 00:00:05" ||
		failed.StateVersion != 0 {
		t.Errorf("deploy-0 fields mismatch: %+v", failed)
	}

	got, err := repo.FindByID(ctx, "deploy-3")
	if err != nil {
		t.Fatalf("find deploy-3: %v", err)
	}

	if got.ProjectID != "project-1" ||
		got.ImageTag != "v1" ||
		got.Kind != deployment.KindRollback ||
		got.State != deployment.StateQueued ||
		got.StateVersion != 0 {
		t.Errorf("deploy-3 fields mismatch: %+v", got)
	}

	if !got.ReplacesDeploymentID.Valid ||
		got.ReplacesDeploymentID.String != "deploy-2" {
		t.Errorf(
			"deploy-3 replaces = %+v, want deploy-2",
			got.ReplacesDeploymentID,
		)
	}

	if !got.RollbackTargetDeploymentID.Valid ||
		got.RollbackTargetDeploymentID.String != "deploy-1" {
		t.Errorf(
			"deploy-3 rollback target = %+v, want deploy-1",
			got.RollbackTargetDeploymentID,
		)
	}

	if got.CreatedAt == "" {
		t.Error("deploy-3 created_at is empty")
	}

	if got.StartedAt.Valid || got.FinishedAt.Valid {
		t.Errorf("deploy-3 unexpected timestamps: %+v", got)
	}

	if _, err := repo.FindByID(ctx, "missing"); !errors.Is(
		err,
		sql.ErrNoRows,
	) {
		t.Errorf("find missing deployment: got %v, want sql.ErrNoRows", err)
	}

	history, err := repo.ListByProjectID(ctx, "project-1")
	if err != nil {
		t.Fatalf("list deployment history: %v", err)
	}

	if len(history) != 4 {
		t.Fatalf("history length = %d, want 4", len(history))
	}

	if history[0].ID != "deploy-3" ||
		history[1].ID != "deploy-2" ||
		history[2].ID != "deploy-1" ||
		history[3].ID != "deploy-0" {
		t.Errorf(
			"unexpected history order: %s, %s, %s, %s",
			history[0].ID,
			history[1].ID,
			history[2].ID,
			history[3].ID,
		)
	}

	empty, err := repo.ListByProjectID(ctx, "other-project")
	if err != nil {
		t.Fatalf("list other project history: %v", err)
	}

	if len(empty) != 0 {
		t.Errorf("other project history length = %d, want 0", len(empty))
	}

	if _, err := repo.FindByID(ctx, "deploy-0"); err != nil {
		t.Fatalf("find deployment after list: %v", err)
	}
}

func TestDeploymentCreateRelationshipIntegrity(t *testing.T) {
	db := setupDatabase(t)
	ctx := context.Background()

	createTestNode(t, db, "node-1")
	createTestProject(t, db, "project-1", "node-1", "app-1")
	createTestProject(t, db, "project-2", "node-1", "app-2")

	repo := repository.NewDeploymentRepository(db)

	createTestDeployment(t, repo, repository.Deployment{
		ID:        "deploy-base",
		ProjectID: "project-1",
		ImageTag:  "v1",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateActive,
	})

	createTestDeployment(t, repo, repository.Deployment{
		ID:        "deploy-other",
		ProjectID: "project-2",
		ImageTag:  "v1",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateActive,
	})

	assertNotFound := func(t *testing.T, id string) {
		t.Helper()

		if _, err := repo.FindByID(ctx, id); !errors.Is(err, sql.ErrNoRows) {
			t.Errorf("find rejected deployment %q: got %v, want sql.ErrNoRows", id, err)
		}
	}

	t.Run("cross-project replaces rejected", func(t *testing.T) {
		err := repo.Create(ctx, repository.Deployment{
			ID:        "deploy-cross-replaces",
			ProjectID: "project-1",
			ImageTag:  "v2",
			Kind:      deployment.KindDeploy,
			State:     deployment.StateQueued,
			ReplacesDeploymentID: sql.NullString{
				String: "deploy-other",
				Valid:  true,
			},
		})
		if err == nil {
			t.Fatal("expected cross-project replaces error")
		}

		if !errors.Is(err, repository.ErrCrossProjectDeployment) {
			t.Errorf(
				"cross-project replaces: got %v, want ErrCrossProjectDeployment",
				err,
			)
		}

		var crossErr *repository.CrossProjectDeploymentError

		if !errors.As(err, &crossErr) {
			t.Fatalf("expected CrossProjectDeploymentError, got %T", err)
		}

		if crossErr.Field != "replaces_deployment_id" ||
			crossErr.DeploymentID != "deploy-other" ||
			crossErr.ProjectID != "project-1" {
			t.Errorf("unexpected cross-project replaces error: %+v", crossErr)
		}

		if !strings.Contains(err.Error(), "replaces_deployment_id") ||
			!strings.Contains(err.Error(), "deploy-other") {
			t.Errorf("error lacks field/reference context: %v", err)
		}

		assertNotFound(t, "deploy-cross-replaces")
	})

	t.Run("cross-project rollback target rejected", func(t *testing.T) {
		err := repo.Create(ctx, repository.Deployment{
			ID:        "deploy-cross-target",
			ProjectID: "project-1",
			ImageTag:  "v1",
			Kind:      deployment.KindRollback,
			State:     deployment.StateQueued,
			ReplacesDeploymentID: sql.NullString{
				String: "deploy-base",
				Valid:  true,
			},
			RollbackTargetDeploymentID: sql.NullString{
				String: "deploy-other",
				Valid:  true,
			},
		})
		if err == nil {
			t.Fatal("expected cross-project rollback target error")
		}

		if !errors.Is(err, repository.ErrCrossProjectDeployment) {
			t.Errorf(
				"cross-project target: got %v, want ErrCrossProjectDeployment",
				err,
			)
		}

		var crossErr *repository.CrossProjectDeploymentError

		if !errors.As(err, &crossErr) {
			t.Fatalf("expected CrossProjectDeploymentError, got %T", err)
		}

		if crossErr.Field != "rollback_target_deployment_id" ||
			crossErr.DeploymentID != "deploy-other" ||
			crossErr.ProjectID != "project-1" {
			t.Errorf("unexpected cross-project target error: %+v", crossErr)
		}

		if !strings.Contains(err.Error(), "rollback_target_deployment_id") ||
			!strings.Contains(err.Error(), "deploy-other") {
			t.Errorf("error lacks field/reference context: %v", err)
		}

		assertNotFound(t, "deploy-cross-target")
	})

	t.Run("missing predecessor rejected", func(t *testing.T) {
		err := repo.Create(ctx, repository.Deployment{
			ID:        "deploy-missing-predecessor",
			ProjectID: "project-1",
			ImageTag:  "v2",
			Kind:      deployment.KindDeploy,
			State:     deployment.StateQueued,
			ReplacesDeploymentID: sql.NullString{
				String: "missing-predecessor",
				Valid:  true,
			},
		})
		if err == nil {
			t.Fatal("expected missing predecessor error")
		}

		if !errors.Is(err, repository.ErrDeploymentNotFound) ||
			!errors.Is(err, sql.ErrNoRows) {
			t.Errorf(
				"missing predecessor: got %v, want ErrDeploymentNotFound/sql.ErrNoRows",
				err,
			)
		}

		var missingErr *repository.MissingDeploymentReferenceError

		if !errors.As(err, &missingErr) {
			t.Fatalf("expected MissingDeploymentReferenceError, got %T", err)
		}

		if missingErr.Field != "replaces_deployment_id" ||
			missingErr.DeploymentID != "missing-predecessor" {
			t.Errorf("unexpected missing predecessor error: %+v", missingErr)
		}

		if !strings.Contains(err.Error(), "replaces_deployment_id") ||
			!strings.Contains(err.Error(), "missing-predecessor") {
			t.Errorf("error lacks field/reference context: %v", err)
		}

		assertNotFound(t, "deploy-missing-predecessor")
	})

	t.Run("missing rollback target rejected", func(t *testing.T) {
		err := repo.Create(ctx, repository.Deployment{
			ID:        "deploy-missing-target",
			ProjectID: "project-1",
			ImageTag:  "v1",
			Kind:      deployment.KindRollback,
			State:     deployment.StateQueued,
			ReplacesDeploymentID: sql.NullString{
				String: "deploy-base",
				Valid:  true,
			},
			RollbackTargetDeploymentID: sql.NullString{
				String: "missing-target",
				Valid:  true,
			},
		})
		if err == nil {
			t.Fatal("expected missing rollback target error")
		}

		if !errors.Is(err, repository.ErrDeploymentNotFound) ||
			!errors.Is(err, sql.ErrNoRows) {
			t.Errorf(
				"missing rollback target: got %v, want ErrDeploymentNotFound/sql.ErrNoRows",
				err,
			)
		}

		var missingErr *repository.MissingDeploymentReferenceError

		if !errors.As(err, &missingErr) {
			t.Fatalf("expected MissingDeploymentReferenceError, got %T", err)
		}

		if missingErr.Field != "rollback_target_deployment_id" ||
			missingErr.DeploymentID != "missing-target" {
			t.Errorf("unexpected missing target error: %+v", missingErr)
		}

		if !strings.Contains(err.Error(), "rollback_target_deployment_id") ||
			!strings.Contains(err.Error(), "missing-target") {
			t.Errorf("error lacks field/reference context: %v", err)
		}

		assertNotFound(t, "deploy-missing-target")
	})

	t.Run("same-project relationships accepted", func(t *testing.T) {
		createTestDeployment(t, repo, repository.Deployment{
			ID:        "deploy-successor",
			ProjectID: "project-1",
			ImageTag:  "v2",
			Kind:      deployment.KindDeploy,
			State:     deployment.StateActive,
			ReplacesDeploymentID: sql.NullString{
				String: "deploy-base",
				Valid:  true,
			},
		})

		createTestDeployment(t, repo, repository.Deployment{
			ID:        "deploy-valid-rollback",
			ProjectID: "project-1",
			ImageTag:  "v1",
			Kind:      deployment.KindRollback,
			State:     deployment.StateQueued,
			ReplacesDeploymentID: sql.NullString{
				String: "deploy-successor",
				Valid:  true,
			},
			RollbackTargetDeploymentID: sql.NullString{
				String: "deploy-base",
				Valid:  true,
			},
		})

		successor, err := repo.FindByID(ctx, "deploy-successor")
		if err != nil {
			t.Fatalf("find deploy-successor: %v", err)
		}

		if !successor.ReplacesDeploymentID.Valid ||
			successor.ReplacesDeploymentID.String != "deploy-base" {
			t.Errorf(
				"successor replaces = %+v, want deploy-base",
				successor.ReplacesDeploymentID,
			)
		}

		rollback, err := repo.FindByID(ctx, "deploy-valid-rollback")
		if err != nil {
			t.Fatalf("find deploy-valid-rollback: %v", err)
		}

		if rollback.Kind != deployment.KindRollback ||
			!rollback.ReplacesDeploymentID.Valid ||
			rollback.ReplacesDeploymentID.String != "deploy-successor" ||
			!rollback.RollbackTargetDeploymentID.Valid ||
			rollback.RollbackTargetDeploymentID.String != "deploy-base" {
			t.Errorf("valid rollback relationships mismatch: %+v", rollback)
		}
	})
}

func TestDeploymentCreateRelationshipValidationIsAtomic(t *testing.T) {
	db := setupDatabase(t)
	ctx := context.Background()

	createTestNode(t, db, "node-1")
	createTestProject(t, db, "project-1", "node-1", "app-1")
	createTestProject(t, db, "project-2", "node-1", "app-2")

	repo := repository.NewDeploymentRepository(db)

	createTestDeployment(t, repo, repository.Deployment{
		ID:        "deploy-base",
		ProjectID: "project-1",
		ImageTag:  "v1",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateActive,
	})

	createTestDeployment(t, repo, repository.Deployment{
		ID:        "deploy-other",
		ProjectID: "project-2",
		ImageTag:  "v1",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateActive,
	})

	countDeployments := func() int {
		t.Helper()

		var count int

		if err := db.QueryRowContext(
			ctx,
			`SELECT COUNT(*) FROM deployments`,
		).Scan(&count); err != nil {
			t.Fatalf("count deployments: %v", err)
		}

		return count
	}

	before := countDeployments()

	err := repo.Create(ctx, repository.Deployment{
		ID:        "deploy-atomic-failed",
		ProjectID: "project-1",
		ImageTag:  "v2",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateQueued,
		ReplacesDeploymentID: sql.NullString{
			String: "deploy-other",
			Valid:  true,
		},
	})
	if !errors.Is(err, repository.ErrCrossProjectDeployment) {
		t.Fatalf(
			"atomic failed create: got %v, want ErrCrossProjectDeployment",
			err,
		)
	}

	if got := countDeployments(); got != before {
		t.Errorf(
			"deployment count after rejected create = %d, want %d",
			got,
			before,
		)
	}

	if _, err := repo.FindByID(
		ctx,
		"deploy-atomic-failed",
	); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("rejected deployment exists: got %v, want sql.ErrNoRows", err)
	}

	// WithTx reuses the caller transaction for both relationship
	// validation and insertion. Rolling back the caller transaction
	// removes a valid write when a later validation fails.
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin transaction: %v", err)
	}

	txRepo := repo.WithTx(tx)

	if err := txRepo.Create(ctx, repository.Deployment{
		ID:        "deploy-tx-valid",
		ProjectID: "project-1",
		ImageTag:  "v2",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateQueued,
		ReplacesDeploymentID: sql.NullString{
			String: "deploy-base",
			Valid:  true,
		},
	}); err != nil {
		tx.Rollback()
		t.Fatalf("create valid deployment inside transaction: %v", err)
	}

	err = txRepo.Create(ctx, repository.Deployment{
		ID:        "deploy-tx-invalid",
		ProjectID: "project-1",
		ImageTag:  "v1",
		Kind:      deployment.KindRollback,
		State:     deployment.StateQueued,
		ReplacesDeploymentID: sql.NullString{
			String: "deploy-tx-valid",
			Valid:  true,
		},
		RollbackTargetDeploymentID: sql.NullString{
			String: "deploy-other",
			Valid:  true,
		},
	})
	if !errors.Is(err, repository.ErrCrossProjectDeployment) {
		tx.Rollback()
		t.Fatalf(
			"in-transaction invalid create: got %v, want ErrCrossProjectDeployment",
			err,
		)
	}

	var crossErr *repository.CrossProjectDeploymentError

	if !errors.As(err, &crossErr) ||
		crossErr.Field != "rollback_target_deployment_id" {
		tx.Rollback()
		t.Fatalf("unexpected in-transaction relationship error: %v", err)
	}

	if _, err := txRepo.FindByID(ctx, "deploy-tx-valid"); err != nil {
		tx.Rollback()
		t.Fatalf("find in-transaction deployment: %v", err)
	}

	if err := tx.Rollback(); err != nil {
		t.Fatalf("rollback transaction: %v", err)
	}

	if _, err := repo.FindByID(
		ctx,
		"deploy-tx-valid",
	); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf(
			"rolled-back transaction deployment exists: got %v, want sql.ErrNoRows",
			err,
		)
	}

	if got := countDeployments(); got != before {
		t.Errorf(
			"deployment count after transaction rollback = %d, want %d",
			got,
			before,
		)
	}
}

func TestDeploymentServiceValidation(t *testing.T) {
	db := setupDatabase(t)
	ctx := context.Background()

	createTestNode(t, db, "node-1")
	createTestProject(t, db, "project-1", "node-1", "app-1")

	repo := repository.NewDeploymentRepository(db)
	svc := service.NewDeploymentService(repo)

	base := repository.Deployment{
		ID:        "deploy-1",
		ProjectID: "project-1",
		ImageTag:  "v1",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateQueued,
	}

	invalidState := base
	invalidState.State = deployment.State("pending")

	if err := svc.Create(ctx, invalidState); !errors.Is(
		err,
		deployment.ErrUnknownState,
	) {
		t.Errorf("create with pending state: got %v, want ErrUnknownState", err)
	}

	invalidKind := base
	invalidKind.Kind = deployment.Kind("release")

	if err := svc.Create(ctx, invalidKind); !errors.Is(
		err,
		deployment.ErrUnknownKind,
	) {
		t.Errorf("create with release kind: got %v, want ErrUnknownKind", err)
	}

	emptyState := base
	emptyState.State = ""

	if err := svc.Create(ctx, emptyState); !errors.Is(
		err,
		service.ErrInvalidDeploymentState,
	) {
		t.Errorf(
			"create with empty state: got %v, want ErrInvalidDeploymentState",
			err,
		)
	}

	defaultKind := base
	defaultKind.Kind = ""

	if err := svc.Create(ctx, defaultKind); err != nil {
		t.Fatalf("create with default kind: %v", err)
	}

	stored, err := svc.FindByID(ctx, "deploy-1")
	if err != nil {
		t.Fatalf("find created deployment: %v", err)
	}

	if stored.Kind != deployment.KindDeploy {
		t.Errorf("default kind = %q, want deploy", stored.Kind)
	}

	if _, _, err := svc.UpdateState(
		ctx,
		"deploy-1",
		deployment.StateActive,
		deployment.SourceAgent,
		0,
	); !errors.Is(err, deployment.ErrInvalidTransition) {
		t.Errorf(
			"invalid service transition: got %v, want ErrInvalidTransition",
			err,
		)
	}

	updated, result, err := svc.UpdateState(
		ctx,
		"deploy-1",
		deployment.StatePulling,
		deployment.SourceAgent,
		0,
	)
	if err != nil {
		t.Fatalf("valid service transition: %v", err)
	}

	if !result.Changed ||
		result.Version != 1 ||
		updated.State != deployment.StatePulling ||
		updated.StateVersion != 1 {
		t.Errorf("unexpected service transition result: %+v %+v", updated, result)
	}
}

func TestDeploymentStateTransitionsAndVersions(t *testing.T) {
	db := setupDatabase(t)
	ctx := context.Background()

	createTestNode(t, db, "node-1")
	createTestProject(t, db, "project-1", "node-1", "app-1")

	repo := repository.NewDeploymentRepository(db)

	createTestDeployment(t, repo, repository.Deployment{
		ID:        "deploy-1",
		ProjectID: "project-1",
		ImageTag:  "v1",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateQueued,
	})

	steps := []struct {
		next   deployment.State
		source deployment.Source
	}{
		{deployment.StatePulling, deployment.SourceAgent},
		{deployment.StateStarting, deployment.SourceAgent},
		{deployment.StateHealthcheck, deployment.SourceAgent},
		{deployment.StateActive, deployment.SourceAgent},
	}

	for i, step := range steps {
		record, result, err := repo.UpdateState(
			ctx,
			"deploy-1",
			step.next,
			step.source,
			uint64(i),
		)
		if err != nil {
			t.Fatalf("transition %d to %s: %v", i, step.next, err)
		}

		if !result.Changed ||
			result.Version != uint64(i+1) ||
			result.State != step.next ||
			record.State != step.next ||
			record.StateVersion != uint64(i+1) {
			t.Errorf(
				"transition %d result mismatch: record=%+v result=%+v",
				i,
				record,
				result,
			)
		}

		if step.next == deployment.StatePulling &&
			!record.StartedAt.Valid {
			t.Error("started_at was not set entering pulling")
		}

		if step.next != deployment.StatePulling &&
			!record.StartedAt.Valid {
			t.Error("started_at was lost after pulling")
		}

		if step.next == deployment.StateActive &&
			!record.FinishedAt.Valid {
			t.Error("finished_at was not set entering active")
		}
	}

	active, err := repo.FindByID(ctx, "deploy-1")
	if err != nil {
		t.Fatalf("find active deployment: %v", err)
	}

	if active.State != deployment.StateActive ||
		active.StateVersion != 4 {
		t.Errorf("unexpected active deployment: %+v", active)
	}

	same, result, err := repo.UpdateState(
		ctx,
		"deploy-1",
		deployment.StateActive,
		deployment.SourceAgent,
		4,
	)
	if err != nil {
		t.Fatalf("same-state active retry: %v", err)
	}

	if result.Changed ||
		result.Version != 4 ||
		result.From != deployment.StateActive ||
		result.State != deployment.StateActive ||
		same.StateVersion != 4 {
		t.Errorf("unexpected same-state result: %+v %+v", same, result)
	}

	if _, _, err := repo.UpdateState(
		ctx,
		"deploy-1",
		deployment.StateQueued,
		deployment.SourceAgent,
		4,
	); !errors.Is(err, deployment.ErrInvalidTransition) {
		t.Errorf("active -> queued: got %v, want ErrInvalidTransition", err)
	}

	if _, _, err := repo.UpdateState(
		ctx,
		"deploy-1",
		deployment.StateRolledBack,
		deployment.SourceAgent,
		4,
	); !errors.Is(err, deployment.ErrServerControlledTransition) {
		t.Errorf(
			"agent rollback: got %v, want ErrServerControlledTransition",
			err,
		)
	}

	rolledBack, result, err := repo.UpdateState(
		ctx,
		"deploy-1",
		deployment.StateRolledBack,
		deployment.SourceServer,
		4,
	)
	if err != nil {
		t.Fatalf("server rollback transition: %v", err)
	}

	if !result.Changed ||
		result.Version != 5 ||
		rolledBack.State != deployment.StateRolledBack ||
		rolledBack.StateVersion != 5 {
		t.Errorf("unexpected rollback result: %+v %+v", rolledBack, result)
	}

	if _, _, err := repo.UpdateState(
		ctx,
		"deploy-1",
		deployment.StateFailed,
		deployment.SourceAgent,
		5,
	); !errors.Is(err, deployment.ErrTerminalState) {
		t.Errorf("rolled_back -> failed: got %v, want ErrTerminalState", err)
	}

	same, result, err = repo.UpdateState(
		ctx,
		"deploy-1",
		deployment.StateRolledBack,
		deployment.SourceServer,
		5,
	)
	if err != nil {
		t.Fatalf("same-state terminal retry: %v", err)
	}

	if result.Changed || same.StateVersion != 5 {
		t.Errorf("terminal same-state changed: %+v %+v", same, result)
	}

	createTestDeployment(t, repo, repository.Deployment{
		ID:        "deploy-2",
		ProjectID: "project-1",
		ImageTag:  "v2",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateQueued,
	})

	failed, result, err := repo.UpdateState(
		ctx,
		"deploy-2",
		deployment.StateFailed,
		deployment.SourceAgent,
		0,
	)
	if err != nil {
		t.Fatalf("queued -> failed: %v", err)
	}

	if !result.Changed ||
		failed.State != deployment.StateFailed ||
		failed.StateVersion != 1 ||
		!failed.FinishedAt.Valid {
		t.Errorf("unexpected failed deployment: %+v %+v", failed, result)
	}
}

func TestDeploymentRollbackPreservesFinishedAt(t *testing.T) {
	db := setupDatabase(t)
	ctx := context.Background()

	createTestNode(t, db, "node-1")
	createTestProject(t, db, "project-1", "node-1", "app-1")

	repo := repository.NewDeploymentRepository(db)

	const (
		startedAt  = "2026-01-01 00:00:01"
		finishedAt = "2026-01-01 00:00:05"
	)

	createTestDeployment(t, repo, repository.Deployment{
		ID:        "deploy-final",
		ProjectID: "project-1",
		ImageTag:  "v2",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateActive,
		StartedAt: sql.NullString{
			String: startedAt,
			Valid:  true,
		},
		FinishedAt: sql.NullString{
			String: finishedAt,
			Valid:  true,
		},
	})

	rolledBack, result, err := repo.UpdateState(
		ctx,
		"deploy-final",
		deployment.StateRolledBack,
		deployment.SourceServer,
		0,
	)
	if err != nil {
		t.Fatalf("active -> rolled_back: %v", err)
	}

	if !result.Changed ||
		result.Version != 1 ||
		rolledBack.State != deployment.StateRolledBack ||
		rolledBack.StateVersion != 1 {
		t.Errorf(
			"unexpected rollback result: record=%+v result=%+v",
			rolledBack,
			result,
		)
	}

	if !rolledBack.StartedAt.Valid ||
		rolledBack.StartedAt.String != startedAt {
		t.Errorf(
			"started_at = %+v, want %q",
			rolledBack.StartedAt,
			startedAt,
		)
	}

	if !rolledBack.FinishedAt.Valid ||
		rolledBack.FinishedAt.String != finishedAt {
		t.Errorf(
			"finished_at after active -> rolled_back = %+v, want preserved %q",
			rolledBack.FinishedAt,
			finishedAt,
		)
	}

	stored, err := repo.FindByID(ctx, "deploy-final")
	if err != nil {
		t.Fatalf("find rolled_back deployment: %v", err)
	}

	if stored.State != deployment.StateRolledBack ||
		!stored.FinishedAt.Valid ||
		stored.FinishedAt.String != finishedAt {
		t.Errorf(
			"stored deployment did not preserve finished_at: %+v",
			stored,
		)
	}

	// active -> rolled_back must not fabricate an original completion
	// timestamp when finished_at was NULL; rollback cutover time belongs
	// to future deployment events.
	createTestDeployment(t, repo, repository.Deployment{
		ID:        "deploy-active-no-finished",
		ProjectID: "project-1",
		ImageTag:  "v3",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateActive,
	})

	withoutFinished, _, err := repo.UpdateState(
		ctx,
		"deploy-active-no-finished",
		deployment.StateRolledBack,
		deployment.SourceServer,
		0,
	)
	if err != nil {
		t.Fatalf("active without finished_at -> rolled_back: %v", err)
	}

	if withoutFinished.FinishedAt.Valid {
		t.Errorf(
			"active -> rolled_back fabricated finished_at %q",
			withoutFinished.FinishedAt.String,
		)
	}
}

func TestDeploymentStaleVersionConflict(t *testing.T) {
	db := setupDatabase(t)
	ctx := context.Background()

	createTestNode(t, db, "node-1")
	createTestProject(t, db, "project-1", "node-1", "app-1")

	repo := repository.NewDeploymentRepository(db)

	createTestDeployment(t, repo, repository.Deployment{
		ID:        "deploy-1",
		ProjectID: "project-1",
		ImageTag:  "v1",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateQueued,
	})

	_, _, err := repo.UpdateState(
		ctx,
		"deploy-1",
		deployment.StatePulling,
		deployment.SourceAgent,
		99,
	)
	if !errors.Is(err, deployment.ErrVersionConflict) {
		t.Fatalf("expected ErrVersionConflict, got %v", err)
	}

	var conflict *deployment.VersionConflictError

	if !errors.As(err, &conflict) {
		t.Fatalf("expected VersionConflictError, got %T", err)
	}

	if conflict.Expected != 99 || conflict.Actual != 0 {
		t.Errorf(
			"conflict expected/actual = %d/%d, want 99/0",
			conflict.Expected,
			conflict.Actual,
		)
	}

	current, err := repo.FindByID(ctx, "deploy-1")
	if err != nil {
		t.Fatalf("find after conflict: %v", err)
	}

	if current.State != deployment.StateQueued ||
		current.StateVersion != 0 {
		t.Errorf("state changed after conflict: %+v", current)
	}

	if _, _, err := repo.UpdateState(
		ctx,
		"deploy-1",
		deployment.StatePulling,
		deployment.SourceAgent,
		0,
	); err != nil {
		t.Fatalf("valid update: %v", err)
	}

	_, _, err = repo.UpdateState(
		ctx,
		"deploy-1",
		deployment.StateStarting,
		deployment.SourceAgent,
		0,
	)
	if !errors.Is(err, deployment.ErrVersionConflict) {
		t.Fatalf("expected stale version conflict, got %v", err)
	}

	if !errors.As(err, &conflict) {
		t.Fatalf("expected VersionConflictError, got %T", err)
	}

	if conflict.Expected != 0 || conflict.Actual != 1 {
		t.Errorf(
			"conflict expected/actual = %d/%d, want 0/1",
			conflict.Expected,
			conflict.Actual,
		)
	}

	current, err = repo.FindByID(ctx, "deploy-1")
	if err != nil {
		t.Fatalf("find after stale starting: %v", err)
	}

	if current.State != deployment.StatePulling ||
		current.StateVersion != 1 {
		t.Errorf("state changed after stale update: %+v", current)
	}

	_, _, err = repo.UpdateState(
		ctx,
		"deploy-1",
		deployment.StatePulling,
		deployment.SourceAgent,
		0,
	)
	if !errors.Is(err, deployment.ErrVersionConflict) {
		t.Errorf(
			"stale same-state retry: got %v, want ErrVersionConflict",
			err,
		)
	}

	_, _, err = repo.UpdateState(
		ctx,
		"missing",
		deployment.StatePulling,
		deployment.SourceAgent,
		0,
	)
	if !errors.Is(err, repository.ErrDeploymentNotFound) {
		t.Errorf("missing update: got %v, want ErrDeploymentNotFound", err)
	}

	if !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("missing update also must match sql.ErrNoRows: %v", err)
	}

	_, _, err = repo.UpdateState(
		ctx,
		"deploy-1",
		deployment.State("bogus"),
		deployment.SourceAgent,
		1,
	)
	if !errors.Is(err, deployment.ErrUnknownState) {
		t.Errorf("unknown next state: got %v, want ErrUnknownState", err)
	}

	_, _, err = repo.UpdateState(
		ctx,
		"deploy-1",
		deployment.StateStarting,
		deployment.Source("http"),
		1,
	)
	if !errors.Is(err, deployment.ErrInvalidSource) {
		t.Errorf("invalid source: got %v, want ErrInvalidSource", err)
	}
}

func TestDeploymentConcurrentStateUpdates(t *testing.T) {
	db := setupDatabase(t)
	ctx := context.Background()

	createTestNode(t, db, "node-1")
	createTestProject(t, db, "project-1", "node-1", "app-1")

	repo := repository.NewDeploymentRepository(db)

	createTestDeployment(t, repo, repository.Deployment{
		ID:        "deploy-1",
		ProjectID: "project-1",
		ImageTag:  "v1",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateQueued,
	})

	const workers = 12

	var wg sync.WaitGroup
	var success atomic.Int32
	var conflicts atomic.Int32

	unexpected := make(chan error, workers)
	start := make(chan struct{})

	for i := 0; i < workers; i++ {
		wg.Add(1)

		go func() {
			defer wg.Done()

			<-start

			_, result, err := repo.UpdateState(
				ctx,
				"deploy-1",
				deployment.StatePulling,
				deployment.SourceAgent,
				0,
			)

			switch {
			case err == nil:
				if !result.Changed || result.Version != 1 {
					unexpected <- fmt.Errorf(
						"unexpected success result: %+v",
						result,
					)

					return
				}

				success.Add(1)

			case errors.Is(err, deployment.ErrVersionConflict):
				conflicts.Add(1)

			default:
				unexpected <- err
			}
		}()
	}

	close(start)
	wg.Wait()
	close(unexpected)

	for err := range unexpected {
		t.Errorf("unexpected concurrent error: %v", err)
	}

	if got := success.Load(); got != 1 {
		t.Errorf("expected 1 successful update, got %d", got)
	}

	if got := conflicts.Load(); got != workers-1 {
		t.Errorf(
			"expected %d version conflicts, got %d",
			workers-1,
			got,
		)
	}

	current, err := repo.FindByID(ctx, "deploy-1")
	if err != nil {
		t.Fatalf("find after concurrent updates: %v", err)
	}

	if current.State != deployment.StatePulling ||
		current.StateVersion != 1 {
		t.Errorf("unexpected state after concurrent updates: %+v", current)
	}
}

func TestDeploymentOneInProgressPerProject(t *testing.T) {
	db := setupDatabase(t)
	ctx := context.Background()

	createTestNode(t, db, "node-1")
	createTestProject(t, db, "project-1", "node-1", "app-1")
	createTestProject(t, db, "project-2", "node-1", "app-2")

	repo := repository.NewDeploymentRepository(db)

	createTestDeployment(t, repo, repository.Deployment{
		ID:        "deploy-queued",
		ProjectID: "project-1",
		ImageTag:  "v1",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateQueued,
	})

	for _, record := range []repository.Deployment{
		{
			ID:        "deploy-pulling",
			ProjectID: "project-1",
			ImageTag:  "v2",
			Kind:      deployment.KindDeploy,
			State:     deployment.StatePulling,
		},
		{
			ID:        "deploy-starting",
			ProjectID: "project-1",
			ImageTag:  "v2",
			Kind:      deployment.KindDeploy,
			State:     deployment.StateStarting,
		},
		{
			ID:        "deploy-healthcheck",
			ProjectID: "project-1",
			ImageTag:  "v2",
			Kind:      deployment.KindDeploy,
			State:     deployment.StateHealthcheck,
		},
	} {
		if err := repo.Create(ctx, record); err == nil {
			t.Errorf(
				"expected in-progress constraint error for %s",
				record.ID,
			)
		}
	}

	// Historical terminal and active deployments are not in-progress,
	// so they must not be blocked by the partial unique index.
	createTestDeployment(t, repo, repository.Deployment{
		ID:        "deploy-active",
		ProjectID: "project-1",
		ImageTag:  "v1",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateActive,
	})

	createTestDeployment(t, repo, repository.Deployment{
		ID:        "deploy-failed",
		ProjectID: "project-1",
		ImageTag:  "v0",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateFailed,
	})

	// Another project has its own in-progress slot.
	createTestDeployment(t, repo, repository.Deployment{
		ID:        "deploy-project-2",
		ProjectID: "project-2",
		ImageTag:  "v1",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateQueued,
	})

	if _, _, err := repo.UpdateState(
		ctx,
		"deploy-queued",
		deployment.StateFailed,
		deployment.SourceAgent,
		0,
	); err != nil {
		t.Fatalf("fail in-progress deployment: %v", err)
	}

	createTestDeployment(t, repo, repository.Deployment{
		ID:        "deploy-next",
		ProjectID: "project-1",
		ImageTag:  "v3",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateQueued,
	})

	if err := repo.Create(ctx, repository.Deployment{
		ID:        "deploy-second-in-progress",
		ProjectID: "project-1",
		ImageTag:  "v4",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateStarting,
	}); err == nil {
		t.Error("expected second in-progress deployment to be rejected")
	}

	history, err := repo.ListByProjectID(ctx, "project-1")
	if err != nil {
		t.Fatalf("list project-1 deployments: %v", err)
	}

	if len(history) != 4 {
		t.Errorf("project-1 history length = %d, want 4", len(history))
	}
}

func TestDeploymentHistoricalActiveAndProjectPointer(t *testing.T) {
	db := setupDatabase(t)
	ctx := context.Background()

	createTestNode(t, db, "node-1")
	createTestProject(t, db, "project-1", "node-1", "app-1")
	createTestProject(t, db, "project-2", "node-1", "app-2")

	deployRepo := repository.NewDeploymentRepository(db)
	projectRepo := repository.NewProjectRepository(db)
	deploySvc := service.NewDeploymentService(deployRepo)

	createTestDeployment(t, deployRepo, repository.Deployment{
		ID:        "deploy-1",
		ProjectID: "project-1",
		ImageTag:  "v1",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateActive,
	})

	createTestDeployment(t, deployRepo, repository.Deployment{
		ID:        "deploy-2",
		ProjectID: "project-1",
		ImageTag:  "v2",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateActive,
		ReplacesDeploymentID: sql.NullString{
			String: "deploy-1",
			Valid:  true,
		},
	})

	createTestDeployment(t, deployRepo, repository.Deployment{
		ID:        "deploy-rollback",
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

	createTestDeployment(t, deployRepo, repository.Deployment{
		ID:        "deploy-other",
		ProjectID: "project-2",
		ImageTag:  "v1",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateActive,
	})

	if err := deployRepo.SetActiveDeployment(
		ctx,
		"project-1",
		"deploy-1",
	); err != nil {
		t.Fatalf("set initial active deployment: %v", err)
	}

	current, err := deployRepo.FindActiveByProjectID(ctx, "project-1")
	if err != nil {
		t.Fatalf("find initial active deployment: %v", err)
	}

	if current.ID != "deploy-1" {
		t.Errorf("initial active deployment = %s, want deploy-1", current.ID)
	}

	if err := deploySvc.SetActiveDeployment(
		ctx,
		"project-1",
		"deploy-2",
	); err != nil {
		t.Fatalf("set current active deployment: %v", err)
	}

	current, err = deployRepo.FindActiveByProjectID(ctx, "project-1")
	if err != nil {
		t.Fatalf("find current active deployment: %v", err)
	}

	if current.ID != "deploy-2" {
		t.Errorf("current active deployment = %s, want deploy-2", current.ID)
	}

	historical, err := deployRepo.FindByID(ctx, "deploy-1")
	if err != nil {
		t.Fatalf("find historical active deployment: %v", err)
	}

	if historical.State != deployment.StateActive {
		t.Errorf(
			"historical deployment state = %q, want active",
			historical.State,
		)
	}

	project, err := projectRepo.FindByID(ctx, "project-1")
	if err != nil {
		t.Fatalf("find project-1: %v", err)
	}

	if !project.ActiveDeploymentID.Valid ||
		project.ActiveDeploymentID.String != "deploy-2" {
		t.Errorf(
			"project active_deployment_id = %+v, want deploy-2",
			project.ActiveDeploymentID,
		)
	}

	if err := deployRepo.SetActiveDeployment(
		ctx,
		"project-1",
		"deploy-other",
	); !errors.Is(err, repository.ErrCrossProjectDeployment) {
		t.Errorf(
			"cross-project active assignment: got %v, want ErrCrossProjectDeployment",
			err,
		)
	}

	project, err = projectRepo.FindByID(ctx, "project-1")
	if err != nil {
		t.Fatalf("find project after cross-project rejection: %v", err)
	}

	if project.ActiveDeploymentID.String != "deploy-2" {
		t.Errorf(
			"pointer changed after cross-project rejection: %+v",
			project.ActiveDeploymentID,
		)
	}

	if err := deployRepo.SetActiveDeployment(
		ctx,
		"project-1",
		"deploy-rollback",
	); !errors.Is(err, repository.ErrDeploymentNotActive) {
		t.Errorf(
			"non-active deployment assignment: got %v, want ErrDeploymentNotActive",
			err,
		)
	}

	if err := deployRepo.SetActiveDeployment(
		ctx,
		"missing-project",
		"deploy-1",
	); !errors.Is(err, repository.ErrProjectNotFound) {
		t.Errorf(
			"missing project assignment: got %v, want ErrProjectNotFound",
			err,
		)
	}

	if err := deployRepo.SetActiveDeployment(
		ctx,
		"project-1",
		"missing-deployment",
	); !errors.Is(err, repository.ErrDeploymentNotFound) {
		t.Errorf(
			"missing deployment assignment: got %v, want ErrDeploymentNotFound",
			err,
		)
	}

	if err := deployRepo.SetActiveDeployment(
		ctx,
		"",
		"deploy-1",
	); !errors.Is(err, repository.ErrInvalidActiveDeployment) {
		t.Errorf(
			"empty project assignment: got %v, want ErrInvalidActiveDeployment",
			err,
		)
	}

	if err := deployRepo.SetActiveDeployment(
		ctx,
		"project-1",
		"",
	); !errors.Is(err, repository.ErrInvalidActiveDeployment) {
		t.Errorf(
			"empty deployment assignment: got %v, want ErrInvalidActiveDeployment",
			err,
		)
	}

	if _, err := deployRepo.FindActiveByProjectID(
		ctx,
		"project-2",
	); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf(
			"project-2 without pointer: got %v, want sql.ErrNoRows",
			err,
		)
	}

	// A rollback deployment follows the regular state machine before
	// taking over the pointer and marking the replaced deployment.
	nextStates := []deployment.State{
		deployment.StatePulling,
		deployment.StateStarting,
		deployment.StateHealthcheck,
		deployment.StateActive,
	}

	for version, next := range nextStates {
		if _, _, err := deployRepo.UpdateState(
			ctx,
			"deploy-rollback",
			next,
			deployment.SourceAgent,
			uint64(version),
		); err != nil {
			t.Fatalf(
				"rollback deployment transition %s: %v",
				next,
				err,
			)
		}
	}

	if err := deployRepo.SetActiveDeployment(
		ctx,
		"project-1",
		"deploy-rollback",
	); err != nil {
		t.Fatalf("point project to rollback deployment: %v", err)
	}

	if _, _, err := deployRepo.UpdateState(
		ctx,
		"deploy-2",
		deployment.StateRolledBack,
		deployment.SourceServer,
		0,
	); err != nil {
		t.Fatalf("mark source deployment rolled_back: %v", err)
	}

	current, err = deployRepo.FindActiveByProjectID(ctx, "project-1")
	if err != nil {
		t.Fatalf("find rollback active deployment: %v", err)
	}

	if current.ID != "deploy-rollback" {
		t.Errorf(
			"active deployment after rollback = %s, want deploy-rollback",
			current.ID,
		)
	}

	historical, err = deployRepo.FindByID(ctx, "deploy-1")
	if err != nil {
		t.Fatalf("find historical active after rollback: %v", err)
	}

	if historical.State != deployment.StateActive {
		t.Errorf(
			"historical state after rollback = %q, want active",
			historical.State,
		)
	}

	replaced, err := deployRepo.FindByID(ctx, "deploy-2")
	if err != nil {
		t.Fatalf("find replaced deployment: %v", err)
	}

	if replaced.State != deployment.StateRolledBack ||
		replaced.StateVersion != 1 {
		t.Errorf("replaced deployment = %+v", replaced)
	}

	if err := deployRepo.SetActiveDeployment(
		ctx,
		"project-2",
		"deploy-other",
	); err != nil {
		t.Fatalf("set project-2 active deployment: %v", err)
	}

	current, err = deployRepo.FindActiveByProjectID(ctx, "project-2")
	if err != nil {
		t.Fatalf("find project-2 active deployment: %v", err)
	}

	if current.ID != "deploy-other" {
		t.Errorf("project-2 active = %s, want deploy-other", current.ID)
	}
}

func TestDeploymentTransactionBoundaries(t *testing.T) {
	db := setupDatabase(t)
	ctx := context.Background()

	createTestNode(t, db, "node-1")
	createTestProject(t, db, "project-1", "node-1", "app-1")

	deployRepo := repository.NewDeploymentRepository(db)
	projectRepo := repository.NewProjectRepository(db)

	createTestDeployment(t, deployRepo, repository.Deployment{
		ID:        "deploy-base",
		ProjectID: "project-1",
		ImageTag:  "v1",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateActive,
	})

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin rollback transaction: %v", err)
	}

	txDeploy := deployRepo.WithTx(tx)

	createTestDeployment(t, txDeploy, repository.Deployment{
		ID:        "deploy-rolled-back",
		ProjectID: "project-1",
		ImageTag:  "v2",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateQueued,
	})

	updated, result, err := txDeploy.UpdateState(
		ctx,
		"deploy-rolled-back",
		deployment.StatePulling,
		deployment.SourceAgent,
		0,
	)
	if err != nil {
		tx.Rollback()
		t.Fatalf("update state inside transaction: %v", err)
	}

	if !result.Changed || updated.StateVersion != 1 {
		tx.Rollback()
		t.Fatalf("unexpected in-transaction update: %+v %+v", updated, result)
	}

	if _, err := txDeploy.FindByID(
		ctx,
		"deploy-rolled-back",
	); err != nil {
		tx.Rollback()
		t.Fatalf("find inside transaction: %v", err)
	}

	if err := tx.Rollback(); err != nil {
		t.Fatalf("rollback transaction: %v", err)
	}

	if _, err := deployRepo.FindByID(
		ctx,
		"deploy-rolled-back",
	); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf(
			"rolled-back deployment lookup: got %v, want sql.ErrNoRows",
			err,
		)
	}

	tx, err = db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin commit transaction: %v", err)
	}

	txDeploy = deployRepo.WithTx(tx)
	txProject := projectRepo.WithTx(tx)

	createTestDeployment(t, txDeploy, repository.Deployment{
		ID:        "deploy-committed",
		ProjectID: "project-1",
		ImageTag:  "v3",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateActive,
	})

	if err := txDeploy.SetActiveDeployment(
		ctx,
		"project-1",
		"deploy-committed",
	); err != nil {
		tx.Rollback()
		t.Fatalf("set active deployment inside transaction: %v", err)
	}

	project, err := txProject.FindByID(ctx, "project-1")
	if err != nil {
		tx.Rollback()
		t.Fatalf("find project inside transaction: %v", err)
	}

	if !project.ActiveDeploymentID.Valid ||
		project.ActiveDeploymentID.String != "deploy-committed" {
		tx.Rollback()
		t.Errorf(
			"in-transaction active pointer = %+v, want deploy-committed",
			project.ActiveDeploymentID,
		)
	}

	if err := tx.Commit(); err != nil {
		t.Fatalf("commit transaction: %v", err)
	}

	committed, err := deployRepo.FindByID(ctx, "deploy-committed")
	if err != nil {
		t.Fatalf("find committed deployment: %v", err)
	}

	if committed.State != deployment.StateActive {
		t.Errorf("committed deployment state = %q", committed.State)
	}

	active, err := deployRepo.FindActiveByProjectID(ctx, "project-1")
	if err != nil {
		t.Fatalf("find committed active deployment: %v", err)
	}

	if active.ID != "deploy-committed" {
		t.Errorf("committed active deployment = %s", active.ID)
	}

	project, err = projectRepo.FindByID(ctx, "project-1")
	if err != nil {
		t.Fatalf("find project after commit: %v", err)
	}

	if project.ActiveDeploymentID.String != "deploy-committed" {
		t.Errorf(
			"committed active pointer = %+v, want deploy-committed",
			project.ActiveDeploymentID,
		)
	}
}

func TestDeploymentPersistenceAfterDatabaseReopen(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "persistence.db")

	db, err := storage.OpenSQLite(ctx, path)
	if err != nil {
		t.Fatalf("open database: %v", err)
	}

	if err := storage.MigrateUp(ctx, db, migrations.Files); err != nil {
		db.Close()
		t.Fatalf("migrate database: %v", err)
	}

	createTestNode(t, db, "node-1")
	createTestProject(t, db, "project-1", "node-1", "app-1")

	deployRepo := repository.NewDeploymentRepository(db)

	createTestDeployment(t, deployRepo, repository.Deployment{
		ID:        "deploy-active",
		ProjectID: "project-1",
		ImageTag:  "v1",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateActive,
	})

	createTestDeployment(t, deployRepo, repository.Deployment{
		ID:        "deploy-in-progress",
		ProjectID: "project-1",
		ImageTag:  "v2",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateQueued,
		ReplacesDeploymentID: sql.NullString{
			String: "deploy-active",
			Valid:  true,
		},
	})

	if _, _, err := deployRepo.UpdateState(
		ctx,
		"deploy-in-progress",
		deployment.StatePulling,
		deployment.SourceAgent,
		0,
	); err != nil {
		db.Close()
		t.Fatalf("transition in-progress deployment: %v", err)
	}

	if err := deployRepo.SetActiveDeployment(
		ctx,
		"project-1",
		"deploy-active",
	); err != nil {
		db.Close()
		t.Fatalf("set active deployment: %v", err)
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

	reopenedDeployRepo := repository.NewDeploymentRepository(reopened)
	reopenedProjectRepo := repository.NewProjectRepository(reopened)

	progress, err := reopenedDeployRepo.FindByID(
		ctx,
		"deploy-in-progress",
	)
	if err != nil {
		t.Fatalf("find deployment after reopen: %v", err)
	}

	if progress.State != deployment.StatePulling ||
		progress.StateVersion != 1 ||
		!progress.StartedAt.Valid ||
		!progress.ReplacesDeploymentID.Valid ||
		progress.ReplacesDeploymentID.String != "deploy-active" {
		t.Errorf("deployment after reopen mismatch: %+v", progress)
	}

	active, err := reopenedDeployRepo.FindActiveByProjectID(
		ctx,
		"project-1",
	)
	if err != nil {
		t.Fatalf("find active deployment after reopen: %v", err)
	}

	if active.ID != "deploy-active" {
		t.Errorf("active deployment after reopen = %s", active.ID)
	}

	project, err := reopenedProjectRepo.FindByID(ctx, "project-1")
	if err != nil {
		t.Fatalf("find project after reopen: %v", err)
	}

	if !project.ActiveDeploymentID.Valid ||
		project.ActiveDeploymentID.String != "deploy-active" {
		t.Errorf(
			"project active pointer after reopen = %+v",
			project.ActiveDeploymentID,
		)
	}

	history, err := reopenedDeployRepo.ListByProjectID(
		ctx,
		"project-1",
	)
	if err != nil {
		t.Fatalf("list deployment history after reopen: %v", err)
	}

	if len(history) != 2 {
		t.Errorf("history after reopen length = %d, want 2", len(history))
	}
}
