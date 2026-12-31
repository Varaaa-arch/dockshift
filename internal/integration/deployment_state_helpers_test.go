package integration_test

import (
	"crypto/sha256"
	"encoding/hex"
	"reflect"
	"testing"

	"dockshift/internal/deployment"
	"dockshift/internal/repository"
	"dockshift/internal/service"
)

const deploymentStateTestCreatedAt = "2026-01-01 00:00:01"

func createPendingTaskForDeployment(
	t *testing.T,
	env *agentTaskTestEnv,
	taskID string,
	deploymentID string,
	nodeID string,
) {
	t.Helper()

	if err := env.tasks.Create(env.ctx, repository.AgentTask{
		ID:           taskID,
		DeploymentID: deploymentID,
		NodeID:       nodeID,
		Status:       "pending",
		Attempt:      0,
		MaxAttempts:  3,
		CreatedAt:    deploymentStateTestCreatedAt,
		UpdatedAt:    deploymentStateTestCreatedAt,
	}); err != nil {
		t.Fatalf("create pending task %s: %v", taskID, err)
	}
}

func leasePendingTask(
	t *testing.T,
	env *agentTaskTestEnv,
	nodeID string,
) *service.AgentTaskAssignment {
	t.Helper()

	assignment, err := env.taskService.Poll(env.ctx, nodeID)
	if err != nil {
		t.Fatalf("poll task for node %s: %v", nodeID, err)
	}
	if assignment == nil {
		t.Fatalf("poll task for node %s returned no assignment", nodeID)
	}

	return assignment
}

// createLeasedDeploymentTask creates a queued deployment in projectID and a
// pending task for nodeID, then leases the task through the Phase 3.5 poll
// service so the returned token is a real fencing credential.
func createLeasedDeploymentTask(
	t *testing.T,
	env *agentTaskTestEnv,
	taskID string,
	deploymentID string,
	projectID string,
	nodeID string,
) *service.AgentTaskAssignment {
	t.Helper()

	createTestDeployment(t, env.deployments, repository.Deployment{
		ID:        deploymentID,
		ProjectID: projectID,
		ImageTag:  "v1",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateQueued,
	})
	createPendingTaskForDeployment(
		t,
		env,
		taskID,
		deploymentID,
		nodeID,
	)

	return leasePendingTask(t, env, nodeID)
}

func reportDeploymentState(
	env *agentTaskTestEnv,
	deploymentID string,
	taskID string,
	nodeID string,
	leaseToken string,
	state deployment.State,
	expectedVersion uint64,
	errorMessage string,
) (*service.DeploymentStateResult, error) {
	return env.stateService.ReportState(
		env.ctx,
		service.DeploymentStateReportInput{
			DeploymentID:    deploymentID,
			TaskID:          taskID,
			NodeID:          nodeID,
			LeaseToken:      leaseToken,
			State:           state,
			ExpectedVersion: expectedVersion,
			ErrorMessage:    errorMessage,
		},
	)
}

func mustReportDeploymentState(
	t *testing.T,
	env *agentTaskTestEnv,
	deploymentID string,
	taskID string,
	nodeID string,
	leaseToken string,
	state deployment.State,
	expectedVersion uint64,
	errorMessage string,
) *service.DeploymentStateResult {
	t.Helper()

	result, err := reportDeploymentState(
		env,
		deploymentID,
		taskID,
		nodeID,
		leaseToken,
		state,
		expectedVersion,
		errorMessage,
	)
	if err != nil {
		t.Fatalf(
			"report state %q for deployment %s: %v",
			state,
			deploymentID,
			err,
		)
	}
	if result == nil {
		t.Fatalf(
			"report state %q for deployment %s returned nil result",
			state,
			deploymentID,
		)
	}

	return result
}

// driveLeasedDeploymentStates reports a sequence of state-changing agent
// transitions starting at the deployment's current state version.
func driveLeasedDeploymentStates(
	t *testing.T,
	env *agentTaskTestEnv,
	assignment *service.AgentTaskAssignment,
	nodeID string,
	states ...deployment.State,
) []*service.DeploymentStateResult {
	t.Helper()

	current := mustFindDeployment(t, env, assignment.DeploymentID)
	version := current.StateVersion
	results := make([]*service.DeploymentStateResult, 0, len(states))

	for _, state := range states {
		result := mustReportDeploymentState(
			t,
			env,
			assignment.DeploymentID,
			assignment.TaskID,
			nodeID,
			assignment.LeaseToken,
			state,
			version,
			"",
		)
		results = append(results, result)
		version = result.StateVersion
	}

	return results
}

func mustFindDeployment(
	t *testing.T,
	env *agentTaskTestEnv,
	id string,
) *repository.Deployment {
	t.Helper()

	record, err := env.deployments.FindByID(env.ctx, id)
	if err != nil {
		t.Fatalf("find deployment %s: %v", id, err)
	}

	return record
}

func mustFindProject(
	t *testing.T,
	env *agentTaskTestEnv,
	id string,
) *repository.Project {
	t.Helper()

	record, err := env.projects.FindByID(env.ctx, id)
	if err != nil {
		t.Fatalf("find project %s: %v", id, err)
	}

	return record
}

