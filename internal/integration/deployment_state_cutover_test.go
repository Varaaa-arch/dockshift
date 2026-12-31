package integration_test

import (
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"dockshift/internal/deployment"
	"dockshift/internal/repository"
	"dockshift/internal/service"
	taskpkg "dockshift/internal/task"
)

func TestDeploymentStateServiceIdempotentRetryAndConflicts(t *testing.T) {
	env := newAgentTaskTestEnv(t)
	assignment := createLeasedDeploymentTask(
		t,
		env,
		"task-idempotent",
		"deploy-idempotent",
		"project-1",
		"node-1",
	)

	first := mustReportDeploymentState(
		t,
		env,
		assignment.DeploymentID,
		assignment.TaskID,
		"node-1",
		assignment.LeaseToken,
		deployment.StatePulling,
		0,
		"",
	)
	if !first.Changed ||
		first.Replay ||
		first.State != deployment.StatePulling ||
		first.StateVersion != 1 {
		t.Fatalf("first report mismatch: %+v", first)
	}
	afterFirst := captureDeploymentStateSnapshot(
		t,
		env,
		assignment.DeploymentID,
		assignment.TaskID,
		"project-1",
	)

	repeat, err := reportDeploymentState(
		env,
		assignment.DeploymentID,
		assignment.TaskID,
		"node-1",
		assignment.LeaseToken,
		deployment.StatePulling,
		0,
		"",
	)
	if err != nil {
		t.Fatalf("identical retry: %v", err)
	}
	if repeat == nil ||
		!repeat.Replay ||
		repeat.Changed ||
		repeat.State != deployment.StatePulling ||
		repeat.StateVersion != 1 {
		t.Errorf("identical retry result mismatch: %+v", repeat)
	}
	afterFirst.assertUnchanged(
		t,
		env,
		assignment.DeploymentID,
		assignment.TaskID,
		"project-1",
	)
	if events := mustListDeploymentEvents(
		t,
		env,
		assignment.DeploymentID,
	); len(events) != 1 {
		t.Errorf(
			"event count after identical retry = %d, want 1",
			len(events),
		)
	}

	_, err = reportDeploymentState(
		env,
		assignment.DeploymentID,
		assignment.TaskID,
		"node-1",
		assignment.LeaseToken,
		deployment.StateStarting,
		0,
		"",
	)
	if !errors.Is(err, deployment.ErrVersionConflict) {
		t.Errorf(
			"conflicting state at applied version error = %v, want ErrVersionConflict",
			err,
		)
	}
	afterFirst.assertUnchanged(
		t,
		env,
		assignment.DeploymentID,
		assignment.TaskID,
		"project-1",
	)

	_, err = reportDeploymentState(
		env,
		assignment.DeploymentID,
		assignment.TaskID,
		"node-1",
		strings.Repeat("e", 64),
		deployment.StatePulling,
		0,
		"",
	)
	if !errors.Is(err, repository.ErrInvalidLease) {
		t.Errorf(
			"conflicting token replay error = %v, want ErrInvalidLease",
			err,
		)
	}
	afterFirst.assertUnchanged(
		t,
		env,
		assignment.DeploymentID,
		assignment.TaskID,
		"project-1",
	)

	// A same-state report against the current version renews the lease but
	// does not increment state_version or write an event.
	env.clock.Advance(30 * time.Second)
	sameState := mustReportDeploymentState(
		t,
		env,
		assignment.DeploymentID,
		assignment.TaskID,
		"node-1",
		assignment.LeaseToken,
		deployment.StatePulling,
		1,
		"",
	)
	if sameState.Changed ||
		sameState.Replay ||
		sameState.State != deployment.StatePulling ||
		sameState.StateVersion != 1 {
		t.Errorf("same-state report result mismatch: %+v", sameState)
	}
	if events := mustListDeploymentEvents(
		t,
		env,
		assignment.DeploymentID,
	); len(events) != 1 {
		t.Errorf(
			"event count after same-state report = %d, want 1",
			len(events),
		)
	}
	taskRecord := mustFindTask(t, env, assignment.TaskID)
	wantExpiry := env.clock.Now().Add(2 * time.Minute).
		UTC().
		Format(stateTimestampTestLayout)
	if taskRecord.LeaseExpiresAt.String != wantExpiry {
		t.Errorf(
			"same-state lease expiry = %s, want %s",
			taskRecord.LeaseExpiresAt.String,
			wantExpiry,
		)
	}

	// Progress to starting and verify retries of that exact report replay
	// without adding a version or event.
	mustReportDeploymentState(
		t,
		env,
		assignment.DeploymentID,
		assignment.TaskID,
		"node-1",
		assignment.LeaseToken,
		deployment.StateStarting,
		1,
		"",
	)
	afterStarting := captureDeploymentStateSnapshot(
		t,
		env,
		assignment.DeploymentID,
		assignment.TaskID,
		"project-1",
	)
	startReplay, err := reportDeploymentState(
		env,
		assignment.DeploymentID,
		assignment.TaskID,
		"node-1",
		assignment.LeaseToken,
		deployment.StateStarting,
		1,
		"",
	)
	if err != nil {
		t.Fatalf("starting replay: %v", err)
	}
	if startReplay == nil ||
		!startReplay.Replay ||
		startReplay.State != deployment.StateStarting ||
		startReplay.StateVersion != 2 {
		t.Errorf("starting replay result mismatch: %+v", startReplay)
	}
	afterStarting.assertUnchanged(
		t,
		env,
		assignment.DeploymentID,
		assignment.TaskID,
		"project-1",
	)

	// A nonterminal event replay returns the stored receipt but does not
	// extend the task lease; agents that need more time must call renew.
	env.clock.Advance(30 * time.Second)
	startReplayAfterAdvance, err := reportDeploymentState(
		env,
		assignment.DeploymentID,
		assignment.TaskID,
		"node-1",
		assignment.LeaseToken,
		deployment.StateStarting,
		1,
		"",
	)
	if err != nil {
		t.Fatalf("starting replay after clock advance: %v", err)
	}
	if startReplayAfterAdvance == nil ||
		!startReplayAfterAdvance.Replay ||
		startReplayAfterAdvance.State != deployment.StateStarting ||
		startReplayAfterAdvance.StateVersion != 2 {
		t.Errorf(
			"starting replay after clock advance result mismatch: %+v",
			startReplayAfterAdvance,
		)
	}
	afterStarting.assertUnchanged(
		t,
		env,
		assignment.DeploymentID,
		assignment.TaskID,
		"project-1",
	)

	mustReportDeploymentState(
		t,
		env,
		assignment.DeploymentID,
		assignment.TaskID,
		"node-1",
		assignment.LeaseToken,
		deployment.StateHealthcheck,
		2,
		"",
	)
	afterHealthcheck := captureDeploymentStateSnapshot(
		t,
		env,
		assignment.DeploymentID,
		assignment.TaskID,
		"project-1",
	)
	historicalReplay, err := reportDeploymentState(
		env,
		assignment.DeploymentID,
		assignment.TaskID,
		"node-1",
		assignment.LeaseToken,
		deployment.StateStarting,
		1,
		"",
	)
	if err != nil {
		t.Fatalf("historical identical replay: %v", err)
	}
	if historicalReplay == nil ||
		!historicalReplay.Replay ||
		historicalReplay.State != deployment.StateStarting ||
		historicalReplay.StateVersion != 2 {
		t.Errorf(
			"historical replay result mismatch: %+v",
			historicalReplay,
		)
	}
	afterHealthcheck.assertUnchanged(
		t,
		env,
		assignment.DeploymentID,
		assignment.TaskID,
		"project-1",
	)
	if events := mustListDeploymentEvents(
		t,
		env,
		assignment.DeploymentID,
	); len(events) != 3 {
		t.Errorf("event count after replays = %d, want 3", len(events))
	}
}

func TestDeploymentStateServiceNormalCutoverFirstDeployment(t *testing.T) {
	env := newAgentTaskTestEnv(t)
	projectBefore := mustFindProject(t, env, "project-1")
	if projectBefore.ActiveDeploymentID.Valid {
		t.Fatalf(
			"fixture project active pointer = %+v, want NULL",
			projectBefore.ActiveDeploymentID,
		)
	}

	assignment := createLeasedDeploymentTask(
		t,
		env,
		"task-first",
		"deploy-first",
		"project-1",
		"node-1",
	)

	results := driveLeasedDeploymentStates(
		t,
		env,
		assignment,
		"node-1",
		deployment.StatePulling,
		deployment.StateStarting,
		deployment.StateHealthcheck,
		deployment.StateActive,
	)
	last := results[len(results)-1]
	if !last.Changed ||
		last.State != deployment.StateActive ||
		last.StateVersion != 4 {
		t.Errorf("final active result mismatch: %+v", last)
	}

	active := mustFindDeployment(t, env, "deploy-first")
	if active.State != deployment.StateActive ||
		active.StateVersion != 4 ||
		!active.FinishedAt.Valid {
		t.Errorf("first deployment mismatch: %+v", active)
	}

	taskRecord := mustFindTask(t, env, assignment.TaskID)
	if taskRecord.Status != taskpkg.StatusCompleted ||
		taskRecord.LeaseToken.Valid {
		t.Errorf("first deployment task mismatch: %+v", taskRecord)
	}

	project := mustFindProject(t, env, "project-1")
	if !project.ActiveDeploymentID.Valid ||
		project.ActiveDeploymentID.String != "deploy-first" {
		t.Errorf(
			"project active pointer = %+v, want deploy-first",
			project.ActiveDeploymentID,
		)
	}

	events := mustListDeploymentEvents(t, env, "deploy-first")
	if len(events) != 4 {
		t.Fatalf("first deployment events = %d, want 4", len(events))
	}
	if events[3].FromState != deployment.StateHealthcheck ||
		events[3].ToState != deployment.StateActive ||
		events[3].StateVersion != 4 ||
		events[3].LeaseTokenHash !=
			deploymentEventTokenHash(assignment.LeaseToken) ||
		events[3].CreatedAt != active.FinishedAt.String {
		t.Errorf("first deployment active event mismatch: %+v", events[3])
	}
}

