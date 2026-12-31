package integration_test

import (
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"dockshift/internal/deployment"
	"dockshift/internal/repository"
	"dockshift/internal/service"
)

func TestMilestone3DeployAndRollbackConcurrentInProgress(t *testing.T) {
	env := setupRollbackTestEnv(t)

	const workers = 2
	type outcome struct {
		kind   string
		result *service.DeploymentOperationResult
		err    error
	}
	outcomes := make([]outcome, workers)
	start := make(chan struct{})
	var wg sync.WaitGroup

	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		res, err := env.service.Deploy(env.ctx, service.DeployInput{
			ProjectID:      "project-1",
			ActorID:        "user-1",
			IdempotencyKey: "m3-concurrent-deploy",
			ImageTag:       "v-next",
		})
		outcomes[0] = outcome{kind: "deploy", result: res, err: err}
	}()
	go func() {
		defer wg.Done()
		<-start
		res, err := env.service.Rollback(env.ctx, service.RollbackInput{
			ProjectID:          "project-1",
			ActorID:            "user-1",
			IdempotencyKey:     "m3-concurrent-rollback",
			TargetDeploymentID: rollbackTargetID,
		})
		outcomes[1] = outcome{kind: "rollback", result: res, err: err}
	}()

	close(start)
	wg.Wait()

	var winner *outcome
	var inProgress int
	for i := range outcomes {
		got := outcomes[i]
		switch {
		case got.err == nil:
			if got.result == nil || got.result.Replay {
				t.Fatalf("%s unexpectedly replayed/nil: %+v", got.kind, got.result)
			}
			if winner != nil {
				t.Fatalf("both operations succeeded: winner=%s second=%s", winner.kind, got.kind)
			}
			copy := got
			winner = &copy
		case errors.Is(got.err, repository.ErrDeploymentInProgress):
			inProgress++
			var depErr *repository.DeploymentInProgressError
			if !errors.As(got.err, &depErr) {
				t.Fatalf("%s in-progress error type=%T want *DeploymentInProgressError", got.kind, got.err)
			}
		default:
			t.Fatalf("%s unexpected error: %v", got.kind, got.err)
		}
	}

	if winner == nil {
		t.Fatal("expected exactly one winning operation")
	}
	if inProgress != 1 {
		t.Fatalf("in-progress conflicts=%d want 1", inProgress)
	}

	deployments, err := env.deployments.ListByProjectID(env.ctx, "project-1")
	if err != nil {
		t.Fatalf("list deployments: %v", err)
	}
	inProgressCount := 0
	for _, d := range deployments {
		if d.State == deployment.StateQueued || d.State == deployment.StatePulling || d.State == deployment.StateStarting || d.State == deployment.StateHealthcheck {
			inProgressCount++
		}
	}
	if inProgressCount != 1 {
		t.Fatalf("in-progress deployments=%d want 1", inProgressCount)
	}
	if len(deployments) != 3 {
		t.Fatalf("deployment count=%d want 3 (2 fixtures + 1 winner)", len(deployments))
	}

	var requestCount int
	if err := env.db.QueryRowContext(env.ctx, `SELECT COUNT(*) FROM deployment_requests WHERE project_id = ?`, "project-1").Scan(&requestCount); err != nil {
		t.Fatalf("count requests: %v", err)
	}
	if requestCount != 1 {
		t.Fatalf("request count=%d want 1 (only winner)", requestCount)
	}
	_ = fmt.Sprintf
	_ = time.Now
}

func TestMilestone3CompletedAndFailedTasksCannotBeClaimedAgain(t *testing.T) {
	env := newAgentTaskTestEnv(t)

	// Completed task
	completed := createLeasedDeploymentTask(t, env, "task-completed", "deploy-completed", "project-1", "node-1")
	for _, st := range []deployment.State{deployment.StatePulling, deployment.StateStarting, deployment.StateHealthcheck, deployment.StateActive} {
		ver := mustFindDeployment(t, env, completed.DeploymentID).StateVersion
		mustReportDeploymentState(t, env, completed.DeploymentID, completed.TaskID, "node-1", completed.LeaseToken, st, ver, "")
	}
	taskRecord := mustFindTask(t, env, completed.TaskID)
	if taskRecord.Status != "completed" {
		t.Fatalf("completed task status=%s", taskRecord.Status)
	}

	// Failed task
	failed := createLeasedDeploymentTask(t, env, "task-failed", "deploy-failed", "project-1", "node-1")
	mustReportDeploymentState(t, env, failed.DeploymentID, failed.TaskID, "node-1", failed.LeaseToken, deployment.StatePulling, 0, "")
	failedVer := mustFindDeployment(t, env, failed.DeploymentID).StateVersion
	mustReportDeploymentState(t, env, failed.DeploymentID, failed.TaskID, "node-1", failed.LeaseToken, deployment.StateFailed, failedVer, "boom")
	failedRecord := mustFindTask(t, env, failed.TaskID)
	if failedRecord.Status != "failed" {
		t.Fatalf("failed task status=%s", failedRecord.Status)
	}

	// No pending task should be claimable.
	got, err := env.taskService.Poll(env.ctx, "node-1")
	if err != nil {
		t.Fatalf("poll after terminal tasks: %v", err)
	}
	if got != nil {
		t.Fatalf("expected no task claim, got %+v", got)
	}
	// Terminal task rows must remain terminal (not re-queued).
	completedAfter := mustFindTask(t, env, completed.TaskID)
	if completedAfter.Status != "completed" || completedAfter.Attempt != 1 {
		t.Fatalf("completed task mutated after poll: %+v", completedAfter)
	}
	failedAfter := mustFindTask(t, env, failed.TaskID)
	if failedAfter.Status != "failed" || failedAfter.Attempt != 1 {
		t.Fatalf("failed task mutated after poll: %+v", failedAfter)
	}
}
