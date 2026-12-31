package integration_test

import (
	"context"
	"database/sql"
	"sync"
	"testing"
	"time"

	"dockshift/internal/deployment"
	"dockshift/internal/repository"
	"dockshift/internal/service"
)

const taskTimestampTestLayout = "2006-01-02 15:04:05"

type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func newTestClock(now time.Time) *testClock {
	return &testClock{now: now.UTC()}
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

type agentTaskTestEnv struct {
	db                *sql.DB
	ctx               context.Context
	clock             *testClock
	tasks             *repository.AgentTaskRepository
	deployments       *repository.DeploymentRepository
	events            *repository.DeploymentEventRepository
	projects          *repository.ProjectRepository
	requests          *repository.DeploymentRequestRepository
	deploymentService *service.DeploymentService
	taskService       *service.AgentTaskService
	stateService      *service.DeploymentStateService
}

func newAgentTaskTestEnv(t *testing.T) *agentTaskTestEnv {
	t.Helper()

	db := setupDatabase(t)
	ctx := context.Background()

	createTestNode(t, db, "node-1")
	createTestNode(t, db, "node-2")
	createTestProject(t, db, "project-1", "node-1", "app-1")
	createTestProject(t, db, "project-2", "node-2", "app-2")

	tasks := repository.NewAgentTaskRepository(db)
	deployments := repository.NewDeploymentRepository(db)
	events := repository.NewDeploymentEventRepository(db)
	projects := repository.NewProjectRepository(db)
	requests := repository.NewDeploymentRequestRepository(db)

	clock := newTestClock(time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC))

	deploymentService := service.NewDeploymentServiceWithIdempotency(
		deployments,
		projects,
		requests,
		tasks,
	)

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

	return &agentTaskTestEnv{
		db:                db,
		ctx:               ctx,
		clock:             clock,
		tasks:             tasks,
		deployments:       deployments,
		events:            events,
		projects:          projects,
		requests:          requests,
		deploymentService: deploymentService,
		taskService:       taskService,
		stateService:      stateService,
	}
}

func createTaskFixture(
	t *testing.T,
	env *agentTaskTestEnv,
	taskID string,
	deploymentID string,
	projectID string,
	nodeID string,
	createdAt string,
) *repository.AgentTask {
	t.Helper()

	if _, err := env.projects.FindByID(env.ctx, projectID); err != nil {
		if err != sql.ErrNoRows {
			t.Fatalf("find project %s: %v", projectID, err)
		}

		createTestProject(t, env.db, projectID, nodeID, "app-"+projectID)
	}

	createTestDeployment(t, env.deployments, repository.Deployment{
		ID:        deploymentID,
		ProjectID: projectID,
		ImageTag:  "v1",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateQueued,
	})

	if err := env.tasks.Create(env.ctx, repository.AgentTask{
		ID:           taskID,
		DeploymentID: deploymentID,
		NodeID:       nodeID,
		Status:       "pending",
		Attempt:      0,
		MaxAttempts:  3,
		CreatedAt:    createdAt,
		UpdatedAt:    createdAt,
	}); err != nil {
		t.Fatalf("create task %s: %v", taskID, err)
	}

	task, err := env.tasks.FindByID(env.ctx, taskID)
	if err != nil {
		t.Fatalf("find task %s: %v", taskID, err)
	}

	return task
}

func moveTaskDeploymentTo(
	t *testing.T,
	env *agentTaskTestEnv,
	deploymentID string,
	target deployment.State,
) *repository.Deployment {
	t.Helper()

	path := []deployment.State{
		deployment.StateQueued,
		deployment.StatePulling,
		deployment.StateStarting,
		deployment.StateHealthcheck,
		deployment.StateActive,
	}

	current, err := env.deployments.FindByID(env.ctx, deploymentID)
	if err != nil {
		t.Fatalf("find deployment %s: %v", deploymentID, err)
	}

	findIndex := func(state deployment.State) int {
		for i, candidate := range path {
			if candidate == state {
				return i
			}
		}
		return -1
	}

	startIndex := findIndex(current.State)
	targetIndex := findIndex(target)
	if startIndex < 0 || targetIndex < 0 || targetIndex < startIndex {
		t.Fatalf(
			"cannot move deployment %s from %q to %q",
			deploymentID,
			current.State,
			target,
		)
	}

	for i := startIndex + 1; i <= targetIndex; i++ {
		updated, _, err := env.deployments.UpdateState(
			env.ctx,
			deploymentID,
			path[i],
			deployment.SourceAgent,
			current.StateVersion,
		)
		if err != nil {
			t.Fatalf(
				"transition deployment %s to %q: %v",
				deploymentID,
				path[i],
				err,
			)
		}
		current = updated
	}

	return current
}

func parseTaskTime(t *testing.T, raw string) time.Time {
	t.Helper()

	parsed, err := time.ParseInLocation(
		taskTimestampTestLayout,
		raw,
		time.UTC,
	)
	if err != nil {
		t.Fatalf("parse task time %q: %v", raw, err)
	}

	return parsed
}

func countAgentTaskRows(
	t *testing.T,
	db *sql.DB,
	table string,
) int {
	t.Helper()

	return countTestRows(t, db, table)
}