func TestDeploymentStateServiceNormalCutoverRetiresPreviousActiveDeployment(t *testing.T) {
	env := newAgentTaskTestEnv(t)
	const oldVersion uint64 = 2
	oldActive := createHistoricalActiveDeploymentFixture(
		t,
		env,
		"deploy-old",
		"project-1",
		"v1",
		oldVersion,
	)
	oldBefore := *oldActive
	if !oldBefore.FinishedAt.Valid {
		t.Fatalf("fixture old active missing historical finished_at: %+v", oldBefore)
	}

	assignment := createLeasedReplacementTask(
		t,
		env,
		"task-new",
		"deploy-new",
		"project-1",
		"node-1",
		"deploy-old",
	)

	driveLeasedDeploymentStates(
		t,
		env,
		assignment,
		"node-1",
		deployment.StatePulling,
		deployment.StateStarting,
		deployment.StateHealthcheck,
	)

	env.clock.Advance(10 * time.Second)
	nowString := env.clock.Now().UTC().Format(stateTimestampTestLayout)
	last := mustReportDeploymentState(
		t,
		env,
		assignment.DeploymentID,
		assignment.TaskID,
		"node-1",
		assignment.LeaseToken,
		deployment.StateActive,
		3,
		"",
	)
	if !last.Changed ||
		last.Replay ||
		last.State != deployment.StateActive ||
		last.StateVersion != 4 {
		t.Errorf("final active result mismatch: %+v", last)
	}

	newDeployment := mustFindDeployment(t, env, "deploy-new")
	if newDeployment.State != deployment.StateActive ||
		newDeployment.StateVersion != 4 ||
		!newDeployment.FinishedAt.Valid ||
		newDeployment.FinishedAt.String != nowString ||
		!newDeployment.ReplacesDeploymentID.Valid ||
		newDeployment.ReplacesDeploymentID.String != "deploy-old" {
		t.Errorf("new deployment mismatch: %+v", newDeployment)
	}

	taskRecord := mustFindTask(t, env, assignment.TaskID)
	if taskRecord.Status != taskpkg.StatusCompleted ||
		taskRecord.LeaseToken.Valid {
		t.Errorf("new task mismatch: %+v", taskRecord)
	}

	project := mustFindProject(t, env, "project-1")
	if !project.ActiveDeploymentID.Valid ||
		project.ActiveDeploymentID.String != "deploy-new" {
		t.Errorf(
			"project active pointer = %+v, want deploy-new",
			project.ActiveDeploymentID,
		)
	}

	oldAfter := mustFindDeployment(t, env, "deploy-old")
	expectedOld := oldBefore
	expectedOld.State = deployment.StateRolledBack
	expectedOld.StateVersion = oldVersion + 1
	if !reflect.DeepEqual(*oldAfter, expectedOld) {
		t.Errorf(
			"replaced active deployment mismatch:\n want=%+v\n got =%+v",
			expectedOld,
			*oldAfter,
		)
	}
	if oldAfter.FinishedAt != oldBefore.FinishedAt {
		t.Errorf(
			"replaced deployment finished_at = %+v, want preserved %+v",
			oldAfter.FinishedAt,
			oldBefore.FinishedAt,
		)
	}

	newEvents := mustListDeploymentEvents(t, env, "deploy-new")
	if len(newEvents) != 4 {
		t.Fatalf("new deployment events = %d, want 4", len(newEvents))
	}
	activeEvent := newEvents[3]
	if activeEvent.DeploymentID != "deploy-new" ||
		activeEvent.TaskID != assignment.TaskID ||
		activeEvent.NodeID != "node-1" ||
		activeEvent.FromState != deployment.StateHealthcheck ||
		activeEvent.ToState != deployment.StateActive ||
		activeEvent.StateVersion != 4 ||
		activeEvent.LeaseTokenHash !=
			deploymentEventTokenHash(assignment.LeaseToken) ||
		activeEvent.ErrorMessage.Valid ||
		activeEvent.CreatedAt != nowString {
		t.Errorf("new deployment active event mismatch: %+v", activeEvent)
	}

	oldEvents := mustListDeploymentEvents(t, env, "deploy-old")
	if len(oldEvents) != 1 {
		t.Fatalf("replaced deployment events = %d, want 1", len(oldEvents))
	}
	oldEvent := oldEvents[0]
	if oldEvent.DeploymentID != "deploy-old" ||
		oldEvent.TaskID != assignment.TaskID ||
		oldEvent.NodeID != "node-1" ||
		oldEvent.FromState != deployment.StateActive ||
		oldEvent.ToState != deployment.StateRolledBack ||
		oldEvent.StateVersion != oldVersion+1 ||
		oldEvent.StateVersion != oldAfter.StateVersion ||
		oldEvent.LeaseTokenHash != activeEvent.LeaseTokenHash ||
		oldEvent.ErrorMessage.Valid ||
		oldEvent.CreatedAt != nowString {
		t.Errorf("replaced deployment cutover event mismatch: %+v", oldEvent)
	}
	if oldEvent.StateVersion == activeEvent.StateVersion {
		t.Errorf(
			"cutover events share state_version %d, want independent versions",
			oldEvent.StateVersion,
		)
	}
	if oldEvent.LeaseTokenHash == assignment.LeaseToken {
		t.Error("replaced deployment event stored raw lease token")
	}
}

func TestDeploymentStateServiceFailedReportPreservesActiveAndFailsTask(t *testing.T) {
	env := newAgentTaskTestEnv(t)
	oldActive := createActiveDeploymentFixture(
		t,
		env,
		"deploy-old",
		"project-1",
		"v1",
	)
	oldBefore := *oldActive

	assignment := createLeasedDeploymentTask(
		t,
		env,
		"task-replacement",
		"deploy-replacement",
		"project-1",
		"node-1",
	)
	driveLeasedDeploymentStates(
		t,
		env,
		assignment,
		"node-1",
		deployment.StatePulling,
		deployment.StateStarting,
	)

	env.clock.Advance(10 * time.Second)
	nowString := env.clock.Now().UTC().Format(stateTimestampTestLayout)
	const failureMessage = "container exited with code 1"

	result := mustReportDeploymentState(
		t,
		env,
		assignment.DeploymentID,
		assignment.TaskID,
		"node-1",
		assignment.LeaseToken,
		deployment.StateFailed,
		2,
		failureMessage,
	)
	if !result.Changed ||
		result.Replay ||
		result.State != deployment.StateFailed ||
		result.StateVersion != 3 {
		t.Errorf("failed result mismatch: %+v", result)
	}

	failed := mustFindDeployment(t, env, "deploy-replacement")
	if failed.State != deployment.StateFailed ||
		failed.StateVersion != 3 ||
		!failed.ErrorMessage.Valid ||
		failed.ErrorMessage.String != failureMessage ||
		!failed.FinishedAt.Valid ||
		failed.FinishedAt.String != nowString {
		t.Errorf("failed replacement deployment mismatch: %+v", failed)
	}

	taskRecord := mustFindTask(t, env, assignment.TaskID)
	if taskRecord.Status != taskpkg.StatusFailed ||
		taskRecord.LeaseToken.Valid ||
		taskRecord.LeasedAt.Valid ||
		taskRecord.LeaseExpiresAt.Valid {
		t.Errorf("failed task mismatch: %+v", taskRecord)
	}

	project := mustFindProject(t, env, "project-1")
	if !project.ActiveDeploymentID.Valid ||
		project.ActiveDeploymentID.String != "deploy-old" {
		t.Errorf(
			"failed replacement altered active pointer: %+v",
			project.ActiveDeploymentID,
		)
	}

	oldAfter := *mustFindDeployment(t, env, "deploy-old")
	if !reflect.DeepEqual(oldAfter, oldBefore) {
		t.Errorf(
			"failed replacement altered old active deployment:\n before=%+v\n after=%+v",
			oldBefore,
			oldAfter,
		)
	}
	if oldEvents := mustListDeploymentEvents(
		t,
		env,
		"deploy-old",
	); len(oldEvents) != 0 {
		t.Errorf("old active events = %d, want 0", len(oldEvents))
	}

	events := mustListDeploymentEvents(
		t,
		env,
		"deploy-replacement",
	)
	if len(events) != 3 {
		t.Fatalf("failed replacement events = %d, want 3", len(events))
	}
	lastEvent := events[2]
	if lastEvent.FromState != deployment.StateStarting ||
		lastEvent.ToState != deployment.StateFailed ||
		lastEvent.StateVersion != 3 ||
		!lastEvent.ErrorMessage.Valid ||
		lastEvent.ErrorMessage.String != failureMessage {
		t.Errorf("last failed event mismatch: %+v", lastEvent)
	}
}

