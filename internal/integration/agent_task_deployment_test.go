package integration_test

import (
	"errors"
	"strings"
	"testing"

	"dockshift/internal/deployment"
	"dockshift/internal/repository"
	"dockshift/internal/service"
)

func TestDeployAndRollbackCreateAgentTasksAtomicallyWithReplay(t *testing.T) {
	env := newAgentTaskTestEnv(t)

	first, err := env.deploymentService.Deploy(env.ctx, service.DeployInput{
		ProjectID:      "project-1",
		ActorID:        "user-1",
		IdempotencyKey: "deploy-key-1",
		ImageTag:       "v1.0.0",
	})
	if err != nil {
		t.Fatalf("deploy project-1: %v", err)
	}

	if first.Replay {
		t.Fatal("first deploy unexpectedly replayed")
	}
	if first.Task == nil {
		t.Fatal("deploy did not create an agent task")
	}
	if first.Task.ID == "" ||
		first.Task.DeploymentID != first.Deployment.ID ||
		first.Task.NodeID != "node-1" ||
		first.Task.Status != "pending" ||
		first.Task.Attempt != 0 ||
		first.Task.MaxAttempts != 3 ||
		first.Task.LeaseToken.Valid ||
		first.Task.LeasedAt.Valid ||
		first.Task.LeaseExpiresAt.Valid ||
		first.Task.CreatedAt == "" ||
		first.Task.UpdatedAt == "" {
		t.Errorf("unexpected created task: %+v", first.Task)
	}
	if first.Deployment.State != deployment.StateQueued {
		t.Errorf("deployment state = %q, want queued", first.Deployment.State)
	}
	if countAgentTaskRows(t, env.db, "deployments") != 1 ||
		countAgentTaskRows(t, env.db, "deployment_requests") != 1 ||
		countAgentTaskRows(t, env.db, "agent_tasks") != 1 {
		t.Fatalf(
			"counts after deploy = deployments:%d requests:%d tasks:%d, want 1/1/1",
			countAgentTaskRows(t, env.db, "deployments"),
			countAgentTaskRows(t, env.db, "deployment_requests"),
			countAgentTaskRows(t, env.db, "agent_tasks"),
		)
	}

	stored, err := env.tasks.FindByDeploymentID(env.ctx, first.Deployment.ID)
	if err != nil {
		t.Fatalf("find task by deployment: %v", err)
	}
	if stored.ID != first.Task.ID {
		t.Errorf("stored task ID = %s, want %s", stored.ID, first.Task.ID)
	}

	replay, err := env.deploymentService.Deploy(env.ctx, service.DeployInput{
		ProjectID:      "project-1",
		ActorID:        "user-1",
		IdempotencyKey: "deploy-key-1",
		ImageTag:       "v1.0.0",
	})
	if err != nil {
		t.Fatalf("replay deploy: %v", err)
	}
	if !replay.Replay {
		t.Error("replay not marked Replay=true")
	}
	if replay.Deployment.ID != first.Deployment.ID ||
		replay.Request.ID != first.Request.ID {
		t.Errorf("replay deployment/request mismatch: %+v", replay)
	}
	if replay.Task == nil || replay.Task.ID != first.Task.ID {
		t.Errorf("replay task = %+v, want %s", replay.Task, first.Task.ID)
	}
	if countAgentTaskRows(t, env.db, "deployments") != 1 ||
		countAgentTaskRows(t, env.db, "deployment_requests") != 1 ||
		countAgentTaskRows(t, env.db, "agent_tasks") != 1 {
		t.Fatal("replay created extra deployment, request, or task rows")
	}

	_, err = env.deploymentService.Deploy(env.ctx, service.DeployInput{
		ProjectID:      "project-1",
		ActorID:        "user-1",
		IdempotencyKey: "deploy-key-1",
		ImageTag:       "v2.0.0",
	})
	if !errors.Is(err, repository.ErrIdempotencyConflict) {
		t.Errorf("conflicting replay error = %v, want ErrIdempotencyConflict", err)
	}
	if countAgentTaskRows(t, env.db, "agent_tasks") != 1 {
		t.Fatal("idempotency conflict created an extra task")
	}

	second, err := env.deploymentService.Deploy(env.ctx, service.DeployInput{
		ProjectID:      "project-2",
		ActorID:        "user-1",
		IdempotencyKey: "deploy-key-2",
		ImageTag:       "v3.0.0",
	})
	if err != nil {
		t.Fatalf("deploy project-2: %v", err)
	}
	if second.Task == nil || second.Task.NodeID != "node-2" {
		t.Errorf("second task node = %+v, want node-2", second.Task)
	}
	if countAgentTaskRows(t, env.db, "deployments") != 2 ||
		countAgentTaskRows(t, env.db, "deployment_requests") != 2 ||
		countAgentTaskRows(t, env.db, "agent_tasks") != 2 {
		t.Fatal("unexpected counts after second project deploy")
	}

	// Prepare a rollback target/current pair on a fresh project.
	createTestProject(t, env.db, "project-rollback", "node-1", "app-rollback")
	createTestDeployment(t, env.deployments, repository.Deployment{
		ID:        "rollback-target",
		ProjectID: "project-rollback",
		ImageTag:  "v1.0.0",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateActive,
	})
	createTestDeployment(t, env.deployments, repository.Deployment{
		ID:        "rollback-current",
		ProjectID: "project-rollback",
		ImageTag:  "v2.0.0",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateActive,
	})
	if err := env.deployments.SetActiveDeployment(
		env.ctx,
		"project-rollback",
		"rollback-current",
	); err != nil {
		t.Fatalf("set active deployment: %v", err)
	}

	rollbackInput := service.RollbackInput{
		ProjectID:          "project-rollback",
		ActorID:            "user-1",
		IdempotencyKey:     "rollback-key-1",
		TargetDeploymentID: "rollback-target",
	}

	rollback, err := env.deploymentService.Rollback(env.ctx, rollbackInput)
	if err != nil {
		t.Fatalf("rollback: %v", err)
	}
	if rollback.Replay {
		t.Fatal("first rollback unexpectedly replayed")
	}
	if rollback.Deployment.Kind != deployment.KindRollback ||
		rollback.Deployment.State != deployment.StateQueued {
		t.Errorf("rollback deployment = %+v", rollback.Deployment)
	}
	if rollback.Task == nil ||
		rollback.Task.DeploymentID != rollback.Deployment.ID ||
		rollback.Task.NodeID != "node-1" ||
		rollback.Task.Status != "pending" ||
		rollback.Task.Attempt != 0 ||
		rollback.Task.MaxAttempts != 3 {
		t.Errorf("rollback task = %+v", rollback.Task)
	}
	if countAgentTaskRows(t, env.db, "deployments") != 5 ||
		countAgentTaskRows(t, env.db, "deployment_requests") != 3 ||
		countAgentTaskRows(t, env.db, "agent_tasks") != 3 {
		t.Fatal("unexpected counts after rollback")
	}

	rollbackReplay, err := env.deploymentService.Rollback(env.ctx, rollbackInput)
	if err != nil {
		t.Fatalf("replay rollback: %v", err)
	}
	if !rollbackReplay.Replay ||
		rollbackReplay.Task == nil ||
		rollbackReplay.Task.ID != rollback.Task.ID {
		t.Errorf("rollback replay mismatch: %+v", rollbackReplay)
	}
	if countAgentTaskRows(t, env.db, "deployments") != 5 ||
		countAgentTaskRows(t, env.db, "deployment_requests") != 3 ||
		countAgentTaskRows(t, env.db, "agent_tasks") != 3 {
		t.Fatal("rollback replay created extra rows")
	}
}

