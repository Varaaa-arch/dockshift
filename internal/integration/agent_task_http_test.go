package integration_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"
	"time"

	"dockshift/internal/repository"
	"dockshift/internal/router"
	"dockshift/internal/security"
	"dockshift/internal/service"
)

type agentTaskHTTPEnv struct {
	*agentTaskTestEnv
	server *httptest.Server
	tokens map[string]string
}

func setupAgentTaskHTTPServer(
	t *testing.T,
	stateOverrides ...*service.DeploymentStateService,
) *agentTaskHTTPEnv {
	t.Helper()

	env := newAgentTaskTestEnv(t)
	stateService := env.stateService
	if len(stateOverrides) > 0 {
		stateService = stateOverrides[0]
	}

	tokens := make(map[string]string, 2)
	for _, nodeID := range []string{"node-1", "node-2"} {
		raw, err := security.GenerateAgentToken()
		if err != nil {
			t.Fatalf("generate agent token: %v", err)
		}
		hash, err := security.HashAgentToken(raw)
		if err != nil {
			t.Fatalf("hash agent token: %v", err)
		}
		if _, err := env.db.ExecContext(
			env.ctx,
			`UPDATE nodes SET agent_token_hash = ? WHERE id = ?`,
			hash,
			nodeID,
		); err != nil {
			t.Fatalf("set node %s token hash: %v", nodeID, err)
		}
		tokens[nodeID] = raw
	}

	nodes := service.NewNodeService(repository.NewNodeRepository(env.db))
	server := httptest.NewServer(
		router.NewWithDeploymentState(
			nil,
			security.NewTokenManager(24*time.Hour),
			nil,
			nodes,
			env.taskService,
			stateService,
		),
	)
	t.Cleanup(server.Close)

	return &agentTaskHTTPEnv{
		agentTaskTestEnv: env,
		server:           server,
		tokens:           tokens,
	}
}

