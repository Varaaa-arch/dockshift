package integration_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"dockshift/internal/containerconfig"
	"dockshift/internal/deployment"
)

func assertIdentityStatePayloadKeys(
	t *testing.T,
	body []byte,
) {
	t.Helper()

	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("decode state payload: %v", err)
	}
	if len(payload) != 6 {
		t.Errorf("identity state payload keys = %v, want 6 fields", payload)
	}
	for _, key := range []string{
		"deployment_id",
		"state",
		"state_version",
		"task_id",
		"container_id",
		"container_name",
	} {
		if _, ok := payload[key]; !ok {
			t.Errorf("identity state payload missing %q: %v", key, payload)
		}
	}
	for _, forbidden := range []string{
		"lease_token",
		"error_message",
		"node_id",
		"env",
	} {
		if _, ok := payload[forbidden]; ok {
			t.Errorf("identity state payload unexpectedly contains %q", forbidden)
		}
	}
}

func TestDeploymentStateHTTPContainerIdentityContract(t *testing.T) {
	env := setupAgentTaskHTTPServer(t)
	lease := createHTTPLeasedTask(
		t,
		env,
		"task-http-identity",
		"deploy-http-identity",
		"project-1",
		"node-1",
	)

	report := func(
		t *testing.T,
		state string,
		expectedVersion uint64,
		extra map[string]any,
	) (int, http.Header, []byte) {
		t.Helper()

		payload := map[string]any{
			"task_id":          lease.TaskID,
			"lease_token":      lease.LeaseToken,
			"state":            state,
			"expected_version": expectedVersion,
		}
		for key, value := range extra {
			payload[key] = value
		}
		return postDeploymentState(
			t,
			env,
			lease.DeploymentID,
			env.tokens["node-1"],
			marshalStateBody(t, payload),
		)
	}

	status, headers, body := report(t, "pulling", 0, nil)
	if status != http.StatusOK {
		t.Fatalf("pulling status = %d, want 200; body=%s", status, body)
	}
	if headers.Get("Cache-Control") != "no-store" {
		t.Errorf("state Cache-Control = %q, want no-store", headers.Get("Cache-Control"))
	}
	assertStatePayloadKeys(t, body)

	status, _, body = report(t, "starting", 1, nil)
	if status != http.StatusOK {
		t.Fatalf("starting status = %d, want 200; body=%s", status, body)
	}
	assertStatePayloadKeys(t, body)

	expectedName, err := containerconfig.ContainerName(
		"project-1",
		"deploy-http-identity",
	)
	if err != nil {
		t.Fatalf("ContainerName() error = %v", err)
	}

	invalidCases := []struct {
		name            string
		state           string
		expectedVersion uint64
		extra           map[string]any
	}{
		{
			name:            "identity on non-starting state",
			state:           "pulling",
			expectedVersion: 2,
			extra: map[string]any{
				"container_id":   "container-http-1",
				"container_name": expectedName,
			},
		},
		{
			name:            "partial identity missing name",
			state:           "starting",
			expectedVersion: 2,
			extra: map[string]any{
				"container_id": "container-http-1",
			},
		},
		{
			name:            "partial identity missing id",
			state:           "starting",
			expectedVersion: 2,
			extra: map[string]any{
				"container_name": expectedName,
			},
		},
		{
			name:            "wrong deterministic name",
			state:           "starting",
			expectedVersion: 2,
			extra: map[string]any{
				"container_id":   "container-http-1",
				"container_name": "dockshift-wrong-name",
			},
		},
		{
			name:            "invalid container id",
			state:           "starting",
			expectedVersion: 2,
			extra: map[string]any{
				"container_id":   "bad/id",
				"container_name": expectedName,
			},
		},
		{
			name:            "identity on failed state",
			state:           "failed",
			expectedVersion: 2,
			extra: map[string]any{
				"error_message":  "failed",
				"container_id":   "container-http-1",
				"container_name": expectedName,
			},
		},
	}

	for _, tt := range invalidCases {
		t.Run(tt.name, func(t *testing.T) {
			status, _, body := report(t, tt.state, tt.expectedVersion, tt.extra)
			if status != http.StatusBadRequest {
				t.Errorf("status = %d, want 400; body=%s", status, body)
			}
			text := string(body)
			for _, forbidden := range []string{
				lease.LeaseToken,
				env.tokens["node-1"],
				env.tokens["node-2"],
			} {
				if forbidden != "" && strings.Contains(text, forbidden) {
					t.Errorf("error response leaked credential: %q", text)
				}
			}
		})
	}

	stored := mustFindDeployment(t, env.agentTaskTestEnv, lease.DeploymentID)
	if stored.State != deployment.StateStarting ||
		stored.StateVersion != 2 ||
		stored.ContainerID.String != "" ||
		stored.ContainerName.String != "" {
		t.Errorf("invalid identity reports mutated deployment: %+v", stored)
	}
	if got := len(mustListDeploymentEvents(t, env.agentTaskTestEnv, lease.DeploymentID)); got != 2 {
		t.Errorf("event count after invalid reports = %d, want 2", got)
	}

	identityPayload := map[string]any{
		"container_id":   "container-http-1",
		"container_name": expectedName,
	}
	status, headers, body = report(t, "starting", 2, identityPayload)
	if status != http.StatusOK {
		t.Fatalf("identity report status = %d, want 200; body=%s", status, body)
	}
	if headers.Get("Cache-Control") != "no-store" {
		t.Errorf("identity response Cache-Control = %q, want no-store", headers.Get("Cache-Control"))
	}
	if !strings.Contains(headers.Get("Content-Type"), "application/json") {
		t.Errorf("identity response Content-Type = %q", headers.Get("Content-Type"))
	}
	assertIdentityStatePayloadKeys(t, body)

	var response httpDeploymentStateResponse
	if err := json.Unmarshal(body, &response); err != nil {
		t.Fatalf("decode identity response: %v", err)
	}
	var identity map[string]any
	if err := json.Unmarshal(body, &identity); err != nil {
		t.Fatalf("decode identity response map: %v", err)
	}
	if identity["container_id"] != "container-http-1" ||
		identity["container_name"] != expectedName ||
		response.State != "starting" ||
		response.StateVersion != 2 {
		t.Errorf("identity response = %v (%+v)", identity, response)
	}
	for _, forbidden := range []string{
		lease.LeaseToken,
		env.tokens["node-1"],
		env.tokens["node-2"],
	} {
		if forbidden != "" && strings.Contains(string(body), forbidden) {
			t.Errorf("identity response leaked credential: %q", string(body))
		}
	}

	stored = mustFindDeployment(t, env.agentTaskTestEnv, lease.DeploymentID)
	if stored.ContainerID.String != "container-http-1" ||
		stored.ContainerName.String != expectedName ||
		stored.StateVersion != 2 {
		t.Errorf("stored deployment after identity report = %+v", stored)
	}

	status, _, body = report(t, "starting", 2, identityPayload)
	if status != http.StatusOK {
		t.Fatalf("repeated identity status = %d, want 200; body=%s", status, body)
	}
	assertIdentityStatePayloadKeys(t, body)
	if got := len(mustListDeploymentEvents(t, env.agentTaskTestEnv, lease.DeploymentID)); got != 2 {
		t.Errorf("repeated identity report changed event count to %d", got)
	}

	status, _, body = report(t, "starting", 2, map[string]any{
		"container_id":   "container-http-other",
		"container_name": expectedName,
	})
	if status != http.StatusConflict {
		t.Fatalf("conflicting identity status = %d, want 409; body=%s", status, body)
	}
	if strings.Contains(string(body), lease.LeaseToken) {
		t.Errorf("conflict response leaked lease token: %s", body)
	}
	stored = mustFindDeployment(t, env.agentTaskTestEnv, lease.DeploymentID)
	if stored.ContainerID.String != "container-http-1" ||
		stored.ContainerName.String != expectedName {
		t.Errorf("conflicting identity mutated stored deployment: %+v", stored)
	}

	status, _, body = report(t, "starting", 1, nil)
	if status != http.StatusOK {
		t.Fatalf("replayed transition status = %d, want 200; body=%s", status, body)
	}
	assertIdentityStatePayloadKeys(t, body)
	if err := json.Unmarshal(body, &identity); err != nil {
		t.Fatalf("decode replay response: %v", err)
	}
	if identity["container_id"] != "container-http-1" ||
		identity["container_name"] != expectedName ||
		identity["state_version"] != float64(2) ||
		identity["state"] != "starting" {
		t.Errorf("replay response = %v", identity)
	}
}
