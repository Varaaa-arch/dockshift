package integration_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"dockshift/internal/deployment"
	"dockshift/internal/repository"
	"dockshift/internal/service"
	"dockshift/internal/storage"
	"dockshift/migrations"
)

func TestAgentTaskRepositoryTypedErrors(t *testing.T) {
	env := newAgentTaskTestEnv(t)

	_, err := env.tasks.FindByID(env.ctx, "missing-task")
	if !errors.Is(err, repository.ErrTaskNotFound) ||
		!errors.Is(err, sql.ErrNoRows) {
		t.Errorf("FindByID missing error = %v, want ErrTaskNotFound/sql.ErrNoRows", err)
	}
	var notFound *repository.TaskNotFoundError
	if !errors.As(err, &notFound) {
		t.Errorf("FindByID missing error type = %T, want *TaskNotFoundError", err)
	}

	_, err = env.tasks.FindByDeploymentID(env.ctx, "missing-deployment")
	if !errors.Is(err, repository.ErrTaskNotFound) {
		t.Errorf("FindByDeploymentID missing error = %v, want ErrTaskNotFound", err)
	}

	_, err = env.tasks.ClaimNext(
		env.ctx,
		"node-1",
		env.clock.Now(),
		time.Minute,
	)
	if !errors.Is(err, repository.ErrNoTaskAvailable) {
		t.Errorf("empty claim error = %v, want ErrNoTaskAvailable", err)
	}

	createTaskFixture(
		t,
		env,
		"task-1",
		"deploy-1",
		"project-typed-1",
		"node-1",
		"2026-01-01 00:00:01",
	)

	claimed, err := env.tasks.ClaimNext(
		env.ctx,
		"node-1",
		env.clock.Now(),
		time.Minute,
	)
	if err != nil {
		t.Fatalf("claim task: %v", err)
	}

	_, err = env.tasks.ClaimNext(
		env.ctx,
		"node-1",
		env.clock.Now(),
		time.Minute,
	)
	if !errors.Is(err, repository.ErrTaskAlreadyLeased) {
		t.Errorf("second claim error = %v, want ErrTaskAlreadyLeased", err)
	}
	var alreadyLeased *repository.TaskAlreadyLeasedError
	if !errors.As(err, &alreadyLeased) || alreadyLeased.TaskID != claimed.ID {
		t.Errorf("already leased error = %#v", err)
	}

	if err := env.tasks.Create(env.ctx, repository.AgentTask{
		ID:           "task-duplicate-deployment",
		DeploymentID: claimed.DeploymentID,
		NodeID:       "node-2",
	}); !errors.Is(err, repository.ErrConcurrentTaskConflict) {
		t.Errorf("duplicate deployment task error = %v, want ErrConcurrentTaskConflict", err)
	}

	if err := env.tasks.Create(env.ctx, repository.AgentTask{
		ID:           "task-missing-node",
		DeploymentID: claimed.DeploymentID,
		NodeID:       "node-missing",
	}); !errors.Is(err, repository.ErrInvalidProjectNode) {
		t.Errorf("missing node task error = %v, want ErrInvalidProjectNode", err)
	}

	createTestProject(t, env.db, "project-typed-2", "node-2", "typed-app-2")
	createTestDeployment(t, env.deployments, repository.Deployment{
		ID:        "deploy-2",
		ProjectID: "project-typed-2",
		ImageTag:  "v1",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateQueued,
	})
	if err := env.tasks.Create(env.ctx, repository.AgentTask{
		ID:           "task-exhausted",
		DeploymentID: "deploy-2",
		NodeID:       "node-2",
		Status:       "pending",
		Attempt:      3,
		MaxAttempts:  3,
	}); err != nil {
		t.Fatalf("create exhausted pending task: %v", err)
	}

	_, err = env.tasks.ClaimNext(
		env.ctx,
		"node-2",
		env.clock.Now(),
		time.Minute,
	)
	if !errors.Is(err, repository.ErrTaskMaxAttemptsExceeded) {
		t.Errorf("exhausted claim error = %v, want ErrTaskMaxAttemptsExceeded", err)
	}
	var maxAttempts *repository.MaxAttemptsExceededError
	if !errors.As(err, &maxAttempts) ||
		maxAttempts.Attempt != 3 ||
		maxAttempts.MaxAttempts != 3 {
		t.Errorf("max attempts error = %#v", err)
	}

	_, err = env.tasks.RenewLease(
		env.ctx,
		claimed.ID,
		"node-1",
		"wrong-token",
		env.clock.Now(),
		time.Minute,
	)
	if !errors.Is(err, repository.ErrInvalidLease) {
		t.Errorf("wrong token renew error = %v, want ErrInvalidLease", err)
	}

	_, err = env.tasks.RenewLease(
		env.ctx,
		claimed.ID,
		"node-2",
		claimed.LeaseToken.String,
		env.clock.Now(),
		time.Minute,
	)
	if !errors.Is(err, repository.ErrInvalidLease) {
		t.Errorf("other node renew error = %v, want ErrInvalidLease", err)
	}

	_, err = env.tasks.RenewLease(
		env.ctx,
		claimed.ID,
		"node-1",
		claimed.LeaseToken.String,
		env.clock.Now().Add(time.Minute+time.Second),
		time.Minute,
	)
	if !errors.Is(err, repository.ErrLeaseExpired) {
		t.Errorf("expired renew error = %v, want ErrLeaseExpired", err)
	}

	// A leased insert on a node that already owns an active lease must be
	// rejected by the partial unique index and classified as a conflict.
	createTestProject(t, env.db, "project-typed-3", "node-1", "typed-app-3")
	createTestDeployment(t, env.deployments, repository.Deployment{
		ID:        "deploy-3",
		ProjectID: "project-typed-3",
		ImageTag:  "v1",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateQueued,
	})
	if err := env.tasks.Create(env.ctx, repository.AgentTask{
		ID:             "task-second-leased",
		DeploymentID:   "deploy-3",
		NodeID:         "node-1",
		Status:         "leased",
		Attempt:        1,
		MaxAttempts:    3,
		LeaseToken:     sql.NullString{String: "token", Valid: true},
		LeasedAt:       sql.NullString{String: "2026-01-02 00:00:00", Valid: true},
		LeaseExpiresAt: sql.NullString{String: "2026-01-02 00:01:00", Valid: true},
	}); !errors.Is(err, repository.ErrConcurrentTaskConflict) {
		t.Errorf("second leased task error = %v, want ErrConcurrentTaskConflict", err)
	}
}