func TestDeploymentStateServiceNormalCutoverRejectsInvalidOrStaleSource(t *testing.T) {
	t.Run("stale replaces_deployment_id", func(t *testing.T) {
		env := newAgentTaskTestEnv(t)
		current := createHistoricalActiveDeploymentFixture(
			t,
			env,
			"deploy-current",
			"project-1",
			"v1",
			2,
		)
		currentBefore := *current
		createTestDeployment(t, env.deployments, repository.Deployment{
			ID:           "deploy-stale",
			ProjectID:    "project-1",
			ImageTag:     "v0",
			Kind:         deployment.KindDeploy,
			State:        deployment.StateActive,
			StateVersion: 1,
		})
		staleBefore := *mustFindDeployment(t, env, "deploy-stale")

		assignment := createLeasedReplacementTask(
			t,
			env,
			"task-stale",
			"deploy-stale-replacement",
			"project-1",
			"node-1",
			"deploy-stale",
		)
		driveLeasedDeploymentStates(
			t,
			env,
			assignment,
			"node-1",
			deployment.StatePulling,
			deployment.StateStarting,
			deployment.StateHealthcheck,
		)
		before := captureDeploymentStateSnapshot(
			t,
			env,
			assignment.DeploymentID,
			assignment.TaskID,
			"project-1",
		)

		result, err := reportDeploymentState(
			env,
			assignment.DeploymentID,
			assignment.TaskID,
			"node-1",
			assignment.LeaseToken,
			deployment.StateActive,
			3,
			"",
		)
		if result != nil {
			t.Errorf("stale cutover returned result: %+v", result)
		}
		if !errors.Is(err, service.ErrDeploymentCutover) {
			t.Fatalf(
				"stale cutover error = %v, want ErrDeploymentCutover",
				err,
			)
		}
		before.assertUnchanged(
			t,
			env,
			assignment.DeploymentID,
			assignment.TaskID,
			"project-1",
		)
		currentAfter := *mustFindDeployment(t, env, "deploy-current")
		if !reflect.DeepEqual(currentAfter, currentBefore) {
			t.Errorf(
				"stale cutover changed current active:\n before=%+v\n after=%+v",
				currentBefore,
				currentAfter,
			)
		}
		staleAfter := *mustFindDeployment(t, env, "deploy-stale")
		if !reflect.DeepEqual(staleAfter, staleBefore) {
			t.Errorf(
				"stale cutover changed stale source:\n before=%+v\n after=%+v",
				staleBefore,
				staleAfter,
			)
		}
		if events := mustListDeploymentEvents(
			t,
			env,
			"deploy-current",
		); len(events) != 0 {
			t.Errorf("stale cutover current events = %d, want 0", len(events))
		}
		if events := mustListDeploymentEvents(
			t,
			env,
			"deploy-stale",
		); len(events) != 0 {
			t.Errorf("stale cutover stale events = %d, want 0", len(events))
		}
	})

	t.Run("replaces source without current active deployment", func(t *testing.T) {
		env := newAgentTaskTestEnv(t)
		createTestDeployment(t, env.deployments, repository.Deployment{
			ID:        "deploy-source",
			ProjectID: "project-1",
			ImageTag:  "v1",
			Kind:      deployment.KindDeploy,
			State:     deployment.StateActive,
		})
		sourceBefore := *mustFindDeployment(t, env, "deploy-source")

		assignment := createLeasedReplacementTask(
			t,
			env,
			"task-no-active",
			"deploy-no-active",
			"project-1",
			"node-1",
			"deploy-source",
		)
		driveLeasedDeploymentStates(
			t,
			env,
			assignment,
			"node-1",
			deployment.StatePulling,
			deployment.StateStarting,
			deployment.StateHealthcheck,
		)
		before := captureDeploymentStateSnapshot(
			t,
			env,
			assignment.DeploymentID,
			assignment.TaskID,
			"project-1",
		)

		result, err := reportDeploymentState(
			env,
			assignment.DeploymentID,
			assignment.TaskID,
			"node-1",
			assignment.LeaseToken,
			deployment.StateActive,
			3,
			"",
		)
		if result != nil {
			t.Errorf("cutover without active returned result: %+v", result)
		}
		if !errors.Is(err, service.ErrDeploymentCutover) {
			t.Fatalf(
				"cutover without active error = %v, want ErrDeploymentCutover",
				err,
			)
		}
		before.assertUnchanged(
			t,
			env,
			assignment.DeploymentID,
			assignment.TaskID,
			"project-1",
		)
		sourceAfter := *mustFindDeployment(t, env, "deploy-source")
		if !reflect.DeepEqual(sourceAfter, sourceBefore) {
			t.Errorf(
				"cutover without active changed source:\n before=%+v\n after=%+v",
				sourceBefore,
				sourceAfter,
			)
		}
		if events := mustListDeploymentEvents(
			t,
			env,
			"deploy-source",
		); len(events) != 0 {
			t.Errorf("source events without active = %d, want 0", len(events))
		}
	})

	t.Run("current active pointer is not active", func(t *testing.T) {
		env := newAgentTaskTestEnv(t)
		current := createHistoricalActiveDeploymentFixture(
			t,
			env,
			"deploy-current",
			"project-1",
			"v1",
			2,
		)
		if _, err := env.db.ExecContext(env.ctx, `
			UPDATE deployments
			SET state = 'failed'
			WHERE id = ?
		`, current.ID); err != nil {
			t.Fatalf("mark current active failed: %v", err)
		}
		currentBefore := *mustFindDeployment(t, env, "deploy-current")

		assignment := createLeasedDeploymentTask(
			t,
			env,
			"task-inactive-current",
			"deploy-inactive-current",
			"project-1",
			"node-1",
		)
		driveLeasedDeploymentStates(
			t,
			env,
			assignment,
			"node-1",
			deployment.StatePulling,
			deployment.StateStarting,
			deployment.StateHealthcheck,
		)
		before := captureDeploymentStateSnapshot(
			t,
			env,
			assignment.DeploymentID,
			assignment.TaskID,
			"project-1",
		)

		result, err := reportDeploymentState(
			env,
			assignment.DeploymentID,
			assignment.TaskID,
			"node-1",
			assignment.LeaseToken,
			deployment.StateActive,
			3,
			"",
		)
		if result != nil {
			t.Errorf("inactive current cutover returned result: %+v", result)
		}
		if !errors.Is(err, service.ErrDeploymentCutover) {
			t.Fatalf(
				"inactive current cutover error = %v, want ErrDeploymentCutover",
				err,
			)
		}
		before.assertUnchanged(
			t,
			env,
			assignment.DeploymentID,
			assignment.TaskID,
			"project-1",
		)
		currentAfter := *mustFindDeployment(t, env, "deploy-current")
		if !reflect.DeepEqual(currentAfter, currentBefore) {
			t.Errorf(
				"inactive current cutover changed current:\n before=%+v\n after=%+v",
				currentBefore,
				currentAfter,
			)
		}
		if events := mustListDeploymentEvents(
			t,
			env,
			"deploy-current",
		); len(events) != 0 {
			t.Errorf("inactive current events = %d, want 0", len(events))
		}
	})

}

type rollbackStateFixture struct {
	env        *agentTaskTestEnv
	assignment *service.AgentTaskAssignment
	target     *repository.Deployment
	source     *repository.Deployment
}

func setupRollbackStateFixture(
	t *testing.T,
	pointerToSource bool,
) *rollbackStateFixture {
	t.Helper()

	env := newAgentTaskTestEnv(t)

	createTestDeployment(t, env.deployments, repository.Deployment{
		ID:        "deploy-target",
		ProjectID: "project-1",
		ImageTag:  "v1",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateActive,
	})
	createTestDeployment(t, env.deployments, repository.Deployment{
		ID:                   "deploy-source",
		ProjectID:            "project-1",
		ImageTag:             "v2",
		Kind:                 deployment.KindDeploy,
		State:                deployment.StateActive,
		ReplacesDeploymentID: sqlNullString("deploy-target"),
	})
	createTestDeployment(t, env.deployments, repository.Deployment{
		ID:                         "deploy-rollback",
		ProjectID:                  "project-1",
		ImageTag:                   "v1",
		Kind:                       deployment.KindRollback,
		State:                      deployment.StateQueued,
		ReplacesDeploymentID:       sqlNullString("deploy-source"),
		RollbackTargetDeploymentID: sqlNullString("deploy-target"),
	})

	if pointerToSource {
		if err := env.deployments.SetActiveDeployment(
			env.ctx,
			"project-1",
			"deploy-target",
		); err != nil {
			t.Fatalf("set active pointer to target: %v", err)
		}
		if err := env.deployments.SetActiveDeployment(
			env.ctx,
			"project-1",
			"deploy-source",
		); err != nil {
			t.Fatalf("set active pointer to source: %v", err)
		}
	} else {
		if err := env.deployments.SetActiveDeployment(
			env.ctx,
			"project-1",
			"deploy-target",
		); err != nil {
			t.Fatalf("set active pointer to target: %v", err)
		}
	}

	createPendingTaskForDeployment(
		t,
		env,
		"task-rollback",
		"deploy-rollback",
		"node-1",
	)
	assignment := leasePendingTask(t, env, "node-1")

	return &rollbackStateFixture{
		env:        env,
		assignment: assignment,
		target:     mustFindDeployment(t, env, "deploy-target"),
		source:     mustFindDeployment(t, env, "deploy-source"),
	}
}

func sqlNullString(value string) sql.NullString {
	return sql.NullString{String: value, Valid: true}
}

