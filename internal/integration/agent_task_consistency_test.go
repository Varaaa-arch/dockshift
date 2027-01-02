package integration_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dockshift/internal/deployment"
	"dockshift/internal/repository"
	"dockshift/internal/service"
	"dockshift/internal/storage"
	"dockshift/migrations"
)

func TestAgentTaskFIFOStableTieBreakerAndReopen(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "agent-task-fifo.db")

	open := func() *sql.DB {
		db, err := storage.OpenSQLite(ctx, path)
		if err != nil {
			t.Fatalf("open database: %v", err)
		}
		if err := storage.MigrateUp(ctx, db, migrations.Files); err != nil {
			db.Close()
			t.Fatalf("migrate database: %v", err)
		}
		return db
	}

	db := open()

	createTestNode(t, db, "node-1")
	createTestProject(t, db, "project-fifo-1", "node-1", "fifo-app-1")
	createTestProject(t, db, "project-fifo-2", "node-1", "fifo-app-2")
	createTestProject(t, db, "project-fifo-3", "node-1", "fifo-app-3")

	deployments := repository.NewDeploymentRepository(db)
	tasks := repository.NewAgentTaskRepository(db)

	// All timestamps are identical. IDs are deliberately inserted in
	// reverse lexicographic order so UUID/ID ordering would pick task-a
	// first, while insertion order (SQLite rowid) must pick task-z first.
	insertionOrder := []struct {
		taskID       string
		deploymentID string
		projectID    string
	}{
		{taskID: "task-z", deploymentID: "deploy-z", projectID: "project-fifo-1"},
		{taskID: "task-a", deploymentID: "deploy-a", projectID: "project-fifo-2"},
		{taskID: "task-m", deploymentID: "deploy-m", projectID: "project-fifo-3"},
	}
	const identicalCreatedAt = "2026-01-01 00:00:00"

	for _, item := range insertionOrder {
		createTestDeployment(t, deployments, repository.Deployment{
			ID:        item.deploymentID,
			ProjectID: item.projectID,
			ImageTag:  "v1",
			Kind:      deployment.KindDeploy,
			State:     deployment.StateQueued,
		})

		if err := tasks.Create(ctx, repository.AgentTask{
			ID:           item.taskID,
			DeploymentID: item.deploymentID,
			NodeID:       "node-1",
			Status:       "pending",
			Attempt:      0,
			MaxAttempts:  3,
			CreatedAt:    identicalCreatedAt,
			UpdatedAt:    identicalCreatedAt,
		}); err != nil {
			t.Fatalf("create task %s: %v", item.taskID, err)
		}
	}

	if err := db.Close(); err != nil {
		t.Fatalf("close database before reopen: %v", err)
	}

	db = open()
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close reopened database: %v", err)
		}
	})

	tasks = repository.NewAgentTaskRepository(db)
	deployments = repository.NewDeploymentRepository(db)
	projects := repository.NewProjectRepository(db)
	clock := newTestClock(time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC))
	taskService := service.NewAgentTaskService(
		tasks,
		deployments,
		projects,
		service.WithAgentTaskClock(clock.Now),
	)

	for index, want := range insertionOrder {
		assignment, err := taskService.Poll(ctx, "node-1")
		if err != nil || assignment == nil {
			t.Fatalf(
				"poll %d after reopen: assignment=%+v err=%v",
				index,
				assignment,
				err,
			)
		}
		if assignment.TaskID != want.taskID {
			t.Fatalf(
				"poll %d claimed %q, want %q (insertion order %q)",
				index,
				assignment.TaskID,
				want.taskID,
				insertionOrder,
			)
		}

		failed, err := taskService.Fail(
			ctx,
			assignment.TaskID,
			"node-1",
			assignment.LeaseToken,
		)
		if err != nil {
			t.Fatalf("clear lease for %s: %v", assignment.TaskID, err)
		}
		if failed.Status != "failed" {
			t.Fatalf("task %s status = %q, want failed", assignment.TaskID, failed.Status)
		}
	}

	none, err := taskService.Poll(ctx, "node-1")
	if err != nil || none != nil {
		t.Errorf("poll after draining queue = %+v, %v, want nil,nil", none, err)
	}

	if countTestRows(t, db, "agent_tasks") != 3 ||
		countTestRows(t, db, "deployments") != 3 {
		t.Fatal("unexpected task/deployment counts after FIFO test")
	}
}