func TestAgentTaskPollFIFOAndNoTaskAvailable(t *testing.T) {
	env := newAgentTaskTestEnv(t)

	createTaskFixture(
		t,
		env,
		"task-1",
		"deploy-1",
		"project-fifo-1",
		"node-1",
		"2026-01-01 00:00:01",
	)
	createTaskFixture(
		t,
		env,
		"task-2",
		"deploy-2",
		"project-fifo-2",
		"node-1",
		"2026-01-01 00:00:02",
	)
	createTaskFixture(
		t,
		env,
		"task-3",
		"deploy-3",
		"project-fifo-3",
		"node-1",
		"2026-01-01 00:00:03",
	)

	first, err := env.taskService.Poll(env.ctx, "node-1")
	if err != nil {
		t.Fatalf("poll first task: %v", err)
	}
	if first == nil {
		t.Fatal("expected first task")
	}
	if first.TaskID != "task-1" ||
		first.DeploymentID != "deploy-1" ||
		first.ProjectID != "project-fifo-1" ||
		first.Kind != deployment.KindDeploy ||
		first.ImageTag != "v1" ||
		first.Attempt != 1 ||
		len(first.LeaseToken) != 64 {
		t.Errorf("first assignment mismatch: %+v", first)
	}
	wantExpiry := env.clock.Now().Add(2 * time.Minute)
	if got := parseTaskTime(t, first.LeaseExpiresAt); !got.Equal(wantExpiry) {
		t.Errorf("first lease expiry = %s, want %s", got, wantExpiry)
	}

	noTask, err := env.taskService.Poll(env.ctx, "node-1")
	if err != nil {
		t.Fatalf("poll while leased: %v", err)
	}
	if noTask != nil {
		t.Errorf("poll while leased returned %+v, want nil", noTask)
	}

	moveTaskDeploymentTo(
		t,
		env,
		first.DeploymentID,
		deployment.StateActive,
	)

	completed, err := env.taskService.Complete(
		env.ctx,
		first.TaskID,
		"node-1",
		first.LeaseToken,
	)
	if err != nil {
		t.Fatalf("complete first task: %v", err)
	}
	if completed.Status != "completed" || completed.LeaseToken.Valid {
		t.Errorf("completed task = %+v", completed)
	}

	second, err := env.taskService.Poll(env.ctx, "node-1")
	if err != nil {
		t.Fatalf("poll second task: %v", err)
	}
	if second == nil || second.TaskID != "task-2" {
		t.Fatalf("second assignment = %+v, want task-2", second)
	}
	if second.LeaseToken == first.LeaseToken {
		t.Error("second task reused first lease token")
	}

	failed, err := env.taskService.Fail(
		env.ctx,
		second.TaskID,
		"node-1",
		second.LeaseToken,
	)
	if err != nil {
		t.Fatalf("fail second task: %v", err)
	}
	if failed.Status != "failed" || failed.LeaseToken.Valid {
		t.Errorf("failed task = %+v", failed)
	}

	third, err := env.taskService.Poll(env.ctx, "node-1")
	if err != nil {
		t.Fatalf("poll third task: %v", err)
	}
	if third == nil || third.TaskID != "task-3" {
		t.Fatalf("third assignment = %+v, want task-3", third)
	}

	moveTaskDeploymentTo(
		t,
		env,
		third.DeploymentID,
		deployment.StateActive,
	)

	if _, err := env.taskService.Complete(
		env.ctx,
		third.TaskID,
		"node-1",
		third.LeaseToken,
	); err != nil {
		t.Fatalf("complete third task: %v", err)
	}

	empty, err := env.taskService.Poll(env.ctx, "node-1")
	if err != nil || empty != nil {
		t.Errorf("poll empty queue = %+v, %v, want nil,nil", empty, err)
	}

	if countAgentTaskRows(t, env.db, "agent_tasks") != 3 ||
		countAgentTaskRows(t, env.db, "deployments") != 3 {
		t.Fatal("unexpected task/deployment counts")
	}
}