func (e *agentTaskHTTPEnv) doPost(
	t *testing.T,
	path string,
	body string,
	agentToken string,
) (int, http.Header, []byte) {
	t.Helper()

	var reader io.Reader
	if body != "" {
		reader = bytes.NewBufferString(body)
	}

	req, err := http.NewRequest(http.MethodPost, e.server.URL+path, reader)
	if err != nil {
		t.Fatalf("create request %s: %v", path, err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if agentToken != "" {
		req.Header.Set("X-Agent-Token", agentToken)
	}

	resp, err := e.server.Client().Do(req)
	if err != nil {
		t.Fatalf("perform request %s: %v", path, err)
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response %s: %v", path, err)
	}

	return resp.StatusCode, resp.Header.Clone(), data
}

func TestAgentTaskHTTPPollAuthAndPayloadContract(t *testing.T) {
	env := setupAgentTaskHTTPServer(t)

	status, _, _ := env.doPost(t, "/api/v1/agent/tasks/poll", "", "")
	if status != http.StatusUnauthorized {
		t.Errorf("poll without token status = %d, want 401", status)
	}

	for _, token := range []string{
		"invalid-token",
		strings.Repeat("a", 64),
	} {
		status, _, _ = env.doPost(t, "/api/v1/agent/tasks/poll", "", token)
		if status != http.StatusUnauthorized {
			t.Errorf("poll invalid token status = %d, want 401", status)
		}
	}

	status, headers, body := env.doPost(
		t,
		"/api/v1/agent/tasks/poll",
		"",
		env.tokens["node-1"],
	)
	if status != http.StatusNoContent {
		t.Fatalf("poll empty queue status = %d, want 204", status)
	}
	if len(body) != 0 {
		t.Errorf("poll 204 body = %q, want empty", string(body))
	}
	if headers.Get("Cache-Control") != "no-store" {
		t.Errorf("poll 204 Cache-Control = %q", headers.Get("Cache-Control"))
	}

	createTaskFixture(
		t,
		env.agentTaskTestEnv,
		"task-http-1",
		"deploy-http-1",
		"project-http-1",
		"node-1",
		"2026-01-01 00:00:01",
	)

	// A caller cannot spoof another node via request JSON.
	status, _, _ = env.doPost(
		t,
		"/api/v1/agent/tasks/poll",
		`{"node_id":"node-1","project_id":"project-http-1"}`,
		env.tokens["node-2"],
	)
	if status != http.StatusNoContent {
		t.Errorf("node-2 spoofed poll status = %d, want 204", status)
	}
	stillPending, err := env.tasks.FindByID(env.ctx, "task-http-1")
	if err != nil {
		t.Fatalf("find unclaimed task: %v", err)
	}
	if stillPending.Status != "pending" || stillPending.Attempt != 0 {
		t.Errorf("node-2 poll mutated node-1 task: %+v", stillPending)
	}

	status, headers, body = env.doPost(
		t,
		"/api/v1/agent/tasks/poll",
		`{"node_id":"node-2","project_id":"project-2"}`,
		env.tokens["node-1"],
	)
	if status != http.StatusOK {
		t.Fatalf("poll claimed status = %d, want 200; body=%s", status, body)
	}
	if !strings.Contains(headers.Get("Content-Type"), "application/json") {
		t.Errorf("poll content type = %q", headers.Get("Content-Type"))
	}
	if headers.Get("Cache-Control") != "no-store" {
		t.Errorf("poll Cache-Control = %q", headers.Get("Cache-Control"))
	}

	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("decode poll payload: %v", err)
	}

	expectedKeys := []string{
		"attempt",
		"config",
		"deployment_id",
		"deployment_state",
		"deployment_state_version",
		"image_tag",
		"kind",
		"lease_expires_at",
		"lease_token",
		"project_id",
		"task_id",
	}
	actualKeys := make([]string, 0, len(payload))
	for key := range payload {
		actualKeys = append(actualKeys, key)
	}
	sort.Strings(actualKeys)
	if strings.Join(actualKeys, ",") != strings.Join(expectedKeys, ",") {
		t.Errorf("poll payload keys = %v, want %v", actualKeys, expectedKeys)
	}
	for _, forbidden := range []string{"env", "env_vars", "environment"} {
		if _, ok := payload[forbidden]; ok {
			t.Errorf("poll payload unexpectedly contains %q", forbidden)
		}
	}

	if payload["task_id"] != "task-http-1" ||
		payload["deployment_id"] != "deploy-http-1" ||
		payload["project_id"] != "project-http-1" ||
		payload["kind"] != "deploy" ||
		payload["image_tag"] != "v1" ||
		payload["attempt"] != float64(1) ||
		payload["deployment_state"] != "queued" ||
		payload["deployment_state_version"] != float64(0) {
		t.Errorf("poll payload mismatch: %+v", payload)
	}

	configPayload, ok := payload["config"].(map[string]any)
	if !ok {
		t.Fatalf("poll config = %#v, want object", payload["config"])
	}
	if configPayload["image_repo"] != "ghcr.io/example/app-project-http-1" {
		t.Errorf("poll config image_repo = %v", configPayload["image_repo"])
	}
	configKeys := make([]string, 0, len(configPayload))
	for key := range configPayload {
		configKeys = append(configKeys, key)
	}
	sort.Strings(configKeys)
	wantConfigKeys := []string{
		"cpu_limit_nano",
		"env",
		"healthcheck",
		"image_repo",
		"memory_limit_bytes",
		"ports",
		"volumes",
	}
	if strings.Join(configKeys, ",") != strings.Join(wantConfigKeys, ",") {
		t.Errorf("poll config keys = %v, want %v", configKeys, wantConfigKeys)
	}
	portsPayload, ok := configPayload["ports"].([]any)
	if !ok || len(portsPayload) != 1 {
		t.Fatalf("poll config ports = %#v, want one legacy port", configPayload["ports"])
	}
	portPayload, _ := portsPayload[0].(map[string]any)
	if portPayload["container_port"] != float64(8080) ||
		portPayload["host_port"] != float64(0) {
		t.Errorf("poll config port = %v, want legacy container port 8080", portPayload)
	}
	if volumesPayload, ok := configPayload["volumes"].([]any); !ok || len(volumesPayload) != 0 {
		t.Errorf("poll config volumes = %#v, want empty array", configPayload["volumes"])
	}

	leaseToken, _ := payload["lease_token"].(string)
	if len(leaseToken) != 64 {
		t.Errorf("lease token length = %d, want 64", len(leaseToken))
	}
	expiresRaw, _ := payload["lease_expires_at"].(string)
	expiresAt, err := time.Parse(time.RFC3339, expiresRaw)
	if err != nil {
		t.Fatalf("parse lease_expires_at %q: %v", expiresRaw, err)
	}
	if want := env.clock.Now().Add(2 * time.Minute); !expiresAt.Equal(want) {
		t.Errorf("poll lease_expires_at = %s, want %s", expiresAt, want)
	}

	status, _, _ = env.doPost(
		t,
		"/api/v1/agent/tasks/poll",
		"",
		env.tokens["node-1"],
	)
	if status != http.StatusNoContent {
		t.Errorf("second node-1 poll status = %d, want 204", status)
	}

	status, _, _ = env.doPost(
		t,
		"/api/v1/agent/tasks/poll",
		"",
		env.tokens["node-2"],
	)
	if status != http.StatusNoContent {
		t.Errorf("node-2 poll while node-1 leased status = %d, want 204", status)
	}

	if countAgentTaskRows(t, env.db, "agent_tasks") != 1 ||
		countAgentTaskRows(t, env.db, "deployments") != 1 {
		t.Fatal("unexpected task/deployment counts after HTTP poll")
	}
}

func TestAgentTaskHTTPRenewContractAndFencing(t *testing.T) {
	env := setupAgentTaskHTTPServer(t)

	createTaskFixture(
		t,
		env.agentTaskTestEnv,
		"task-renew-http",
		"deploy-renew-http",
		"project-renew-http",
		"node-1",
		"2026-01-01 00:00:01",
	)

	renewPath := "/api/v1/agent/tasks/task-renew-http/renew"

	status, _, _ := env.doPost(t, renewPath, `{"lease_token":"x"}`, "")
	if status != http.StatusUnauthorized {
		t.Errorf("renew without token status = %d, want 401", status)
	}
	status, _, _ = env.doPost(t, renewPath, `{"lease_token":"x"}`, "invalid-token")
	if status != http.StatusUnauthorized {
		t.Errorf("renew invalid token status = %d, want 401", status)
	}

	status, _, body := env.doPost(
		t,
		"/api/v1/agent/tasks/poll",
		"",
		env.tokens["node-1"],
	)
	if status != http.StatusOK {
		t.Fatalf("poll task status = %d; body=%s", status, body)
	}

	var pollPayload struct {
		TaskID         string `json:"task_id"`
		LeaseToken     string `json:"lease_token"`
		LeaseExpiresAt string `json:"lease_expires_at"`
	}
	if err := json.Unmarshal(body, &pollPayload); err != nil {
		t.Fatalf("decode poll payload: %v", err)
	}
	if pollPayload.TaskID != "task-renew-http" || pollPayload.LeaseToken == "" {
		t.Fatalf("unexpected poll payload: %+v", pollPayload)
	}

	for _, invalidBody := range []string{
		`{}`,
		`{"lease_token":""}`,
		`{"lease_token":"` + pollPayload.LeaseToken + `","extra":true}`,
		`{invalid-json}`,
	} {
		status, _, _ = env.doPost(
			t,
			renewPath,
			invalidBody,
			env.tokens["node-1"],
		)
		if status != http.StatusBadRequest {
			t.Errorf("renew body %s status = %d, want 400", invalidBody, status)
		}
	}

	// Wrong token for the right node.
	status, _, _ = env.doPost(
		t,
		renewPath,
		`{"lease_token":"wrong-token"}`,
		env.tokens["node-1"],
	)
	if status != http.StatusConflict {
		t.Errorf("renew wrong token status = %d, want 409", status)
	}

	// Right token but another authenticated node.
	status, _, _ = env.doPost(
		t,
		renewPath,
		`{"lease_token":"`+pollPayload.LeaseToken+`"}`,
		env.tokens["node-2"],
	)
	if status != http.StatusConflict {
		t.Errorf("renew other node status = %d, want 409", status)
	}

	env.clock.Advance(30 * time.Second)

	status, headers, body := env.doPost(
		t,
		renewPath,
		`{"lease_token":"`+pollPayload.LeaseToken+`"}`,
		env.tokens["node-1"],
	)
	if status != http.StatusOK {
		t.Fatalf("renew success status = %d; body=%s", status, body)
	}
	if !strings.Contains(headers.Get("Content-Type"), "application/json") {
		t.Errorf("renew content type = %q", headers.Get("Content-Type"))
	}
	if headers.Get("Cache-Control") != "no-store" {
		t.Errorf("renew Cache-Control = %q", headers.Get("Cache-Control"))
	}

	var renewPayload map[string]any
	if err := json.Unmarshal(body, &renewPayload); err != nil {
		t.Fatalf("decode renew payload: %v", err)
	}
	if len(renewPayload) != 2 ||
		renewPayload["task_id"] != "task-renew-http" {
		t.Errorf("renew payload mismatch: %+v", renewPayload)
	}
	renewExpiresRaw, _ := renewPayload["lease_expires_at"].(string)
	renewExpiresAt, err := time.Parse(time.RFC3339, renewExpiresRaw)
	if err != nil {
		t.Fatalf("parse renewed lease expiry: %v", err)
	}
	wantRenewed := env.clock.Now().Add(2 * time.Minute)
	if !renewExpiresAt.Equal(wantRenewed) {
		t.Errorf("renewed expiry = %s, want %s", renewExpiresAt, wantRenewed)
	}

	storedRenewed, err := env.tasks.FindByID(env.ctx, "task-renew-http")
	if err != nil {
		t.Fatalf("find renewed task: %v", err)
	}
	if !parseTaskTime(t, storedRenewed.LeaseExpiresAt.String).Equal(wantRenewed) {
		t.Errorf(
			"stored renewed expiry = %s, want %s",
			storedRenewed.LeaseExpiresAt.String,
			wantRenewed,
		)
	}

	env.clock.Advance(2*time.Minute + time.Second)

	status, _, _ = env.doPost(
		t,
		renewPath,
		`{"lease_token":"`+pollPayload.LeaseToken+`"}`,
		env.tokens["node-1"],
	)
	if status != http.StatusConflict {
		t.Errorf("renew expired status = %d, want 409", status)
	}

	// Poll triggers lazy recovery and reclaims with a new token.
	status, _, body = env.doPost(
		t,
		"/api/v1/agent/tasks/poll",
		"",
		env.tokens["node-1"],
	)
	if status != http.StatusOK {
		t.Fatalf("poll retry status = %d; body=%s", status, body)
	}

	var retryPayload struct {
		Attempt        int    `json:"attempt"`
		LeaseToken     string `json:"lease_token"`
		LeaseExpiresAt string `json:"lease_expires_at"`
	}
	if err := json.Unmarshal(body, &retryPayload); err != nil {
		t.Fatalf("decode retry payload: %v", err)
	}
	if retryPayload.Attempt != 2 ||
		retryPayload.LeaseToken == "" ||
		retryPayload.LeaseToken == pollPayload.LeaseToken {
		t.Errorf("retry payload mismatch: %+v", retryPayload)
	}

	status, _, _ = env.doPost(
		t,
		renewPath,
		`{"lease_token":"`+pollPayload.LeaseToken+`"}`,
		env.tokens["node-1"],
	)
	if status != http.StatusConflict {
		t.Errorf("renew old token after reclaim status = %d, want 409", status)
	}

	status, _, body = env.doPost(
		t,
		renewPath,
		`{"lease_token":"`+retryPayload.LeaseToken+`"}`,
		env.tokens["node-1"],
	)
	if status != http.StatusOK {
		t.Fatalf("renew new token status = %d; body=%s", status, body)
	}

	status, _, _ = env.doPost(
		t,
		"/api/v1/agent/tasks/task-missing/renew",
		`{"lease_token":"some-token"}`,
		env.tokens["node-1"],
	)
	if status != http.StatusNotFound {
		t.Errorf("renew missing task status = %d, want 404", status)
	}
}