func TestDeploymentStateServiceRollbackCutoverFollowsOptionB(t *testing.T) {
	fixture := setupRollbackStateFixture(t, true)
	env := fixture.env
	assignment := fixture.assignment

	targetBefore := *fixture.target
	sourceBefore := *fixture.source

	results := driveLeasedDeploymentStates(
		t,
		env,
		assignment,
		"node-1",
		deployment.StatePulling,
		deployment.StateStarting,
		deployment.StateHealthcheck,
		deployment.StateActive,
	)
	last := results[len(results)-1]
	if !last.Changed ||
		last.State != deployment.StateActive ||
		last.StateVersion != 4 {
		t.Errorf("rollback active result mismatch: %+v", last)
	}

	rollbackDeployment := mustFindDeployment(t, env, "deploy-rollback")
	if rollbackDeployment.State != deployment.StateActive ||
		rollbackDeployment.StateVersion != 4 {
		t.Errorf("rollback deployment mismatch: %+v", rollbackDeployment)
	}

	taskRecord := mustFindTask(t, env, assignment.TaskID)
	if taskRecord.Status != taskpkg.StatusCompleted ||
		taskRecord.LeaseToken.Valid {
		t.Errorf("rollback task mismatch: %+v", taskRecord)
	}

	project := mustFindProject(t, env, "project-1")
	if !project.ActiveDeploymentID.Valid ||
		project.ActiveDeploymentID.String != "deploy-rollback" {
		t.Errorf(
			"project active pointer = %+v, want deploy-rollback",
			project.ActiveDeploymentID,
		)
	}

	targetAfter := *mustFindDeployment(t, env, "deploy-target")
	if !reflect.DeepEqual(targetAfter, targetBefore) {
		t.Errorf(
			"rollback target changed:\n before=%+v\n after=%+v",
			targetBefore,
			targetAfter,
		)
	}
	if events := mustListDeploymentEvents(
		t,
		env,
		"deploy-target",
	); len(events) != 0 {
		t.Errorf("rollback target events = %d, want 0", len(events))
	}

	sourceAfter := mustFindDeployment(t, env, "deploy-source")
	if sourceAfter.State != deployment.StateRolledBack ||
		sourceAfter.StateVersion != 1 ||
		sourceAfter.ErrorMessage != sourceBefore.ErrorMessage ||
		sourceAfter.StartedAt != sourceBefore.StartedAt ||
		sourceAfter.FinishedAt != sourceBefore.FinishedAt {
		t.Errorf(
			"rollback source mismatch: before=%+v after=%+v",
			sourceBefore,
			sourceAfter,
		)
	}

	rollbackEvents := mustListDeploymentEvents(
		t,
		env,
		"deploy-rollback",
	)
	if len(rollbackEvents) != 4 {
		t.Fatalf("rollback events = %d, want 4", len(rollbackEvents))
	}
	activeEvent := rollbackEvents[3]
	if activeEvent.FromState != deployment.StateHealthcheck ||
		activeEvent.ToState != deployment.StateActive ||
		activeEvent.StateVersion != 4 ||
		activeEvent.LeaseTokenHash !=
			deploymentEventTokenHash(assignment.LeaseToken) {
		t.Errorf("rollback active event mismatch: %+v", activeEvent)
	}

	sourceEvents := mustListDeploymentEvents(
		t,
		env,
		"deploy-source",
	)
	if len(sourceEvents) != 1 {
		t.Fatalf("source events = %d, want 1", len(sourceEvents))
	}
	sourceEvent := sourceEvents[0]
	if sourceEvent.DeploymentID != "deploy-source" ||
		sourceEvent.TaskID != assignment.TaskID ||
		sourceEvent.NodeID != "node-1" ||
		sourceEvent.FromState != deployment.StateActive ||
		sourceEvent.ToState != deployment.StateRolledBack ||
		sourceEvent.StateVersion != 1 ||
		sourceEvent.LeaseTokenHash != activeEvent.LeaseTokenHash ||
		sourceEvent.ErrorMessage.Valid ||
		sourceEvent.CreatedAt != activeEvent.CreatedAt {
		t.Errorf("rollback source event mismatch: %+v", sourceEvent)
	}

	// Replaying the terminal rollback report must not duplicate either the
	// rollback active event or the source rolled_back event.
	afterSuccess := captureDeploymentStateSnapshot(
		t,
		env,
		"deploy-rollback",
		assignment.TaskID,
		"project-1",
	)
	retry, err := reportDeploymentState(
		env,
		assignment.DeploymentID,
		assignment.TaskID,
		"node-1",
		assignment.LeaseToken,
		deployment.StateActive,
		3,
		"",
	)
	if err != nil {
		t.Fatalf("rollback active replay: %v", err)
	}
	if retry == nil ||
		!retry.Replay ||
		retry.State != deployment.StateActive ||
		retry.StateVersion != 4 {
		t.Errorf("rollback active replay result mismatch: %+v", retry)
	}
	afterSuccess.assertUnchanged(
		t,
		env,
		"deploy-rollback",
		assignment.TaskID,
		"project-1",
	)
	if events := mustListDeploymentEvents(
		t,
		env,
		"deploy-source",
	); len(events) != 1 {
		t.Errorf("source events after replay = %d, want 1", len(events))
	}
	if events := mustListDeploymentEvents(
		t,
		env,
		"deploy-rollback",
	); len(events) != 4 {
		t.Errorf("rollback events after replay = %d, want 4", len(events))
	}
}

func TestDeploymentStateServiceRollbackFailurePreservesSource(t *testing.T) {
	fixture := setupRollbackStateFixture(t, true)
	env := fixture.env
	assignment := fixture.assignment

	targetBefore := *fixture.target
	sourceBefore := *fixture.source

	driveLeasedDeploymentStates(
		t,
		env,
		assignment,
		"node-1",
		deployment.StatePulling,
	)

	env.clock.Advance(10 * time.Second)
	nowString := env.clock.Now().UTC().Format(stateTimestampTestLayout)
	const failureMessage = "rollback healthcheck failed"

	result := mustReportDeploymentState(
		t,
		env,
		assignment.DeploymentID,
		assignment.TaskID,
		"node-1",
		assignment.LeaseToken,
		deployment.StateFailed,
		1,
		failureMessage,
	)
	if !result.Changed || result.StateVersion != 2 {
		t.Errorf("failed rollback result mismatch: %+v", result)
	}

	rollbackDeployment := mustFindDeployment(t, env, "deploy-rollback")
	if rollbackDeployment.State != deployment.StateFailed ||
		rollbackDeployment.StateVersion != 2 ||
		rollbackDeployment.ErrorMessage.String != failureMessage ||
		rollbackDeployment.FinishedAt.String != nowString {
		t.Errorf("failed rollback deployment mismatch: %+v", rollbackDeployment)
	}

	project := mustFindProject(t, env, "project-1")
	if !project.ActiveDeploymentID.Valid ||
		project.ActiveDeploymentID.String != "deploy-source" {
		t.Errorf(
			"failed rollback altered active pointer: %+v",
			project.ActiveDeploymentID,
		)
	}

	sourceAfter := *mustFindDeployment(t, env, "deploy-source")
	if !reflect.DeepEqual(sourceAfter, sourceBefore) {
		t.Errorf(
			"failed rollback changed source:\n before=%+v\n after=%+v",
			sourceBefore,
			sourceAfter,
		)
	}
	if events := mustListDeploymentEvents(
		t,
		env,
		"deploy-source",
	); len(events) != 0 {
		t.Errorf("failed rollback source events = %d, want 0", len(events))
	}

	targetAfter := *mustFindDeployment(t, env, "deploy-target")
	if !reflect.DeepEqual(targetAfter, targetBefore) {
		t.Errorf(
			"failed rollback changed target:\n before=%+v\n after=%+v",
			targetBefore,
			targetAfter,
		)
	}

	taskRecord := mustFindTask(t, env, assignment.TaskID)
	if taskRecord.Status != taskpkg.StatusFailed ||
		taskRecord.LeaseToken.Valid {
		t.Errorf("failed rollback task mismatch: %+v", taskRecord)
	}
}

func TestDeploymentStateServiceRollbackCutoverRequiresCurrentSource(t *testing.T) {
	fixture := setupRollbackStateFixture(t, false)
	env := fixture.env
	assignment := fixture.assignment

	driveLeasedDeploymentStates(
		t,
		env,
		assignment,
		"node-1",
		deployment.StatePulling,
		deployment.StateStarting,
		deployment.StateHealthcheck,
	)

	rollbackBefore := captureDeploymentStateSnapshot(
		t,
		env,
		"deploy-rollback",
		assignment.TaskID,
		"project-1",
	)
	sourceBefore := *mustFindDeployment(t, env, "deploy-source")
	targetBefore := *mustFindDeployment(t, env, "deploy-target")

	result, err := reportDeploymentState(
		env,
		assignment.DeploymentID,
		assignment.TaskID,
		"node-1",
		assignment.LeaseToken,
		deployment.StateActive,
		3,
		"",
	)
	if result != nil {
		t.Errorf("invalid rollback cutover returned result: %+v", result)
	}
	if !errors.Is(err, service.ErrRollbackCutover) {
		t.Fatalf(
			"rollback cutover error = %v, want ErrRollbackCutover",
			err,
		)
	}

	rollbackBefore.assertUnchanged(
		t,
		env,
		"deploy-rollback",
		assignment.TaskID,
		"project-1",
	)
	sourceAfter := *mustFindDeployment(t, env, "deploy-source")
	if !reflect.DeepEqual(sourceAfter, sourceBefore) {
		t.Errorf(
			"rejected rollback cutover changed source:\n before=%+v\n after=%+v",
			sourceBefore,
			sourceAfter,
		)
	}
	targetAfter := *mustFindDeployment(t, env, "deploy-target")
	if !reflect.DeepEqual(targetAfter, targetBefore) {
		t.Errorf(
			"rejected rollback cutover changed target:\n before=%+v\n after=%+v",
			targetBefore,
			targetAfter,
		)
	}
	if events := mustListDeploymentEvents(
		t,
		env,
		"deploy-source",
	); len(events) != 0 {
		t.Errorf("rejected rollback source events = %d, want 0", len(events))
	}
}