func TestAgentTaskLeaseRenewalRecoveryAndFencing(t *testing.T) {
	env := newAgentTaskTestEnv(t)

	createTaskFixture(
		t,
		env,
		"task-lease",
		"deploy-lease",
		"project-lease",
		"node-1",
		"2026-01-01 00:00:01",
	)

	claimed, err := env.taskService.Poll(env.ctx, "node-1")
	if err != nil || claimed == nil {
		t.Fatalf("claim task: %+v, %v", claimed, err)
	}
	oldToken := claimed.LeaseToken
	initialExpiry, err := env.tasks.FindByID(env.ctx, claimed.TaskID)
	if err != nil {
		t.Fatalf("find claimed task: %v", err)
	}

	if _, err := env.taskService.Renew(
		env.ctx,
		claimed.TaskID,
		"node-1",
		"wrong-token",
	); !errors.Is(err, repository.ErrInvalidLease) {
		t.Errorf("wrong token renewal error = %v, want ErrInvalidLease", err)
	}

	if _, err := env.taskService.Renew(
		env.ctx,
		claimed.TaskID,
		"node-2",
		oldToken,
	); !errors.Is(err, repository.ErrInvalidLease) {
		t.Errorf("other node renewal error = %v, want ErrInvalidLease", err)
	}

	if _, err := env.taskService.ValidateLease(
		env.ctx,
		claimed.TaskID,
		"node-2",
		oldToken,
	); !errors.Is(err, repository.ErrInvalidLease) {
		t.Errorf("other node fencing error = %v, want ErrInvalidLease", err)
	}

	env.clock.Advance(30 * time.Second)

	renewed, err := env.taskService.Renew(
		env.ctx,
		claimed.TaskID,
		"node-1",
		oldToken,
	)
	if err != nil {
		t.Fatalf("renew lease: %v", err)
	}
	if renewed.Status != "leased" ||
		renewed.Attempt != 1 ||
		renewed.LeaseToken.String != oldToken {
		t.Errorf("renewed task mismatch: %+v", renewed)
	}
	renewedExpiry := parseTaskTime(t, renewed.LeaseExpiresAt.String)
	if !renewedExpiry.Equal(env.clock.Now().Add(2*time.Minute)) ||
		!renewedExpiry.After(parseTaskTime(t, initialExpiry.LeaseExpiresAt.String)) {
		t.Errorf("renewed expiry = %s, initial = %s", renewedExpiry, initialExpiry.LeaseExpiresAt.String)
	}

	env.clock.Advance(2*time.Minute + time.Second)

	if _, err := env.taskService.Renew(
		env.ctx,
		claimed.TaskID,
		"node-1",
		oldToken,
	); !errors.Is(err, repository.ErrLeaseExpired) {
		t.Errorf("expired renewal error = %v, want ErrLeaseExpired", err)
	}
	unchanged, err := env.tasks.FindByID(env.ctx, claimed.TaskID)
	if err != nil {
		t.Fatalf("find expired task: %v", err)
	}
	if unchanged.LeaseExpiresAt.String != renewed.LeaseExpiresAt.String {
		t.Error("failed expired renewal mutated lease expiry")
	}

	recovery, err := env.taskService.RecoverExpiredLeases(env.ctx)
	if err != nil {
		t.Fatalf("recover expired leases: %v", err)
	}
	if len(recovery.Requeued) != 1 || len(recovery.Failed) != 0 {
		t.Errorf("recovery result = %+v, want 1 requeued", recovery)
	}

	recovered, err := env.tasks.FindByID(env.ctx, claimed.TaskID)
	if err != nil {
		t.Fatalf("find recovered task: %v", err)
	}
	if recovered.Status != "pending" ||
		recovered.Attempt != 1 ||
		recovered.LeaseToken.Valid ||
		recovered.LeasedAt.Valid ||
		recovered.LeaseExpiresAt.Valid {
		t.Errorf("recovered task mismatch: %+v", recovered)
	}

	if _, err := env.taskService.ValidateLease(
		env.ctx,
		claimed.TaskID,
		"node-1",
		oldToken,
	); !errors.Is(err, repository.ErrInvalidLease) {
		t.Errorf("recovered task accepted old token: %v", err)
	}
	if _, err := env.taskService.Renew(
		env.ctx,
		claimed.TaskID,
		"node-1",
		oldToken,
	); !errors.Is(err, repository.ErrInvalidLease) {
		t.Errorf("renew after recovery with old token = %v, want ErrInvalidLease", err)
	}

	reclaimed, err := env.taskService.Poll(env.ctx, "node-1")
	if err != nil || reclaimed == nil {
		t.Fatalf("reclaim task: %+v, %v", reclaimed, err)
	}
	if reclaimed.TaskID != claimed.TaskID ||
		reclaimed.Attempt != 2 ||
		reclaimed.LeaseToken == oldToken ||
		len(reclaimed.LeaseToken) != 64 {
		t.Errorf("reclaimed assignment mismatch: %+v", reclaimed)
	}
	if got := parseTaskTime(t, reclaimed.LeaseExpiresAt); !got.Equal(env.clock.Now().Add(2 * time.Minute)) {
		t.Errorf("reclaimed expiry = %s", got)
	}

	if _, err := env.taskService.ValidateLease(
		env.ctx,
		claimed.TaskID,
		"node-1",
		oldToken,
	); !errors.Is(err, repository.ErrInvalidLease) {
		t.Errorf("old token accepted after reclaim: %v", err)
	}
	if _, err := env.taskService.Renew(
		env.ctx,
		claimed.TaskID,
		"node-1",
		oldToken,
	); !errors.Is(err, repository.ErrInvalidLease) {
		t.Errorf("old token renewed after reclaim: %v", err)
	}
	if _, err := env.taskService.ValidateLease(
		env.ctx,
		claimed.TaskID,
		"node-1",
		reclaimed.LeaseToken,
	); err != nil {
		t.Errorf("new token rejected: %v", err)
	}
	if _, err := env.taskService.Renew(
		env.ctx,
		claimed.TaskID,
		"node-1",
		reclaimed.LeaseToken,
	); err != nil {
		t.Errorf("new token renewal failed: %v", err)
	}
}