func TestDeployTaskCreationFailureRollsBackEverything(t *testing.T) {
	env := newAgentTaskTestEnv(t)

	if _, err := env.db.ExecContext(env.ctx, `
		CREATE TRIGGER fail_agent_task_insert
		BEFORE INSERT ON agent_tasks
		BEGIN
			SELECT RAISE(ABORT, 'forced agent task insert failure');
		END;
	`); err != nil {
		t.Fatalf("create failure trigger: %v", err)
	}

	input := service.DeployInput{
		ProjectID:      "project-1",
		ActorID:        "user-1",
		IdempotencyKey: "rollback-task-key",
		ImageTag:       "v1",
	}

	_, err := env.deploymentService.Deploy(env.ctx, input)
	if err == nil {
		t.Fatal("expected deploy to fail when task insert fails")
	}
	if !errors.Is(err, service.ErrDeploymentOperationFailed) {
		t.Errorf("deploy failure error = %v, want ErrDeploymentOperationFailed", err)
	}
	if strings.Contains(err.Error(), "forced agent task insert failure") {
		t.Errorf("deploy error leaked raw SQLite detail: %v", err)
	}
	if got := countAgentTaskRows(t, env.db, "deployments"); got != 0 {
		t.Errorf("deployments after failed task insert = %d, want 0", got)
	}
	if got := countAgentTaskRows(t, env.db, "deployment_requests"); got != 0 {
		t.Errorf("requests after failed task insert = %d, want 0", got)
	}
	if got := countAgentTaskRows(t, env.db, "agent_tasks"); got != 0 {
		t.Errorf("tasks after failed task insert = %d, want 0", got)
	}

	if _, err := env.db.ExecContext(env.ctx, `DROP TRIGGER fail_agent_task_insert`); err != nil {
		t.Fatalf("drop failure trigger: %v", err)
	}

	retry, err := env.deploymentService.Deploy(env.ctx, input)
	if err != nil {
		t.Fatalf("deploy after dropping trigger: %v", err)
	}
	if retry.Task == nil || retry.Task.ID == "" {
		t.Fatal("retry deploy did not create task")
	}
	if got := countAgentTaskRows(t, env.db, "deployments"); got != 1 {
		t.Errorf("deployments after retry = %d, want 1", got)
	}
	if got := countAgentTaskRows(t, env.db, "deployment_requests"); got != 1 {
		t.Errorf("requests after retry = %d, want 1", got)
	}
	if got := countAgentTaskRows(t, env.db, "agent_tasks"); got != 1 {
		t.Errorf("tasks after retry = %d, want 1", got)
	}
}

