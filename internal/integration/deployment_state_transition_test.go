package integration_test

import (
	"context"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"dockshift/internal/deployment"
	"dockshift/internal/repository"
	"dockshift/internal/service"
	taskpkg "dockshift/internal/task"
)

const stateTimestampTestLayout = "2006-01-02 15:04:05"

func TestDeploymentStateServiceValidAgentTransitions(t *testing.T) {
	t.Run("normal deploy lifecycle", func(t *testing.T) {
		env := newAgentTaskTestEnv(t)
		assignment := createLeasedDeploymentTask(
			t,
			env,
			"task-state-1",
			"deploy-state-1",
			"project-1",
			"node-1",
		)

		initialTask := mustFindTask(t, env, "task-state-1")
		if assignment.Attempt != 1 ||
			assignment.Kind != deployment.KindDeploy ||
			assignment.ImageTag != "v1" ||
			!initialTask.LeaseToken.Valid ||
			initialTask.LeaseToken.String != assignment.LeaseToken ||
			initialTask.LeaseExpiresAt.String != "2026-01-02 00:02:00" {
			t.Fatalf(
				"unexpected leased task fixture: assignment=%+v task=%+v",
				assignment,
				initialTask,
			)
		}

		leaseHash := deploymentEventTokenHash(assignment.LeaseToken)
		inProgress := []deployment.State{
			deployment.StatePulling,
			deployment.StateStarting,
			deployment.StateHealthcheck,
		}
		previous := deployment.StateQueued

		for index, state := range inProgress {
			env.clock.Advance(10 * time.Second)
			now := env.clock.Now()
			nowString := now.UTC().Format(stateTimestampTestLayout)

			result := mustReportDeploymentState(
				t,
				env,
				assignment.DeploymentID,
				assignment.TaskID,
				"node-1",
				assignment.LeaseToken,
				state,
				uint64(index),
				"",
			)
			if !result.Changed ||
				result.Replay ||
				result.DeploymentID != assignment.DeploymentID ||
				result.TaskID != assignment.TaskID ||
				result.State != state ||
				result.StateVersion != uint64(index+1) {
				t.Errorf(
					"transition %d result mismatch: %+v",
					index,
					result,
				)
			}

			updated := mustFindDeployment(t, env, assignment.DeploymentID)
			if updated.State != state ||
				updated.StateVersion != uint64(index+1) ||
				!updated.StartedAt.Valid ||
				updated.StartedAt.String != "2026-01-02 00:00:10" ||
				updated.FinishedAt.Valid ||
				updated.ErrorMessage.Valid {
				t.Errorf(
					"deployment after %s mismatch: %+v",
					state,
					updated,
				)
			}

			taskRecord := mustFindTask(t, env, assignment.TaskID)
			wantExpiry := now.Add(2 * time.Minute).
				UTC().
				Format(stateTimestampTestLayout)
			if taskRecord.Status != taskpkg.StatusLeased ||
				!taskRecord.LeaseExpiresAt.Valid ||
				taskRecord.LeaseExpiresAt.String != wantExpiry ||
				!taskRecord.LeaseToken.Valid ||
				taskRecord.LeaseToken.String != assignment.LeaseToken {
				t.Errorf(
					"task after %s mismatch: %+v, want expiry %s",
					state,
					taskRecord,
					wantExpiry,
				)
			}

			events := mustListDeploymentEvents(
				t,
				env,
				assignment.DeploymentID,
			)
			if len(events) != index+1 {
				t.Fatalf(
					"event count after %s = %d, want %d",
					state,
					len(events),
					index+1,
				)
			}

			event := events[index]
			if event.DeploymentID != assignment.DeploymentID ||
				event.TaskID != assignment.TaskID ||
				event.NodeID != "node-1" ||
				event.FromState != previous ||
				event.ToState != state ||
				event.StateVersion != uint64(index+1) ||
				event.LeaseTokenHash != leaseHash ||
				event.ErrorMessage.Valid ||
				event.CreatedAt != nowString {
				t.Errorf(
					"event after %s mismatch: %+v",
					state,
					event,
				)
			}

			previous = state
		}

		env.clock.Advance(10 * time.Second)
		now := env.clock.Now()
		nowString := now.UTC().Format(stateTimestampTestLayout)

		activeResult := mustReportDeploymentState(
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
		if !activeResult.Changed ||
			activeResult.Replay ||
			activeResult.State != deployment.StateActive ||
			activeResult.StateVersion != 4 {
			t.Errorf("active result mismatch: %+v", activeResult)
		}

		active := mustFindDeployment(t, env, assignment.DeploymentID)
		if active.State != deployment.StateActive ||
			active.StateVersion != 4 ||
			!active.StartedAt.Valid ||
			active.StartedAt.String != "2026-01-02 00:00:10" ||
			!active.FinishedAt.Valid ||
			active.FinishedAt.String != nowString ||
			active.ErrorMessage.Valid {
			t.Errorf("active deployment mismatch: %+v", active)
		}

		completedTask := mustFindTask(t, env, assignment.TaskID)
		if completedTask.Status != taskpkg.StatusCompleted ||
			completedTask.LeaseToken.Valid ||
			completedTask.LeasedAt.Valid ||
			completedTask.LeaseExpiresAt.Valid ||
			completedTask.UpdatedAt != nowString {
			t.Errorf("completed task mismatch: %+v", completedTask)
		}

		project := mustFindProject(t, env, "project-1")
		if !project.ActiveDeploymentID.Valid ||
			project.ActiveDeploymentID.String != assignment.DeploymentID {
			t.Errorf(
				"project active pointer = %+v, want %s",
				project.ActiveDeploymentID,
				assignment.DeploymentID,
			)
		}

		events := mustListDeploymentEvents(
			t,
			env,
			assignment.DeploymentID,
		)
		if len(events) != 4 {
			t.Fatalf("event count after active = %d, want 4", len(events))
		}
		finalEvent := events[3]
		if finalEvent.FromState != deployment.StateHealthcheck ||
			finalEvent.ToState != deployment.StateActive ||
			finalEvent.StateVersion != 4 ||
			finalEvent.LeaseTokenHash != leaseHash ||
			finalEvent.ErrorMessage.Valid ||
			finalEvent.CreatedAt != nowString {
			t.Errorf("final active event mismatch: %+v", finalEvent)
		}
	})

	failureCases := []struct {
		name   string
		prefix []deployment.State
		from   deployment.State
	}{
		{
			name: "failure from queued",
			from: deployment.StateQueued,
		},
		{
			name:   "failure from pulling",
			prefix: []deployment.State{deployment.StatePulling},
			from:   deployment.StatePulling,
		},
		{
			name: "failure from starting",
			prefix: []deployment.State{
				deployment.StatePulling,
				deployment.StateStarting,
			},
			from: deployment.StateStarting,
		},
		{
			name: "failure from healthcheck",
			prefix: []deployment.State{
				deployment.StatePulling,
				deployment.StateStarting,
				deployment.StateHealthcheck,
			},
			from: deployment.StateHealthcheck,
		},
	}

	for _, tc := range failureCases {
		t.Run(tc.name, func(t *testing.T) {
			env := newAgentTaskTestEnv(t)
			assignment := createLeasedDeploymentTask(
				t,
				env,
				"task-"+strings.ReplaceAll(tc.name, " ", "-"),
				"deploy-fail-"+string(tc.from),
				"project-1",
				"node-1",
			)

			if len(tc.prefix) > 0 {
				driveLeasedDeploymentStates(
					t,
					env,
					assignment,
					"node-1",
					tc.prefix...,
				)
			}

			current := mustFindDeployment(t, env, assignment.DeploymentID)
			if current.State != tc.from {
				t.Fatalf(
					"deployment state = %q, want %q",
					current.State,
					tc.from,
				)
			}

			env.clock.Advance(10 * time.Second)
			nowString := env.clock.Now().UTC().
				Format(stateTimestampTestLayout)
			errorMessage := "failure at " + string(tc.from)
			expectedVersion := current.StateVersion + 1

			result := mustReportDeploymentState(
				t,
				env,
				assignment.DeploymentID,
				assignment.TaskID,
				"node-1",
				assignment.LeaseToken,
				deployment.StateFailed,
				current.StateVersion,
				errorMessage,
			)
			if !result.Changed ||
				result.Replay ||
				result.State != deployment.StateFailed ||
				result.StateVersion != expectedVersion {
				t.Errorf("failed result mismatch: %+v", result)
			}

			failed := mustFindDeployment(t, env, assignment.DeploymentID)
			if failed.State != deployment.StateFailed ||
				failed.StateVersion != expectedVersion ||
				!failed.ErrorMessage.Valid ||
				failed.ErrorMessage.String != errorMessage ||
				!failed.FinishedAt.Valid ||
				failed.FinishedAt.String != nowString {
				t.Errorf("failed deployment mismatch: %+v", failed)
			}
			if tc.from == deployment.StateQueued {
				if failed.StartedAt.Valid {
					t.Errorf(
						"queued failure started_at = %+v, want NULL",
						failed.StartedAt,
					)
				}
			} else if !failed.StartedAt.Valid {
				t.Errorf(
					"failure from %s missing started_at",
					tc.from,
				)
			}

			taskRecord := mustFindTask(t, env, assignment.TaskID)
			if taskRecord.Status != taskpkg.StatusFailed ||
				taskRecord.LeaseToken.Valid ||
				taskRecord.LeasedAt.Valid ||
				taskRecord.LeaseExpiresAt.Valid ||
				taskRecord.UpdatedAt != nowString {
				t.Errorf("failed task mismatch: %+v", taskRecord)
			}

			project := mustFindProject(t, env, "project-1")
			if project.ActiveDeploymentID.Valid {
				t.Errorf(
					"failed report changed active pointer: %+v",
					project.ActiveDeploymentID,
				)
			}

			events := mustListDeploymentEvents(
				t,
				env,
				assignment.DeploymentID,
			)
			if len(events) != int(expectedVersion) {
				t.Fatalf(
					"event count = %d, want %d",
					len(events),
					expectedVersion,
				)
			}
			failureEvent := events[len(events)-1]
			if failureEvent.FromState != tc.from ||
				failureEvent.ToState != deployment.StateFailed ||
				failureEvent.StateVersion != expectedVersion ||
				failureEvent.LeaseTokenHash !=
					deploymentEventTokenHash(assignment.LeaseToken) ||
				!failureEvent.ErrorMessage.Valid ||
				failureEvent.ErrorMessage.String != errorMessage ||
				failureEvent.CreatedAt != nowString {
				t.Errorf(
					"failure event mismatch: %+v",
					failureEvent,
				)
			}

			afterFailure := captureDeploymentStateSnapshot(
				t,
				env,
				assignment.DeploymentID,
				assignment.TaskID,
				"project-1",
			)
			replay, err := reportDeploymentState(
				env,
				assignment.DeploymentID,
				assignment.TaskID,
				"node-1",
				assignment.LeaseToken,
				deployment.StateFailed,
				current.StateVersion,
				errorMessage,
			)
			if err != nil {
				t.Fatalf("replay failed report: %v", err)
			}
			if replay == nil ||
				!replay.Replay ||
				replay.Changed ||
				replay.StateVersion != expectedVersion {
				t.Errorf("failed replay result mismatch: %+v", replay)
			}
			afterFailure.assertUnchanged(
				t,
				env,
				assignment.DeploymentID,
				assignment.TaskID,
				"project-1",
			)
		})
	}
}

func TestDeploymentStateServiceRejectsInvalidAndServerOnlyStates(t *testing.T) {
	cases := []struct {
		name      string
		from      deployment.State
		requested deployment.State
		wantError error
	}{
		{
			name:      "queued to starting",
			from:      deployment.StateQueued,
			requested: deployment.StateStarting,
			wantError: deployment.ErrInvalidTransition,
		},
		{
			name:      "agent cannot report queued",
			from:      deployment.StateQueued,
			requested: deployment.StateQueued,
			wantError: deployment.ErrInvalidTransition,
		},
		{
			name:      "queued to rolled_back server only",
			from:      deployment.StateQueued,
			requested: deployment.StateRolledBack,
			wantError: deployment.ErrServerControlledTransition,
		},
		{
			name:      "pulling to healthcheck",
			from:      deployment.StatePulling,
			requested: deployment.StateHealthcheck,
			wantError: deployment.ErrInvalidTransition,
		},
		{
			name:      "pulling to active before healthcheck",
			from:      deployment.StatePulling,
			requested: deployment.StateActive,
			wantError: deployment.ErrInvalidTransition,
		},
		{
			name:      "starting to active before healthcheck",
			from:      deployment.StateStarting,
			requested: deployment.StateActive,
			wantError: deployment.ErrInvalidTransition,
		},
		{
			name:      "starting backwards to pulling",
			from:      deployment.StateStarting,
			requested: deployment.StatePulling,
			wantError: deployment.ErrInvalidTransition,
		},
		{
			name:      "healthcheck to rolled_back server only",
			from:      deployment.StateHealthcheck,
			requested: deployment.StateRolledBack,
			wantError: deployment.ErrServerControlledTransition,
		},
		{
			name:      "healthcheck backwards to starting",
			from:      deployment.StateHealthcheck,
			requested: deployment.StateStarting,
			wantError: deployment.ErrInvalidTransition,
		},
		{
			name:      "active to pulling",
			from:      deployment.StateActive,
			requested: deployment.StatePulling,
			wantError: deployment.ErrInvalidTransition,
		},
		{
			name:      "active to failed",
			from:      deployment.StateActive,
			requested: deployment.StateFailed,
			wantError: deployment.ErrInvalidTransition,
		},
		{
			name:      "active to rolled_back server only",
			from:      deployment.StateActive,
			requested: deployment.StateRolledBack,
			wantError: deployment.ErrServerControlledTransition,
		},
		{
			name:      "failed to pulling",
			from:      deployment.StateFailed,
			requested: deployment.StatePulling,
			wantError: deployment.ErrTerminalState,
		},
		{
			name:      "failed to active",
			from:      deployment.StateFailed,
			requested: deployment.StateActive,
			wantError: deployment.ErrTerminalState,
		},
		{
			name:      "failed to rolled_back server only",
			from:      deployment.StateFailed,
			requested: deployment.StateRolledBack,
			wantError: deployment.ErrServerControlledTransition,
		},
		{
			name:      "rolled_back to pulling",
			from:      deployment.StateRolledBack,
			requested: deployment.StatePulling,
			wantError: deployment.ErrTerminalState,
		},
		{
			name:      "rolled_back to failed",
			from:      deployment.StateRolledBack,
			requested: deployment.StateFailed,
			wantError: deployment.ErrTerminalState,
		},
		{
			name:      "rolled_back to active",
			from:      deployment.StateRolledBack,
			requested: deployment.StateActive,
			wantError: deployment.ErrTerminalState,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newAgentTaskTestEnv(t)
			deploymentID := "deploy-invalid-" + string(tc.from)
			createTestDeployment(t, env.deployments, repository.Deployment{
				ID:        deploymentID,
				ProjectID: "project-1",
				ImageTag:  "v1",
				Kind:      deployment.KindDeploy,
				State:     tc.from,
			})
			createPendingTaskForDeployment(
				t,
				env,
				"task-invalid",
				deploymentID,
				"node-1",
			)
			assignment := leasePendingTask(t, env, "node-1")

			before := captureDeploymentStateSnapshot(
				t,
				env,
				deploymentID,
				assignment.TaskID,
				"project-1",
			)

			result, err := reportDeploymentState(
				env,
				deploymentID,
				assignment.TaskID,
				"node-1",
				assignment.LeaseToken,
				tc.requested,
				0,
				"",
			)
			if err == nil {
				t.Fatalf(
					"report %s -> %s unexpectedly succeeded: %+v",
					tc.from,
					tc.requested,
					result,
				)
			}
			if result != nil {
				t.Errorf("rejected report returned result: %+v", result)
			}
			if !errors.Is(err, tc.wantError) {
				t.Errorf(
					"error = %v, want %v",
					err,
					tc.wantError,
				)
			}

			before.assertUnchanged(
				t,
				env,
				deploymentID,
				assignment.TaskID,
				"project-1",
			)
		})
	}
}

