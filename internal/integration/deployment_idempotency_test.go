package integration_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"dockshift/internal/deployment"
	"dockshift/internal/repository"
	"dockshift/internal/service"
	"dockshift/internal/storage"
	"dockshift/migrations"
)

const (
	rollbackTargetID  = "deploy-target"
	rollbackCurrentID = "deploy-current"
)

type idempotencyTestEnv struct {
	db          *sql.DB
	ctx         context.Context
	deployments *repository.DeploymentRepository
	projects    *repository.ProjectRepository
	requests    *repository.DeploymentRequestRepository
	service     *service.DeploymentService
}

func setupIdempotencyTestEnv(t *testing.T) *idempotencyTestEnv {
	t.Helper()

	db := setupDatabase(t)
	ctx := context.Background()

	createTestNode(t, db, "node-1")
	createTestProject(t, db, "project-1", "node-1", "app-1")

	deployments := repository.NewDeploymentRepository(db)
	projects := repository.NewProjectRepository(db)
	requests := repository.NewDeploymentRequestRepository(db)

	deployService := service.NewDeploymentServiceWithIdempotency(
		deployments,
		projects,
		requests,
	)

	return &idempotencyTestEnv{
		db:          db,
		ctx:         ctx,
		deployments: deployments,
		projects:    projects,
		requests:    requests,
		service:     deployService,
	}
}