func TestDeploymentStateServiceRollbackCutoverPointerMismatchPrecedence(t *testing.T) {
	env := newAgentTaskTestEnv(t)

	currentActive := createActiveDeploymentFixture(
		t,
		env,
		"deploy-current-active",
		"project-1",
		"v-current",
	)
	target := createActiveDeploymentFixture(
		t,
		env,
		"deploy-target",
		"project-1",
		"v-target",
	)
	// Keep project pointer on the real current active source.
	if err := env.deployments.SetActiveDeployment(
		env.ctx,
		"project-1",
		currentActive.ID,
	); err != nil {
		t.Fatalf("restore project active pointer: %v", err)
	}

	// Cross-project deployment exists, but is invalid as rollback source for
	// project-1 and does not match project-1's active pointer.
	crossProjectSource := createActiveDeploymentFixture(
		t,
		env,
		"deploy-cross-project-source",
		"project-2",
		"v-other",
	)

	createTestDeployment(t, env.deployments, repository.Deployment{
		ID:        "deploy-rollback-precedence",
		ProjectID: "project-1",
		ImageTag:  target.ImageTag,
		Kind:      deployment.KindRollback,
		State:     deployment.StateQueued,
		ReplacesDeploymentID: sql.NullString{
			String: currentActive.ID,
			Valid:  true,
		},
		RollbackTargetDeploymentID: sql.NullString{
			String: target.ID,
			Valid:  true,
		},
	})
	if _, err := env.db.ExecContext(env.ctx, `
		UPDATE deployments
		SET replaces_deployment_id = ?
		WHERE id = ?
	`, crossProjectSource.ID, "deploy-rollback-precedence"); err != nil {
		t.Fatalf("set cross-project replaces_deployment_id: %v", err)
	}

	createPendingTaskForDeployment(
		t,
		env,
		"task-rollback-precedence",
		"deploy-rollback-precedence",
		"node-1",
	)
	assignment := leasePendingTask(t, env, "node-1")
	driveLeasedDeploymentStates(
		t,
		env,
		assignment,
		"node-1",
		deployment.StatePulling,
		deployment.StateStarting,
		deployment.StateHealthcheck,
	)

	rollbackBefore := captureDeploymentStateSnapshot(
		t,
		env,
		"deploy-rollback-precedence",
		assignment.TaskID,
		"project-1",
	)
	currentBefore := *mustFindDeployment(t, env, currentActive.ID)
	targetBefore := *mustFindDeployment(t, env, target.ID)
	crossProjectBefore := *mustFindDeployment(t, env, crossProjectSource.ID)

	result, err := reportDeploymentState(
		env,
		assignment.DeploymentID,
		assignment.TaskID,
		"node-1",
		assignment.LeaseToken,
		deployment.StateActive,
		3,
		"",
	)
	if result != nil {
		t.Fatalf("pointer-mismatch precedence returned result: %+v", result)
	}
	if !errors.Is(err, service.ErrRollbackCutover) {
		t.Fatalf(
			"pointer-mismatch precedence error = %v, want ErrRollbackCutover",
			err,
		)
	}
	if errors.Is(err, repository.ErrCrossProjectDeployment) {
		t.Fatalf("error should not be cross-project lookup error: %v", err)
	}
	if errors.Is(err, repository.ErrDeploymentNotFound) {
		t.Fatalf("error should not be source lookup not-found error: %v", err)
	}

	rollbackBefore.assertUnchanged(
		t,
		env,
		"deploy-rollback-precedence",
		assignment.TaskID,
		"project-1",
	)
	currentAfter := *mustFindDeployment(t, env, currentActive.ID)
	if !reflect.DeepEqual(currentAfter, currentBefore) {
		t.Errorf(
			"pointer-mismatch precedence changed current active:\n before=%+v\n after=%+v",
			currentBefore,
			currentAfter,
		)
	}
	targetAfter := *mustFindDeployment(t, env, target.ID)
	if !reflect.DeepEqual(targetAfter, targetBefore) {
		t.Errorf(
			"pointer-mismatch precedence changed target:\n before=%+v\n after=%+v",
			targetBefore,
			targetAfter,
		)
	}
	crossProjectAfter := *mustFindDeployment(t, env, crossProjectSource.ID)
	if !reflect.DeepEqual(crossProjectAfter, crossProjectBefore) {
		t.Errorf(
			"pointer-mismatch precedence changed cross-project deployment:\n before=%+v\n after=%+v",
			crossProjectBefore,
			crossProjectAfter,
		)
	}
	if events := mustListDeploymentEvents(t, env, currentActive.ID); len(events) != 0 {
		t.Errorf("current active events = %d, want 0", len(events))
	}
	if events := mustListDeploymentEvents(t, env, crossProjectSource.ID); len(events) != 0 {
		t.Errorf("cross-project source events = %d, want 0", len(events))
	}
	if events := mustListDeploymentEvents(t, env, "deploy-rollback-precedence"); len(events) != 3 {
		t.Errorf("rollback events = %d, want 3", len(events))
	}
}