func TestAgentTaskLazyRecoveryAndNodeIsolation(t *testing.T) {
	env := newAgentTaskTestEnv(t)

	createTaskFixture(
		t,
		env,
		"task-node-1",
		"deploy-node-1",
		"project-isolation-1",
		"node-1",
		"2026-01-01 00:00:01",
	)

	claimed, err := env.taskService.Poll(env.ctx, "node-1")
	if err != nil || claimed == nil {
		t.Fatalf("poll node-1: %+v, %v", claimed, err)
	}

	// node-2 must not receive node-1's unexpired leased task.
	none, err := env.taskService.Poll(env.ctx, "node-2")
	if err != nil || none != nil {
		t.Errorf("poll node-2 = %+v, %v, want nil,nil", none, err)
	}
	stored, err := env.tasks.FindByID(env.ctx, "task-node-1")
	if err != nil {
		t.Fatalf("find node-1 task: %v", err)
	}
	if stored.NodeID != "node-1" ||
		stored.Status != "leased" ||
		stored.LeaseToken.String != claimed.LeaseToken {
		t.Errorf("node-1 lease changed after node-2 poll: %+v", stored)
	}

	env.clock.Advance(2*time.Minute + time.Second)

	createTaskFixture(
		t,
		env,
		"task-node-2",
		"deploy-node-2",
		"project-isolation-2",
		"node-2",
		"2026-01-01 00:00:02",
	)

	// node-2 polling lazily recovers expired leases globally before claiming
	// its own task.
	node2Task, err := env.taskService.Poll(env.ctx, "node-2")
	if err != nil || node2Task == nil {
		t.Fatalf("poll node-2 task: %+v, %v", node2Task, err)
	}
	if node2Task.TaskID != "task-node-2" || node2Task.Attempt != 1 {
		t.Errorf("node-2 assignment mismatch: %+v", node2Task)
	}

	recovered, err := env.tasks.FindByID(env.ctx, "task-node-1")
	if err != nil {
		t.Fatalf("find lazily recovered task: %v", err)
	}
	if recovered.Status != "pending" ||
		recovered.Attempt != 1 ||
		recovered.LeaseToken.Valid {
		t.Errorf("lazy recovery mismatch: %+v", recovered)
	}

	node1Again, err := env.taskService.Poll(env.ctx, "node-1")
	if err != nil || node1Again == nil {
		t.Fatalf("poll node-1 after lazy recovery: %+v, %v", node1Again, err)
	}
	if node1Again.TaskID != "task-node-1" ||
		node1Again.Attempt != 2 ||
		node1Again.LeaseToken == claimed.LeaseToken {
		t.Errorf("node-1 reclaim mismatch: %+v", node1Again)
	}
}