func TestAgentTaskCompleteRejectsNonActiveDeployment(t *testing.T) {
	states := []deployment.State{
		deployment.StateQueued,
		deployment.StatePulling,
		deployment.StateStarting,
		deployment.StateHealthcheck,
		deployment.StateFailed,
		deployment.StateRolledBack,
	}

	for _, state := range states {
		t.Run(string(state), func(t *testing.T) {
			env := newAgentTaskTestEnv(t)

			createTaskFixture(
				t,
				env,
				"task-complete",
				"deploy-complete",
				"project-complete",
				"node-1",
				"2026-01-01 00:00:01",
			)

			switch state {
			case deployment.StateQueued:
				// Already queued from fixture.
			case deployment.StateFailed:
				if _, _, err := env.deployments.UpdateState(
					env.ctx,
					"deploy-complete",
					deployment.StateFailed,
					deployment.SourceServer,
					0,
				); err != nil {
					t.Fatalf("transition deployment to failed: %v", err)
				}
			case deployment.StateRolledBack:
				active := moveTaskDeploymentTo(
					t,
					env,
					"deploy-complete",
					deployment.StateActive,
				)
				if _, _, err := env.deployments.UpdateState(
					env.ctx,
					"deploy-complete",
					deployment.StateRolledBack,
					deployment.SourceServer,
					active.StateVersion,
				); err != nil {
					t.Fatalf("transition deployment to rolled_back: %v", err)
				}
			default:
				moveTaskDeploymentTo(
					t,
					env,
					"deploy-complete",
					state,
				)
			}

			beforeDeployment, err := env.deployments.FindByID(
				env.ctx,
				"deploy-complete",
			)
			if err != nil {
				t.Fatalf("find deployment before poll: %v", err)
			}

			claimed, err := env.taskService.Poll(env.ctx, "node-1")
			if err != nil || claimed == nil {
				t.Fatalf("poll task: %+v, %v", claimed, err)
			}

			completed, err := env.taskService.Complete(
				env.ctx,
				claimed.TaskID,
				"node-1",
				claimed.LeaseToken,
			)
			if err == nil {
				t.Fatal("Complete succeeded on non-active deployment")
			}
			if completed != nil {
				t.Errorf("Complete returned task on failure: %+v", completed)
			}
			if !errors.Is(err, repository.ErrTaskDeploymentState) {
				t.Errorf(
					"Complete error = %v, want ErrTaskDeploymentState",
					err,
				)
			}
			var stateErr *repository.TaskDeploymentStateError
			if !errors.As(err, &stateErr) {
				t.Errorf(
					"Complete error type = %T, want *TaskDeploymentStateError",
					err,
				)
			} else if stateErr.Operation != "complete" ||
				stateErr.TaskID != "task-complete" ||
				stateErr.DeploymentID != "deploy-complete" ||
				stateErr.State != state ||
				(stateErr.Required != deployment.StateActive && stateErr.Required != deployment.StateHealthy) {
				t.Errorf("Complete state error mismatch: %+v", stateErr)
			}

			taskRecord, err := env.tasks.FindByID(env.ctx, "task-complete")
			if err != nil {
				t.Fatalf("find task after rejected Complete: %v", err)
			}
			if taskRecord.Status != "leased" ||
				taskRecord.Attempt != 1 ||
				!taskRecord.LeaseToken.Valid ||
				taskRecord.LeaseToken.String != claimed.LeaseToken {
				t.Errorf("rejected Complete mutated task: %+v", taskRecord)
			}

			afterDeployment, err := env.deployments.FindByID(
				env.ctx,
				"deploy-complete",
			)
			if err != nil {
				t.Fatalf("find deployment after rejected Complete: %v", err)
			}
			if afterDeployment.State != beforeDeployment.State ||
				afterDeployment.StateVersion != beforeDeployment.StateVersion ||
				afterDeployment.ErrorMessage != beforeDeployment.ErrorMessage ||
				afterDeployment.FinishedAt != beforeDeployment.FinishedAt {
				t.Errorf(
					"rejected Complete mutated deployment: before=%+v after=%+v",
					beforeDeployment,
					afterDeployment,
				)
			}
		})
	}
}