func TestDeploymentStateServiceAtomicRollbackOnInjectedFailures(t *testing.T) {
	t.Run("event insert failure rolls back state report", func(t *testing.T) {
		env := newAgentTaskTestEnv(t)
		assignment := createLeasedDeploymentTask(
			t,
			env,
			"task-event-fail",
			"deploy-event-fail",
			"project-1",
			"node-1",
		)
		before := captureDeploymentStateSnapshot(
			t,
			env,
			assignment.DeploymentID,
			assignment.TaskID,
			"project-1",
		)

		if _, err := env.db.ExecContext(env.ctx, `
			CREATE TRIGGER inject_event_failure
			BEFORE INSERT ON deployment_events
			BEGIN
				SELECT RAISE(ABORT, 'injected event failure');
			END;
		`); err != nil {
			t.Fatalf("create event failure trigger: %v", err)
		}

		result, err := reportDeploymentState(
			env,
			assignment.DeploymentID,
			assignment.TaskID,
			"node-1",
			assignment.LeaseToken,
			deployment.StatePulling,
			0,
			"",
		)
		if err == nil || result != nil {
			t.Fatalf(
				"report with failing event insert result=%+v err=%v",
				result,
				err,
			)
		}
		before.assertUnchanged(
			t,
			env,
			assignment.DeploymentID,
			assignment.TaskID,
			"project-1",
		)
	})

	t.Run("old deployment update failure rolls back all", func(t *testing.T) {
		env := newAgentTaskTestEnv(t)
		oldActive := createHistoricalActiveDeploymentFixture(
			t,
			env,
			"deploy-old",
			"project-1",
			"v1",
			2,
		)
		oldBefore := *oldActive
		assignment := createLeasedReplacementTask(
			t,
			env,
			"task-fail-old-update",
			"deploy-fail-old-update",
			"project-1",
			"node-1",
			"deploy-old",
		)
		driveLeasedDeploymentStates(
			t,
			env,
			assignment,
			"node-1",
			deployment.StatePulling,
			deployment.StateStarting,
			deployment.StateHealthcheck,
		)
		before := captureDeploymentStateSnapshot(
			t,
			env,
			assignment.DeploymentID,
			assignment.TaskID,
			"project-1",
		)

		if _, err := env.db.ExecContext(env.ctx, `
			CREATE TRIGGER inject_old_deployment_update_failure
			BEFORE UPDATE ON deployments
			WHEN OLD.id = 'deploy-old'
			BEGIN
				SELECT RAISE(ABORT, 'injected old deployment update failure');
			END;
		`); err != nil {
			t.Fatalf("create old deployment update failure trigger: %v", err)
		}

		result, err := reportDeploymentState(
			env,
			assignment.DeploymentID,
			assignment.TaskID,
			"node-1",
			assignment.LeaseToken,
			deployment.StateActive,
			3,
			"",
		)
		if err == nil || result != nil {
			t.Fatalf(
				"report with failing old deployment update result=%+v err=%v",
				result,
				err,
			)
		}
		before.assertUnchanged(
			t,
			env,
			assignment.DeploymentID,
			assignment.TaskID,
			"project-1",
		)
		oldAfter := *mustFindDeployment(t, env, "deploy-old")
		if !reflect.DeepEqual(oldAfter, oldBefore) {
			t.Errorf(
				"old update failure changed old active:\n before=%+v\n after=%+v",
				oldBefore,
				oldAfter,
			)
		}
		if events := mustListDeploymentEvents(
			t,
			env,
			"deploy-old",
		); len(events) != 0 {
			t.Errorf("old update failure old events = %d, want 0", len(events))
		}
	})

	t.Run("old deployment event failure rolls back all", func(t *testing.T) {
		env := newAgentTaskTestEnv(t)
		oldActive := createHistoricalActiveDeploymentFixture(
			t,
			env,
			"deploy-old",
			"project-1",
			"v1",
			2,
		)
		oldBefore := *oldActive
		assignment := createLeasedReplacementTask(
			t,
			env,
			"task-fail-old-event",
			"deploy-fail-old-event",
			"project-1",
			"node-1",
			"deploy-old",
		)
		driveLeasedDeploymentStates(
			t,
			env,
			assignment,
			"node-1",
			deployment.StatePulling,
			deployment.StateStarting,
			deployment.StateHealthcheck,
		)
		before := captureDeploymentStateSnapshot(
			t,
			env,
			assignment.DeploymentID,
			assignment.TaskID,
			"project-1",
		)

		if _, err := env.db.ExecContext(env.ctx, `
			CREATE TRIGGER inject_old_deployment_event_failure
			BEFORE INSERT ON deployment_events
			WHEN NEW.deployment_id = 'deploy-old'
			BEGIN
				SELECT RAISE(ABORT, 'injected old deployment event failure');
			END;
		`); err != nil {
			t.Fatalf("create old deployment event failure trigger: %v", err)
		}

		result, err := reportDeploymentState(
			env,
			assignment.DeploymentID,
			assignment.TaskID,
			"node-1",
			assignment.LeaseToken,
			deployment.StateActive,
			3,
			"",
		)
		if err == nil || result != nil {
			t.Fatalf(
				"report with failing old deployment event result=%+v err=%v",
				result,
				err,
			)
		}
		before.assertUnchanged(
			t,
			env,
			assignment.DeploymentID,
			assignment.TaskID,
			"project-1",
		)
		oldAfter := *mustFindDeployment(t, env, "deploy-old")
		if !reflect.DeepEqual(oldAfter, oldBefore) {
			t.Errorf(
				"old event failure changed old active:\n before=%+v\n after=%+v",
				oldBefore,
				oldAfter,
			)
		}
		if events := mustListDeploymentEvents(
			t,
			env,
			"deploy-old",
		); len(events) != 0 {
			t.Errorf("old event failure old events = %d, want 0", len(events))
		}
		if events := mustListDeploymentEvents(
			t,
			env,
			assignment.DeploymentID,
		); len(events) != 3 {
			t.Errorf(
				"old event failure new events = %d, want 3",
				len(events),
			)
		}
	})

	t.Run("task completion failure after deployment cutover rolls back all", func(t *testing.T) {
		env := newAgentTaskTestEnv(t)
		oldActive := createHistoricalActiveDeploymentFixture(
			t,
			env,
			"deploy-old",
			"project-1",
			"v1",
			2,
		)
		oldBefore := *oldActive
		assignment := createLeasedReplacementTask(
			t,
			env,
			"task-fail-update",
			"deploy-fail-update",
			"project-1",
			"node-1",
			"deploy-old",
		)
		driveLeasedDeploymentStates(
			t,
			env,
			assignment,
			"node-1",
			deployment.StatePulling,
			deployment.StateStarting,
			deployment.StateHealthcheck,
		)
		before := captureDeploymentStateSnapshot(
			t,
			env,
			assignment.DeploymentID,
			assignment.TaskID,
			"project-1",
		)

		if _, err := env.db.ExecContext(env.ctx, `
			CREATE TRIGGER inject_task_failure
			BEFORE UPDATE ON agent_tasks
			BEGIN
				SELECT RAISE(ABORT, 'injected task failure');
			END;
		`); err != nil {
			t.Fatalf("create task failure trigger: %v", err)
		}

		result, err := reportDeploymentState(
			env,
			assignment.DeploymentID,
			assignment.TaskID,
			"node-1",
			assignment.LeaseToken,
			deployment.StateActive,
			3,
			"",
		)
		if err == nil || result != nil {
			t.Fatalf(
				"report with failing task update result=%+v err=%v",
				result,
				err,
			)
		}
		before.assertUnchanged(
			t,
			env,
			assignment.DeploymentID,
			assignment.TaskID,
			"project-1",
		)
		oldAfter := *mustFindDeployment(t, env, "deploy-old")
		if !reflect.DeepEqual(oldAfter, oldBefore) {
			t.Errorf(
				"task failure rollback changed old active:\n before=%+v\n after=%+v",
				oldBefore,
				oldAfter,
			)
		}
		if events := mustListDeploymentEvents(
			t,
			env,
			"deploy-old",
		); len(events) != 0 {
			t.Errorf("task failure rollback old events = %d, want 0", len(events))
		}
	})

	t.Run("pointer update failure rolls back active cutover", func(t *testing.T) {
		env := newAgentTaskTestEnv(t)
		oldActive := createActiveDeploymentFixture(
			t,
			env,
			"deploy-old",
			"project-1",
			"v1",
		)
		oldBefore := *oldActive
		assignment := createLeasedDeploymentTask(
			t,
			env,
			"task-fail-pointer",
			"deploy-fail-pointer",
			"project-1",
			"node-1",
		)
		driveLeasedDeploymentStates(
			t,
			env,
			assignment,
			"node-1",
			deployment.StatePulling,
			deployment.StateStarting,
			deployment.StateHealthcheck,
		)
		before := captureDeploymentStateSnapshot(
			t,
			env,
			assignment.DeploymentID,
			assignment.TaskID,
			"project-1",
		)

		if _, err := env.db.ExecContext(env.ctx, `
			CREATE TRIGGER inject_pointer_failure
			BEFORE UPDATE OF active_deployment_id ON projects
			BEGIN
				SELECT RAISE(ABORT, 'injected pointer failure');
			END;
		`); err != nil {
			t.Fatalf("create pointer failure trigger: %v", err)
		}

		result, err := reportDeploymentState(
			env,
			assignment.DeploymentID,
			assignment.TaskID,
			"node-1",
			assignment.LeaseToken,
			deployment.StateActive,
			3,
			"",
		)
		if err == nil || result != nil {
			t.Fatalf(
				"report with failing pointer update result=%+v err=%v",
				result,
				err,
			)
		}
		before.assertUnchanged(
			t,
			env,
			assignment.DeploymentID,
			assignment.TaskID,
			"project-1",
		)
		oldAfter := *mustFindDeployment(t, env, "deploy-old")
		if !reflect.DeepEqual(oldAfter, oldBefore) {
			t.Errorf(
				"pointer failure rollback changed old active:\n before=%+v\n after=%+v",
				oldBefore,
				oldAfter,
			)
		}
		if events := mustListDeploymentEvents(
			t,
			env,
			"deploy-old",
		); len(events) != 0 {
			t.Errorf("pointer failure rollback old events = %d, want 0", len(events))
		}
	})

	t.Run("rollback source event failure rolls back cutover", func(t *testing.T) {
		fixture := setupRollbackStateFixture(t, true)
		env := fixture.env
		assignment := fixture.assignment

		driveLeasedDeploymentStates(
			t,
			env,
			assignment,
			"node-1",
			deployment.StatePulling,
			deployment.StateStarting,
			deployment.StateHealthcheck,
		)
		rollbackBefore := captureDeploymentStateSnapshot(
			t,
			env,
			"deploy-rollback",
			assignment.TaskID,
			"project-1",
		)
		sourceBefore := *mustFindDeployment(t, env, "deploy-source")
		targetBefore := *mustFindDeployment(t, env, "deploy-target")

		if _, err := env.db.ExecContext(env.ctx, `
			CREATE TRIGGER inject_source_event_failure
			BEFORE INSERT ON deployment_events
			WHEN NEW.deployment_id = 'deploy-source'
			BEGIN
				SELECT RAISE(ABORT, 'injected source event failure');
			END;
		`); err != nil {
			t.Fatalf("create source event failure trigger: %v", err)
		}

		result, err := reportDeploymentState(
			env,
			assignment.DeploymentID,
			assignment.TaskID,
			"node-1",
			assignment.LeaseToken,
			deployment.StateActive,
			3,
			"",
		)
		if err == nil || result != nil {
			t.Fatalf(
				"report with failing source event result=%+v err=%v",
				result,
				err,
			)
		}
		rollbackBefore.assertUnchanged(
			t,
			env,
			"deploy-rollback",
			assignment.TaskID,
			"project-1",
		)
		sourceAfter := *mustFindDeployment(t, env, "deploy-source")
		if !reflect.DeepEqual(sourceAfter, sourceBefore) {
			t.Errorf(
				"source event failure changed source:\n before=%+v\n after=%+v",
				sourceBefore,
				sourceAfter,
			)
		}
		targetAfter := *mustFindDeployment(t, env, "deploy-target")
		if !reflect.DeepEqual(targetAfter, targetBefore) {
			t.Errorf(
				"source event failure changed target:\n before=%+v\n after=%+v",
				targetBefore,
				targetAfter,
			)
		}
		if events := mustListDeploymentEvents(
			t,
			env,
			"deploy-source",
		); len(events) != 0 {
			t.Errorf(
				"source events after rollback failure = %d, want 0",
				len(events),
			)
		}
	})

	t.Run("task failure update rolls back failed report", func(t *testing.T) {
		env := newAgentTaskTestEnv(t)
		assignment := createLeasedDeploymentTask(
			t,
			env,
			"task-fail-report",
			"deploy-fail-report",
			"project-1",
			"node-1",
		)
		before := captureDeploymentStateSnapshot(
			t,
			env,
			assignment.DeploymentID,
			assignment.TaskID,
			"project-1",
		)

		if _, err := env.db.ExecContext(env.ctx, `
			CREATE TRIGGER inject_failed_task_update
			BEFORE UPDATE ON agent_tasks
			BEGIN
				SELECT RAISE(ABORT, 'injected failed task update');
			END;
		`); err != nil {
			t.Fatalf("create failed task update trigger: %v", err)
		}

		result, err := reportDeploymentState(
			env,
			assignment.DeploymentID,
			assignment.TaskID,
			"node-1",
			assignment.LeaseToken,
			deployment.StateFailed,
			0,
			"forced failure",
		)
		if err == nil || result != nil {
			t.Fatalf(
				"failed report with task update failure result=%+v err=%v",
				result,
				err,
			)
		}
		before.assertUnchanged(
			t,
			env,
			assignment.DeploymentID,
			assignment.TaskID,
			"project-1",
		)
	})
}