func TestAgentTaskThreeAttemptsExhaustionFailsDeployment(t *testing.T) {
	env := newAgentTaskTestEnv(t)

	createTaskFixture(
		t,
		env,
		"task-retry",
		"deploy-retry",
		"project-retry",
		"node-1",
		"2026-01-01 00:00:01",
	)

	if _, _, err := env.deployments.UpdateState(
		env.ctx,
		"deploy-retry",
		deployment.StatePulling,
		deployment.SourceAgent,
		0,
	); err != nil {
		t.Fatalf("transition deployment to pulling: %v", err)
	}

	tokens := make([]string, 0, 3)

	for attempt := 1; attempt <= 3; attempt++ {
		assignment, err := env.taskService.Poll(env.ctx, "node-1")
		if err != nil || assignment == nil {
			t.Fatalf("attempt %d poll: %+v, %v", attempt, assignment, err)
		}
		if assignment.Attempt != attempt {
			t.Errorf("attempt %d assignment attempt = %d", attempt, assignment.Attempt)
		}
		for _, previous := range tokens {
			if assignment.LeaseToken == previous {
				t.Errorf("attempt %d reused lease token", attempt)
			}
		}
		tokens = append(tokens, assignment.LeaseToken)

		env.clock.Advance(2*time.Minute + time.Second)

		recovery, err := env.taskService.RecoverExpiredLeases(env.ctx)
		if err != nil {
			t.Fatalf("attempt %d recover: %v", attempt, err)
		}

		if attempt < 3 {
			if len(recovery.Requeued) != 1 || len(recovery.Failed) != 0 {
				t.Errorf("attempt %d recovery = %+v, want requeued", attempt, recovery)
			}

			taskRecord, err := env.tasks.FindByID(env.ctx, "task-retry")
			if err != nil {
				t.Fatalf("attempt %d find task: %v", attempt, err)
			}
			if taskRecord.Status != "pending" ||
				taskRecord.Attempt != attempt ||
				taskRecord.LeaseToken.Valid {
				t.Errorf("attempt %d task state = %+v", attempt, taskRecord)
			}

			dep, err := env.deployments.FindByID(env.ctx, "deploy-retry")
			if err != nil {
				t.Fatalf("attempt %d find deployment: %v", attempt, err)
			}
			if dep.State != deployment.StatePulling || dep.StateVersion != 1 {
				t.Errorf("attempt %d deployment mutated early: %+v", attempt, dep)
			}
			continue
		}

		if len(recovery.Requeued) != 0 || len(recovery.Failed) != 1 {
			t.Errorf("attempt 3 recovery = %+v, want failed", recovery)
		}

		taskRecord, err := env.tasks.FindByID(env.ctx, "task-retry")
		if err != nil {
			t.Fatalf("find exhausted task: %v", err)
		}
		if taskRecord.Status != "failed" ||
			taskRecord.Attempt != 3 ||
			taskRecord.MaxAttempts != 3 ||
			taskRecord.LeaseToken.Valid ||
			taskRecord.LeasedAt.Valid ||
			taskRecord.LeaseExpiresAt.Valid {
			t.Errorf("exhausted task state = %+v", taskRecord)
		}

		dep, err := env.deployments.FindByID(env.ctx, "deploy-retry")
		if err != nil {
			t.Fatalf("find failed deployment: %v", err)
		}
		if dep.State != deployment.StateFailed ||
			dep.StateVersion != 2 ||
			!dep.ErrorMessage.Valid ||
			!strings.Contains(dep.ErrorMessage.String, "max attempts") ||
			!dep.FinishedAt.Valid {
			t.Errorf("exhausted deployment state = %+v", dep)
		}
	}

	for _, token := range tokens {
		if _, err := env.taskService.ValidateLease(
			env.ctx,
			"task-retry",
			"node-1",
			token,
		); !errors.Is(err, repository.ErrInvalidLease) {
			t.Errorf("stale token %q accepted after exhaustion: %v", token, err)
		}
	}

	none, err := env.taskService.Poll(env.ctx, "node-1")
	if err != nil || none != nil {
		t.Errorf("poll after exhaustion = %+v, %v, want nil,nil", none, err)
	}

	recovery, err := env.taskService.RecoverExpiredLeases(env.ctx)
	if err != nil {
		t.Fatalf("recovery after exhaustion: %v", err)
	}
	if len(recovery.Requeued) != 0 || len(recovery.Failed) != 0 {
		t.Errorf("recovery after exhaustion = %+v, want empty", recovery)
	}

	if countAgentTaskRows(t, env.db, "agent_tasks") != 1 ||
		countAgentTaskRows(t, env.db, "deployments") != 1 {
		t.Fatal("unexpected task/deployment counts after exhaustion")
	}
}