func TestAgentTaskCompleteSucceedsWhenDeploymentActive(t *testing.T) {
	env := newAgentTaskTestEnv(t)

	createTaskFixture(
		t,
		env,
		"task-complete-active",
		"deploy-complete-active",
		"project-complete-active",
		"node-1",
		"2026-01-01 00:00:01",
	)

	active := moveTaskDeploymentTo(
		t,
		env,
		"deploy-complete-active",
		deployment.StateActive,
	)

	claimed, err := env.taskService.Poll(env.ctx, "node-1")
	if err != nil || claimed == nil {
		t.Fatalf("poll task: %+v, %v", claimed, err)
	}

	completed, err := env.taskService.Complete(
		env.ctx,
		claimed.TaskID,
		"node-1",
		claimed.LeaseToken,
	)
	if err != nil {
		t.Fatalf("Complete on active deployment: %v", err)
	}
	if completed.Status != "completed" ||
		completed.Attempt != 1 ||
		completed.LeaseToken.Valid ||
		completed.LeasedAt.Valid ||
		completed.LeaseExpiresAt.Valid {
		t.Errorf("completed task mismatch: %+v", completed)
	}

	storedDeployment, err := env.deployments.FindByID(
		env.ctx,
		"deploy-complete-active",
	)
	if err != nil {
		t.Fatalf("find active deployment: %v", err)
	}
	if storedDeployment.State != deployment.StateActive ||
		storedDeployment.StateVersion != active.StateVersion {
		t.Errorf("Complete mutated deployment: %+v", storedDeployment)
	}

	if _, err := env.taskService.Complete(
		env.ctx,
		claimed.TaskID,
		"node-1",
		claimed.LeaseToken,
	); !errors.Is(err, repository.ErrInvalidLease) {
		t.Errorf("second Complete error = %v, want ErrInvalidLease", err)
	}
}

func TestAgentTaskFailTransitionsInProgressDeploymentAtomically(t *testing.T) {
	states := []deployment.State{
		deployment.StateQueued,
		deployment.StatePulling,
		deployment.StateStarting,
		deployment.StateHealthcheck,
	}

	for _, state := range states {
		t.Run(string(state), func(t *testing.T) {
			env := newAgentTaskTestEnv(t)

			createTaskFixture(
				t,
				env,
				"task-fail",
				"deploy-fail",
				"project-fail",
				"node-1",
				"2026-01-01 00:00:01",
			)

			if state != deployment.StateQueued {
				moveTaskDeploymentTo(
					t,
					env,
					"deploy-fail",
					state,
				)
			}

			beforeDeployment, err := env.deployments.FindByID(
				env.ctx,
				"deploy-fail",
			)
			if err != nil {
				t.Fatalf("find deployment before poll: %v", err)
			}

			claimed, err := env.taskService.Poll(env.ctx, "node-1")
			if err != nil || claimed == nil {
				t.Fatalf("poll task: %+v, %v", claimed, err)
			}

			failed, err := env.taskService.Fail(
				env.ctx,
				claimed.TaskID,
				"node-1",
				claimed.LeaseToken,
			)
			if err != nil {
				t.Fatalf("Fail task: %v", err)
			}
			if failed.Status != "failed" ||
				failed.Attempt != 1 ||
				failed.LeaseToken.Valid ||
				failed.LeasedAt.Valid ||
				failed.LeaseExpiresAt.Valid {
				t.Errorf("failed task mismatch: %+v", failed)
			}

			afterDeployment, err := env.deployments.FindByID(
				env.ctx,
				"deploy-fail",
			)
			if err != nil {
				t.Fatalf("find deployment after Fail: %v", err)
			}
			if afterDeployment.State != deployment.StateFailed ||
				afterDeployment.StateVersion != beforeDeployment.StateVersion+1 ||
				!afterDeployment.ErrorMessage.Valid ||
				!strings.Contains(afterDeployment.ErrorMessage.String, "agent task failed") ||
				!afterDeployment.FinishedAt.Valid {
				t.Errorf(
					"failed deployment mismatch: before=%+v after=%+v",
					beforeDeployment,
					afterDeployment,
				)
			}

			if _, err := env.taskService.ValidateLease(
				env.ctx,
				claimed.TaskID,
				"node-1",
				claimed.LeaseToken,
			); !errors.Is(err, repository.ErrInvalidLease) {
				t.Errorf("token accepted after Fail: %v", err)
			}

			none, err := env.taskService.Poll(env.ctx, "node-1")
			if err != nil || none != nil {
				t.Errorf("poll after Fail = %+v, %v, want nil,nil", none, err)
			}
		})
	}
}