func TestDeploymentStateServiceConcurrentDuplicateReport(t *testing.T) {
	env := newAgentTaskTestEnv(t)
	oldActive := createActiveDeploymentFixture(
		t,
		env,
		"deploy-old",
		"project-1",
		"v1",
	)
	oldBefore := *oldActive
	assignment := createLeasedDeploymentTask(
		t,
		env,
		"task-concurrent-dup",
		"deploy-concurrent-dup",
		"project-1",
		"node-1",
	)
	driveLeasedDeploymentStates(
		t,
		env,
		assignment,
		"node-1",
		deployment.StatePulling,
		deployment.StateStarting,
		deployment.StateHealthcheck,
	)

	type outcome struct {
		result *service.DeploymentStateResult
		err    error
	}
	start := make(chan struct{})
	outcomes := make(chan outcome, 2)
	var wg sync.WaitGroup

	for index := 0; index < 2; index++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			result, err := reportDeploymentState(
				env,
				assignment.DeploymentID,
				assignment.TaskID,
				"node-1",
				assignment.LeaseToken,
				deployment.StateActive,
				3,
				"",
			)
			outcomes <- outcome{result: result, err: err}
		}()
	}

	close(start)
	wg.Wait()
	close(outcomes)

	var changed, replayed int
	for item := range outcomes {
		if item.err != nil {
			t.Fatalf("concurrent duplicate report error: %v", item.err)
		}
		if item.result == nil ||
			item.result.State != deployment.StateActive ||
			item.result.StateVersion != 4 {
			t.Errorf("concurrent duplicate result mismatch: %+v", item.result)
			continue
		}
		if item.result.Changed {
			changed++
		}
		if item.result.Replay {
			replayed++
		}
	}
	if changed != 1 || replayed != 1 {
		t.Errorf(
			"concurrent duplicate changed=%d replayed=%d, want 1/1",
			changed,
			replayed,
		)
	}

	events := mustListDeploymentEvents(
		t,
		env,
		"deploy-concurrent-dup",
	)
	if len(events) != 4 {
		t.Errorf("concurrent duplicate events = %d, want 4", len(events))
	}
	deploymentRecord := mustFindDeployment(
		t,
		env,
		"deploy-concurrent-dup",
	)
	if deploymentRecord.State != deployment.StateActive ||
		deploymentRecord.StateVersion != 4 {
		t.Errorf("concurrent duplicate deployment mismatch: %+v", deploymentRecord)
	}
	taskRecord := mustFindTask(t, env, assignment.TaskID)
	if taskRecord.Status != taskpkg.StatusCompleted ||
		taskRecord.LeaseToken.Valid {
		t.Errorf("concurrent duplicate task mismatch: %+v", taskRecord)
	}
	project := mustFindProject(t, env, "project-1")
	if project.ActiveDeploymentID.String != "deploy-concurrent-dup" {
		t.Errorf(
			"concurrent duplicate pointer = %+v, want deploy-concurrent-dup",
			project.ActiveDeploymentID,
		)
	}
	oldAfter := *mustFindDeployment(t, env, "deploy-old")
	expectedOld := oldBefore
	expectedOld.State = deployment.StateRolledBack
	expectedOld.StateVersion = oldBefore.StateVersion + 1
	if !reflect.DeepEqual(oldAfter, expectedOld) {
		t.Errorf(
			"concurrent duplicate old active mismatch:\n want=%+v\n got =%+v",
			expectedOld,
			oldAfter,
		)
	}
	oldEvents := mustListDeploymentEvents(t, env, "deploy-old")
	if len(oldEvents) != 1 {
		t.Fatalf("concurrent duplicate old events = %d, want 1", len(oldEvents))
	}
	oldEvent := oldEvents[0]
	if oldEvent.DeploymentID != "deploy-old" ||
		oldEvent.TaskID != assignment.TaskID ||
		oldEvent.NodeID != "node-1" ||
		oldEvent.FromState != deployment.StateActive ||
		oldEvent.ToState != deployment.StateRolledBack ||
		oldEvent.StateVersion != oldAfter.StateVersion ||
		oldEvent.LeaseTokenHash !=
			deploymentEventTokenHash(assignment.LeaseToken) ||
		oldEvent.ErrorMessage.Valid ||
		oldEvent.CreatedAt != events[3].CreatedAt {
		t.Errorf("concurrent duplicate old cutover event mismatch: %+v", oldEvent)
	}
}

func TestDeploymentStateServiceConcurrentConflictingReport(t *testing.T) {
	for iteration := 0; iteration < 3; iteration++ {
		t.Run(fmt.Sprintf("iteration %d", iteration+1), func(t *testing.T) {
			env := newAgentTaskTestEnv(t)
			oldActive := createActiveDeploymentFixture(
				t,
				env,
				"deploy-old",
				"project-1",
				"v1",
			)
			oldBefore := *oldActive
			assignment := createLeasedDeploymentTask(
				t,
				env,
				"task-concurrent-conflict",
				"deploy-concurrent-conflict",
				"project-1",
				"node-1",
			)
			driveLeasedDeploymentStates(
				t,
				env,
				assignment,
				"node-1",
				deployment.StatePulling,
				deployment.StateStarting,
				deployment.StateHealthcheck,
			)

			type request struct {
				state        deployment.State
				errorMessage string
			}
			requests := []request{
				{state: deployment.StateActive},
				{state: deployment.StateFailed, errorMessage: "boom"},
			}

			type outcome struct {
				request request
				result  *service.DeploymentStateResult
				err     error
			}
			start := make(chan struct{})
			outcomes := make(chan outcome, len(requests))
			var wg sync.WaitGroup

			for _, req := range requests {
				wg.Add(1)
				go func(req request) {
					defer wg.Done()
					<-start
					result, err := reportDeploymentState(
						env,
						assignment.DeploymentID,
						assignment.TaskID,
						"node-1",
						assignment.LeaseToken,
						req.state,
						3,
						req.errorMessage,
					)
					outcomes <- outcome{
						request: req,
						result:  result,
						err:     err,
					}
				}(req)
			}

			close(start)
			wg.Wait()
			close(outcomes)

			var (
				successes int
				conflicts int
				winner    outcome
			)
			for item := range outcomes {
				switch {
				case item.err == nil:
					successes++
					winner = item
				case errors.Is(item.err, deployment.ErrVersionConflict):
					conflicts++
				default:
					t.Errorf(
						"conflicting report error = %v, want ErrVersionConflict",
						item.err,
					)
				}
			}
			if successes != 1 || conflicts != 1 {
				t.Fatalf(
					"conflicting report successes=%d conflicts=%d, want 1/1",
					successes,
					conflicts,
				)
			}
			if winner.result == nil ||
				!winner.result.Changed ||
				winner.result.StateVersion != 4 ||
				winner.result.State != winner.request.state {
				t.Fatalf("conflicting winner mismatch: %+v", winner.result)
			}

			events := mustListDeploymentEvents(
				t,
				env,
				assignment.DeploymentID,
			)
			if len(events) != 4 {
				t.Errorf("conflicting events = %d, want 4", len(events))
			}
			deploymentRecord := mustFindDeployment(
				t,
				env,
				assignment.DeploymentID,
			)
			project := mustFindProject(t, env, "project-1")
			taskRecord := mustFindTask(t, env, assignment.TaskID)

			switch winner.result.State {
			case deployment.StateActive:
				if deploymentRecord.State != deployment.StateActive ||
					deploymentRecord.StateVersion != 4 {
					t.Errorf(
						"active winner deployment mismatch: %+v",
						deploymentRecord,
					)
				}
				if taskRecord.Status != taskpkg.StatusCompleted ||
					taskRecord.LeaseToken.Valid {
					t.Errorf(
						"active winner task mismatch: %+v",
						taskRecord,
					)
				}
				if project.ActiveDeploymentID.String !=
					assignment.DeploymentID {
					t.Errorf(
						"active winner pointer = %+v",
						project.ActiveDeploymentID,
					)
				}
			case deployment.StateFailed:
				if deploymentRecord.State != deployment.StateFailed ||
					deploymentRecord.StateVersion != 4 ||
					deploymentRecord.ErrorMessage.String != "boom" {
					t.Errorf(
						"failed winner deployment mismatch: %+v",
						deploymentRecord,
					)
				}
				if taskRecord.Status != taskpkg.StatusFailed ||
					taskRecord.LeaseToken.Valid {
					t.Errorf(
						"failed winner task mismatch: %+v",
						taskRecord,
					)
				}
				if !project.ActiveDeploymentID.Valid ||
					project.ActiveDeploymentID.String != "deploy-old" {
					t.Errorf(
						"failed winner pointer = %+v, want deploy-old",
						project.ActiveDeploymentID,
					)
				}
			default:
				t.Fatalf(
					"unexpected winner state %q",
					winner.result.State,
				)
			}

			oldAfter := *mustFindDeployment(t, env, "deploy-old")
			oldEvents := mustListDeploymentEvents(t, env, "deploy-old")
			switch winner.result.State {
			case deployment.StateActive:
				expectedOld := oldBefore
				expectedOld.State = deployment.StateRolledBack
				expectedOld.StateVersion = oldBefore.StateVersion + 1
				if !reflect.DeepEqual(oldAfter, expectedOld) {
					t.Errorf(
						"active winner old active mismatch:\n want=%+v\n got =%+v",
						expectedOld,
						oldAfter,
					)
				}
				if len(oldEvents) != 1 {
					t.Errorf(
						"active winner old events = %d, want 1",
						len(oldEvents),
					)
				} else if oldEvents[0].FromState != deployment.StateActive ||
					oldEvents[0].ToState != deployment.StateRolledBack ||
					oldEvents[0].StateVersion != oldAfter.StateVersion ||
					oldEvents[0].TaskID != assignment.TaskID ||
					oldEvents[0].NodeID != "node-1" ||
					oldEvents[0].LeaseTokenHash !=
						deploymentEventTokenHash(assignment.LeaseToken) ||
					oldEvents[0].CreatedAt != events[3].CreatedAt {
					t.Errorf(
						"active winner old cutover event mismatch: %+v",
						oldEvents[0],
					)
				}
			case deployment.StateFailed:
				if !reflect.DeepEqual(oldAfter, oldBefore) {
					t.Errorf(
						"failed winner changed old active:\n before=%+v\n after=%+v",
						oldBefore,
						oldAfter,
					)
				}
				if len(oldEvents) != 0 {
					t.Errorf(
						"failed winner old events = %d, want 0",
						len(oldEvents),
					)
				}
			}
		})
	}
}