func TestAgentTaskPersistenceAndRecoveryAfterReopen(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "agent-task-reopen.db")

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
	createTestNode(t, db, "node-2")
	createTestProject(t, db, "project-reopen-1", "node-1", "reopen-app-1")
	createTestProject(t, db, "project-reopen-2", "node-2", "reopen-app-2")

	clock := newTestClock(time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC))

	newRepos := func(db *sql.DB) (*repository.AgentTaskRepository, *repository.DeploymentRepository, *service.AgentTaskService) {
		tasks := repository.NewAgentTaskRepository(db)
		deployments := repository.NewDeploymentRepository(db)
		projects := repository.NewProjectRepository(db)
		taskService := service.NewAgentTaskService(
			tasks,
			deployments,
			projects,
			service.WithAgentTaskClock(clock.Now),
		)
		return tasks, deployments, taskService
	}

	tasks, deployments, taskService := newRepos(db)

	createTestDeployment(t, deployments, repository.Deployment{
		ID:        "deploy-reopen-1",
		ProjectID: "project-reopen-1",
		ImageTag:  "v1",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateQueued,
	})
	createTestDeployment(t, deployments, repository.Deployment{
		ID:        "deploy-reopen-2",
		ProjectID: "project-reopen-2",
		ImageTag:  "v1",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateQueued,
	})

	if err := tasks.Create(ctx, repository.AgentTask{
		ID:           "task-pending",
		DeploymentID: "deploy-reopen-1",
		NodeID:       "node-1",
		Status:       "pending",
		Attempt:      0,
		MaxAttempts:  3,
		CreatedAt:    "2026-01-01 00:00:01",
	}); err != nil {
		t.Fatalf("create pending task: %v", err)
	}
	if err := tasks.Create(ctx, repository.AgentTask{
		ID:           "task-leased",
		DeploymentID: "deploy-reopen-2",
		NodeID:       "node-2",
		Status:       "pending",
		Attempt:      0,
		MaxAttempts:  3,
		CreatedAt:    "2026-01-01 00:00:02",
	}); err != nil {
		t.Fatalf("create leased-to-be task: %v", err)
	}

	leased, err := taskService.Poll(ctx, "node-2")
	if err != nil || leased == nil {
		t.Fatalf("poll node-2 before reopen: %+v, %v", leased, err)
	}
	oldToken := leased.LeaseToken

	if err := db.Close(); err != nil {
		t.Fatalf("close database before reopen: %v", err)
	}

	db = open()
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close reopened database: %v", err)
		}
	})

	tasks, deployments, taskService = newRepos(db)

	pendingBefore, err := tasks.FindByID(ctx, "task-pending")
	if err != nil {
		t.Fatalf("find pending task after reopen: %v", err)
	}
	if pendingBefore.Status != "pending" || pendingBefore.Attempt != 0 {
		t.Errorf("pending task did not survive reopen: %+v", pendingBefore)
	}

	leasedBefore, err := tasks.FindByID(ctx, "task-leased")
	if err != nil {
		t.Fatalf("find leased task after reopen: %v", err)
	}
	if leasedBefore.Status != "leased" ||
		leasedBefore.LeaseToken.String != oldToken ||
		leasedBefore.Attempt != 1 {
		t.Errorf("leased task did not survive reopen: %+v", leasedBefore)
	}

	clock.Advance(30 * time.Second)

	node1Task, err := taskService.Poll(ctx, "node-1")
	if err != nil || node1Task == nil || node1Task.TaskID != "task-pending" {
		t.Fatalf("poll node-1 after reopen: %+v, %v", node1Task, err)
	}

	node2None, err := taskService.Poll(ctx, "node-2")
	if err != nil || node2None != nil {
		t.Errorf("poll node-2 while lease unexpired = %+v, %v, want nil,nil", node2None, err)
	}

	renewed, err := taskService.Renew(ctx, "task-leased", "node-2", oldToken)
	if err != nil {
		t.Fatalf("renew lease after reopen: %v", err)
	}
	if renewed.Status != "leased" || renewed.LeaseToken.String != oldToken {
		t.Errorf("renewed task after reopen = %+v", renewed)
	}

	clock.Advance(5 * time.Minute)

	recovery, err := taskService.RecoverExpiredLeases(ctx)
	if err != nil {
		t.Fatalf("recover after reopen: %v", err)
	}
	if len(recovery.Requeued) != 2 || len(recovery.Failed) != 0 {
		t.Errorf("recovery after reopen = %+v, want 2 requeued", recovery)
	}

	reclaimed, err := taskService.Poll(ctx, "node-2")
	if err != nil || reclaimed == nil {
		t.Fatalf("reclaim node-2 task: %+v, %v", reclaimed, err)
	}
	if reclaimed.TaskID != "task-leased" ||
		reclaimed.Attempt != 2 ||
		reclaimed.LeaseToken == oldToken {
		t.Errorf("reclaimed task after reopen mismatch: %+v", reclaimed)
	}

	if _, err := taskService.ValidateLease(
		ctx,
		"task-leased",
		"node-2",
		oldToken,
	); !errors.Is(err, repository.ErrInvalidLease) {
		t.Errorf("old token accepted after reopen reclaim: %v", err)
	}

	if countTestRows(t, db, "agent_tasks") != 2 ||
		countTestRows(t, db, "deployments") != 2 {
		t.Fatal("unexpected task/deployment counts after reopen")
	}
}