func TestRollbackTaskCreationFailureRollsBackEverything(t *testing.T) {
	env := newAgentTaskTestEnv(t)

	createTestDeployment(t, env.deployments, repository.Deployment{
		ID:        "rb-target",
		ProjectID: "project-1",
		ImageTag:  "v1",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateActive,
	})
	createTestDeployment(t, env.deployments, repository.Deployment{
		ID:        "rb-current",
		ProjectID: "project-1",
		ImageTag:  "v2",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateActive,
	})
	if err := env.deployments.SetActiveDeployment(env.ctx, "project-1", "rb-current"); err != nil {
		t.Fatalf("set active deployment: %v", err)
	}

	if _, err := env.db.ExecContext(env.ctx, `
		CREATE TRIGGER fail_agent_task_insert
		BEFORE INSERT ON agent_tasks
		BEGIN
			SELECT RAISE(ABORT, 'forced agent task insert failure');
		END;
	`); err != nil {
		t.Fatalf("create failure trigger: %v", err)
	}

	input := service.RollbackInput{
		ProjectID:          "project-1",
		ActorID:            "user-1",
		IdempotencyKey:     "rollback-task-key",
		TargetDeploymentID: "rb-target",
	}

	_, err := env.deploymentService.Rollback(env.ctx, input)
	if err == nil {
		t.Fatal("expected rollback to fail when task insert fails")
	}
	if !errors.Is(err, service.ErrDeploymentOperationFailed) {
		t.Errorf("rollback failure = %v, want ErrDeploymentOperationFailed", err)
	}
	if countAgentTaskRows(t, env.db, "deployments") != 2 ||
		countAgentTaskRows(t, env.db, "deployment_requests") != 0 ||
		countAgentTaskRows(t, env.db, "agent_tasks") != 0 {
		t.Fatal("failed rollback left partial rows")
	}

	if _, err := env.db.ExecContext(env.ctx, `DROP TRIGGER fail_agent_task_insert`); err != nil {
		t.Fatalf("drop failure trigger: %v", err)
	}

	if _, err := env.deploymentService.Rollback(env.ctx, input); err != nil {
		t.Fatalf("rollback after dropping trigger: %v", err)
	}
	if countAgentTaskRows(t, env.db, "deployments") != 3 ||
		countAgentTaskRows(t, env.db, "deployment_requests") != 1 ||
		countAgentTaskRows(t, env.db, "agent_tasks") != 1 {
		t.Fatal("rollback retry row counts mismatch")
	}
}

func TestDeployInvalidProjectNodeReturnsTypedErrorAndRollsBack(t *testing.T) {
	env := newAgentTaskTestEnv(t)

	if _, err := env.db.ExecContext(env.ctx, `PRAGMA foreign_keys = OFF`); err != nil {
		t.Fatalf("disable foreign keys for fixture setup: %v", err)
	}

	createTestProject(t, env.db, "project-empty-node", "", "app-empty-node")
	createTestProject(t, env.db, "project-missing-node", "missing-node", "app-missing-node")

	if _, err := env.db.ExecContext(env.ctx, `PRAGMA foreign_keys = ON`); err != nil {
		t.Fatalf("re-enable foreign keys: %v", err)
	}

	t.Cleanup(func() {
		_, _ = env.db.ExecContext(
			env.ctx,
			`DELETE FROM projects WHERE id IN ('project-empty-node', 'project-missing-node')`,
		)
	})

	for _, tc := range []struct {
		name      string
		projectID string
	}{
		{name: "empty node", projectID: "project-empty-node"},
		{name: "missing node", projectID: "project-missing-node"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := env.deploymentService.Deploy(env.ctx, service.DeployInput{
				ProjectID:      tc.projectID,
				ActorID:        "user-1",
				IdempotencyKey: "key-" + tc.projectID,
				ImageTag:       "v1",
			})
			if !errors.Is(err, repository.ErrInvalidProjectNode) {
				t.Fatalf(
					"deploy error = %v, want ErrInvalidProjectNode",
					err,
				)
			}

			var invalid *repository.InvalidProjectNodeError
			if !errors.As(err, &invalid) {
				t.Errorf("error type = %T, want *InvalidProjectNodeError", err)
			}

			if got := countAgentTaskRows(t, env.db, "deployments"); got != 0 {
				t.Errorf("deployments after invalid node failure = %d, want 0", got)
			}
			if got := countAgentTaskRows(t, env.db, "deployment_requests"); got != 0 {
				t.Errorf("requests after invalid node failure = %d, want 0", got)
			}
			if got := countAgentTaskRows(t, env.db, "agent_tasks"); got != 0 {
				t.Errorf("tasks after invalid node failure = %d, want 0", got)
			}
		})
	}
}