func TestDeploymentStateServiceTerminalRetryAfterNormalCutover(t *testing.T) {
	env := newAgentTaskTestEnv(t)
	oldActive := createHistoricalActiveDeploymentFixture(
		t,
		env,
		"deploy-old-retry",
		"project-1",
		"v1",
		2,
	)
	oldBefore := *oldActive
	assignment := createLeasedReplacementTask(
		t,
		env,
		"task-retry-cutover",
		"deploy-retry-cutover",
		"project-1",
		"node-1",
		"deploy-old-retry",
	)
	driveLeasedDeploymentStates(
		t,
		env,
		assignment,
		"node-1",
		deployment.StatePulling,
		deployment.StateStarting,
		deployment.StateHealthcheck,
	)

	first := mustReportDeploymentState(
		t,
		env,
		assignment.DeploymentID,
		assignment.TaskID,
		"node-1",
		assignment.LeaseToken,
		deployment.StateActive,
		3,
		"",
	)
	if !first.Changed || first.StateVersion != 4 {
		t.Fatalf("first active report mismatch: %+v", first)
	}

	oldAfterCutover := *mustFindDeployment(t, env, "deploy-old-retry")
	if oldAfterCutover.State != deployment.StateRolledBack ||
		oldAfterCutover.StateVersion != oldBefore.StateVersion+1 ||
		oldAfterCutover.FinishedAt != oldBefore.FinishedAt {
		t.Errorf("old deployment after cutover mismatch: %+v", oldAfterCutover)
	}
	oldEventsAfterCutover := mustListDeploymentEvents(
		t,
		env,
		"deploy-old-retry",
	)
	if len(oldEventsAfterCutover) != 1 {
		t.Fatalf(
			"old deployment events after cutover = %d, want 1",
			len(oldEventsAfterCutover),
		)
	}
	newSnapshot := captureDeploymentStateSnapshot(
		t,
		env,
		assignment.DeploymentID,
		assignment.TaskID,
		"project-1",
	)

	retry, err := reportDeploymentState(
		env,
		assignment.DeploymentID,
		assignment.TaskID,
		"node-1",
		assignment.LeaseToken,
		deployment.StateActive,
		3,
		"",
	)
	if err != nil {
		t.Fatalf("terminal retry after normal cutover: %v", err)
	}
	if retry == nil ||
		!retry.Replay ||
		retry.Changed ||
		retry.State != deployment.StateActive ||
		retry.StateVersion != 4 {
		t.Errorf("terminal retry after normal cutover result mismatch: %+v", retry)
	}
	newSnapshot.assertUnchanged(
		t,
		env,
		assignment.DeploymentID,
		assignment.TaskID,
		"project-1",
	)

	oldAfterRetry := *mustFindDeployment(t, env, "deploy-old-retry")
	if !reflect.DeepEqual(oldAfterRetry, oldAfterCutover) {
		t.Errorf(
			"terminal retry changed old deployment:\n before=%+v\n after=%+v",
			oldAfterCutover,
			oldAfterRetry,
		)
	}
	oldEventsAfterRetry := mustListDeploymentEvents(
		t,
		env,
		"deploy-old-retry",
	)
	if !reflect.DeepEqual(oldEventsAfterRetry, oldEventsAfterCutover) {
		t.Errorf(
			"terminal retry changed old events:\n before=%+v\n after=%+v",
			oldEventsAfterCutover,
			oldEventsAfterRetry,
		)
	}
	if newEvents := mustListDeploymentEvents(
		t,
		env,
		assignment.DeploymentID,
	); len(newEvents) != 4 {
		t.Errorf("new deployment events after retry = %d, want 4", len(newEvents))
	}
}

func TestDeploymentStateServiceTerminalResponseLossRetry(t *testing.T) {
	t.Run("active terminal report", func(t *testing.T) {
		env := newAgentTaskTestEnv(t)
		assignment := createLeasedDeploymentTask(
			t,
			env,
			"task-loss-active",
			"deploy-loss-active",
			"project-1",
			"node-1",
		)
		driveLeasedDeploymentStates(
			t,
			env,
			assignment,
			"node-1",
			deployment.StatePulling,
			deployment.StateStarting,
			deployment.StateHealthcheck,
		)

		first := mustReportDeploymentState(
			t,
			env,
			assignment.DeploymentID,
			assignment.TaskID,
			"node-1",
			assignment.LeaseToken,
			deployment.StateActive,
			3,
			"",
		)
		if !first.Changed || first.StateVersion != 4 {
			t.Fatalf("first active report mismatch: %+v", first)
		}
		afterSuccess := captureDeploymentStateSnapshot(
			t,
			env,
			assignment.DeploymentID,
			assignment.TaskID,
			"project-1",
		)

		retry, err := reportDeploymentState(
			env,
			assignment.DeploymentID,
			assignment.TaskID,
			"node-1",
			assignment.LeaseToken,
			deployment.StateActive,
			3,
			"",
		)
		if err != nil {
			t.Fatalf("active terminal retry: %v", err)
		}
		if retry == nil ||
			!retry.Replay ||
			retry.Changed ||
			retry.State != deployment.StateActive ||
			retry.StateVersion != 4 {
			t.Errorf("active terminal retry result mismatch: %+v", retry)
		}
		afterSuccess.assertUnchanged(
			t,
			env,
			assignment.DeploymentID,
			assignment.TaskID,
			"project-1",
		)

		_, err = reportDeploymentState(
			env,
			assignment.DeploymentID,
			assignment.TaskID,
			"node-1",
			strings.Repeat("d", 64),
			deployment.StateActive,
			3,
			"",
		)
		if !errors.Is(err, repository.ErrInvalidLease) {
			t.Errorf(
				"active terminal wrong-token retry error = %v, want ErrInvalidLease",
				err,
			)
		}
		afterSuccess.assertUnchanged(
			t,
			env,
			assignment.DeploymentID,
			assignment.TaskID,
			"project-1",
		)

		_, err = reportDeploymentState(
			env,
			assignment.DeploymentID,
			assignment.TaskID,
			"node-1",
			assignment.LeaseToken,
			deployment.StateFailed,
			3,
			"",
		)
		if !errors.Is(err, deployment.ErrVersionConflict) {
			t.Errorf(
				"active terminal conflicting-state retry error = %v, want ErrVersionConflict",
				err,
			)
		}
		afterSuccess.assertUnchanged(
			t,
			env,
			assignment.DeploymentID,
			assignment.TaskID,
			"project-1",
		)
		if events := mustListDeploymentEvents(
			t,
			env,
			assignment.DeploymentID,
		); len(events) != 4 {
			t.Errorf(
				"active terminal events after retries = %d, want 4",
				len(events),
			)
		}
	})

	t.Run("failed terminal report", func(t *testing.T) {
		env := newAgentTaskTestEnv(t)
		assignment := createLeasedDeploymentTask(
			t,
			env,
			"task-loss-failed",
			"deploy-loss-failed",
			"project-1",
			"node-1",
		)

		first := mustReportDeploymentState(
			t,
			env,
			assignment.DeploymentID,
			assignment.TaskID,
			"node-1",
			assignment.LeaseToken,
			deployment.StateFailed,
			0,
			"disk full",
		)
		if !first.Changed || first.StateVersion != 1 {
			t.Fatalf("first failed report mismatch: %+v", first)
		}
		afterSuccess := captureDeploymentStateSnapshot(
			t,
			env,
			assignment.DeploymentID,
			assignment.TaskID,
			"project-1",
		)

		retry, err := reportDeploymentState(
			env,
			assignment.DeploymentID,
			assignment.TaskID,
			"node-1",
			assignment.LeaseToken,
			deployment.StateFailed,
			0,
			"disk full",
		)
		if err != nil {
			t.Fatalf("failed terminal retry: %v", err)
		}
		if retry == nil ||
			!retry.Replay ||
			retry.Changed ||
			retry.State != deployment.StateFailed ||
			retry.StateVersion != 1 {
			t.Errorf("failed terminal retry result mismatch: %+v", retry)
		}
		afterSuccess.assertUnchanged(
			t,
			env,
			assignment.DeploymentID,
			assignment.TaskID,
			"project-1",
		)

		for _, tc := range []struct {
			name         string
			token        string
			errorMessage string
			want         error
		}{
			{
				name:         "different error message",
				token:        assignment.LeaseToken,
				errorMessage: "different failure",
				want:         service.ErrDeploymentReportConflict,
			},
			{
				name:         "empty error message differs from receipt",
				token:        assignment.LeaseToken,
				errorMessage: "",
				want:         service.ErrDeploymentReportConflict,
			},
			{
				name:         "wrong token",
				token:        strings.Repeat("c", 64),
				errorMessage: "disk full",
				want:         repository.ErrInvalidLease,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				result, err := reportDeploymentState(
					env,
					assignment.DeploymentID,
					assignment.TaskID,
					"node-1",
					tc.token,
					deployment.StateFailed,
					0,
					tc.errorMessage,
				)
				if result != nil || !errors.Is(err, tc.want) {
					t.Errorf(
						"terminal retry result=%+v err=%v, want %v",
						result,
						err,
						tc.want,
					)
				}
				if strings.Contains(err.Error(), tc.token) ||
					strings.Contains(err.Error(), assignment.LeaseToken) {
					t.Error("terminal retry error leaked lease token")
				}
				afterSuccess.assertUnchanged(
					t,
					env,
					assignment.DeploymentID,
					assignment.TaskID,
					"project-1",
				)
			})
		}

		if events := mustListDeploymentEvents(
			t,
			env,
			assignment.DeploymentID,
		); len(events) != 1 {
			t.Errorf(
				"failed terminal events after retries = %d, want 1",
				len(events),
			)
		}
	})
}
