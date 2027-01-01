package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"testing"
	"time"

	"dockshift/internal/agent"
	"dockshift/internal/deployment"
	"dockshift/internal/service"
	taskpkg "dockshift/internal/task"
)

func TestAgentRuntimeAgainstRealServerHTTPFlow(t *testing.T) {
	env := setupDeploymentLogHTTPServer(t)

	created, err := env.deploymentService.Deploy(
		env.ctx,
		service.DeployInput{
			ProjectID:      "project-1",
			ActorID:        "user-1",
			IdempotencyKey: "phase-4-1-agent-runtime",
			ImageTag:       "v1.0.0",
		},
	)
	if err != nil {
		t.Fatalf("deploy: %v", err)
	}
	if created.Task == nil {
		t.Fatal("deploy did not create an agent task")
	}

	client, err := agent.NewHTTPClient(
		env.server.URL,
		env.tokens["node-1"],
		2*time.Second,
	)
	if err != nil {
		t.Fatalf("NewHTTPClient() error = %v", err)
	}

	processorResult := make(chan error, 1)
	processor := agent.TaskProcessorFunc(func(
		ctx context.Context,
		task agent.Task,
		session agent.TaskSession,
	) (processErr error) {
		defer func() {
			processorResult <- processErr
		}()

		if task.TaskID != created.Task.ID ||
			task.DeploymentID != created.Deployment.ID ||
			task.ProjectID != "project-1" ||
			task.Kind != string(deployment.KindDeploy) ||
			task.ImageTag != "v1.0.0" ||
			task.Attempt != 1 {
			return fmt.Errorf("unexpected polled task: %+v", task)
		}

		expectState := func(
			state deployment.State,
			expectedVersion uint64,
		) error {
			result, err := session.ReportState(
				ctx,
				agent.SessionStateReport{
					State:           string(state),
					ExpectedVersion: expectedVersion,
				},
			)
			if err != nil {
				return err
			}
			if result.DeploymentID != created.Deployment.ID ||
				result.TaskID != created.Task.ID ||
				result.State != string(state) ||
				result.StateVersion != expectedVersion+1 {
				return fmt.Errorf("unexpected state report result: %+v", result)
			}
			return nil
		}

		if err := expectState(deployment.StatePulling, 0); err != nil {
			return err
		}
		if _, err := session.IngestLogs(ctx, []agent.LogEntry{{
			Sequence: 1,
			Level:    "info",
			Message:  "pulling image",
		}}); err != nil {
			return err
		}

		if err := expectState(deployment.StateStarting, 1); err != nil {
			return err
		}
		if err := expectState(deployment.StateHealthcheck, 2); err != nil {
			return err
		}
		if _, err := session.IngestLogs(ctx, []agent.LogEntry{
			{Sequence: 2, Level: "info", Message: "starting container"},
			{Sequence: 3, Level: "info", Message: "healthcheck passed"},
		}); err != nil {
			return err
		}

		return expectState(deployment.StateActive, 3)
	})
	var logs bytes.Buffer
	runtime, err := agent.NewRuntime(
		client,
		processor,
		agent.WithLogger(log.New(&logs, "", 0)),
		agent.WithClock(env.clock.Now),
		agent.WithPollInterval(10*time.Millisecond),
		agent.WithHeartbeatInterval(time.Hour),
		agent.WithRenewalInterval(time.Minute),
	)
	if err != nil {
		t.Fatalf("NewRuntime() error = %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	runErr := make(chan error, 1)
	go func() {
		runErr <- runtime.Run(ctx)
	}()

	select {
	case err := <-processorResult:
		if err != nil {
			cancel()
			<-runErr
			t.Fatalf("processor error: %v", err)
		}
	case <-time.After(3 * time.Second):
		cancel()
		<-runErr
		t.Fatal("timed out waiting for agent runtime to process task")
	}

	cancel()
	select {
	case err := <-runErr:
		if err != nil {
			t.Fatalf("runtime Run() error = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("runtime did not shut down gracefully")
	}

	if bytes.Contains(logs.Bytes(), []byte(env.tokens["node-1"])) {
		t.Fatalf("runtime log leaked agent token: %s", logs.String())
	}

	storedDeployment := mustFindDeployment(
		t,
		env.agentTaskTestEnv,
		created.Deployment.ID,
	)
	if storedDeployment.State != deployment.StateActive ||
		storedDeployment.StateVersion != 4 ||
		!storedDeployment.FinishedAt.Valid {
		t.Errorf("stored deployment = %+v", storedDeployment)
	}

	storedTask := mustFindTask(t, env.agentTaskTestEnv, created.Task.ID)
	if storedTask.Status != taskpkg.StatusCompleted ||
		storedTask.LeaseToken.Valid ||
		storedTask.Attempt != 1 {
		t.Errorf("stored task = %+v", storedTask)
	}

	project := mustFindProject(t, env.agentTaskTestEnv, "project-1")
	if !project.ActiveDeploymentID.Valid ||
		project.ActiveDeploymentID.String != created.Deployment.ID {
		t.Errorf("project active deployment = %+v", project.ActiveDeploymentID)
	}

	events := mustListDeploymentEvents(
		t,
		env.agentTaskTestEnv,
		created.Deployment.ID,
	)
	if len(events) != 4 {
		t.Fatalf("event count = %d, want 4", len(events))
	}
	wantStates := []deployment.State{
		deployment.StatePulling,
		deployment.StateStarting,
		deployment.StateHealthcheck,
		deployment.StateActive,
	}
	for i, event := range events {
		if event.StateVersion != uint64(i+1) ||
			event.ToState != wantStates[i] {
			t.Errorf("event[%d] = %+v", i, event)
		}
	}

	status, _, body := doGet(
		t,
		env.agentTaskHTTPEnv,
		"/api/v1/deployments/"+created.Deployment.ID,
		env.adminToken,
	)
	if status != http.StatusOK {
		t.Fatalf("GET deployment status = %d body=%s", status, body)
	}
	var detail struct {
		State        string `json:"state"`
		StateVersion uint64 `json:"state_version"`
	}
	if err := json.Unmarshal(body, &detail); err != nil {
		t.Fatalf("decode deployment detail: %v", err)
	}
	if detail.State != string(deployment.StateActive) ||
		detail.StateVersion != 4 {
		t.Errorf("deployment detail = %+v", detail)
	}

	status, _, body = doGet(
		t,
		env.agentTaskHTTPEnv,
		"/api/v1/deployments/"+created.Deployment.ID+"/logs",
		env.adminToken,
	)
	if status != http.StatusOK {
		t.Fatalf("GET deployment logs status = %d body=%s", status, body)
	}
	var logPage struct {
		Entries []struct {
			Sequence int64  `json:"sequence"`
			Level    string `json:"level"`
			Message  string `json:"message"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(body, &logPage); err != nil {
		t.Fatalf("decode deployment logs: %v", err)
	}
	if len(logPage.Entries) != 3 {
		t.Fatalf("log entry count = %d, want 3", len(logPage.Entries))
	}
	if logPage.Entries[0].Sequence != 1 ||
		logPage.Entries[1].Sequence != 2 ||
		logPage.Entries[2].Sequence != 3 {
		t.Errorf("log sequences = %+v", logPage.Entries)
	}
}