func TestDeploymentStateServiceOwnershipAndLeaseValidation(t *testing.T) {
	t.Run("wrong node", func(t *testing.T) {
		env := newAgentTaskTestEnv(t)
		assignment := createLeasedDeploymentTask(
			t,
			env,
			"task-node",
			"deploy-node",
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

		result, err := reportDeploymentState(
			env,
			assignment.DeploymentID,
			assignment.TaskID,
			"node-2",
			assignment.LeaseToken,
			deployment.StatePulling,
			0,
			"",
		)
		if result != nil || !errors.Is(err, repository.ErrInvalidLease) {
			t.Fatalf(
				"wrong node result=%+v err=%v, want ErrInvalidLease",
				result,
				err,
			)
		}
		if strings.Contains(err.Error(), assignment.LeaseToken) {
			t.Error("wrong node error leaked lease token")
		}
		before.assertUnchanged(
			t,
			env,
			assignment.DeploymentID,
			assignment.TaskID,
			"project-1",
		)
	})

	t.Run("task belongs to another deployment", func(t *testing.T) {
		env := newAgentTaskTestEnv(t)
		assignment := createLeasedDeploymentTask(
			t,
			env,
			"task-owner",
			"deploy-owner",
			"project-1",
			"node-1",
		)
		createTestDeployment(t, env.deployments, repository.Deployment{
			ID:        "deploy-other",
			ProjectID: "project-2",
			ImageTag:  "v1",
			Kind:      deployment.KindDeploy,
			State:     deployment.StateQueued,
		})
		createPendingTaskForDeployment(
			t,
			env,
			"task-other",
			"deploy-other",
			"node-2",
		)
		before := captureDeploymentStateSnapshot(
			t,
			env,
			assignment.DeploymentID,
			assignment.TaskID,
			"project-1",
		)

		_, err := reportDeploymentState(
			env,
			assignment.DeploymentID,
			"task-other",
			"node-1",
			assignment.LeaseToken,
			deployment.StatePulling,
			0,
			"",
		)
		if !errors.Is(err, repository.ErrInvalidLease) {
			t.Fatalf(
				"cross-deployment task error = %v, want ErrInvalidLease",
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

	t.Run("missing task", func(t *testing.T) {
		env := newAgentTaskTestEnv(t)
		assignment := createLeasedDeploymentTask(
			t,
			env,
			"task-missing-ref",
			"deploy-missing-ref",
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

		_, err := reportDeploymentState(
			env,
			assignment.DeploymentID,
			"task-does-not-exist",
			"node-1",
			assignment.LeaseToken,
			deployment.StatePulling,
			0,
			"",
		)
		if !errors.Is(err, repository.ErrTaskNotFound) {
			t.Fatalf(
				"missing task error = %v, want ErrTaskNotFound",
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

	t.Run("wrong lease token", func(t *testing.T) {
		env := newAgentTaskTestEnv(t)
		assignment := createLeasedDeploymentTask(
			t,
			env,
			"task-token",
			"deploy-token",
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
		wrongToken := strings.Repeat("f", 64)

		_, err := reportDeploymentState(
			env,
			assignment.DeploymentID,
			assignment.TaskID,
			"node-1",
			wrongToken,
			deployment.StatePulling,
			0,
			"",
		)
		if !errors.Is(err, repository.ErrInvalidLease) {
			t.Fatalf(
				"wrong token error = %v, want ErrInvalidLease",
				err,
			)
		}
		if strings.Contains(err.Error(), wrongToken) ||
			strings.Contains(err.Error(), assignment.LeaseToken) {
			t.Error("wrong token error leaked lease token")
		}
		before.assertUnchanged(
			t,
			env,
			assignment.DeploymentID,
			assignment.TaskID,
			"project-1",
		)
	})

	t.Run("expired lease", func(t *testing.T) {
		env := newAgentTaskTestEnv(t)
		assignment := createLeasedDeploymentTask(
			t,
			env,
			"task-expired",
			"deploy-expired",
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

		env.clock.Advance(2 * time.Minute)

		_, err := reportDeploymentState(
			env,
			assignment.DeploymentID,
			assignment.TaskID,
			"node-1",
			assignment.LeaseToken,
			deployment.StatePulling,
			0,
			"",
		)
		if !errors.Is(err, repository.ErrLeaseExpired) {
			t.Fatalf(
				"expired lease error = %v, want ErrLeaseExpired",
				err,
			)
		}
		if strings.Contains(err.Error(), assignment.LeaseToken) {
			t.Error("expired lease error leaked lease token")
		}
		before.assertUnchanged(
			t,
			env,
			assignment.DeploymentID,
			assignment.TaskID,
			"project-1",
		)
	})

	t.Run("reclaimed lease fences old token", func(t *testing.T) {
		env := newAgentTaskTestEnv(t)
		oldAssignment := createLeasedDeploymentTask(
			t,
			env,
			"task-reclaim",
			"deploy-reclaim",
			"project-1",
			"node-1",
		)

		env.clock.Advance(2*time.Minute + time.Second)
		newAssignment := leasePendingTask(t, env, "node-1")
		if newAssignment.Attempt != 2 ||
			newAssignment.LeaseToken == oldAssignment.LeaseToken {
			t.Fatalf(
				"reclaimed assignment mismatch: old=%+v new=%+v",
				oldAssignment,
				newAssignment,
			)
		}

		before := captureDeploymentStateSnapshot(
			t,
			env,
			newAssignment.DeploymentID,
			newAssignment.TaskID,
			"project-1",
		)

		_, err := reportDeploymentState(
			env,
			newAssignment.DeploymentID,
			newAssignment.TaskID,
			"node-1",
			oldAssignment.LeaseToken,
			deployment.StatePulling,
			0,
			"",
		)
		if !errors.Is(err, repository.ErrInvalidLease) {
			t.Fatalf(
				"old token error = %v, want ErrInvalidLease",
				err,
			)
		}
		before.assertUnchanged(
			t,
			env,
			newAssignment.DeploymentID,
			newAssignment.TaskID,
			"project-1",
		)

		result := mustReportDeploymentState(
			t,
			env,
			newAssignment.DeploymentID,
			newAssignment.TaskID,
			"node-1",
			newAssignment.LeaseToken,
			deployment.StatePulling,
			0,
			"",
		)
		if !result.Changed ||
			result.Replay ||
			result.StateVersion != 1 ||
			result.State != deployment.StatePulling {
			t.Errorf("new token report mismatch: %+v", result)
		}
	})
}

func TestDeploymentStateServiceInputValidationAndFailureMessageRules(t *testing.T) {
	t.Run("unconfigured service", func(t *testing.T) {
		var nilService *service.DeploymentStateService
		_, err := nilService.ReportState(
			context.Background(),
			service.DeploymentStateReportInput{},
		)
		if !errors.Is(
			err,
			service.ErrDeploymentStateServiceNotConfigured,
		) {
			t.Errorf(
				"nil service error = %v, want ErrDeploymentStateServiceNotConfigured",
				err,
			)
		}

		unconfigured := service.NewDeploymentStateService(
			nil,
			nil,
			nil,
			nil,
		)
		_, err = unconfigured.ReportState(
			context.Background(),
			service.DeploymentStateReportInput{},
		)
		if !errors.Is(
			err,
			service.ErrDeploymentStateServiceNotConfigured,
		) {
			t.Errorf(
				"unconfigured service error = %v, want ErrDeploymentStateServiceNotConfigured",
				err,
			)
		}
	})

	env := newAgentTaskTestEnv(t)
	assignment := createLeasedDeploymentTask(
		t,
		env,
		"task-validate",
		"deploy-validate",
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

	validInput := func() service.DeploymentStateReportInput {
		return service.DeploymentStateReportInput{
			DeploymentID:    assignment.DeploymentID,
			TaskID:          assignment.TaskID,
			NodeID:          "node-1",
			LeaseToken:      assignment.LeaseToken,
			State:           deployment.StatePulling,
			ExpectedVersion: 0,
		}
	}

	cases := []struct {
		name   string
		mutate func(*service.DeploymentStateReportInput)
		want   error
	}{
		{
			name: "empty deployment ID",
			mutate: func(in *service.DeploymentStateReportInput) {
				in.DeploymentID = "   "
			},
			want: service.ErrInvalidDeploymentStateReport,
		},
		{
			name: "empty task ID",
			mutate: func(in *service.DeploymentStateReportInput) {
				in.TaskID = ""
			},
			want: service.ErrInvalidDeploymentStateReport,
		},
		{
			name: "empty node ID",
			mutate: func(in *service.DeploymentStateReportInput) {
				in.NodeID = ""
			},
			want: service.ErrInvalidNodeID,
		},
		{
			name: "empty lease token",
			mutate: func(in *service.DeploymentStateReportInput) {
				in.LeaseToken = "   "
			},
			want: service.ErrInvalidDeploymentStateReport,
		},
		{
			name: "unknown state",
			mutate: func(in *service.DeploymentStateReportInput) {
				in.State = deployment.State("pending")
			},
			want: deployment.ErrUnknownState,
		},
		{
			name: "agent queued state rejected",
			mutate: func(in *service.DeploymentStateReportInput) {
				in.State = deployment.StateQueued
			},
			want: deployment.ErrInvalidTransition,
		},
		{
			name: "server only rolled_back rejected",
			mutate: func(in *service.DeploymentStateReportInput) {
				in.State = deployment.StateRolledBack
			},
			want: deployment.ErrServerControlledTransition,
		},
		{
			name: "expected version too large",
			mutate: func(in *service.DeploymentStateReportInput) {
				in.ExpectedVersion = math.MaxUint64
			},
			want: service.ErrInvalidDeploymentStateReport,
		},
		{
			name: "error message on non-failed state",
			mutate: func(in *service.DeploymentStateReportInput) {
				in.ErrorMessage = "not allowed"
			},
			want: service.ErrInvalidDeploymentStateReport,
		},
		{
			name: "error message too long",
			mutate: func(in *service.DeploymentStateReportInput) {
				in.State = deployment.StateFailed
				in.ErrorMessage = strings.Repeat(
					"x",
					service.MaxDeploymentErrorMessageBytes+1,
				)
			},
			want: service.ErrInvalidDeploymentStateReport,
		},
		{
			name: "error message with control characters",
			mutate: func(in *service.DeploymentStateReportInput) {
				in.State = deployment.StateFailed
				in.ErrorMessage = "line one\nline two"
			},
			want: service.ErrInvalidDeploymentStateReport,
		},
		{
			name: "error message invalid UTF-8",
			mutate: func(in *service.DeploymentStateReportInput) {
				in.State = deployment.StateFailed
				in.ErrorMessage = string([]byte{0xff, 0xfe})
			},
			want: service.ErrInvalidDeploymentStateReport,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			input := validInput()
			tc.mutate(&input)

			result, err := env.stateService.ReportState(env.ctx, input)
			if result != nil || err == nil {
				t.Fatalf(
					"invalid input result=%+v err=%v, want error",
					result,
					err,
				)
			}
			if !errors.Is(err, tc.want) {
				t.Errorf("error = %v, want %v", err, tc.want)
			}
			if strings.Contains(err.Error(), assignment.LeaseToken) {
				t.Error("validation error leaked lease token")
			}
		})
	}

	before.assertUnchanged(
		t,
		env,
		assignment.DeploymentID,
		assignment.TaskID,
		"project-1",
	)

	t.Run("failed message trimmed and stored", func(t *testing.T) {
		result := mustReportDeploymentState(
			t,
			env,
			assignment.DeploymentID,
			assignment.TaskID,
			"node-1",
			assignment.LeaseToken,
			deployment.StateFailed,
			0,
			"  trimmed failure  ",
		)
		if !result.Changed || result.StateVersion != 1 {
			t.Errorf("failed report result mismatch: %+v", result)
		}

		deploymentRecord := mustFindDeployment(
			t,
			env,
			assignment.DeploymentID,
		)
		if !deploymentRecord.ErrorMessage.Valid ||
			deploymentRecord.ErrorMessage.String != "trimmed failure" {
			t.Errorf(
				"stored error_message = %+v, want trimmed failure",
				deploymentRecord.ErrorMessage,
			)
		}
		events := mustListDeploymentEvents(
			t,
			env,
			assignment.DeploymentID,
		)
		if len(events) != 1 ||
			!events[0].ErrorMessage.Valid ||
			events[0].ErrorMessage.String != "trimmed failure" {
			t.Errorf("event error message mismatch: %+v", events)
		}
	})

	t.Run("failed message max length accepted", func(t *testing.T) {
		boundaryEnv := newAgentTaskTestEnv(t)
		boundaryAssignment := createLeasedDeploymentTask(
			t,
			boundaryEnv,
			"task-boundary",
			"deploy-boundary",
			"project-1",
			"node-1",
		)
		message := strings.Repeat(
			"y",
			service.MaxDeploymentErrorMessageBytes,
		)
		mustReportDeploymentState(
			t,
			boundaryEnv,
			boundaryAssignment.DeploymentID,
			boundaryAssignment.TaskID,
			"node-1",
			boundaryAssignment.LeaseToken,
			deployment.StateFailed,
			0,
			message,
		)

		deploymentRecord := mustFindDeployment(
			t,
			boundaryEnv,
			boundaryAssignment.DeploymentID,
		)
		if deploymentRecord.ErrorMessage.String != message ||
			len(deploymentRecord.ErrorMessage.String) !=
				service.MaxDeploymentErrorMessageBytes {
			t.Errorf(
				"max length error message length = %d, want %d",
				len(deploymentRecord.ErrorMessage.String),
				service.MaxDeploymentErrorMessageBytes,
			)
		}
	})

	t.Run("empty failure message uses default", func(t *testing.T) {
		defaultEnv := newAgentTaskTestEnv(t)
		defaultAssignment := createLeasedDeploymentTask(
			t,
			defaultEnv,
			"task-default",
			"deploy-default",
			"project-1",
			"node-1",
		)
		mustReportDeploymentState(
			t,
			defaultEnv,
			defaultAssignment.DeploymentID,
			defaultAssignment.TaskID,
			"node-1",
			defaultAssignment.LeaseToken,
			deployment.StateFailed,
			0,
			"   ",
		)

		const wantDefault = "agent reported deployment failure"
		deploymentRecord := mustFindDeployment(
			t,
			defaultEnv,
			defaultAssignment.DeploymentID,
		)
		if deploymentRecord.ErrorMessage.String != wantDefault {
			t.Errorf(
				"default error_message = %q, want %q",
				deploymentRecord.ErrorMessage.String,
				wantDefault,
			)
		}
		events := mustListDeploymentEvents(
			t,
			defaultEnv,
			defaultAssignment.DeploymentID,
		)
		if len(events) != 1 ||
			events[0].ErrorMessage.String != wantDefault {
			t.Errorf("default event error mismatch: %+v", events)
		}
	})
}