func TestAgentTaskFailRejectsDeploymentStatesThatCannotFail(t *testing.T) {
	cases := []struct {
		name      string
		setup     func(t *testing.T, env *agentTaskTestEnv)
		wantError error
	}{
		{
			name: "active",
			setup: func(t *testing.T, env *agentTaskTestEnv) {
				moveTaskDeploymentTo(
					t,
					env,
					"deploy-fail",
					deployment.StateActive,
				)
			},
			wantError: deployment.ErrInvalidTransition,
		},
		{
			name: "rolled_back",
			setup: func(t *testing.T, env *agentTaskTestEnv) {
				active := moveTaskDeploymentTo(
					t,
					env,
					"deploy-fail",
					deployment.StateActive,
				)
				if _, _, err := env.deployments.UpdateState(
					env.ctx,
					"deploy-fail",
					deployment.StateRolledBack,
					deployment.SourceServer,
					active.StateVersion,
				); err != nil {
					t.Fatalf("transition deployment to rolled_back: %v", err)
				}
			},
			wantError: deployment.ErrTerminalState,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newAgentTaskTestEnv(t)

			createTaskFixture(
				t,
				env,
				"task-fail",
				"deploy-fail",
				"project-fail",
				"node-1",
				"2026-01-01 00:00:01",
			)
			tc.setup(t, env)

			beforeDeployment, err := env.deployments.FindByID(
				env.ctx,
				"deploy-fail",
			)
			if err != nil {
				t.Fatalf("find deployment before poll: %v", err)
			}

			claimed, err := env.taskService.Poll(env.ctx, "node-1")
			if err != nil || claimed == nil {
				t.Fatalf("poll task: %+v, %v", claimed, err)
			}

			failed, err := env.taskService.Fail(
				env.ctx,
				claimed.TaskID,
				"node-1",
				claimed.LeaseToken,
			)
			if err == nil {
				t.Fatal("Fail succeeded on deployment that cannot fail")
			}
			if failed != nil {
				t.Errorf("Fail returned task on failure: %+v", failed)
			}
			if !errors.Is(err, tc.wantError) {
				t.Errorf("Fail error = %v, want %v", err, tc.wantError)
			}

			taskRecord, err := env.tasks.FindByID(env.ctx, "task-fail")
			if err != nil {
				t.Fatalf("find task after rejected Fail: %v", err)
			}
			if taskRecord.Status != "leased" ||
				taskRecord.Attempt != 1 ||
				!taskRecord.LeaseToken.Valid ||
				taskRecord.LeaseToken.String != claimed.LeaseToken {
				t.Errorf("rejected Fail mutated task: %+v", taskRecord)
			}

			afterDeployment, err := env.deployments.FindByID(
				env.ctx,
				"deploy-fail",
			)
			if err != nil {
				t.Fatalf("find deployment after rejected Fail: %v", err)
			}
			if afterDeployment.State != beforeDeployment.State ||
				afterDeployment.StateVersion != beforeDeployment.StateVersion ||
				afterDeployment.ErrorMessage != beforeDeployment.ErrorMessage ||
				afterDeployment.FinishedAt != beforeDeployment.FinishedAt {
				t.Errorf(
					"rejected Fail mutated deployment: before=%+v after=%+v",
					beforeDeployment,
					afterDeployment,
				)
			}
		})
	}
}

func TestAgentTaskFailOnAlreadyFailedDeploymentIsIdempotent(t *testing.T) {
	env := newAgentTaskTestEnv(t)

	createTaskFixture(
		t,
		env,
		"task-fail-idempotent",
		"deploy-fail-idempotent",
		"project-fail-idempotent",
		"node-1",
		"2026-01-01 00:00:01",
	)

	if _, _, err := env.deployments.UpdateState(
		env.ctx,
		"deploy-fail-idempotent",
		deployment.StateFailed,
		deployment.SourceServer,
		0,
	); err != nil {
		t.Fatalf("transition deployment to failed: %v", err)
	}

	beforeDeployment, err := env.deployments.FindByID(
		env.ctx,
		"deploy-fail-idempotent",
	)
	if err != nil {
		t.Fatalf("find failed deployment before poll: %v", err)
	}

	claimed, err := env.taskService.Poll(env.ctx, "node-1")
	if err != nil || claimed == nil {
		t.Fatalf("poll task: %+v, %v", claimed, err)
	}

	failed, err := env.taskService.Fail(
		env.ctx,
		claimed.TaskID,
		"node-1",
		claimed.LeaseToken,
	)
	if err != nil {
		t.Fatalf("Fail on already failed deployment: %v", err)
	}
	if failed.Status != "failed" || failed.LeaseToken.Valid {
		t.Errorf("failed task mismatch: %+v", failed)
	}

	afterDeployment, err := env.deployments.FindByID(
		env.ctx,
		"deploy-fail-idempotent",
	)
	if err != nil {
		t.Fatalf("find failed deployment after Fail: %v", err)
	}
	if afterDeployment.State != deployment.StateFailed ||
		afterDeployment.StateVersion != beforeDeployment.StateVersion ||
		afterDeployment.ErrorMessage != beforeDeployment.ErrorMessage ||
		afterDeployment.FinishedAt != beforeDeployment.FinishedAt {
		t.Errorf(
			"idempotent Fail mutated deployment: before=%+v after=%+v",
			beforeDeployment,
			afterDeployment,
		)
	}
}