func mustFindTask(
	t *testing.T,
	env *agentTaskTestEnv,
	id string,
) *repository.AgentTask {
	t.Helper()

	record, err := env.tasks.FindByID(env.ctx, id)
	if err != nil {
		t.Fatalf("find task %s: %v", id, err)
	}

	return record
}

func mustListDeploymentEvents(
	t *testing.T,
	env *agentTaskTestEnv,
	deploymentID string,
) []repository.DeploymentEvent {
	t.Helper()

	events, err := env.events.ListByDeploymentID(env.ctx, deploymentID)
	if err != nil {
		t.Fatalf("list deployment events for %s: %v", deploymentID, err)
	}

	return events
}

func createActiveDeploymentFixture(
	t *testing.T,
	env *agentTaskTestEnv,
	deploymentID string,
	projectID string,
	imageTag string,
) *repository.Deployment {
	t.Helper()

	createTestDeployment(t, env.deployments, repository.Deployment{
		ID:        deploymentID,
		ProjectID: projectID,
		ImageTag:  imageTag,
		Kind:      deployment.KindDeploy,
		State:     deployment.StateActive,
	})

	if err := env.deployments.SetActiveDeployment(
		env.ctx,
		projectID,
		deploymentID,
	); err != nil {
		t.Fatalf("set active deployment %s: %v", deploymentID, err)
	}

	return mustFindDeployment(t, env, deploymentID)
}

// createHistoricalActiveDeploymentFixture creates an active deployment
// with a non-zero version and historical lifecycle timestamps so cutover
// tests can prove the replaced deployment keeps its finished_at.
func createHistoricalActiveDeploymentFixture(
	t *testing.T,
	env *agentTaskTestEnv,
	deploymentID string,
	projectID string,
	imageTag string,
	stateVersion uint64,
) *repository.Deployment {
	t.Helper()

	createTestDeployment(t, env.deployments, repository.Deployment{
		ID:           deploymentID,
		ProjectID:    projectID,
		ImageTag:     imageTag,
		Kind:         deployment.KindDeploy,
		State:        deployment.StateActive,
		StateVersion: stateVersion,
		CreatedAt:    "2025-12-01 01:02:03",
		StartedAt:    sqlNullString("2025-12-01 01:02:04"),
		FinishedAt:   sqlNullString("2025-12-01 01:02:05"),
	})

	if err := env.deployments.SetActiveDeployment(
		env.ctx,
		projectID,
		deploymentID,
	); err != nil {
		t.Fatalf("set active deployment %s: %v", deploymentID, err)
	}

	return mustFindDeployment(t, env, deploymentID)
}

// createLeasedReplacementTask creates a queued normal deploy deployment
// whose replaces_deployment_id points at replacesID, plus a leased task.
func createLeasedReplacementTask(
	t *testing.T,
	env *agentTaskTestEnv,
	taskID string,
	deploymentID string,
	projectID string,
	nodeID string,
	replacesID string,
) *service.AgentTaskAssignment {
	t.Helper()

	createTestDeployment(t, env.deployments, repository.Deployment{
		ID:                   deploymentID,
		ProjectID:            projectID,
		ImageTag:             "v2",
		Kind:                 deployment.KindDeploy,
		State:                deployment.StateQueued,
		ReplacesDeploymentID: sqlNullString(replacesID),
	})
	createPendingTaskForDeployment(
		t,
		env,
		taskID,
		deploymentID,
		nodeID,
	)

	return leasePendingTask(t, env, nodeID)
}

func deploymentEventTokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

type deploymentStateSnapshot struct {
	deployment repository.Deployment
	project    repository.Project
	task       repository.AgentTask
	events     []repository.DeploymentEvent
}

func captureDeploymentStateSnapshot(
	t *testing.T,
	env *agentTaskTestEnv,
	deploymentID string,
	taskID string,
	projectID string,
) deploymentStateSnapshot {
	t.Helper()

	return deploymentStateSnapshot{
		deployment: *mustFindDeployment(t, env, deploymentID),
		project:    *mustFindProject(t, env, projectID),
		task:       *mustFindTask(t, env, taskID),
		events:     mustListDeploymentEvents(t, env, deploymentID),
	}
}

func (before deploymentStateSnapshot) assertUnchanged(
	t *testing.T,
	env *agentTaskTestEnv,
	deploymentID string,
	taskID string,
	projectID string,
) {
	t.Helper()

	after := captureDeploymentStateSnapshot(
		t,
		env,
		deploymentID,
		taskID,
		projectID,
	)

	if !reflect.DeepEqual(after.deployment, before.deployment) {
		t.Errorf(
			"deployment changed:\n before=%+v\n after=%+v",
			before.deployment,
			after.deployment,
		)
	}
	if !reflect.DeepEqual(after.project, before.project) {
		t.Errorf(
			"project changed:\n before=%+v\n after=%+v",
			before.project,
			after.project,
		)
	}
	if !reflect.DeepEqual(after.task, before.task) {
		t.Errorf(
			"task changed:\n before=%+v\n after=%+v",
			before.task,
			after.task,
		)
	}
	if !reflect.DeepEqual(after.events, before.events) {
		t.Errorf(
			"deployment events changed:\n before=%+v\n after=%+v",
			before.events,
			after.events,
		)
	}
}