func TestConcurrentAgentTaskPollSameNode(t *testing.T) {
	env := newAgentTaskTestEnv(t)

	const taskCount = 5

	for i := 0; i < taskCount; i++ {
		suffix := string(rune('1' + i))
		createTaskFixture(
			t,
			env,
			"task-same-"+suffix,
			"deploy-same-"+suffix,
			"project-same-"+suffix,
			"node-1",
			"2026-01-01 00:00:0"+suffix,
		)
	}

	type pollOutcome struct {
		assignment *service.AgentTaskAssignment
		err        error
	}

	const workers = 12
	start := make(chan struct{})
	outcomes := make([]pollOutcome, workers)
	var wg sync.WaitGroup

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			<-start
			assignment, err := env.taskService.Poll(env.ctx, "node-1")
			outcomes[index] = pollOutcome{assignment: assignment, err: err}
		}(i)
	}
	close(start)
	wg.Wait()

	var winner *service.AgentTaskAssignment
	nilCount := 0
	for i, outcome := range outcomes {
		if outcome.err != nil {
			t.Errorf("worker %d error: %v", i, outcome.err)
			continue
		}
		if outcome.assignment == nil {
			nilCount++
			continue
		}
		if winner != nil {
			t.Errorf("multiple same-node winners: %+v and %+v", winner, outcome.assignment)
		}
		winner = outcome.assignment
	}

	if winner == nil {
		t.Fatal("expected exactly one same-node poll winner")
	}
	if nilCount != workers-1 {
		t.Errorf("nil poll outcomes = %d, want %d", nilCount, workers-1)
	}
	if winner.TaskID != "task-same-1" || winner.Attempt != 1 {
		t.Errorf("winner mismatch: %+v", winner)
	}

	var leasedCount, pendingCount, attemptOneCount int
	rows, err := env.db.QueryContext(env.ctx, `
		SELECT status, attempt FROM agent_tasks
	`)
	if err != nil {
		t.Fatalf("query task states: %v", err)
	}
	for rows.Next() {
		var status string
		var attempt int
		if err := rows.Scan(&status, &attempt); err != nil {
			rows.Close()
			t.Fatalf("scan task state: %v", err)
		}
		switch status {
		case "leased":
			leasedCount++
		case "pending":
			pendingCount++
		}
		if attempt == 1 {
			attemptOneCount++
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		t.Fatalf("task state rows: %v", err)
	}
	rows.Close()

	if leasedCount != 1 || pendingCount != taskCount-1 || attemptOneCount != 1 {
		t.Errorf(
			"task state counts leased=%d pending=%d attempt1=%d",
			leasedCount,
			pendingCount,
			attemptOneCount,
		)
	}
	if countAgentTaskRows(t, env.db, "agent_tasks") != taskCount ||
		countAgentTaskRows(t, env.db, "deployments") != taskCount {
		t.Fatal("unexpected task/deployment counts after same-node concurrency")
	}
}