func TestAgentTaskFailRollsBackDeploymentOnTaskUpdateFailure(t *testing.T) {
	env := newAgentTaskTestEnv(t)

	createTaskFixture(
		t,
		env,
		"task-fail-rollback",
		"deploy-fail-rollback",
		"project-fail-rollback",
		"node-1",
		"2026-01-01 00:00:01",
	)

	moveTaskDeploymentTo(
		t,
		env,
		"deploy-fail-rollback",
		deployment.StatePulling,
	)

	beforeDeployment, err := env.deployments.FindByID(
		env.ctx,
		"deploy-fail-rollback",
	)
	if err != nil {
		t.Fatalf("find deployment before poll: %v", err)
	}

	claimed, err := env.taskService.Poll(env.ctx, "node-1")
	if err != nil || claimed == nil {
		t.Fatalf("poll task: %+v, %v", claimed, err)
	}

	if _, err := env.db.ExecContext(env.ctx, `
		CREATE TRIGGER fail_agent_task_update
		BEFORE UPDATE OF status ON agent_tasks
		WHEN NEW.status = 'failed'
		BEGIN
			SELECT RAISE(ABORT, 'forced agent task fail update failure');
		END;
	`); err != nil {
		t.Fatalf("create task update failure trigger: %v", err)
	}

	if _, err := env.taskService.Fail(
		env.ctx,
		claimed.TaskID,
		"node-1",
		claimed.LeaseToken,
	); err == nil {
		t.Fatal("expected Fail to fail when task update is aborted")
	}

	afterFailedAttempt, err := env.deployments.FindByID(
		env.ctx,
		"deploy-fail-rollback",
	)
	if err != nil {
		t.Fatalf("find deployment after failed Fail: %v", err)
	}
	if afterFailedAttempt.State != deployment.StatePulling ||
		afterFailedAttempt.StateVersion != beforeDeployment.StateVersion ||
		afterFailedAttempt.ErrorMessage.Valid ||
		afterFailedAttempt.FinishedAt.Valid {
		t.Errorf(
			"deployment not rolled back: before=%+v after=%+v",
			beforeDeployment,
			afterFailedAttempt,
		)
	}

	taskRecord, err := env.tasks.FindByID(env.ctx, "task-fail-rollback")
	if err != nil {
		t.Fatalf("find task after failed Fail: %v", err)
	}
	if taskRecord.Status != "leased" ||
		taskRecord.Attempt != 1 ||
		!taskRecord.LeaseToken.Valid ||
		taskRecord.LeaseToken.String != claimed.LeaseToken {
		t.Errorf("task not rolled back after failed Fail: %+v", taskRecord)
	}

	if _, err := env.db.ExecContext(
		env.ctx,
		`DROP TRIGGER fail_agent_task_update`,
	); err != nil {
		t.Fatalf("drop task update failure trigger: %v", err)
	}

	failed, err := env.taskService.Fail(
		env.ctx,
		claimed.TaskID,
		"node-1",
		claimed.LeaseToken,
	)
	if err != nil {
		t.Fatalf("Fail after dropping trigger: %v", err)
	}
	if failed.Status != "failed" || failed.LeaseToken.Valid {
		t.Errorf("failed task after retry: %+v", failed)
	}

	finalDeployment, err := env.deployments.FindByID(
		env.ctx,
		"deploy-fail-rollback",
	)
	if err != nil {
		t.Fatalf("find final deployment: %v", err)
	}
	if finalDeployment.State != deployment.StateFailed ||
		finalDeployment.StateVersion != beforeDeployment.StateVersion+1 ||
		!finalDeployment.ErrorMessage.Valid ||
		!finalDeployment.FinishedAt.Valid {
		t.Errorf("final deployment mismatch: %+v", finalDeployment)
	}
}
