package integration_test

import (
	"bytes"
	"dockshift/internal/repository"
	"encoding/json"
	"io"
	"net/http"
	"testing"

	"dockshift/internal/deployment"
	"dockshift/internal/service"
	taskpkg "dockshift/internal/task"
)

func doHTTPPost(t *testing.T, env *deploymentLogHTTPEnv, path, body, agentToken string) (int, http.Header, []byte) {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = bytes.NewBufferString(body)
	}
	req, err := http.NewRequest(http.MethodPost, env.server.URL+path, reader)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if agentToken != "" {
		req.Header.Set("X-Agent-Token", agentToken)
	}
	resp, err := env.server.Client().Do(req)
	if err != nil {
		t.Fatalf("do request: %v", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return resp.StatusCode, resp.Header.Clone(), data
}

func postStateHTTP(t *testing.T, env *deploymentLogHTTPEnv, deploymentID, token string, payload map[string]any) (int, []byte) {
	t.Helper()
	b, _ := json.Marshal(payload)
	status, _, body := doHTTPPost(t, env, "/api/v1/agent/deployments/"+deploymentID+"/state", string(b), token)
	return status, body
}

func postLogsHTTP(t *testing.T, env *deploymentLogHTTPEnv, deploymentID, token string, payload map[string]any) (int, []byte) {
	t.Helper()
	b, _ := json.Marshal(payload)
	status, _, body := doHTTPPost(t, env, "/api/v1/agent/deployments/"+deploymentID+"/logs", string(b), token)
	return status, body
}

func mustDecodeJSON(t *testing.T, body []byte, dst any) {
	t.Helper()
	if err := json.Unmarshal(body, dst); err != nil {
		t.Fatalf("decode json %q: %v", string(body), err)
	}
}

func TestMilestone3EndToEndHTTPFlow(t *testing.T) {
	env := setupDeploymentLogHTTPServer(t)

	// Real idempotent deployment service (admin-side creation path), backed by same DB/repos.
	requests := repository.NewDeploymentRequestRepository(env.db)
	deploySvc := service.NewDeploymentServiceWithIdempotency(env.deployments, env.projects, requests, env.tasks)

	// Scenario 1: Normal first deployment.
	create1, err := deploySvc.Deploy(env.ctx, service.DeployInput{
		ProjectID: "project-1", ActorID: "user-1", IdempotencyKey: "m3-e2e-deploy-1", ImageTag: "v1",
	})
	if err != nil || create1 == nil || create1.Replay {
		t.Fatalf("create first deployment: result=%+v err=%v", create1, err)
	}
	first := create1.Deployment

	// Agent polls via HTTP.
	status, _, body := doHTTPPost(t, env, "/api/v1/agent/tasks/poll", "", env.tokens["node-1"])
	if status != http.StatusOK {
		t.Fatalf("poll first status=%d body=%s", status, body)
	}
	var poll struct {
		TaskID       string `json:"task_id"`
		DeploymentID string `json:"deployment_id"`
		LeaseToken   string `json:"lease_token"`
		Attempt      int    `json:"attempt"`
	}
	mustDecodeJSON(t, body, &poll)
	if poll.DeploymentID != first.ID || poll.Attempt != 1 || poll.LeaseToken == "" {
		t.Fatalf("poll payload unexpected: %+v", poll)
	}

	// Agent reports state transitions via HTTP and sends logs while lease is active.
	for i, st := range []string{"pulling", "starting", "healthcheck"} {
		status, body = postStateHTTP(t, env, first.ID, env.tokens["node-1"], map[string]any{
			"task_id": poll.TaskID, "lease_token": poll.LeaseToken, "state": st, "expected_version": i,
		})
		if status != http.StatusOK {
			t.Fatalf("state %s status=%d body=%s", st, status, body)
		}
	}

	// Agent sends logs via HTTP (and exact replay while lease still active).
	logPayload := map[string]any{
		"task_id": poll.TaskID, "lease_token": poll.LeaseToken,
		"entries": []map[string]any{{"sequence": 1, "level": "info", "message": "deploy started"}, {"sequence": 2, "level": "info", "message": "deploy healthy"}},
	}
	status, body = postLogsHTTP(t, env, first.ID, env.tokens["node-1"], logPayload)
	if status != http.StatusOK {
		t.Fatalf("log ingest status=%d body=%s", status, body)
	}
	status, body = postLogsHTTP(t, env, first.ID, env.tokens["node-1"], logPayload)
	if status != http.StatusOK {
		t.Fatalf("log replay status=%d body=%s", status, body)
	}

	// Final transition to active.
	status, body = postStateHTTP(t, env, first.ID, env.tokens["node-1"], map[string]any{
		"task_id": poll.TaskID, "lease_token": poll.LeaseToken, "state": "active", "expected_version": 3,
	})
	if status != http.StatusOK {
		t.Fatalf("state active status=%d body=%s", status, body)
	}

	// Admin reads detail/logs/history via HTTP.
	status, _, body = doGet(t, env.agentTaskHTTPEnv, "/api/v1/deployments/"+first.ID, env.adminToken)
	if status != http.StatusOK {
		t.Fatalf("detail status=%d body=%s", status, body)
	}
	var detail map[string]any
	mustDecodeJSON(t, body, &detail)
	if detail["state"] != "active" || detail["state_version"] != float64(4) || detail["node_id"] != "node-1" {
		t.Fatalf("detail mismatch: %+v", detail)
	}
	status, _, body = doGet(t, env.agentTaskHTTPEnv, "/api/v1/deployments/"+first.ID+"/logs", env.adminToken)
	if status != http.StatusOK {
		t.Fatalf("logs status=%d body=%s", status, body)
	}
	var logsPage map[string]any
	mustDecodeJSON(t, body, &logsPage)
	if entries, _ := logsPage["entries"].([]any); len(entries) != 2 {
		t.Fatalf("logs entries=%v", logsPage["entries"])
	}
	status, _, body = doGet(t, env.agentTaskHTTPEnv, "/api/v1/projects/project-1/deployments", env.adminToken)
	if status != http.StatusOK {
		t.Fatalf("history status=%d body=%s", status, body)
	}
	var history map[string]any
	mustDecodeJSON(t, body, &history)
	if entries, _ := history["entries"].([]any); len(entries) != 1 {
		t.Fatalf("history entries count unexpected: %+v", history["entries"])
	}

	// DB verification scenario 1.
	dep1 := mustFindDeployment(t, env.agentTaskTestEnv, first.ID)
	task1 := mustFindTask(t, env.agentTaskTestEnv, poll.TaskID)
	proj1 := mustFindProject(t, env.agentTaskTestEnv, "project-1")
	if dep1.State != deployment.StateActive || dep1.StateVersion != 4 {
		t.Fatalf("dep1 state/version=%s/%d", dep1.State, dep1.StateVersion)
	}
	if task1.Status != taskpkg.StatusCompleted || task1.LeaseToken.Valid {
		t.Fatalf("task1 not completed/cleared: %+v", task1)
	}
	if !proj1.ActiveDeploymentID.Valid || proj1.ActiveDeploymentID.String != first.ID {
		t.Fatalf("project active pointer=%+v want %s", proj1.ActiveDeploymentID, first.ID)
	}
	if events := mustListDeploymentEvents(t, env.agentTaskTestEnv, first.ID); len(events) != 4 {
		t.Fatalf("first deployment events=%d want 4", len(events))
	}

	// Scenario 2: Replacement deployment.
	create2, err := deploySvc.Deploy(env.ctx, service.DeployInput{
		ProjectID: "project-1", ActorID: "user-1", IdempotencyKey: "m3-e2e-deploy-2", ImageTag: "v2",
	})
	if err != nil || create2 == nil {
		t.Fatalf("create second deployment: result=%+v err=%v", create2, err)
	}
	second := create2.Deployment
	status, _, body = doHTTPPost(t, env, "/api/v1/agent/tasks/poll", "", env.tokens["node-1"])
	if status != http.StatusOK {
		t.Fatalf("poll second status=%d body=%s", status, body)
	}
	var poll2 struct {
		TaskID     string `json:"task_id"`
		LeaseToken string `json:"lease_token"`
	}
	mustDecodeJSON(t, body, &poll2)
	for i, st := range []string{"pulling", "starting", "healthcheck", "active"} {
		status, body = postStateHTTP(t, env, second.ID, env.tokens["node-1"], map[string]any{
			"task_id": poll2.TaskID, "lease_token": poll2.LeaseToken, "state": st, "expected_version": i,
		})
		if status != http.StatusOK {
			t.Fatalf("second state %s status=%d body=%s", st, status, body)
		}
	}
	dep1After := mustFindDeployment(t, env.agentTaskTestEnv, first.ID)
	dep2 := mustFindDeployment(t, env.agentTaskTestEnv, second.ID)
	proj2 := mustFindProject(t, env.agentTaskTestEnv, "project-1")
	if dep1After.State != deployment.StateRolledBack {
		t.Fatalf("old deployment state=%s want rolled_back", dep1After.State)
	}
	if dep2.State != deployment.StateActive {
		t.Fatalf("new deployment state=%s want active", dep2.State)
	}
	if !proj2.ActiveDeploymentID.Valid || proj2.ActiveDeploymentID.String != second.ID {
		t.Fatalf("active pointer after replacement=%+v want %s", proj2.ActiveDeploymentID, second.ID)
	}
	if mustFindTask(t, env.agentTaskTestEnv, poll2.TaskID).Status != taskpkg.StatusCompleted {
		t.Fatalf("second task not completed")
	}
	if len(mustListDeploymentEvents(t, env.agentTaskTestEnv, first.ID)) != 5 { // 4 original + rolled_back
		t.Fatalf("old deployment events=%d want 5", len(mustListDeploymentEvents(t, env.agentTaskTestEnv, first.ID)))
	}
	if len(mustListDeploymentEvents(t, env.agentTaskTestEnv, second.ID)) != 4 {
		t.Fatalf("new deployment events=%d want 4", len(mustListDeploymentEvents(t, env.agentTaskTestEnv, second.ID)))
	}

	// Scenario 3: Failed deployment keeps previous active.
	create3, err := deploySvc.Deploy(env.ctx, service.DeployInput{
		ProjectID: "project-1", ActorID: "user-1", IdempotencyKey: "m3-e2e-deploy-3", ImageTag: "v3-bad",
	})
	if err != nil || create3 == nil {
		t.Fatalf("create third deployment: %v", err)
	}
	third := create3.Deployment
	status, _, body = doHTTPPost(t, env, "/api/v1/agent/tasks/poll", "", env.tokens["node-1"])
	if status != http.StatusOK {
		t.Fatalf("poll third status=%d body=%s", status, body)
	}
	var poll3 struct {
		TaskID     string `json:"task_id"`
		LeaseToken string `json:"lease_token"`
	}
	mustDecodeJSON(t, body, &poll3)
	status, _ = postStateHTTP(t, env, third.ID, env.tokens["node-1"], map[string]any{
		"task_id": poll3.TaskID, "lease_token": poll3.LeaseToken, "state": "pulling", "expected_version": 0,
	})
	if status != http.StatusOK {
		t.Fatalf("third pulling status=%d", status)
	}
	status, _ = postStateHTTP(t, env, third.ID, env.tokens["node-1"], map[string]any{
		"task_id": poll3.TaskID, "lease_token": poll3.LeaseToken, "state": "failed", "expected_version": 1, "error_message": "boom",
	})
	if status != http.StatusOK {
		t.Fatalf("third failed status=%d", status)
	}
	dep3 := mustFindDeployment(t, env.agentTaskTestEnv, third.ID)
	if dep3.State != deployment.StateFailed || !dep3.ErrorMessage.Valid || dep3.ErrorMessage.String != "boom" {
		t.Fatalf("dep3 mismatch: %+v", dep3)
	}
	if mustFindTask(t, env.agentTaskTestEnv, poll3.TaskID).Status != taskpkg.StatusFailed {
		t.Fatalf("third task not failed")
	}
	proj3 := mustFindProject(t, env.agentTaskTestEnv, "project-1")
	if proj3.ActiveDeploymentID.String != second.ID {
		t.Fatalf("active pointer changed after failed deploy: %+v", proj3.ActiveDeploymentID)
	}

	// Scenario 4: Rollback Option B (rollback to first deployment).
	rb, err := deploySvc.Rollback(env.ctx, service.RollbackInput{
		ProjectID: "project-1", ActorID: "user-1", IdempotencyKey: "m3-e2e-rollback-1", TargetDeploymentID: first.ID,
	})
	if err != nil || rb == nil {
		t.Fatalf("create rollback: %v", err)
	}
	rollbackDep := rb.Deployment
	status, _, body = doHTTPPost(t, env, "/api/v1/agent/tasks/poll", "", env.tokens["node-1"])
	if status != http.StatusOK {
		t.Fatalf("poll rollback status=%d body=%s", status, body)
	}
	var pollRB struct {
		TaskID       string `json:"task_id"`
		LeaseToken   string `json:"lease_token"`
		DeploymentID string `json:"deployment_id"`
	}
	mustDecodeJSON(t, body, &pollRB)
	if pollRB.TaskID == "" || pollRB.LeaseToken == "" || pollRB.DeploymentID != rollbackDep.ID {
		t.Fatalf("rollback poll payload unexpected: %+v rollbackDep=%s body=%s", pollRB, rollbackDep.ID, string(body))
	}
	for i, st := range []string{"pulling", "starting", "healthcheck", "active"} {
		status, body = postStateHTTP(t, env, rollbackDep.ID, env.tokens["node-1"], map[string]any{
			"task_id": pollRB.TaskID, "lease_token": pollRB.LeaseToken, "state": st, "expected_version": i,
		})
		if status != http.StatusOK {
			t.Fatalf("rollback state %s status=%d body=%s", st, status, body)
		}
	}
	sourceAfterRB := mustFindDeployment(t, env.agentTaskTestEnv, second.ID)
	targetAfterRB := mustFindDeployment(t, env.agentTaskTestEnv, first.ID)
	rollbackAfter := mustFindDeployment(t, env.agentTaskTestEnv, rollbackDep.ID)
	projAfterRB := mustFindProject(t, env.agentTaskTestEnv, "project-1")
	if sourceAfterRB.State != deployment.StateRolledBack {
		t.Fatalf("rollback source state=%s want rolled_back", sourceAfterRB.State)
	}
	if targetAfterRB.State != deployment.StateRolledBack {
		// target (first) was already rolled_back when replaced by second; rollback Option B does not change target.
		t.Fatalf("rollback target state=%s want rolled_back(historical unchanged)", targetAfterRB.State)
	}
	if rollbackAfter.State != deployment.StateActive {
		t.Fatalf("rollback deployment state=%s want active", rollbackAfter.State)
	}
	if projAfterRB.ActiveDeploymentID.String != rollbackDep.ID {
		t.Fatalf("active pointer after rollback=%+v want %s", projAfterRB.ActiveDeploymentID, rollbackDep.ID)
	}

	// Scenario 5: Retry/replay.
	replayCreate, err := deploySvc.Deploy(env.ctx, service.DeployInput{
		ProjectID: "project-1", ActorID: "user-1", IdempotencyKey: "m3-e2e-deploy-1", ImageTag: "v1",
	})
	if err != nil || replayCreate == nil || !replayCreate.Replay || replayCreate.Deployment.ID != first.ID {
		t.Fatalf("idempotent create replay mismatch: %+v err=%v", replayCreate, err)
	}
	var count int
	if err := env.db.QueryRowContext(env.ctx, `SELECT COUNT(*) FROM deployments WHERE project_id = ?`, "project-1").Scan(&count); err != nil {
		t.Fatalf("count deployments: %v", err)
	}
	if count != 4 {
		t.Fatalf("deployment count after replay create=%d want 4", count)
	}
	// Terminal state replay for first deployment (after lease cleared by completion).
	status, body = postStateHTTP(t, env, first.ID, env.tokens["node-1"], map[string]any{
		"task_id": poll.TaskID, "lease_token": poll.LeaseToken, "state": "active", "expected_version": 3,
	})
	if status != http.StatusOK {
		t.Fatalf("terminal replay status=%d body=%s", status, body)
	}
	var logsPage2 map[string]any
	status, _, body = doGet(t, env.agentTaskHTTPEnv, "/api/v1/deployments/"+first.ID+"/logs", env.adminToken)
	if status != http.StatusOK {
		t.Fatalf("logs after replay status=%d", status)
	}
	mustDecodeJSON(t, body, &logsPage2)
	if entries, _ := logsPage2["entries"].([]any); len(entries) != 2 {
		t.Fatalf("log entries duplicated after replay: %v", logsPage2["entries"])
	}
	if len(mustListDeploymentEvents(t, env.agentTaskTestEnv, first.ID)) != 5 {
		t.Fatalf("first deployment events duplicated after replay")
	}

	// Scenario 6: Unauthorized/stale agent.
	status, body = postStateHTTP(t, env, rollbackDep.ID, env.tokens["node-2"], map[string]any{
		"task_id": pollRB.TaskID, "lease_token": pollRB.LeaseToken, "state": "failed", "expected_version": 4, "error_message": "should not apply",
	})
	if status != http.StatusConflict && status != http.StatusUnauthorized && status != http.StatusNotFound {
		t.Fatalf("wrong-node state status=%d body=%s", status, body)
	}
	rollbackStillActive := mustFindDeployment(t, env.agentTaskTestEnv, rollbackDep.ID)
	if rollbackStillActive.State != deployment.StateActive {
		t.Fatalf("rollback state mutated by wrong node: %+v", rollbackStillActive)
	}
	status, body = postLogsHTTP(t, env, first.ID, "invalid-token", map[string]any{
		"task_id": poll.TaskID, "lease_token": poll.LeaseToken,
		"entries": []map[string]any{{"sequence": 3, "level": "info", "message": "nope"}},
	})
	if status != http.StatusUnauthorized {
		t.Fatalf("invalid token log status=%d body=%s", status, body)
	}
	status, _, body = doGet(t, env.agentTaskHTTPEnv, "/api/v1/deployments/"+first.ID+"/logs", env.adminToken)
	mustDecodeJSON(t, body, &logsPage2)
	if entries, _ := logsPage2["entries"].([]any); len(entries) != 2 {
		t.Fatalf("logs mutated by unauthorized request: %v", logsPage2["entries"])
	}
}