func TestConcurrentAgentTaskPollCrossNode(t *testing.T) {
	env := newAgentTaskTestEnv(t)

	createTaskFixture(
		t,
		env,
		"task-n1-old",
		"deploy-n1-old",
		"project-cross-n1-old",
		"node-1",
		"2026-01-01 00:00:01",
	)
	createTaskFixture(
		t,
		env,
		"task-n1-new",
		"deploy-n1-new",
		"project-cross-n1-new",
		"node-1",
		"2026-01-01 00:00:02",
	)
	createTaskFixture(
		t,
		env,
		"task-n2-old",
		"deploy-n2-old",
		"project-cross-n2-old",
		"node-2",
		"2026-01-01 00:00:01",
	)
	createTaskFixture(
		t,
		env,
		"task-n2-new",
		"deploy-n2-new",
		"project-cross-n2-new",
		"node-2",
		"2026-01-01 00:00:02",
	)

	type pollOutcome struct {
		nodeID     string
		assignment *service.AgentTaskAssignment
		err        error
	}

	nodes := []string{"node-1", "node-2"}
	outcomes := make([]pollOutcome, 0, 8)
	var mu sync.Mutex
	var wg sync.WaitGroup
	start := make(chan struct{})

	for _, nodeID := range nodes {
		for i := 0; i < 4; i++ {
			wg.Add(1)
			go func(node string) {
				defer wg.Done()
				<-start
				assignment, err := env.taskService.Poll(env.ctx, node)
				mu.Lock()
				outcomes = append(outcomes, pollOutcome{
					nodeID:     node,
					assignment: assignment,
					err:        err,
				})
				mu.Unlock()
			}(nodeID)
		}
	}
	close(start)
	wg.Wait()

	winners := make(map[string]*service.AgentTaskAssignment)
	for i, outcome := range outcomes {
		if outcome.err != nil {
			t.Errorf("outcome %d node %s error: %v", i, outcome.nodeID, outcome.err)
			continue
		}
		if outcome.assignment == nil {
			continue
		}
		if existing := winners[outcome.nodeID]; existing != nil {
			t.Errorf(
				"node %s had multiple winners: %+v and %+v",
				outcome.nodeID,
				existing,
				outcome.assignment,
			)
			continue
		}
		winners[outcome.nodeID] = outcome.assignment
	}

	wantWinners := map[string]string{
		"node-1": "task-n1-old",
		"node-2": "task-n2-old",
	}

	for nodeID, wantTask := range wantWinners {
		winner := winners[nodeID]
		if winner == nil {
			t.Errorf("node %s had no winner", nodeID)
			continue
		}
		if winner.TaskID != wantTask ||
			winner.Attempt != 1 ||
			len(winner.LeaseToken) != 64 {
			t.Errorf("node %s winner mismatch: %+v", nodeID, winner)
		}
	}

	if len(winners) != 2 {
		t.Errorf("winner count = %d, want 2", len(winners))
	}
	if winners["node-1"] != nil &&
		winners["node-2"] != nil &&
		winners["node-1"].LeaseToken == winners["node-2"].LeaseToken {
		t.Error("cross-node winners share lease token")
	}

	for _, taskID := range []string{"task-n1-new", "task-n2-new"} {
		taskRecord, err := env.tasks.FindByID(env.ctx, taskID)
		if err != nil {
			t.Fatalf("find remaining task %s: %v", taskID, err)
		}
		if taskRecord.Status != "pending" || taskRecord.Attempt != 0 {
			t.Errorf("remaining task %s changed: %+v", taskID, taskRecord)
		}
	}

	if countAgentTaskRows(t, env.db, "agent_tasks") != 4 ||
		countAgentTaskRows(t, env.db, "deployments") != 4 {
		t.Fatal("unexpected task/deployment counts after cross-node concurrency")
	}
}