func setupRollbackTestEnv(t *testing.T) *idempotencyTestEnv {
	t.Helper()

	env := setupIdempotencyTestEnv(t)

	createTestDeployment(t, env.deployments, repository.Deployment{
		ID:        rollbackTargetID,
		ProjectID: "project-1",
		ImageTag:  "v1.0.0",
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

	createTestDeployment(t, env.deployments, repository.Deployment{
		ID:        rollbackCurrentID,
		ProjectID: "project-1",
		ImageTag:  "v2.0.0",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateActive,
		ReplacesDeploymentID: sql.NullString{
			String: rollbackTargetID,
			Valid:  true,
		},
	})

	if err := env.deployments.SetActiveDeployment(
		env.ctx,
		"project-1",
		rollbackCurrentID,
	); err != nil {
		t.Fatalf("set current active deployment: %v", err)
	}

	return env
}

func countTestRows(t *testing.T, db *sql.DB, table string) int {
	t.Helper()

	var count int

	if err := db.QueryRowContext(
		context.Background(),
		"SELECT COUNT(*) FROM "+table,
	).Scan(&count); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}

	return count
}

func (e *idempotencyTestEnv) assertCounts(
	t *testing.T,
	wantDeployments int,
	wantRequests int,
) {
	t.Helper()

	if got := countTestRows(t, e.db, "deployments"); got != wantDeployments {
		t.Errorf(
			"deployment count = %d, want %d",
			got,
			wantDeployments,
		)
	}

	if got := countTestRows(t, e.db, "deployment_requests"); got != wantRequests {
		t.Errorf(
			"deployment request count = %d, want %d",
			got,
			wantRequests,
		)
	}
}

func transitionTestDeployment(
	t *testing.T,
	repo *repository.DeploymentRepository,
	id string,
	next deployment.State,
	source deployment.Source,
	version uint64,
) {
	t.Helper()

	if _, _, err := repo.UpdateState(
		context.Background(),
		id,
		next,
		source,
		version,
	); err != nil {
		t.Fatalf("transition %s -> %s: %v", id, next, err)
	}
}

func TestIdempotentDeployCreateAndReplay(t *testing.T) {
	env := setupIdempotencyTestEnv(t)

	input := service.DeployInput{
		ProjectID:      "  project-1  ",
		ActorID:        "  user-1  ",
		IdempotencyKey: "deploy-key-1",
		ImageTag:       "  v1.0.0  ",
	}

	first, err := env.service.Deploy(env.ctx, input)
	if err != nil {
		t.Fatalf("first deploy: %v", err)
	}

	if first.Replay {
		t.Error("first deploy unexpectedly marked as replay")
	}

	deployed := first.Deployment

	if deployed.ID == "" ||
		deployed.ProjectID != "project-1" ||
		deployed.ImageTag != "v1.0.0" ||
		deployed.Kind != deployment.KindDeploy ||
		deployed.State != deployment.StateQueued ||
		deployed.StateVersion != 0 ||
		deployed.CreatedAt == "" {
		t.Errorf("unexpected deployed record: %+v", deployed)
	}

	if deployed.ReplacesDeploymentID.Valid ||
		deployed.RollbackTargetDeploymentID.Valid ||
		deployed.StartedAt.Valid ||
		deployed.FinishedAt.Valid {
		t.Errorf("unexpected deploy relationships/timestamps: %+v", deployed)
	}

	request := first.Request

	if request.ID == "" ||
		request.ProjectID != "project-1" ||
		request.DeploymentID != deployed.ID ||
		request.ActorID != "user-1" ||
		request.OperationKind != deployment.KindDeploy ||
		request.CreatedAt == "" {
		t.Errorf("unexpected request record: %+v", request)
	}

	wantKeyHash, err := deployment.HashIdempotencyKey("deploy-key-1")
	if err != nil {
		t.Fatalf("hash key: %v", err)
	}

	wantRequestHash, err := deployment.HashDeployRequest(
		"project-1",
		"v1.0.0",
	)
	if err != nil {
		t.Fatalf("hash request: %v", err)
	}

	if request.IdempotencyKeyHash != wantKeyHash {
		t.Errorf(
			"stored key hash = %q, want %q",
			request.IdempotencyKeyHash,
			wantKeyHash,
		)
	}

	if request.RequestHash != wantRequestHash {
		t.Errorf(
			"stored request hash = %q, want %q",
			request.RequestHash,
			wantRequestHash,
		)
	}

	var rawKeyRows int

	if err := env.db.QueryRowContext(env.ctx, `
		SELECT COUNT(*)
		FROM deployment_requests
		WHERE idempotency_key_hash = 'deploy-key-1'
			OR request_hash = 'deploy-key-1'
	`).Scan(&rawKeyRows); err != nil {
		t.Fatalf("check raw key storage: %v", err)
	}

	if rawKeyRows != 0 {
		t.Errorf("raw idempotency key was stored in %d rows", rawKeyRows)
	}

	env.assertCounts(t, 1, 1)

	byDeployment, err := env.requests.FindByDeploymentID(
		env.ctx,
		deployed.ID,
	)
	if err != nil {
		t.Fatalf("find request by deployment: %v", err)
	}

	if byDeployment.ID != request.ID ||
		byDeployment.RequestHash != request.RequestHash {
		t.Errorf("request by deployment mismatch: %+v", byDeployment)
	}

	byScope, err := env.requests.FindByScopeAndKey(
		env.ctx,
		"project-1",
		"user-1",
		deployment.KindDeploy,
		wantKeyHash,
	)
	if err != nil {
		t.Fatalf("find request by scope: %v", err)
	}

	if byScope.ID != request.ID {
		t.Errorf("request by scope mismatch: %+v", byScope)
	}

	replay, err := env.service.Deploy(env.ctx, service.DeployInput{
		ProjectID:      "project-1",
		ActorID:        "user-1",
		IdempotencyKey: "deploy-key-1",
		ImageTag:       "v1.0.0",
	})
	if err != nil {
		t.Fatalf("replay deploy: %v", err)
	}

	if !replay.Replay {
		t.Error("replay deploy not marked Replay=true")
	}

	if replay.Deployment.ID != deployed.ID ||
		replay.Deployment.State != deployment.StateQueued ||
		replay.Deployment.StateVersion != 0 ||
		replay.Request.ID != request.ID ||
		replay.Request.CreatedAt != request.CreatedAt ||
		replay.Request.IdempotencyKeyHash != wantKeyHash ||
		replay.Request.RequestHash != wantRequestHash {
		t.Errorf(
			"replay result mismatch: deployment=%+v request=%+v",
			replay.Deployment,
			replay.Request,
		)
	}

	env.assertCounts(t, 1, 1)
}

func TestIdempotentDeployValidation(t *testing.T) {
	env := setupIdempotencyTestEnv(t)

	_, err := env.service.Deploy(env.ctx, service.DeployInput{
		ProjectID:      " ",
		ActorID:        "user-1",
		IdempotencyKey: "key",
		ImageTag:       "v1",
	})
	if !errors.Is(err, service.ErrInvalidProjectID) {
		t.Errorf("empty project: got %v, want ErrInvalidProjectID", err)
	}

	_, err = env.service.Deploy(env.ctx, service.DeployInput{
		ProjectID:      "project-1",
		ActorID:        " ",
		IdempotencyKey: "key",
		ImageTag:       "v1",
	})
	if !errors.Is(err, service.ErrInvalidActorID) {
		t.Errorf("empty actor: got %v, want ErrInvalidActorID", err)
	}

	_, err = env.service.Deploy(env.ctx, service.DeployInput{
		ProjectID:      "project-1",
		ActorID:        "user-1",
		IdempotencyKey: "key",
		ImageTag:       "   ",
	})
	if !errors.Is(err, service.ErrInvalidImageTag) {
		t.Errorf("empty image tag: got %v, want ErrInvalidImageTag", err)
	}

	secretKey := strings.Repeat("x", deployment.MaxIdempotencyKeyBytes+1)

	_, err = env.service.Deploy(env.ctx, service.DeployInput{
		ProjectID:      "project-1",
		ActorID:        "user-1",
		IdempotencyKey: secretKey,
		ImageTag:       "v1",
	})
	if !errors.Is(err, deployment.ErrInvalidIdempotencyKey) {
		t.Errorf(
			"too-long key: got %v, want ErrInvalidIdempotencyKey",
			err,
		)
	}

	if strings.Contains(err.Error(), secretKey) {
		t.Errorf("validation error leaked raw key: %q", err.Error())
	}

	_, err = env.service.Deploy(env.ctx, service.DeployInput{
		ProjectID:      "project-1",
		ActorID:        "user-1",
		IdempotencyKey: "   ",
		ImageTag:       "v1",
	})
	if !errors.Is(err, deployment.ErrInvalidIdempotencyKey) {
		t.Errorf(
			"whitespace-only key: got %v, want ErrInvalidIdempotencyKey",
			err,
		)
	}

	_, err = env.service.Deploy(env.ctx, service.DeployInput{
		ProjectID:      "missing-project",
		ActorID:        "user-1",
		IdempotencyKey: "key",
		ImageTag:       "v1",
	})
	if !errors.Is(err, repository.ErrProjectNotFound) {
		t.Errorf(
			"missing project: got %v, want ErrProjectNotFound",
			err,
		)
	}

	var notFound *repository.ProjectNotFoundError
	if !errors.As(err, &notFound) || notFound.ID != "missing-project" {
		t.Errorf("missing project error type/ID mismatch: %v", err)
	}

	env.assertCounts(t, 0, 0)
}

func TestIdempotentDeployConflictAndInProgress(t *testing.T) {
	env := setupIdempotencyTestEnv(t)

	first, err := env.service.Deploy(env.ctx, service.DeployInput{
		ProjectID:      "project-1",
		ActorID:        "user-1",
		IdempotencyKey: "key-1",
		ImageTag:       "v1",
	})
	if err != nil {
		t.Fatalf("first deploy: %v", err)
	}

	_, err = env.service.Deploy(env.ctx, service.DeployInput{
		ProjectID:      "project-1",
		ActorID:        "user-1",
		IdempotencyKey: "key-1",
		ImageTag:       "v2",
	})
	if !errors.Is(err, repository.ErrIdempotencyConflict) {
		t.Fatalf(
			"same key different payload: got %v, want ErrIdempotencyConflict",
			err,
		)
	}

	var conflict *repository.IdempotencyConflictError
	if !errors.As(err, &conflict) {
		t.Fatalf("conflict error type = %T", err)
	}

	if conflict.ProjectID != "project-1" ||
		conflict.ActorID != "user-1" ||
		conflict.OperationKind != deployment.KindDeploy ||
		conflict.DeploymentID != first.Deployment.ID {
		t.Errorf("unexpected conflict error details: %+v", conflict)
	}

	if strings.Contains(err.Error(), "key-1") {
		t.Errorf("conflict error leaked raw key: %q", err.Error())
	}

	env.assertCounts(t, 1, 1)

	_, err = env.service.Deploy(env.ctx, service.DeployInput{
		ProjectID:      "project-1",
		ActorID:        "user-1",
		IdempotencyKey: "key-2",
		ImageTag:       "v1",
	})
	if !errors.Is(err, repository.ErrDeploymentInProgress) {
		t.Fatalf(
			"different key while in progress: got %v, want ErrDeploymentInProgress",
			err,
		)
	}

	var inProgress *repository.DeploymentInProgressError
	if !errors.As(err, &inProgress) {
		t.Fatalf("in-progress error type = %T", err)
	}

	if inProgress.ProjectID != "project-1" ||
		inProgress.DeploymentID != first.Deployment.ID {
		t.Errorf("unexpected in-progress error: %+v", inProgress)
	}

	env.assertCounts(t, 1, 1)

	transitionTestDeployment(
		t,
		env.deployments,
		first.Deployment.ID,
		deployment.StateFailed,
		deployment.SourceAgent,
		0,
	)

	next, err := env.service.Deploy(env.ctx, service.DeployInput{
		ProjectID:      "project-1",
		ActorID:        "user-1",
		IdempotencyKey: "key-3",
		ImageTag:       "v2",
	})
	if err != nil {
		t.Fatalf("deploy after previous failed: %v", err)
	}

	if next.Replay || next.Deployment.ID == first.Deployment.ID {
		t.Errorf("unexpected deploy after failure: %+v", next)
	}

	env.assertCounts(t, 2, 2)
}

func TestIdempotentDeployReplayAfterStateChanged(t *testing.T) {
	env := setupIdempotencyTestEnv(t)

	input := service.DeployInput{
		ProjectID:      "project-1",
		ActorID:        "user-1",
		IdempotencyKey: "state-change-key",
		ImageTag:       "v1",
	}

	first, err := env.service.Deploy(env.ctx, input)
	if err != nil {
		t.Fatalf("first deploy: %v", err)
	}

	steps := []struct {
		state   deployment.State
		version uint64
	}{
		{state: deployment.StatePulling, version: 0},
		{state: deployment.StateStarting, version: 1},
		{state: deployment.StateHealthcheck, version: 2},
		{state: deployment.StateActive, version: 3},
	}

	for _, step := range steps {
		transitionTestDeployment(
			t,
			env.deployments,
			first.Deployment.ID,
			step.state,
			deployment.SourceAgent,
			step.version,
		)
	}

	replayActive, err := env.service.Deploy(env.ctx, input)
	if err != nil {
		t.Fatalf("replay after active: %v", err)
	}

	if !replayActive.Replay ||
		replayActive.Deployment.ID != first.Deployment.ID ||
		replayActive.Deployment.State != deployment.StateActive ||
		replayActive.Deployment.StateVersion != 4 ||
		!replayActive.Deployment.FinishedAt.Valid ||
		replayActive.Request.ID != first.Request.ID {
		t.Errorf("active replay mismatch: %+v", replayActive)
	}

	env.assertCounts(t, 1, 1)

	transitionTestDeployment(
		t,
		env.deployments,
		first.Deployment.ID,
		deployment.StateRolledBack,
		deployment.SourceServer,
		4,
	)

	replayRolledBack, err := env.service.Deploy(env.ctx, input)
	if err != nil {
		t.Fatalf("replay after rolled_back: %v", err)
	}

	if !replayRolledBack.Replay ||
		replayRolledBack.Deployment.ID != first.Deployment.ID ||
		replayRolledBack.Deployment.State != deployment.StateRolledBack ||
		replayRolledBack.Deployment.StateVersion != 5 ||
		replayRolledBack.Request.ID != first.Request.ID {
		t.Errorf("rolled_back replay mismatch: %+v", replayRolledBack)
	}

	env.assertCounts(t, 1, 1)
}

func TestIdempotentDeployScopeIncludesActorAndProject(t *testing.T) {
	env := setupIdempotencyTestEnv(t)

	first, err := env.service.Deploy(env.ctx, service.DeployInput{
		ProjectID:      "project-1",
		ActorID:        "user-1",
		IdempotencyKey: "shared-key",
		ImageTag:       "v1",
	})
	if err != nil {
		t.Fatalf("first actor deploy: %v", err)
	}

	transitionTestDeployment(
		t,
		env.deployments,
		first.Deployment.ID,
		deployment.StateFailed,
		deployment.SourceAgent,
		0,
	)

	secondActor, err := env.service.Deploy(env.ctx, service.DeployInput{
		ProjectID:      "project-1",
		ActorID:        "user-2",
		IdempotencyKey: "shared-key",
		ImageTag:       "v1",
	})
	if err != nil {
		t.Fatalf("second actor deploy: %v", err)
	}

	if secondActor.Replay ||
		secondActor.Deployment.ID == first.Deployment.ID {
		t.Errorf("same key under another actor was not isolated: %+v", secondActor)
	}

	createTestProject(t, env.db, "project-2", "node-1", "app-2")

	thirdProject, err := env.service.Deploy(env.ctx, service.DeployInput{
		ProjectID:      "project-2",
		ActorID:        "user-1",
		IdempotencyKey: "shared-key",
		ImageTag:       "v1",
	})
	if err != nil {
		t.Fatalf("second project deploy: %v", err)
	}

	if thirdProject.Replay ||
		thirdProject.Deployment.ID == first.Deployment.ID ||
		thirdProject.Deployment.ID == secondActor.Deployment.ID {
		t.Errorf("same key under another project was not isolated: %+v", thirdProject)
	}

	replayFirst, err := env.service.Deploy(env.ctx, service.DeployInput{
		ProjectID:      "project-1",
		ActorID:        "user-1",
		IdempotencyKey: "shared-key",
		ImageTag:       "v1",
	})
	if err != nil {
		t.Fatalf("replay first actor: %v", err)
	}

	if !replayFirst.Replay ||
		replayFirst.Deployment.ID != first.Deployment.ID {
		t.Errorf("first actor replay mismatch: %+v", replayFirst)
	}

	env.assertCounts(t, 3, 3)
}

func TestIdempotentDeployFailureRollsBackTransaction(t *testing.T) {
	env := setupIdempotencyTestEnv(t)

	if _, err := env.db.ExecContext(env.ctx, `
		CREATE TRIGGER fail_deployment_request_insert
		BEFORE INSERT ON deployment_requests
		WHEN NEW.actor_id = 'actor-fail'
		BEGIN
			SELECT RAISE(ABORT, 'forced request insert failure');
		END;
	`); err != nil {
		t.Fatalf("create failure trigger: %v", err)
	}

	input := service.DeployInput{
		ProjectID:      "project-1",
		ActorID:        "actor-fail",
		IdempotencyKey: "failed-key",
		ImageTag:       "v1",
	}

	_, err := env.service.Deploy(env.ctx, input)
	if err == nil {
		t.Fatal("expected forced request insert failure")
	}

	if !errors.Is(err, service.ErrDeploymentOperationFailed) {
		t.Errorf(
			"failed deploy error = %v, want ErrDeploymentOperationFailed",
			err,
		)
	}

	var operationErr *service.DeploymentOperationError
	if !errors.As(err, &operationErr) {
		t.Errorf(
			"failure error type = %T, want *DeploymentOperationError",
			err,
		)
	}

	for _, forbidden := range []string{
		"forced request insert failure",
		"SQLITE",
		"constraint failed",
	} {
		if strings.Contains(err.Error(), forbidden) {
			t.Errorf(
				"deploy error leaked raw persistence detail %q: %q",
				forbidden,
				err.Error(),
			)
		}
	}

	env.assertCounts(t, 0, 0)

	if _, err := env.db.ExecContext(
		env.ctx,
		`DROP TRIGGER fail_deployment_request_insert`,
	); err != nil {
		t.Fatalf("drop failure trigger: %v", err)
	}

	retried, err := env.service.Deploy(env.ctx, input)
	if err != nil {
		t.Fatalf("retry after rollback: %v", err)
	}

	if retried.Replay {
		t.Error("retry after rolled-back transaction unexpectedly replayed")
	}

	env.assertCounts(t, 1, 1)
}

func TestIdempotentRollbackCreatesNewDeployment(t *testing.T) {
	env := setupRollbackTestEnv(t)

	targetBefore, err := env.deployments.FindByID(
		env.ctx,
		rollbackTargetID,
	)
	if err != nil {
		t.Fatalf("find target before rollback: %v", err)
	}

	currentBefore, err := env.deployments.FindByID(
		env.ctx,
		rollbackCurrentID,
	)
	if err != nil {
		t.Fatalf("find current before rollback: %v", err)
	}

	projectBefore, err := env.projects.FindByID(
		env.ctx,
		"project-1",
	)
	if err != nil {
		t.Fatalf("find project before rollback: %v", err)
	}

	env.assertCounts(t, 2, 0)

	result, err := env.service.Rollback(env.ctx, service.RollbackInput{
		ProjectID:          "  project-1  ",
		ActorID:            "  user-1  ",
		IdempotencyKey:     "rollback-key-1",
		TargetDeploymentID: "  " + rollbackTargetID + "  ",
	})
	if err != nil {
		t.Fatalf("first rollback: %v", err)
	}

	if result.Replay {
		t.Error("first rollback unexpectedly marked as replay")
	}

	created := result.Deployment

	if created.ID == "" ||
		created.ID == rollbackTargetID ||
		created.ID == rollbackCurrentID ||
		created.ProjectID != "project-1" ||
		created.ImageTag != "v1.0.0" ||
		created.Kind != deployment.KindRollback ||
		created.State != deployment.StateQueued ||
		created.StateVersion != 0 ||
		created.CreatedAt == "" {
		t.Errorf("unexpected rollback deployment: %+v", created)
	}

	if !created.ReplacesDeploymentID.Valid ||
		created.ReplacesDeploymentID.String != rollbackCurrentID {
		t.Errorf(
			"rollback replaces = %+v, want %s",
			created.ReplacesDeploymentID,
			rollbackCurrentID,
		)
	}

	if !created.RollbackTargetDeploymentID.Valid ||
		created.RollbackTargetDeploymentID.String != rollbackTargetID {
		t.Errorf(
			"rollback target = %+v, want %s",
			created.RollbackTargetDeploymentID,
			rollbackTargetID,
		)
	}

	if created.StartedAt.Valid || created.FinishedAt.Valid {
		t.Errorf("queued rollback has unexpected timestamps: %+v", created)
	}

	request := result.Request

	if request.ID == "" ||
		request.ProjectID != "project-1" ||
		request.DeploymentID != created.ID ||
		request.ActorID != "user-1" ||
		request.OperationKind != deployment.KindRollback ||
		request.CreatedAt == "" {
		t.Errorf("unexpected rollback request: %+v", request)
	}

	wantKeyHash, err := deployment.HashIdempotencyKey("rollback-key-1")
	if err != nil {
		t.Fatalf("hash rollback key: %v", err)
	}

	wantRequestHash, err := deployment.HashRollbackRequest(
		"project-1",
		rollbackTargetID,
	)
	if err != nil {
		t.Fatalf("hash rollback request: %v", err)
	}

	if request.IdempotencyKeyHash != wantKeyHash ||
		request.RequestHash != wantRequestHash {
		t.Errorf(
			"rollback hash mismatch: key=%q request=%q",
			request.IdempotencyKeyHash,
			request.RequestHash,
		)
	}

	targetAfter, err := env.deployments.FindByID(
		env.ctx,
		rollbackTargetID,
	)
	if err != nil {
		t.Fatalf("find target after rollback: %v", err)
	}

	currentAfter, err := env.deployments.FindByID(
		env.ctx,
		rollbackCurrentID,
	)
	if err != nil {
		t.Fatalf("find current after rollback: %v", err)
	}

	projectAfter, err := env.projects.FindByID(
		env.ctx,
		"project-1",
	)
	if err != nil {
		t.Fatalf("find project after rollback: %v", err)
	}

	if !reflect.DeepEqual(targetBefore, targetAfter) {
		t.Errorf(
			"rollback mutated target: before=%+v after=%+v",
			targetBefore,
			targetAfter,
		)
	}

	if !reflect.DeepEqual(currentBefore, currentAfter) {
		t.Errorf(
			"rollback mutated current active: before=%+v after=%+v",
			currentBefore,
			currentAfter,
		)
	}

	if !reflect.DeepEqual(projectBefore, projectAfter) {
		t.Errorf(
			"rollback mutated project pointer: before=%+v after=%+v",
			projectBefore,
			projectAfter,
		)
	}

	env.assertCounts(t, 3, 1)
}

func TestIdempotentRollbackReplayAndConflict(t *testing.T) {
	env := setupRollbackTestEnv(t)

	createTestDeployment(t, env.deployments, repository.Deployment{
		ID:        "deploy-target-2",
		ProjectID: "project-1",
		ImageTag:  "v0.9.0",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateActive,
	})

	env.assertCounts(t, 3, 0)

	input := service.RollbackInput{
		ProjectID:          "project-1",
		ActorID:            "user-1",
		IdempotencyKey:     "rollback-replay-key",
		TargetDeploymentID: rollbackTargetID,
	}

	first, err := env.service.Rollback(env.ctx, input)
	if err != nil {
		t.Fatalf("first rollback: %v", err)
	}

	env.assertCounts(t, 4, 1)

	replay, err := env.service.Rollback(env.ctx, input)
	if err != nil {
		t.Fatalf("rollback replay: %v", err)
	}

	if !replay.Replay ||
		replay.Deployment.ID != first.Deployment.ID ||
		replay.Deployment.State != deployment.StateQueued ||
		replay.Request.ID != first.Request.ID {
		t.Errorf("rollback replay mismatch: %+v", replay)
	}

	env.assertCounts(t, 4, 1)

	// Change mutable state so fresh validation would reject the request
	// (target is now the current active and a rollback is in progress).
	if err := env.deployments.SetActiveDeployment(
		env.ctx,
		"project-1",
		rollbackTargetID,
	); err != nil {
		t.Fatalf("switch current active to target: %v", err)
	}

	replayAfterStateChange, err := env.service.Rollback(env.ctx, input)
	if err != nil {
		t.Fatalf("rollback replay after pointer change: %v", err)
	}

	if !replayAfterStateChange.Replay ||
		replayAfterStateChange.Deployment.ID != first.Deployment.ID ||
		replayAfterStateChange.Request.ID != first.Request.ID {
		t.Errorf(
			"rollback replay after pointer change mismatch: %+v",
			replayAfterStateChange,
		)
	}

	env.assertCounts(t, 4, 1)

	transitionTestDeployment(
		t,
		env.deployments,
		first.Deployment.ID,
		deployment.StateFailed,
		deployment.SourceAgent,
		0,
	)

	replayAfterFailure, err := env.service.Rollback(env.ctx, input)
	if err != nil {
		t.Fatalf("rollback replay after failure state: %v", err)
	}

	if !replayAfterFailure.Replay ||
		replayAfterFailure.Deployment.ID != first.Deployment.ID ||
		replayAfterFailure.Deployment.State != deployment.StateFailed ||
		replayAfterFailure.Deployment.StateVersion != 1 ||
		replayAfterFailure.Request.ID != first.Request.ID {
		t.Errorf(
			"rollback replay after failure mismatch: %+v",
			replayAfterFailure,
		)
	}

	env.assertCounts(t, 4, 1)

	_, err = env.service.Rollback(env.ctx, service.RollbackInput{
		ProjectID:          "project-1",
		ActorID:            "user-1",
		IdempotencyKey:     "rollback-replay-key",
		TargetDeploymentID: "deploy-target-2",
	})
	if !errors.Is(err, repository.ErrIdempotencyConflict) {
		t.Fatalf(
			"same key different target: got %v, want ErrIdempotencyConflict",
			err,
		)
	}

	var conflict *repository.IdempotencyConflictError
	if !errors.As(err, &conflict) ||
		conflict.DeploymentID != first.Deployment.ID ||
		conflict.OperationKind != deployment.KindRollback {
		t.Errorf("unexpected rollback conflict: %+v %v", conflict, err)
	}

	if strings.Contains(err.Error(), "rollback-replay-key") {
		t.Errorf("rollback conflict leaked raw key: %q", err.Error())
	}

	env.assertCounts(t, 4, 1)
}

func TestIdempotentRollbackValidationErrors(t *testing.T) {
	t.Run("missing target", func(t *testing.T) {
		env := setupRollbackTestEnv(t)

		_, err := env.service.Rollback(env.ctx, service.RollbackInput{
			ProjectID:          "project-1",
			ActorID:            "user-1",
			IdempotencyKey:     "key",
			TargetDeploymentID: "missing-target",
		})
		if !errors.Is(err, repository.ErrDeploymentNotFound) ||
			!errors.Is(err, sql.ErrNoRows) {
			t.Fatalf(
				"missing target: got %v, want ErrDeploymentNotFound/sql.ErrNoRows",
				err,
			)
		}

		var notFound *repository.DeploymentNotFoundError
		if !errors.As(err, &notFound) ||
			notFound.ID != "missing-target" {
			t.Errorf("unexpected missing target error: %v", err)
		}

		env.assertCounts(t, 2, 0)
	})

	t.Run("cross project target", func(t *testing.T) {
		env := setupRollbackTestEnv(t)

		createTestProject(t, env.db, "project-2", "node-1", "app-2")
		createTestDeployment(t, env.deployments, repository.Deployment{
			ID:        "deploy-other",
			ProjectID: "project-2",
			ImageTag:  "v1",
			Kind:      deployment.KindDeploy,
			State:     deployment.StateActive,
		})

		env.assertCounts(t, 3, 0)

		_, err := env.service.Rollback(env.ctx, service.RollbackInput{
			ProjectID:          "project-1",
			ActorID:            "user-1",
			IdempotencyKey:     "key",
			TargetDeploymentID: "deploy-other",
		})
		if !errors.Is(err, repository.ErrCrossProjectDeployment) {
			t.Fatalf(
				"cross-project target: got %v, want ErrCrossProjectDeployment",
				err,
			)
		}

		var crossErr *repository.CrossProjectDeploymentError
		if !errors.As(err, &crossErr) ||
			crossErr.ProjectID != "project-1" ||
			crossErr.DeploymentID != "deploy-other" ||
			crossErr.Field != "rollback_target_deployment_id" {
			t.Errorf("unexpected cross-project error: %+v %v", crossErr, err)
		}

		env.assertCounts(t, 3, 0)
	})

	t.Run("target never active", func(t *testing.T) {
		env := setupRollbackTestEnv(t)

		createTestDeployment(t, env.deployments, repository.Deployment{
			ID:        "deploy-failed",
			ProjectID: "project-1",
			ImageTag:  "v3",
			Kind:      deployment.KindDeploy,
			State:     deployment.StateFailed,
		})

		env.assertCounts(t, 3, 0)

		_, err := env.service.Rollback(env.ctx, service.RollbackInput{
			ProjectID:          "project-1",
			ActorID:            "user-1",
			IdempotencyKey:     "key",
			TargetDeploymentID: "deploy-failed",
		})
		if !errors.Is(err, service.ErrRollbackTargetNotEligible) {
			t.Fatalf(
				"failed target: got %v, want ErrRollbackTargetNotEligible",
				err,
			)
		}

		var notEligible *service.RollbackTargetNotEligibleError
		if !errors.As(err, &notEligible) ||
			notEligible.TargetID != "deploy-failed" ||
			notEligible.State != deployment.StateFailed {
			t.Errorf("unexpected not-eligible error: %v", err)
		}

		env.assertCounts(t, 3, 0)
	})

	t.Run("no active deployment", func(t *testing.T) {
		env := setupIdempotencyTestEnv(t)

		createTestDeployment(t, env.deployments, repository.Deployment{
			ID:        "deploy-target",
			ProjectID: "project-1",
			ImageTag:  "v1",
			Kind:      deployment.KindDeploy,
			State:     deployment.StateActive,
		})

		env.assertCounts(t, 1, 0)

		_, err := env.service.Rollback(env.ctx, service.RollbackInput{
			ProjectID:          "project-1",
			ActorID:            "user-1",
			IdempotencyKey:     "key",
			TargetDeploymentID: "deploy-target",
		})
		if !errors.Is(err, service.ErrNoActiveDeployment) {
			t.Fatalf(
				"no active deployment: got %v, want ErrNoActiveDeployment",
				err,
			)
		}

		var noActive *service.NoActiveDeploymentError
		if !errors.As(err, &noActive) ||
			noActive.ProjectID != "project-1" {
			t.Errorf("unexpected no-active error: %v", err)
		}

		env.assertCounts(t, 1, 0)
	})

	t.Run("target is current active", func(t *testing.T) {
		env := setupRollbackTestEnv(t)

		_, err := env.service.Rollback(env.ctx, service.RollbackInput{
			ProjectID:          "project-1",
			ActorID:            "user-1",
			IdempotencyKey:     "key",
			TargetDeploymentID: rollbackCurrentID,
		})
		if !errors.Is(err, service.ErrRollbackTargetIsCurrent) {
			t.Fatalf(
				"current active target: got %v, want ErrRollbackTargetIsCurrent",
				err,
			)
		}

		var isCurrent *service.RollbackTargetIsCurrentError
		if !errors.As(err, &isCurrent) ||
			isCurrent.ProjectID != "project-1" ||
			isCurrent.TargetID != rollbackCurrentID {
			t.Errorf("unexpected current-target error: %v", err)
		}

		env.assertCounts(t, 2, 0)
	})

	t.Run("in progress conflict", func(t *testing.T) {
		env := setupRollbackTestEnv(t)

		createTestDeployment(t, env.deployments, repository.Deployment{
			ID:        "deploy-in-progress",
			ProjectID: "project-1",
			ImageTag:  "v3",
			Kind:      deployment.KindDeploy,
			State:     deployment.StateQueued,
		})

		env.assertCounts(t, 3, 0)

		_, err := env.service.Rollback(env.ctx, service.RollbackInput{
			ProjectID:          "project-1",
			ActorID:            "user-1",
			IdempotencyKey:     "key",
			TargetDeploymentID: rollbackTargetID,
		})
		if !errors.Is(err, repository.ErrDeploymentInProgress) {
			t.Fatalf(
				"rollback in-progress conflict: got %v, want ErrDeploymentInProgress",
				err,
			)
		}

		var inProgress *repository.DeploymentInProgressError
		if !errors.As(err, &inProgress) ||
			inProgress.ProjectID != "project-1" ||
			inProgress.DeploymentID != "deploy-in-progress" {
			t.Errorf("unexpected in-progress error: %+v %v", inProgress, err)
		}

		env.assertCounts(t, 3, 0)
	})

	t.Run("missing project", func(t *testing.T) {
		env := setupRollbackTestEnv(t)

		_, err := env.service.Rollback(env.ctx, service.RollbackInput{
			ProjectID:          "missing-project",
			ActorID:            "user-1",
			IdempotencyKey:     "key",
			TargetDeploymentID: rollbackTargetID,
		})
		if !errors.Is(err, repository.ErrProjectNotFound) {
			t.Fatalf(
				"missing project rollback: got %v, want ErrProjectNotFound",
				err,
			)
		}

		env.assertCounts(t, 2, 0)
	})
}

func TestIdempotentRollbackAllowsHistoricalRolledBackTarget(t *testing.T) {
	env := setupIdempotencyTestEnv(t)

	createTestDeployment(t, env.deployments, repository.Deployment{
		ID:        "deploy-rolled-back-target",
		ProjectID: "project-1",
		ImageTag:  "v1.0.0",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateActive,
	})

	transitionTestDeployment(
		t,
		env.deployments,
		"deploy-rolled-back-target",
		deployment.StateRolledBack,
		deployment.SourceServer,
		0,
	)

	targetBefore, err := env.deployments.FindByID(
		env.ctx,
		"deploy-rolled-back-target",
	)
	if err != nil {
		t.Fatalf("find rolled_back target before: %v", err)
	}

	createTestDeployment(t, env.deployments, repository.Deployment{
		ID:        rollbackCurrentID,
		ProjectID: "project-1",
		ImageTag:  "v2.0.0",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateActive,
	})

	if err := env.deployments.SetActiveDeployment(
		env.ctx,
		"project-1",
		rollbackCurrentID,
	); err != nil {
		t.Fatalf("set current active: %v", err)
	}

	result, err := env.service.Rollback(env.ctx, service.RollbackInput{
		ProjectID:          "project-1",
		ActorID:            "user-1",
		IdempotencyKey:     "rollback-historical",
		TargetDeploymentID: "deploy-rolled-back-target",
	})
	if err != nil {
		t.Fatalf("rollback to historical rolled_back target: %v", err)
	}

	created := result.Deployment

	if result.Replay ||
		created.Kind != deployment.KindRollback ||
		created.State != deployment.StateQueued ||
		created.ImageTag != "v1.0.0" ||
		!created.ReplacesDeploymentID.Valid ||
		created.ReplacesDeploymentID.String != rollbackCurrentID ||
		!created.RollbackTargetDeploymentID.Valid ||
		created.RollbackTargetDeploymentID.String != "deploy-rolled-back-target" {
		t.Errorf("unexpected historical rollback deployment: %+v", created)
	}

	targetAfter, err := env.deployments.FindByID(
		env.ctx,
		"deploy-rolled-back-target",
	)
	if err != nil {
		t.Fatalf("find rolled_back target after: %v", err)
	}

	if !reflect.DeepEqual(targetBefore, targetAfter) {
		t.Errorf(
			"historical rolled_back target mutated: before=%+v after=%+v",
			targetBefore,
			targetAfter,
		)
	}

	env.assertCounts(t, 3, 1)
}

func TestIdempotentRollbackFailureRollsBackTransaction(t *testing.T) {
	env := setupRollbackTestEnv(t)

	if _, err := env.db.ExecContext(env.ctx, `
		CREATE TRIGGER fail_rollback_request_insert
		BEFORE INSERT ON deployment_requests
		WHEN NEW.actor_id = 'actor-rollback-fail'
		BEGIN
			SELECT RAISE(ABORT, 'forced rollback request failure');
		END;
	`); err != nil {
		t.Fatalf("create rollback failure trigger: %v", err)
	}

	input := service.RollbackInput{
		ProjectID:          "project-1",
		ActorID:            "actor-rollback-fail",
		IdempotencyKey:     "failed-rollback-key",
		TargetDeploymentID: rollbackTargetID,
	}

	_, err := env.service.Rollback(env.ctx, input)
	if err == nil {
		t.Fatal("expected forced rollback request failure")
	}

	if !errors.Is(err, service.ErrDeploymentOperationFailed) {
		t.Errorf(
			"failed rollback error = %v, want ErrDeploymentOperationFailed",
			err,
		)
	}

	if strings.Contains(err.Error(), "forced rollback request failure") ||
		strings.Contains(err.Error(), "SQLITE") {
		t.Errorf("rollback error leaked raw persistence detail: %q", err.Error())
	}

	env.assertCounts(t, 2, 0)

	project, err := env.projects.FindByID(env.ctx, "project-1")
	if err != nil {
		t.Fatalf("find project after failed rollback: %v", err)
	}

	if !project.ActiveDeploymentID.Valid ||
		project.ActiveDeploymentID.String != rollbackCurrentID {
		t.Errorf("project pointer changed after failed rollback: %+v", project)
	}

	if _, err := env.db.ExecContext(
		env.ctx,
		`DROP TRIGGER fail_rollback_request_insert`,
	); err != nil {
		t.Fatalf("drop rollback failure trigger: %v", err)
	}

	retried, err := env.service.Rollback(env.ctx, input)
	if err != nil {
		t.Fatalf("retry rollback after rollback transaction: %v", err)
	}

	if retried.Replay {
		t.Error("retried rollback unexpectedly replayed")
	}

	env.assertCounts(t, 3, 1)
}

func TestConcurrentIdempotentDeployIdentical(t *testing.T) {
	env := setupIdempotencyTestEnv(t)

	const workers = 8

	type outcome struct {
		result *service.DeploymentOperationResult
		err    error
	}

	outcomes := make([]outcome, workers)

	var wg sync.WaitGroup
	start := make(chan struct{})

	input := service.DeployInput{
		ProjectID:      "project-1",
		ActorID:        "user-1",
		IdempotencyKey: "concurrent-identical-key",
		ImageTag:       "v1",
	}

	for i := 0; i < workers; i++ {
		wg.Add(1)

		go func(i int) {
			defer wg.Done()
			<-start

			result, err := env.service.Deploy(env.ctx, input)
			outcomes[i] = outcome{result: result, err: err}
		}(i)
	}

	close(start)
	wg.Wait()

	var created, replayed int
	var deploymentID, requestID string

	for i, got := range outcomes {
		if got.err != nil {
			t.Errorf("worker %d error: %v", i, got.err)
			continue
		}

		if got.result.Replay {
			replayed++
		} else {
			created++
		}

		if deploymentID == "" {
			deploymentID = got.result.Deployment.ID
			requestID = got.result.Request.ID
		}

		if got.result.Deployment.ID != deploymentID ||
			got.result.Request.ID != requestID {
			t.Errorf(
				"worker %d got different IDs: deployment=%s request=%s",
				i,
				got.result.Deployment.ID,
				got.result.Request.ID,
			)
		}
	}

	if created != 1 || replayed != workers-1 {
		t.Errorf(
			"created/replayed = %d/%d, want 1/%d",
			created,
			replayed,
			workers-1,
		)
	}

	env.assertCounts(t, 1, 1)
}

func TestConcurrentIdempotentDeployConflictingPayload(t *testing.T) {
	env := setupIdempotencyTestEnv(t)

	const workers = 8

	type outcome struct {
		result *service.DeploymentOperationResult
		err    error
		tag    string
	}

	outcomes := make([]outcome, workers)

	var wg sync.WaitGroup
	start := make(chan struct{})

	for i := 0; i < workers; i++ {
		wg.Add(1)

		tag := fmt.Sprintf("v%d", i)

		go func(i int, tag string) {
			defer wg.Done()
			<-start

			result, err := env.service.Deploy(env.ctx, service.DeployInput{
				ProjectID:      "project-1",
				ActorID:        "user-1",
				IdempotencyKey: "concurrent-conflict-key",
				ImageTag:       tag,
			})
			outcomes[i] = outcome{result: result, err: err, tag: tag}
		}(i, tag)
	}

	close(start)
	wg.Wait()

	var winner *service.DeploymentOperationResult
	var conflicts int

	for i, got := range outcomes {
		switch {
		case got.err == nil:
			if got.result.Replay {
				t.Errorf("worker %d unexpectedly replayed", i)
			}

			if winner != nil {
				t.Errorf(
					"multiple winning deploys: first=%+v second=%+v",
					winner,
					got.result,
				)
			}

			winner = got.result

		case errors.Is(got.err, repository.ErrIdempotencyConflict):
			conflicts++

			var conflict *repository.IdempotencyConflictError
			if !errors.As(got.err, &conflict) {
				t.Errorf(
					"worker %d error type = %T, want IdempotencyConflictError",
					i,
					got.err,
				)
			}

			if winner != nil && conflict.DeploymentID != winner.Deployment.ID {
				t.Errorf(
					"worker %d conflict deployment ID = %s, want %s",
					i,
					conflict.DeploymentID,
					winner.Deployment.ID,
				)
			}

		default:
			t.Errorf("worker %d unexpected error: %v", i, got.err)
		}
	}

	if winner == nil {
		t.Fatal("expected exactly one winning deploy")
	}

	if conflicts != workers-1 {
		t.Errorf("conflicts = %d, want %d", conflicts, workers-1)
	}

	wantRequestHash, err := deployment.HashDeployRequest(
		"project-1",
		winner.Deployment.ImageTag,
	)
	if err != nil {
		t.Fatalf("hash winning request: %v", err)
	}

	request, err := env.requests.FindByDeploymentID(
		env.ctx,
		winner.Deployment.ID,
	)
	if err != nil {
		t.Fatalf("find winning request: %v", err)
	}

	if request.RequestHash != wantRequestHash {
		t.Errorf(
			"winning request hash = %q, want %q",
			request.RequestHash,
			wantRequestHash,
		)
	}

	env.assertCounts(t, 1, 1)
}

func TestConcurrentIdempotentDeployDifferentKeys(t *testing.T) {
	env := setupIdempotencyTestEnv(t)

	const workers = 8

	type outcome struct {
		result *service.DeploymentOperationResult
		err    error
	}

	outcomes := make([]outcome, workers)

	var wg sync.WaitGroup
	start := make(chan struct{})

	for i := 0; i < workers; i++ {
		wg.Add(1)

		key := fmt.Sprintf("concurrent-key-%d", i)

		go func(i int, key string) {
			defer wg.Done()
			<-start

			result, err := env.service.Deploy(env.ctx, service.DeployInput{
				ProjectID:      "project-1",
				ActorID:        "user-1",
				IdempotencyKey: key,
				ImageTag:       "v1",
			})
			outcomes[i] = outcome{result: result, err: err}
		}(i, key)
	}

	close(start)
	wg.Wait()

	var winner *service.DeploymentOperationResult
	var inProgressCount int

	for i, got := range outcomes {
		switch {
		case got.err == nil:
			if got.result.Replay {
				t.Errorf("worker %d unexpectedly replayed", i)
			}

			if winner != nil {
				t.Errorf("multiple successful different-key deploys")
			}

			winner = got.result

		case errors.Is(got.err, repository.ErrDeploymentInProgress):
			inProgressCount++

			var inProgress *repository.DeploymentInProgressError
			if !errors.As(got.err, &inProgress) {
				t.Errorf(
					"worker %d error type = %T, want DeploymentInProgressError",
					i,
					got.err,
				)
			}

			if winner != nil &&
				inProgress.DeploymentID != winner.Deployment.ID {
				t.Errorf(
					"worker %d conflict deployment ID = %s, want %s",
					i,
					inProgress.DeploymentID,
					winner.Deployment.ID,
				)
			}

		default:
			t.Errorf("worker %d unexpected error: %v", i, got.err)
		}
	}

	if winner == nil {
		t.Fatal("expected exactly one successful deploy")
	}

	if inProgressCount != workers-1 {
		t.Errorf(
			"in-progress conflicts = %d, want %d",
			inProgressCount,
			workers-1,
		)
	}

	env.assertCounts(t, 1, 1)
}

func TestConcurrentIdempotentRollbackIdentical(t *testing.T) {
	env := setupRollbackTestEnv(t)

	const workers = 8

	type outcome struct {
		result *service.DeploymentOperationResult
		err    error
	}

	outcomes := make([]outcome, workers)

	var wg sync.WaitGroup
	start := make(chan struct{})

	input := service.RollbackInput{
		ProjectID:          "project-1",
		ActorID:            "user-1",
		IdempotencyKey:     "concurrent-rollback-key",
		TargetDeploymentID: rollbackTargetID,
	}

	for i := 0; i < workers; i++ {
		wg.Add(1)

		go func(i int) {
			defer wg.Done()
			<-start

			result, err := env.service.Rollback(env.ctx, input)
			outcomes[i] = outcome{result: result, err: err}
		}(i)
	}

	close(start)
	wg.Wait()

	var created, replayed int
	var deploymentID, requestID string

	for i, got := range outcomes {
		if got.err != nil {
			t.Errorf("worker %d error: %v", i, got.err)
			continue
		}

		if got.result.Replay {
			replayed++
		} else {
			created++
		}

		if deploymentID == "" {
			deploymentID = got.result.Deployment.ID
			requestID = got.result.Request.ID
		}

		if got.result.Deployment.ID != deploymentID ||
			got.result.Request.ID != requestID {
			t.Errorf(
				"worker %d got different IDs: deployment=%s request=%s",
				i,
				got.result.Deployment.ID,
				got.result.Request.ID,
			)
		}
	}

	if created != 1 || replayed != workers-1 {
		t.Errorf(
			"created/replayed = %d/%d, want 1/%d",
			created,
			replayed,
			workers-1,
		)
	}

	env.assertCounts(t, 3, 1)
}

func TestConcurrentIdempotentRollbackDifferentKeys(t *testing.T) {
	env := setupRollbackTestEnv(t)

	const workers = 8

	type outcome struct {
		result *service.DeploymentOperationResult
		err    error
	}

	outcomes := make([]outcome, workers)

	var wg sync.WaitGroup
	start := make(chan struct{})

	for i := 0; i < workers; i++ {
		wg.Add(1)

		key := fmt.Sprintf("concurrent-rollback-key-%d", i)

		go func(i int, key string) {
			defer wg.Done()
			<-start

			result, err := env.service.Rollback(
				env.ctx,
				service.RollbackInput{
					ProjectID:          "project-1",
					ActorID:            "user-1",
					IdempotencyKey:     key,
					TargetDeploymentID: rollbackTargetID,
				},
			)
			outcomes[i] = outcome{result: result, err: err}
		}(i, key)
	}

	close(start)
	wg.Wait()

	var winner *service.DeploymentOperationResult
	var inProgressCount int

	for i, got := range outcomes {
		switch {
		case got.err == nil:
			if got.result.Replay {
				t.Errorf("worker %d unexpectedly replayed", i)
			}

			if winner != nil {
				t.Errorf("multiple successful rollback deploys")
			}

			winner = got.result

		case errors.Is(got.err, repository.ErrDeploymentInProgress):
			inProgressCount++

			var inProgress *repository.DeploymentInProgressError
			if !errors.As(got.err, &inProgress) {
				t.Errorf(
					"worker %d error type = %T, want DeploymentInProgressError",
					i,
					got.err,
				)
			}

			if winner != nil &&
				inProgress.DeploymentID != winner.Deployment.ID {
				t.Errorf(
					"worker %d conflict deployment ID = %s, want %s",
					i,
					inProgress.DeploymentID,
					winner.Deployment.ID,
				)
			}

		default:
			t.Errorf("worker %d unexpected error: %v", i, got.err)
		}
	}

	if winner == nil {
		t.Fatal("expected exactly one successful rollback")
	}

	if inProgressCount != workers-1 {
		t.Errorf(
			"in-progress conflicts = %d, want %d",
			inProgressCount,
			workers-1,
		)
	}

	env.assertCounts(t, 3, 1)
}

func TestIdempotentDeploymentPersistenceAfterDatabaseReopen(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "idempotency-persistence.db")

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
	projectRepo := repository.NewProjectRepository(db)
	requestRepo := repository.NewDeploymentRequestRepository(db)
	deployService := service.NewDeploymentServiceWithIdempotency(
		deployRepo,
		projectRepo,
		requestRepo,
	)

	createTestDeployment(t, deployRepo, repository.Deployment{
		ID:        rollbackTargetID,
		ProjectID: "project-1",
		ImageTag:  "v1.0.0",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateActive,
	})

	deployInput := service.DeployInput{
		ProjectID:      "project-1",
		ActorID:        "user-1",
		IdempotencyKey: "persisted-deploy-key",
		ImageTag:       "v2.0.0",
	}

	deployed, err := deployService.Deploy(ctx, deployInput)
	if err != nil {
		db.Close()
		t.Fatalf("persist deploy: %v", err)
	}

	steps := []struct {
		state   deployment.State
		version uint64
	}{
		{state: deployment.StatePulling, version: 0},
		{state: deployment.StateStarting, version: 1},
		{state: deployment.StateHealthcheck, version: 2},
		{state: deployment.StateActive, version: 3},
	}

	for _, step := range steps {
		if _, _, err := deployRepo.UpdateState(
			ctx,
			deployed.Deployment.ID,
			step.state,
			deployment.SourceAgent,
			step.version,
		); err != nil {
			db.Close()
			t.Fatalf("transition persisted deploy: %v", err)
		}
	}

	if err := deployRepo.SetActiveDeployment(
		ctx,
		"project-1",
		deployed.Deployment.ID,
	); err != nil {
		db.Close()
		t.Fatalf("set persisted deploy active: %v", err)
	}

	rollbackInput := service.RollbackInput{
		ProjectID:          "project-1",
		ActorID:            "user-1",
		IdempotencyKey:     "persisted-rollback-key",
		TargetDeploymentID: rollbackTargetID,
	}

	rolledBack, err := deployService.Rollback(ctx, rollbackInput)
	if err != nil {
		db.Close()
		t.Fatalf("persist rollback: %v", err)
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
	reopenedRequestRepo := repository.NewDeploymentRequestRepository(reopened)
	reopenedService := service.NewDeploymentServiceWithIdempotency(
		reopenedDeployRepo,
		reopenedProjectRepo,
		reopenedRequestRepo,
	)

	deployReplay, err := reopenedService.Deploy(ctx, deployInput)
	if err != nil {
		t.Fatalf("replay persisted deploy: %v", err)
	}

	if !deployReplay.Replay ||
		deployReplay.Deployment.ID != deployed.Deployment.ID ||
		deployReplay.Deployment.State != deployment.StateActive ||
		deployReplay.Deployment.StateVersion != 4 ||
		deployReplay.Request.ID != deployed.Request.ID {
		t.Errorf("persisted deploy replay mismatch: %+v", deployReplay)
	}

	rollbackReplay, err := reopenedService.Rollback(ctx, rollbackInput)
	if err != nil {
		t.Fatalf("replay persisted rollback: %v", err)
	}

	if !rollbackReplay.Replay ||
		rollbackReplay.Deployment.ID != rolledBack.Deployment.ID ||
		rollbackReplay.Deployment.State != deployment.StateQueued ||
		rollbackReplay.Request.ID != rolledBack.Request.ID {
		t.Errorf("persisted rollback replay mismatch: %+v", rollbackReplay)
	}

	if got := countTestRows(t, reopened, "deployments"); got != 3 {
		t.Errorf("reopened deployment count = %d, want 3", got)
	}

	if got := countTestRows(t, reopened, "deployment_requests"); got != 2 {
		t.Errorf("reopened request count = %d, want 2", got)
	}

	deployKeyHash, err := deployment.HashIdempotencyKey(
		deployInput.IdempotencyKey,
	)
	if err != nil {
		t.Fatalf("hash persisted deploy key: %v", err)
	}

	storedDeployRequest, err := reopenedRequestRepo.FindByScopeAndKey(
		ctx,
		"project-1",
		"user-1",
		deployment.KindDeploy,
		deployKeyHash,
	)
	if err != nil {
		t.Fatalf("find persisted deploy request: %v", err)
	}

	if storedDeployRequest.DeploymentID != deployed.Deployment.ID {
		t.Errorf(
			"persisted deploy request deployment = %s, want %s",
			storedDeployRequest.DeploymentID,
			deployed.Deployment.ID,
		)
	}

	storedRollbackRequest, err := reopenedRequestRepo.FindByDeploymentID(
		ctx,
		rolledBack.Deployment.ID,
	)
	if err != nil {
		t.Fatalf("find persisted rollback request: %v", err)
	}

	if storedRollbackRequest.OperationKind != deployment.KindRollback ||
		storedRollbackRequest.ActorID != "user-1" {
		t.Errorf(
			"persisted rollback request mismatch: %+v",
			storedRollbackRequest,
		)
	}
}

func TestDeploymentRequestRepositoryValidationAndScope(t *testing.T) {
	env := setupIdempotencyTestEnv(t)

	createTestDeployment(t, env.deployments, repository.Deployment{
		ID:        "deploy-1",
		ProjectID: "project-1",
		ImageTag:  "v1",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateActive,
	})

	keyHash, err := deployment.HashIdempotencyKey("repo-key")
	if err != nil {
		t.Fatalf("hash key: %v", err)
	}

	requestHash, err := deployment.HashDeployRequest("project-1", "v1")
	if err != nil {
		t.Fatalf("hash request: %v", err)
	}

	base := repository.DeploymentRequest{
		ID:                 "request-1",
		ProjectID:          "project-1",
		DeploymentID:       "deploy-1",
		ActorID:            "user-1",
		OperationKind:      deployment.KindDeploy,
		IdempotencyKeyHash: keyHash,
		RequestHash:        requestHash,
	}

	if err := env.requests.Create(env.ctx, base); err != nil {
		t.Fatalf("create base request: %v", err)
	}

	duplicate := base
	duplicate.ID = "request-duplicate"
	duplicate.RequestHash = strings.Repeat("f", 64)

	err = env.requests.Create(env.ctx, duplicate)
	if !errors.Is(err, repository.ErrIdempotencyConflict) {
		t.Fatalf(
			"duplicate scope: got %v, want ErrIdempotencyConflict",
			err,
		)
	}

	var conflict *repository.IdempotencyConflictError
	if !errors.As(err, &conflict) {
		t.Fatalf("duplicate error type = %T", err)
	}

	if conflict.ProjectID != "project-1" ||
		conflict.ActorID != "user-1" ||
		conflict.OperationKind != deployment.KindDeploy {
		t.Errorf("unexpected duplicate conflict: %+v", conflict)
	}

	if got := countTestRows(t, env.db, "deployment_requests"); got != 1 {
		t.Errorf("request count after duplicate = %d, want 1", got)
	}

	otherActor := base
	otherActor.ID = "request-other-actor"
	otherActor.ActorID = "user-2"
	if err := env.requests.Create(env.ctx, otherActor); err != nil {
		t.Fatalf("create request for other actor: %v", err)
	}

	otherOperation := base
	otherOperation.ID = "request-other-operation"
	otherOperation.OperationKind = deployment.KindRollback
	if err := env.requests.Create(env.ctx, otherOperation); err != nil {
		t.Fatalf("create request for other operation: %v", err)
	}

	createTestProject(t, env.db, "project-2", "node-1", "app-2")
	createTestDeployment(t, env.deployments, repository.Deployment{
		ID:        "deploy-2",
		ProjectID: "project-2",
		ImageTag:  "v1",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateActive,
	})

	otherProject := base
	otherProject.ID = "request-other-project"
	otherProject.ProjectID = "project-2"
	otherProject.DeploymentID = "deploy-2"
	if err := env.requests.Create(env.ctx, otherProject); err != nil {
		t.Fatalf("create request for other project: %v", err)
	}

	if got := countTestRows(t, env.db, "deployment_requests"); got != 4 {
		t.Errorf("request count after scoped creates = %d, want 4", got)
	}

	invalidKeyHash := base
	invalidKeyHash.ID = "request-invalid-key-hash"
	invalidKeyHash.IdempotencyKeyHash = "raw-idempotency-key"

	err = env.requests.Create(env.ctx, invalidKeyHash)
	if !errors.Is(err, deployment.ErrInvalidIdempotencyKey) {
		t.Errorf(
			"invalid key hash: got %v, want ErrInvalidIdempotencyKey",
			err,
		)
	}

	if strings.Contains(err.Error(), "raw-idempotency-key") {
		t.Errorf("invalid key hash error leaked raw key: %q", err.Error())
	}

	invalidFingerprint := base
	invalidFingerprint.ID = "request-invalid-fingerprint"
	invalidFingerprint.RequestHash = "raw-fingerprint"

	err = env.requests.Create(env.ctx, invalidFingerprint)
	if !errors.Is(err, deployment.ErrInvalidRequestFingerprint) {
		t.Errorf(
			"invalid request hash: got %v, want ErrInvalidRequestFingerprint",
			err,
		)
	}

	invalidKind := base
	invalidKind.ID = "request-invalid-kind"
	invalidKind.OperationKind = deployment.Kind("promote")

	err = env.requests.Create(env.ctx, invalidKind)
	if !errors.Is(err, deployment.ErrUnknownKind) {
		t.Errorf(
			"invalid operation kind: got %v, want ErrUnknownKind",
			err,
		)
	}

	missingField := base
	missingField.ID = "request-missing-field"
	missingField.ActorID = ""

	err = env.requests.Create(env.ctx, missingField)
	if !errors.Is(err, repository.ErrInvalidDeploymentRequest) {
		t.Errorf(
			"missing actor: got %v, want ErrInvalidDeploymentRequest",
			err,
		)
	}

	_, err = env.requests.FindByScopeAndKey(
		env.ctx,
		"project-1",
		"missing-actor",
		deployment.KindDeploy,
		keyHash,
	)
	if !errors.Is(err, sql.ErrNoRows) ||
		!errors.Is(err, repository.ErrDeploymentRequestNotFound) {
		t.Errorf(
			"missing scope lookup: got %v, want sql.ErrNoRows/ErrDeploymentRequestNotFound",
			err,
		)
	}

	var notFound *repository.DeploymentRequestNotFoundError
	if !errors.As(err, &notFound) {
		t.Errorf("missing scope error type = %T", err)
	}

	_, err = env.requests.FindByDeploymentID(
		env.ctx,
		"missing-deployment",
	)
	if !errors.Is(err, sql.ErrNoRows) ||
		!errors.Is(err, repository.ErrDeploymentRequestNotFound) {
		t.Errorf(
			"missing deployment lookup: got %v, want sql.ErrNoRows/ErrDeploymentRequestNotFound",
			err,
		)
	}

	if err := env.requests.Create(env.ctx, duplicate); !errors.Is(
		err,
		repository.ErrIdempotencyConflict,
	) {
		t.Errorf("duplicate scope retry: got %v, want conflict", err)
	}

	tx, err := env.db.BeginTx(env.ctx, nil)
	if err != nil {
		t.Fatalf("begin transaction: %v", err)
	}

	txRequests := env.requests.WithTx(tx)

	txRequest := base
	txRequest.ID = "request-tx"
	txRequest.ActorID = "tx-actor"

	if err := txRequests.Create(env.ctx, txRequest); err != nil {
		tx.Rollback()
		t.Fatalf("create request inside transaction: %v", err)
	}

	if _, err := txRequests.FindByScopeAndKey(
		env.ctx,
		"project-1",
		"tx-actor",
		deployment.KindDeploy,
		keyHash,
	); err != nil {
		tx.Rollback()
		t.Fatalf("find request inside transaction: %v", err)
	}

	if err := tx.Rollback(); err != nil {
		t.Fatalf("rollback transaction: %v", err)
	}

	if got := countTestRows(t, env.db, "deployment_requests"); got != 4 {
		t.Errorf(
			"request count after transaction rollback = %d, want 4",
			got,
		)
	}
}
