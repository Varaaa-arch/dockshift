package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"dockshift/internal/deployment"
	"dockshift/internal/repository"
	taskpkg "dockshift/internal/task"
)

type httpLeasedTask struct {
	TaskID       string
	DeploymentID string
	LeaseToken   string
}

type httpDeploymentStateResponse struct {
	DeploymentID string `json:"deployment_id"`
	TaskID       string `json:"task_id"`
	State        string `json:"state"`
	StateVersion uint64 `json:"state_version"`
}

func createHTTPLeasedTask(
	t *testing.T,
	env *agentTaskHTTPEnv,
	taskID string,
	deploymentID string,
	projectID string,
	nodeID string,
) httpLeasedTask {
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
		env.agentTaskTestEnv,
		taskID,
		deploymentID,
		nodeID,
	)

	status, _, body := env.doPost(
		t,
		"/api/v1/agent/tasks/poll",
		"",
		env.tokens[nodeID],
	)
	if status != http.StatusOK {
		t.Fatalf(
			"poll task status = %d, want 200; body=%s",
			status,
			body,
		)
	}

	var payload struct {
		TaskID       string `json:"task_id"`
		DeploymentID string `json:"deployment_id"`
		LeaseToken   string `json:"lease_token"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("decode poll payload: %v", err)
	}

	return httpLeasedTask{
		TaskID:       payload.TaskID,
		DeploymentID: payload.DeploymentID,
		LeaseToken:   payload.LeaseToken,
	}
}

func postDeploymentState(
	t *testing.T,
	env *agentTaskHTTPEnv,
	deploymentID string,
	agentToken string,
	body string,
) (int, http.Header, []byte) {
	t.Helper()

	return env.doPost(
		t,
		"/api/v1/agent/deployments/"+deploymentID+"/state",
		body,
		agentToken,
	)
}

func marshalStateBody(
	t *testing.T,
	payload map[string]any,
) string {
	t.Helper()

	data, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal state body: %v", err)
	}

	return string(data)
}

func decodeStateResponse(
	t *testing.T,
	body []byte,
) httpDeploymentStateResponse {
	t.Helper()

	var response httpDeploymentStateResponse
	if err := json.Unmarshal(body, &response); err != nil {
		t.Fatalf("decode state response %q: %v", body, err)
	}

	return response
}

func assertStatePayloadKeys(
	t *testing.T,
	body []byte,
) {
	t.Helper()

	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("decode state payload: %v", err)
	}
	if len(payload) != 4 {
		t.Errorf("state payload keys = %v, want 4 fields", payload)
	}
	for _, key := range []string{
		"deployment_id",
		"state",
		"state_version",
		"task_id",
	} {
		if _, ok := payload[key]; !ok {
			t.Errorf("state payload missing %q: %v", key, payload)
		}
	}
	for _, forbidden := range []string{
		"lease_token",
		"error_message",
		"node_id",
	} {
		if _, ok := payload[forbidden]; ok {
			t.Errorf("state payload unexpectedly contains %q", forbidden)
		}
	}
}

func TestDeploymentStateHTTPAuthBodyValidationAndContract(t *testing.T) {
	env := setupAgentTaskHTTPServer(t)
	lease := createHTTPLeasedTask(
		t,
		env,
		"task-http-validate",
		"deploy-http-validate",
		"project-1",
		"node-1",
	)

	validBody := marshalStateBody(t, map[string]any{
		"task_id":          lease.TaskID,
		"lease_token":      lease.LeaseToken,
		"state":            "pulling",
		"expected_version": 0,
	})
	before := captureDeploymentStateSnapshot(
		t,
		env.agentTaskTestEnv,
		lease.DeploymentID,
		lease.TaskID,
		"project-1",
	)
	assertNoTokenLeak := func(body []byte) {
		t.Helper()
		text := string(body)
		for _, secret := range []string{
			lease.LeaseToken,
			env.tokens["node-1"],
			env.tokens["node-2"],
		} {
			if secret != "" && strings.Contains(text, secret) {
				t.Errorf("HTTP response leaked credential: %q", text)
			}
		}
	}

	authCases := []struct {
		name       string
		token      string
		body       string
		wantStatus int
	}{
		{
			name:       "missing agent token",
			token:      "",
			body:       validBody,
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:       "invalid agent token",
			token:      "invalid-token",
			body:       validBody,
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:       "wrong node token",
			token:      env.tokens["node-2"],
			body:       validBody,
			wantStatus: http.StatusConflict,
		},
		{
			name:  "node id cannot come from body",
			token: env.tokens["node-1"],
			body: marshalStateBody(t, map[string]any{
				"task_id":          lease.TaskID,
				"lease_token":      lease.LeaseToken,
				"state":            "pulling",
				"expected_version": 0,
				"node_id":          "node-1",
			}),
			wantStatus: http.StatusBadRequest,
		},
	}

	for _, tc := range authCases {
		t.Run(tc.name, func(t *testing.T) {
			status, _, body := postDeploymentState(
				t,
				env,
				lease.DeploymentID,
				tc.token,
				tc.body,
			)
			if status != tc.wantStatus {
				t.Errorf(
					"status = %d, want %d; body=%s",
					status,
					tc.wantStatus,
					body,
				)
			}
			assertNoTokenLeak(body)
		})
	}

	errorCases := []struct {
		name       string
		body       string
		wantStatus int
		wantBody   string
	}{
		{
			name:       "malformed JSON",
			body:       "{",
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "trailing JSON",
			body:       validBody + `{"extra":true}`,
			wantStatus: http.StatusBadRequest,
		},
		{
			name: "unknown field",
			body: marshalStateBody(t, map[string]any{
				"task_id":          lease.TaskID,
				"lease_token":      lease.LeaseToken,
				"state":            "pulling",
				"expected_version": 0,
				"extra":            true,
			}),
			wantStatus: http.StatusBadRequest,
		},
		{
			name: "missing expected_version",
			body: marshalStateBody(t, map[string]any{
				"task_id":     lease.TaskID,
				"lease_token": lease.LeaseToken,
				"state":       "pulling",
			}),
			wantStatus: http.StatusBadRequest,
			wantBody:   "expected_version is required",
		},
		{
			name: "string expected_version",
			body: marshalStateBody(t, map[string]any{
				"task_id":          lease.TaskID,
				"lease_token":      lease.LeaseToken,
				"state":            "pulling",
				"expected_version": "0",
			}),
			wantStatus: http.StatusBadRequest,
		},
		{
			name: "negative expected_version",
			body: marshalStateBody(t, map[string]any{
				"task_id":          lease.TaskID,
				"lease_token":      lease.LeaseToken,
				"state":            "pulling",
				"expected_version": -1,
			}),
			wantStatus: http.StatusBadRequest,
		},
		{
			name: "unknown state",
			body: marshalStateBody(t, map[string]any{
				"task_id":          lease.TaskID,
				"lease_token":      lease.LeaseToken,
				"state":            "pending",
				"expected_version": 0,
			}),
			wantStatus: http.StatusBadRequest,
		},
		{
			name: "error_message on non-failed state",
			body: marshalStateBody(t, map[string]any{
				"task_id":          lease.TaskID,
				"lease_token":      lease.LeaseToken,
				"state":            "pulling",
				"expected_version": 0,
				"error_message":    "not failed",
			}),
			wantStatus: http.StatusBadRequest,
		},
		{
			name: "error_message too long",
			body: marshalStateBody(t, map[string]any{
				"task_id":          lease.TaskID,
				"lease_token":      lease.LeaseToken,
				"state":            "failed",
				"expected_version": 0,
				"error_message": strings.Repeat(
					"z",
					1025,
				),
			}),
			wantStatus: http.StatusBadRequest,
		},
		{
			name: "error_message control character",
			body: marshalStateBody(t, map[string]any{
				"task_id":          lease.TaskID,
				"lease_token":      lease.LeaseToken,
				"state":            "failed",
				"expected_version": 0,
				"error_message":    "bad\nmessage",
			}),
			wantStatus: http.StatusBadRequest,
		},
		{
			name: "missing task_id",
			body: marshalStateBody(t, map[string]any{
				"lease_token":      lease.LeaseToken,
				"state":            "pulling",
				"expected_version": 0,
			}),
			wantStatus: http.StatusBadRequest,
		},
		{
			name: "missing lease_token",
			body: marshalStateBody(t, map[string]any{
				"task_id":          lease.TaskID,
				"state":            "pulling",
				"expected_version": 0,
			}),
			wantStatus: http.StatusBadRequest,
		},
		{
			name: "oversized body",
			body: marshalStateBody(t, map[string]any{
				"task_id":          lease.TaskID,
				"lease_token":      lease.LeaseToken,
				"state":            "failed",
				"expected_version": 0,
				"error_message":    strings.Repeat("y", 9000),
			}),
			wantStatus: http.StatusBadRequest,
		},
		{
			name: "missing task not found",
			body: marshalStateBody(t, map[string]any{
				"task_id":          "missing-task",
				"lease_token":      lease.LeaseToken,
				"state":            "pulling",
				"expected_version": 0,
			}),
			wantStatus: http.StatusNotFound,
		},
		{
			name: "wrong lease token",
			body: marshalStateBody(t, map[string]any{
				"task_id":          lease.TaskID,
				"lease_token":      strings.Repeat("a", 64),
				"state":            "pulling",
				"expected_version": 0,
			}),
			wantStatus: http.StatusConflict,
		},
		{
			name: "stale or future expected version",
			body: marshalStateBody(t, map[string]any{
				"task_id":          lease.TaskID,
				"lease_token":      lease.LeaseToken,
				"state":            "pulling",
				"expected_version": 9,
			}),
			wantStatus: http.StatusConflict,
		},
		{
			name: "queued state rejected",
			body: marshalStateBody(t, map[string]any{
				"task_id":          lease.TaskID,
				"lease_token":      lease.LeaseToken,
				"state":            "queued",
				"expected_version": 0,
			}),
			wantStatus: http.StatusConflict,
		},
		{
			name: "server only rolled_back rejected",
			body: marshalStateBody(t, map[string]any{
				"task_id":          lease.TaskID,
				"lease_token":      lease.LeaseToken,
				"state":            "rolled_back",
				"expected_version": 0,
			}),
			wantStatus: http.StatusConflict,
		},
	}

	for _, tc := range errorCases {
		t.Run(tc.name, func(t *testing.T) {
			status, _, body := postDeploymentState(
				t,
				env,
				lease.DeploymentID,
				env.tokens["node-1"],
				tc.body,
			)
			if status != tc.wantStatus {
				t.Errorf(
					"status = %d, want %d; body=%s",
					status,
					tc.wantStatus,
					body,
				)
			}
			if tc.wantBody != "" &&
				!strings.Contains(string(body), tc.wantBody) {
				t.Errorf(
					"body = %q, want to contain %q",
					body,
					tc.wantBody,
				)
			}
			assertNoTokenLeak(body)
		})
	}

	before.assertUnchanged(
		t,
		env.agentTaskTestEnv,
		lease.DeploymentID,
		lease.TaskID,
		"project-1",
	)

	status, headers, body := postDeploymentState(
		t,
		env,
		lease.DeploymentID,
		env.tokens["node-1"],
		validBody,
	)
	if status != http.StatusOK {
		t.Fatalf("valid state report status = %d; body=%s", status, body)
	}
	if !strings.Contains(headers.Get("Content-Type"), "application/json") {
		t.Errorf("state response content type = %q", headers.Get("Content-Type"))
	}
	if headers.Get("Cache-Control") != "no-store" {
		t.Errorf("state response Cache-Control = %q", headers.Get("Cache-Control"))
	}
	assertNoTokenLeak(body)
	assertStatePayloadKeys(t, body)
	response := decodeStateResponse(t, body)
	if response.DeploymentID != lease.DeploymentID ||
		response.TaskID != lease.TaskID ||
		response.State != "pulling" ||
		response.StateVersion != 1 {
		t.Errorf("state response mismatch: %+v", response)
	}

	afterFirst := captureDeploymentStateSnapshot(
		t,
		env.agentTaskTestEnv,
		lease.DeploymentID,
		lease.TaskID,
		"project-1",
	)

	status, _, retryBody := postDeploymentState(
		t,
		env,
		lease.DeploymentID,
		env.tokens["node-1"],
		validBody,
	)
	if status != http.StatusOK {
		t.Fatalf("identical retry status = %d; body=%s", status, retryBody)
	}
	assertNoTokenLeak(retryBody)
	if retryResponse := decodeStateResponse(t, retryBody); retryResponse != response {
		t.Errorf(
			"identical retry response = %+v, want %+v",
			retryResponse,
			response,
		)
	}
	afterFirst.assertUnchanged(
		t,
		env.agentTaskTestEnv,
		lease.DeploymentID,
		lease.TaskID,
		"project-1",
	)
	if events := mustListDeploymentEvents(
		t,
		env.agentTaskTestEnv,
		lease.DeploymentID,
	); len(events) != 1 {
		t.Errorf("event count after HTTP retry = %d, want 1", len(events))
	}

	assertInvalidTransition := func(name string, body string) {
		t.Helper()
		status, _, responseBody := postDeploymentState(
			t,
			env,
			lease.DeploymentID,
			env.tokens["node-1"],
			body,
		)
		if status != http.StatusConflict {
			t.Errorf(
				"%s status = %d, want 409; body=%s",
				name,
				status,
				responseBody,
			)
		}
		assertNoTokenLeak(responseBody)
		afterFirst.assertUnchanged(
			t,
			env.agentTaskTestEnv,
			lease.DeploymentID,
			lease.TaskID,
			"project-1",
		)
	}

	assertInvalidTransition(
		"active before healthcheck",
		marshalStateBody(t, map[string]any{
			"task_id":          lease.TaskID,
			"lease_token":      lease.LeaseToken,
			"state":            "active",
			"expected_version": 1,
		}),
	)
	assertInvalidTransition(
		"rolled_back server only",
		marshalStateBody(t, map[string]any{
			"task_id":          lease.TaskID,
			"lease_token":      lease.LeaseToken,
			"state":            "rolled_back",
			"expected_version": 1,
		}),
	)
	assertInvalidTransition(
		"queued state",
		marshalStateBody(t, map[string]any{
			"task_id":          lease.TaskID,
			"lease_token":      lease.LeaseToken,
			"state":            "queued",
			"expected_version": 1,
		}),
	)

	status, _, body = postDeploymentState(
		t,
		env,
		lease.DeploymentID,
		env.tokens["node-2"],
		marshalStateBody(t, map[string]any{
			"task_id":          lease.TaskID,
			"lease_token":      lease.LeaseToken,
			"state":            "starting",
			"expected_version": 1,
		}),
	)
	if status != http.StatusConflict {
		t.Errorf("wrong node state status = %d, want 409; body=%s", status, body)
	}
	afterFirst.assertUnchanged(
		t,
		env.agentTaskTestEnv,
		lease.DeploymentID,
		lease.TaskID,
		"project-1",
	)

	env.clock.Advance(2 * time.Minute)
	status, _, body = postDeploymentState(
		t,
		env,
		lease.DeploymentID,
		env.tokens["node-1"],
		marshalStateBody(t, map[string]any{
			"task_id":          lease.TaskID,
			"lease_token":      lease.LeaseToken,
			"state":            "starting",
			"expected_version": 1,
		}),
	)
	if status != http.StatusConflict {
		t.Errorf("expired lease state status = %d, want 409; body=%s", status, body)
	}
	assertNoTokenLeak(body)
	afterFirst.assertUnchanged(
		t,
		env.agentTaskTestEnv,
		lease.DeploymentID,
		lease.TaskID,
		"project-1",
	)
}

func TestDeploymentStateHTTPLifecycleAndTerminalReplay(t *testing.T) {
	env := setupAgentTaskHTTPServer(t)
	oldActive := createActiveDeploymentFixture(
		t,
		env.agentTaskTestEnv,
		"deploy-http-old",
		"project-1",
		"v1",
	)
	oldBefore := *oldActive

	lease := createHTTPLeasedTask(
		t,
		env,
		"task-http-life",
		"deploy-http-life",
		"project-1",
		"node-1",
	)

	transitions := []struct {
		state   deployment.State
		version uint64
	}{
		{state: deployment.StatePulling, version: 0},
		{state: deployment.StateStarting, version: 1},
		{state: deployment.StateHealthcheck, version: 2},
		{state: deployment.StateActive, version: 3},
	}

	var finalBody []byte
	var finalResponse httpDeploymentStateResponse

	for _, transition := range transitions {
		status, headers, body := postDeploymentState(
			t,
			env,
			lease.DeploymentID,
			env.tokens["node-1"],
			marshalStateBody(t, map[string]any{
				"task_id":          lease.TaskID,
				"lease_token":      lease.LeaseToken,
				"state":            string(transition.state),
				"expected_version": transition.version,
			}),
		)
		if status != http.StatusOK {
			t.Fatalf(
				"%s report status = %d; body=%s",
				transition.state,
				status,
				body,
			)
		}
		if headers.Get("Cache-Control") != "no-store" {
			t.Errorf(
				"%s Cache-Control = %q",
				transition.state,
				headers.Get("Cache-Control"),
			)
		}
		assertStatePayloadKeys(t, body)
		response := decodeStateResponse(t, body)
		if response.DeploymentID != lease.DeploymentID ||
			response.TaskID != lease.TaskID ||
			response.State != string(transition.state) ||
			response.StateVersion != transition.version+1 {
			t.Errorf(
				"%s response mismatch: %+v",
				transition.state,
				response,
			)
		}
		if transition.state == deployment.StateActive {
			finalBody = append([]byte(nil), body...)
			finalResponse = response
		}
	}

	active := mustFindDeployment(t, env.agentTaskTestEnv, lease.DeploymentID)
	if active.State != deployment.StateActive ||
		active.StateVersion != 4 ||
		!active.FinishedAt.Valid {
		t.Errorf("active deployment mismatch: %+v", active)
	}
	taskRecord := mustFindTask(t, env.agentTaskTestEnv, lease.TaskID)
	if taskRecord.Status != taskpkg.StatusCompleted ||
		taskRecord.LeaseToken.Valid {
		t.Errorf("completed task mismatch: %+v", taskRecord)
	}
	project := mustFindProject(t, env.agentTaskTestEnv, "project-1")
	if project.ActiveDeploymentID.String != lease.DeploymentID {
		t.Errorf(
			"project active pointer = %+v, want %s",
			project.ActiveDeploymentID,
			lease.DeploymentID,
		)
	}
	oldAfter := *mustFindDeployment(t, env.agentTaskTestEnv, "deploy-http-old")
	expectedOld := oldBefore
	expectedOld.State = deployment.StateRolledBack
	expectedOld.StateVersion = oldBefore.StateVersion + 1
	if !reflect.DeepEqual(oldAfter, expectedOld) {
		t.Errorf(
			"HTTP lifecycle old active mismatch:\n want=%+v\n got =%+v",
			expectedOld,
			oldAfter,
		)
	}
	oldEvents := mustListDeploymentEvents(
		t,
		env.agentTaskTestEnv,
		"deploy-http-old",
	)
	if len(oldEvents) != 1 {
		t.Fatalf("old active events = %d, want 1", len(oldEvents))
	}
	events := mustListDeploymentEvents(
		t,
		env.agentTaskTestEnv,
		lease.DeploymentID,
	)
	if len(events) != 4 {
		t.Errorf("lifecycle events = %d, want 4", len(events))
	}
	activeEvent := events[3]
	if oldEvents[0].DeploymentID != "deploy-http-old" ||
		oldEvents[0].TaskID != lease.TaskID ||
		oldEvents[0].NodeID != "node-1" ||
		oldEvents[0].FromState != deployment.StateActive ||
		oldEvents[0].ToState != deployment.StateRolledBack ||
		oldEvents[0].StateVersion != oldAfter.StateVersion ||
		oldEvents[0].LeaseTokenHash !=
			deploymentEventTokenHash(lease.LeaseToken) ||
		oldEvents[0].CreatedAt != activeEvent.CreatedAt {
		t.Errorf("HTTP lifecycle old cutover event mismatch: %+v", oldEvents[0])
	}
	if activeEvent.StateVersion != 4 ||
		activeEvent.FromState != deployment.StateHealthcheck ||
		activeEvent.ToState != deployment.StateActive {
		t.Errorf("HTTP lifecycle active event mismatch: %+v", activeEvent)
	}

	afterSuccess := captureDeploymentStateSnapshot(
		t,
		env.agentTaskTestEnv,
		lease.DeploymentID,
		lease.TaskID,
		"project-1",
	)

	status, _, retryBody := postDeploymentState(
		t,
		env,
		lease.DeploymentID,
		env.tokens["node-1"],
		marshalStateBody(t, map[string]any{
			"task_id":          lease.TaskID,
			"lease_token":      lease.LeaseToken,
			"state":            "active",
			"expected_version": 3,
		}),
	)
	if status != http.StatusOK {
		t.Fatalf("active HTTP replay status = %d; body=%s", status, retryBody)
	}
	if string(retryBody) != string(finalBody) {
		t.Errorf(
			"active HTTP replay body = %s, want %s",
			retryBody,
			finalBody,
		)
	}
	if response := decodeStateResponse(t, retryBody); response != finalResponse {
		t.Errorf(
			"active HTTP replay response = %+v, want %+v",
			response,
			finalResponse,
		)
	}
	afterSuccess.assertUnchanged(
		t,
		env.agentTaskTestEnv,
		lease.DeploymentID,
		lease.TaskID,
		"project-1",
	)
	if events := mustListDeploymentEvents(
		t,
		env.agentTaskTestEnv,
		lease.DeploymentID,
	); len(events) != 4 {
		t.Errorf("events after HTTP replay = %d, want 4", len(events))
	}

	status, _, body := postDeploymentState(
		t,
		env,
		lease.DeploymentID,
		env.tokens["node-1"],
		marshalStateBody(t, map[string]any{
			"task_id":          lease.TaskID,
			"lease_token":      strings.Repeat("b", 64),
			"state":            "active",
			"expected_version": 3,
		}),
	)
	if status != http.StatusConflict {
		t.Errorf("wrong token terminal replay status = %d, want 409; body=%s", status, body)
	}
	afterSuccess.assertUnchanged(
		t,
		env.agentTaskTestEnv,
		lease.DeploymentID,
		lease.TaskID,
		"project-1",
	)

	status, _, body = postDeploymentState(
		t,
		env,
		lease.DeploymentID,
		env.tokens["node-1"],
		marshalStateBody(t, map[string]any{
			"task_id":          lease.TaskID,
			"lease_token":      lease.LeaseToken,
			"state":            "failed",
			"expected_version": 3,
		}),
	)
	if status != http.StatusConflict {
		t.Errorf("conflicting terminal state status = %d, want 409; body=%s", status, body)
	}
	afterSuccess.assertUnchanged(
		t,
		env.agentTaskTestEnv,
		lease.DeploymentID,
		lease.TaskID,
		"project-1",
	)
	oldAfterRetries := *mustFindDeployment(
		t,
		env.agentTaskTestEnv,
		"deploy-http-old",
	)
	if !reflect.DeepEqual(oldAfterRetries, oldAfter) {
		t.Errorf(
			"HTTP replay changed old active:\n before=%+v\n after=%+v",
			oldAfter,
			oldAfterRetries,
		)
	}
	oldEventsAfterRetries := mustListDeploymentEvents(
		t,
		env.agentTaskTestEnv,
		"deploy-http-old",
	)
	if !reflect.DeepEqual(oldEventsAfterRetries, oldEvents) {
		t.Errorf(
			"HTTP replay changed old events:\n before=%+v\n after=%+v",
			oldEvents,
			oldEventsAfterRetries,
		)
	}
}

func TestDeploymentStateHTTPFailedReportAndResponseLossReplay(t *testing.T) {
	env := setupAgentTaskHTTPServer(t)
	lease := createHTTPLeasedTask(
		t,
		env,
		"task-http-fail",
		"deploy-http-fail",
		"project-1",
		"node-1",
	)

	failureBody := marshalStateBody(t, map[string]any{
		"task_id":          lease.TaskID,
		"lease_token":      lease.LeaseToken,
		"state":            "failed",
		"expected_version": 0,
		"error_message":    "  image pull failed  ",
	})

	status, _, body := postDeploymentState(
		t,
		env,
		lease.DeploymentID,
		env.tokens["node-1"],
		failureBody,
	)
	if status != http.StatusOK {
		t.Fatalf("failed HTTP report status = %d; body=%s", status, body)
	}
	response := decodeStateResponse(t, body)
	if response.DeploymentID != lease.DeploymentID ||
		response.TaskID != lease.TaskID ||
		response.State != "failed" ||
		response.StateVersion != 1 {
		t.Errorf("failed HTTP response mismatch: %+v", response)
	}

	failed := mustFindDeployment(t, env.agentTaskTestEnv, lease.DeploymentID)
	if failed.State != deployment.StateFailed ||
		failed.ErrorMessage.String != "image pull failed" {
		t.Errorf("failed deployment mismatch: %+v", failed)
	}
	taskRecord := mustFindTask(t, env.agentTaskTestEnv, lease.TaskID)
	if taskRecord.Status != taskpkg.StatusFailed ||
		taskRecord.LeaseToken.Valid {
		t.Errorf("failed task mismatch: %+v", taskRecord)
	}
	events := mustListDeploymentEvents(
		t,
		env.agentTaskTestEnv,
		lease.DeploymentID,
	)
	if len(events) != 1 ||
		events[0].ErrorMessage.String != "image pull failed" {
		t.Errorf("failed event mismatch: %+v", events)
	}

	afterSuccess := captureDeploymentStateSnapshot(
		t,
		env.agentTaskTestEnv,
		lease.DeploymentID,
		lease.TaskID,
		"project-1",
	)

	status, _, retryBody := postDeploymentState(
		t,
		env,
		lease.DeploymentID,
		env.tokens["node-1"],
		failureBody,
	)
	if status != http.StatusOK {
		t.Fatalf("failed HTTP replay status = %d; body=%s", status, retryBody)
	}
	if retryResponse := decodeStateResponse(t, retryBody); retryResponse != response {
		t.Errorf(
			"failed HTTP replay response = %+v, want %+v",
			retryResponse,
			response,
		)
	}
	afterSuccess.assertUnchanged(
		t,
		env.agentTaskTestEnv,
		lease.DeploymentID,
		lease.TaskID,
		"project-1",
	)

	status, _, body = postDeploymentState(
		t,
		env,
		lease.DeploymentID,
		env.tokens["node-1"],
		marshalStateBody(t, map[string]any{
			"task_id":          lease.TaskID,
			"lease_token":      lease.LeaseToken,
			"state":            "failed",
			"expected_version": 0,
			"error_message":    "different failure",
		}),
	)
	if status != http.StatusConflict {
		t.Errorf("failed HTTP conflicting replay status = %d, want 409; body=%s", status, body)
	}
	afterSuccess.assertUnchanged(
		t,
		env.agentTaskTestEnv,
		lease.DeploymentID,
		lease.TaskID,
		"project-1",
	)
	if events := mustListDeploymentEvents(
		t,
		env.agentTaskTestEnv,
		lease.DeploymentID,
	); len(events) != 1 {
		t.Errorf("failed events after replay conflict = %d, want 1", len(events))
	}
}

func TestDeploymentStateHTTPUnavailableService(t *testing.T) {
	env := setupAgentTaskHTTPServer(t, nil)
	lease := createHTTPLeasedTask(
		t,
		env,
		"task-http-unavailable",
		"deploy-http-unavailable",
		"project-1",
		"node-1",
	)

	status, _, body := postDeploymentState(
		t,
		env,
		lease.DeploymentID,
		env.tokens["node-1"],
		marshalStateBody(t, map[string]any{
			"task_id":          lease.TaskID,
			"lease_token":      lease.LeaseToken,
			"state":            "pulling",
			"expected_version": 0,
		}),
	)
	if status != http.StatusServiceUnavailable {
		t.Errorf(
			"unavailable service status = %d, want 503; body=%s",
			status,
			body,
		)
	}
	if events := mustListDeploymentEvents(
		t,
		env.agentTaskTestEnv,
		lease.DeploymentID,
	); len(events) != 0 {
		t.Errorf("unavailable report created events: %d", len(events))
	}
}

func TestDeploymentStateHTTPHealthcheckToHealthyAndStaleTerminalReports(t *testing.T) {
	env := setupAgentTaskHTTPServer(t)
	lease := createHTTPLeasedTask(t, env, "task-http-healthy", "deploy-http-healthy", "project-1", "node-1")

	steps := []struct {
		state   deployment.State
		version uint64
	}{
		{state: deployment.StatePulling, version: 0},
		{state: deployment.StateStarting, version: 1},
		{state: deployment.StateHealthcheck, version: 2},
		{state: deployment.StateHealthy, version: 3},
	}
	for _, step := range steps {
		status, _, body := postDeploymentState(t, env, lease.DeploymentID, env.tokens["node-1"], marshalStateBody(t, map[string]any{
			"task_id":          lease.TaskID,
			"lease_token":      lease.LeaseToken,
			"state":            string(step.state),
			"expected_version": step.version,
		}))
		if status != http.StatusOK {
			t.Fatalf("%s status=%d body=%s", step.state, status, string(body))
		}
	}

	// Duplicate/stale report after healthy must not corrupt state.
	status, _, _ := postDeploymentState(t, env, lease.DeploymentID, env.tokens["node-1"], marshalStateBody(t, map[string]any{
		"task_id":          lease.TaskID,
		"lease_token":      lease.LeaseToken,
		"state":            "healthy",
		"expected_version": 3,
	}))
	if status == http.StatusOK {
		// idempotent replay accepted
	} else if status != http.StatusConflict && status != http.StatusGone {
		t.Fatalf("duplicate healthy status=%d, want ok/conflict/gone", status)
	}

	// Late failed after healthy must not mutate state.
	status, _, _ = postDeploymentState(t, env, lease.DeploymentID, env.tokens["node-1"], marshalStateBody(t, map[string]any{
		"task_id":          lease.TaskID,
		"lease_token":      lease.LeaseToken,
		"state":            "failed",
		"expected_version": 4,
		"error_message":    "late failure",
	}))
	if status != http.StatusConflict && status != http.StatusGone && status != http.StatusBadRequest {
		t.Fatalf("late failed status=%d, want conflict/gone/bad request", status)
	}

	record, err := env.deployments.FindByID(context.Background(), lease.DeploymentID)
	if err != nil {
		t.Fatalf("FindByID: %v", err)
	}
	if record.State != deployment.StateHealthy {
		t.Fatalf("state=%s want healthy", record.State)
	}
	if record.StateVersion != 4 {
		t.Fatalf("version=%d want 4", record.StateVersion)
	}
}

func TestDeploymentStateHTTPHealthcheckFailure(t *testing.T) {
	env := setupAgentTaskHTTPServer(t)
	lease := createHTTPLeasedTask(t, env, "task-http-hc-fail", "deploy-http-hc-fail", "project-1", "node-1")
	for _, step := range []struct {
		state   string
		version uint64
		msg     string
	}{
		{state: "pulling", version: 0},
		{state: "starting", version: 1},
		{state: "healthcheck", version: 2},
		{state: "failed", version: 3, msg: "http health check unexpected status: got 500 want 200"},
	} {
		payload := map[string]any{"task_id": lease.TaskID, "lease_token": lease.LeaseToken, "state": step.state, "expected_version": step.version}
		if step.msg != "" {
			payload["error_message"] = step.msg
		}
		status, _, body := postDeploymentState(t, env, lease.DeploymentID, env.tokens["node-1"], marshalStateBody(t, map[string]any(payload)))
		if status != http.StatusOK {
			t.Fatalf("%s status=%d body=%s", step.state, status, string(body))
		}
	}
	// duplicate/stale failed report must not corrupt state
	status, _, _ := postDeploymentState(t, env, lease.DeploymentID, env.tokens["node-1"], marshalStateBody(t, map[string]any{
		"task_id": lease.TaskID, "lease_token": lease.LeaseToken, "state": "failed", "expected_version": 4, "error_message": "http health check unexpected status: got 500 want 200",
	}))
	if status != http.StatusOK && status != http.StatusConflict && status != http.StatusGone {
		t.Fatalf("duplicate failed status=%d, want ok/conflict/gone", status)
	}
	record, err := env.deployments.FindByID(context.Background(), lease.DeploymentID)
	if err != nil {
		t.Fatalf("FindByID: %v", err)
	}
	if record.State != deployment.StateFailed || record.StateVersion != 4 {
		t.Fatalf("state=%s version=%d", record.State, record.StateVersion)
	}
}
