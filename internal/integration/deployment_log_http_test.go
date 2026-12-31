package integration_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"dockshift/internal/deployment"
	"dockshift/internal/repository"
	"dockshift/internal/router"
	"dockshift/internal/security"
	"dockshift/internal/service"
)

// ---- HTTP test environment ---- //

// deploymentLogHTTPEnv wraps agentTaskHTTPEnv and adds a pre-issued admin
// Bearer token for the admin read endpoints.
type deploymentLogHTTPEnv struct {
	*agentTaskHTTPEnv
	logService *service.DeploymentLogService
	adminToken string
}

// setupDeploymentLogHTTPServer sets up a full HTTP test server with all
// Phase 3.7 services wired. It creates a one-shot admin user and issues a
// Bearer token so admin read endpoints can be called without a separate
// login flow.
func setupDeploymentLogHTTPServer(t *testing.T) *deploymentLogHTTPEnv {
	t.Helper()

	base := newAgentTaskTestEnv(t)

	logRepo := repository.NewDeploymentLogRepository(base.db)
	logService := service.NewDeploymentLogService(
		logRepo,
		base.tasks,
		base.deployments,
		base.projects,
		service.WithDeploymentLogClock(base.clock.Now),
	)

	// Provision agent tokens.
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
		if _, err := base.db.ExecContext(
			base.ctx,
			`UPDATE nodes SET agent_token_hash = ? WHERE id = ?`,
			hash, nodeID,
		); err != nil {
			t.Fatalf("set node %s token hash: %v", nodeID, err)
		}
		tokens[nodeID] = raw
	}

	nodes := service.NewNodeService(repository.NewNodeRepository(base.db))
	tokenMgr := security.NewTokenManager(24 * time.Hour)

	ph, err := security.HashPassword("test-password")
	if err != nil {
		t.Fatalf("hash password: %v", err)
	}
	adminUser := repository.User{
		ID:           "user-admin-log",
		Email:        "admin-log@test.local",
		PasswordHash: ph,
		Role:         "admin",
	}
	userRepo := repository.NewUserRepository(base.db)
	userService := service.NewUserService(userRepo)
	if err := userService.Create(base.ctx, adminUser); err != nil {
		t.Fatalf("create admin user: %v", err)
	}

	adminToken, err := tokenMgr.Issue(adminUser.ID)
	if err != nil {
		t.Fatalf("issue admin token: %v", err)
	}

	srv := httptest.NewServer(router.NewWithObservability(
		userService,
		tokenMgr,
		nil,
		nodes,
		base.taskService,
		base.stateService,
		logService,
	))
	t.Cleanup(srv.Close)

	httpEnv := &agentTaskHTTPEnv{
		agentTaskTestEnv: base,
		server:           srv,
		tokens:           tokens,
	}

	return &deploymentLogHTTPEnv{
		agentTaskHTTPEnv: httpEnv,
		logService:       logService,
		adminToken:       adminToken,
	}
}

// ---- HTTP helpers ---- //

func doGet(
	t *testing.T,
	env *agentTaskHTTPEnv,
	path string,
	bearerToken string,
) (int, http.Header, []byte) {
	t.Helper()

	req, err := http.NewRequest(
		http.MethodGet,
		env.server.URL+path,
		nil,
	)
	if err != nil {
		t.Fatalf("create GET request %s: %v", path, err)
	}

	if bearerToken != "" {
		req.Header.Set("Authorization", "Bearer "+bearerToken)
	}

	resp, err := env.server.Client().Do(req)
	if err != nil {
		t.Fatalf("perform GET %s: %v", path, err)
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response body: %v", err)
	}

	return resp.StatusCode, resp.Header.Clone(), data
}

func postLogs(
	t *testing.T,
	env *agentTaskHTTPEnv,
	deploymentID string,
	agentToken string,
	body string,
) (int, http.Header, []byte) {
	t.Helper()

	return env.doPost(
		t,
		"/api/v1/agent/deployments/"+deploymentID+"/logs",
		body,
		agentToken,
	)
}

func marshalLogBody(t *testing.T, payload map[string]any) string {
	t.Helper()

	data, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal log body: %v", err)
	}

	return string(data)
}

// logBodyForLease builds a valid ingest body for the given lease and entries.
func logBodyForLease(
	t *testing.T,
	lease httpLeasedTask,
	entries []map[string]any,
) string {
	t.Helper()

	return marshalLogBody(t, map[string]any{
		"task_id":     lease.TaskID,
		"lease_token": lease.LeaseToken,
		"entries":     entries,
	})
}

// ---- Agent log ingestion tests ---- //

func TestLogIngestHTTPAuthAndValidation(t *testing.T) {
	env := setupDeploymentLogHTTPServer(t)

	lease := createHTTPLeasedTask(
		t,
		env.agentTaskHTTPEnv,
		"task-log-auth",
		"deploy-log-auth",
		"project-1",
		"node-1",
	)

	validBody := logBodyForLease(t, lease, []map[string]any{
		{"sequence": 1, "level": "info", "message": "hello"},
	})

	assertNoSecret := func(body []byte) {
		t.Helper()

		for _, secret := range []string{
			lease.LeaseToken,
			env.tokens["node-1"],
			env.tokens["node-2"],
		} {
			if secret != "" && strings.Contains(string(body), secret) {
				t.Errorf("response leaked credential: %q", secret)
			}
		}
	}

	// Missing agent token.
	status, _, body := postLogs(t, env.agentTaskHTTPEnv, lease.DeploymentID, "", validBody)
	if status != http.StatusUnauthorized {
		t.Errorf("missing token status = %d, want 401; body=%s", status, body)
	}

	// Invalid agent token.
	status, _, body = postLogs(t, env.agentTaskHTTPEnv, lease.DeploymentID, "invalid-token", validBody)
	if status != http.StatusUnauthorized {
		t.Errorf("invalid token status = %d, want 401; body=%s", status, body)
	}

	// Wrong node — task belongs to node-1.
	status, _, body = postLogs(t, env.agentTaskHTTPEnv, lease.DeploymentID, env.tokens["node-2"], validBody)
	if status != http.StatusConflict {
		t.Errorf("wrong node status = %d, want 409; body=%s", status, body)
	}
	assertNoSecret(body)

	errorCases := []struct {
		name       string
		body       string
		wantStatus int
	}{
		{
			name:       "malformed JSON",
			body:       "{",
			wantStatus: http.StatusBadRequest,
		},
		{
			name: "unknown field",
			body: marshalLogBody(t, map[string]any{
				"task_id": lease.TaskID, "lease_token": lease.LeaseToken,
				"entries": []map[string]any{{"sequence": 1, "level": "info", "message": "x"}},
				"extra":   true,
			}),
			wantStatus: http.StatusBadRequest,
		},
		{
			name: "missing task_id",
			body: marshalLogBody(t, map[string]any{
				"lease_token": lease.LeaseToken,
				"entries":     []map[string]any{{"sequence": 1, "level": "info", "message": "x"}},
			}),
			wantStatus: http.StatusBadRequest,
		},
		{
			name: "missing lease_token",
			body: marshalLogBody(t, map[string]any{
				"task_id": lease.TaskID,
				"entries": []map[string]any{{"sequence": 1, "level": "info", "message": "x"}},
			}),
			wantStatus: http.StatusBadRequest,
		},
		{
			name: "empty entries",
			body: marshalLogBody(t, map[string]any{
				"task_id": lease.TaskID, "lease_token": lease.LeaseToken,
				"entries": []map[string]any{},
			}),
			wantStatus: http.StatusBadRequest,
		},
		{
			name: "sequence zero",
			body: marshalLogBody(t, map[string]any{
				"task_id": lease.TaskID, "lease_token": lease.LeaseToken,
				"entries": []map[string]any{{"sequence": 0, "level": "info", "message": "x"}},
			}),
			wantStatus: http.StatusBadRequest,
		},
		{
			name: "sequence negative",
			body: marshalLogBody(t, map[string]any{
				"task_id": lease.TaskID, "lease_token": lease.LeaseToken,
				"entries": []map[string]any{{"sequence": -1, "level": "info", "message": "x"}},
			}),
			wantStatus: http.StatusBadRequest,
		},
		{
			name: "unknown level",
			body: marshalLogBody(t, map[string]any{
				"task_id": lease.TaskID, "lease_token": lease.LeaseToken,
				"entries": []map[string]any{{"sequence": 1, "level": "trace", "message": "x"}},
			}),
			wantStatus: http.StatusBadRequest,
		},
		{
			name: "empty message",
			body: marshalLogBody(t, map[string]any{
				"task_id": lease.TaskID, "lease_token": lease.LeaseToken,
				"entries": []map[string]any{{"sequence": 1, "level": "info", "message": ""}},
			}),
			wantStatus: http.StatusBadRequest,
		},
		{
			name: "message too large",
			body: marshalLogBody(t, map[string]any{
				"task_id": lease.TaskID, "lease_token": lease.LeaseToken,
				"entries": []map[string]any{{"sequence": 1, "level": "info", "message": strings.Repeat("x", 4097)}},
			}),
			wantStatus: http.StatusBadRequest,
		},
		{
			name: "control character in message",
			body: marshalLogBody(t, map[string]any{
				"task_id": lease.TaskID, "lease_token": lease.LeaseToken,
				"entries": []map[string]any{{"sequence": 1, "level": "info", "message": "bad\nmessage"}},
			}),
			wantStatus: http.StatusBadRequest,
		},
		{
			name: "duplicate sequence in batch",
			body: marshalLogBody(t, map[string]any{
				"task_id": lease.TaskID, "lease_token": lease.LeaseToken,
				"entries": []map[string]any{
					{"sequence": 1, "level": "info", "message": "a"},
					{"sequence": 1, "level": "info", "message": "b"},
				},
			}),
			wantStatus: http.StatusBadRequest,
		},
		{
			name: "wrong task id",
			body: marshalLogBody(t, map[string]any{
				"task_id": "wrong-task", "lease_token": lease.LeaseToken,
				"entries": []map[string]any{{"sequence": 1, "level": "info", "message": "x"}},
			}),
			wantStatus: http.StatusConflict,
		},
		{
			name: "wrong lease token",
			body: marshalLogBody(t, map[string]any{
				"task_id": lease.TaskID, "lease_token": strings.Repeat("a", 64),
				"entries": []map[string]any{{"sequence": 1, "level": "info", "message": "x"}},
			}),
			wantStatus: http.StatusConflict,
		},
	}

	for _, tc := range errorCases {
		t.Run(tc.name, func(t *testing.T) {
			status, _, body := postLogs(
				t,
				env.agentTaskHTTPEnv,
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
			assertNoSecret(body)
		})
	}

	// Valid request must succeed.
	status, headers, body := postLogs(
		t,
		env.agentTaskHTTPEnv,
		lease.DeploymentID,
		env.tokens["node-1"],
		validBody,
	)
	if status != http.StatusOK {
		t.Fatalf("valid ingest status = %d; body=%s", status, body)
	}
	if !strings.Contains(headers.Get("Content-Type"), "application/json") {
		t.Errorf("Content-Type = %q", headers.Get("Content-Type"))
	}
	if headers.Get("Cache-Control") != "no-store" {
		t.Errorf("Cache-Control = %q", headers.Get("Cache-Control"))
	}
	assertNoSecret(body)

	var resp map[string]any
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp["deployment_id"] != lease.DeploymentID {
		t.Errorf("deployment_id = %v, want %s", resp["deployment_id"], lease.DeploymentID)
	}
	if resp["accepted"] != float64(1) {
		t.Errorf("accepted = %v, want 1", resp["accepted"])
	}
}

func TestLogIngestHTTPValidSingleEntry(t *testing.T) {
	env := setupDeploymentLogHTTPServer(t)

	lease := createHTTPLeasedTask(
		t,
		env.agentTaskHTTPEnv,
		"task-single-entry",
		"deploy-single-entry",
		"project-1",
		"node-1",
	)

	status, _, body := postLogs(
		t,
		env.agentTaskHTTPEnv,
		lease.DeploymentID,
		env.tokens["node-1"],
		logBodyForLease(t, lease, []map[string]any{
			{"sequence": 1, "level": "info", "message": "pulling image"},
		}),
	)
	if status != http.StatusOK {
		t.Fatalf("single entry status = %d; body=%s", status, body)
	}

	page, err := env.logService.GetLogs(env.ctx, lease.DeploymentID, 0, 10)
	if err != nil {
		t.Fatalf("get logs: %v", err)
	}
	if len(page.Entries) != 1 {
		t.Fatalf("log count = %d, want 1", len(page.Entries))
	}
	if page.Entries[0].Sequence != 1 || page.Entries[0].Level != "info" || page.Entries[0].Message != "pulling image" {
		t.Errorf("log entry mismatch: %+v", page.Entries[0])
	}
}

func TestLogIngestHTTPValidBatch(t *testing.T) {
	env := setupDeploymentLogHTTPServer(t)

	lease := createHTTPLeasedTask(
		t,
		env.agentTaskHTTPEnv,
		"task-batch-entries",
		"deploy-batch-entries",
		"project-1",
		"node-1",
	)

	entries := make([]map[string]any, 5)
	for i := range entries {
		entries[i] = map[string]any{
			"sequence": i + 1,
			"level":    "info",
			"message":  fmt.Sprintf("step %d", i+1),
		}
	}

	status, _, body := postLogs(
		t,
		env.agentTaskHTTPEnv,
		lease.DeploymentID,
		env.tokens["node-1"],
		logBodyForLease(t, lease, entries),
	)
	if status != http.StatusOK {
		t.Fatalf("batch status = %d; body=%s", status, body)
	}

	var resp map[string]any
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp["accepted"] != float64(5) {
		t.Errorf("accepted = %v, want 5", resp["accepted"])
	}

	page, err := env.logService.GetLogs(env.ctx, lease.DeploymentID, 0, 20)
	if err != nil {
		t.Fatalf("get logs: %v", err)
	}
	if len(page.Entries) != 5 {
		t.Fatalf("log count = %d, want 5", len(page.Entries))
	}
	for i, e := range page.Entries {
		if e.Sequence != int64(i+1) {
			t.Errorf("entry[%d].sequence = %d, want %d", i, e.Sequence, i+1)
		}
	}
}

func TestLogIngestHTTPExactRetry(t *testing.T) {
	env := setupDeploymentLogHTTPServer(t)

	lease := createHTTPLeasedTask(
		t,
		env.agentTaskHTTPEnv,
		"task-retry-exact",
		"deploy-retry-exact",
		"project-1",
		"node-1",
	)

	body := logBodyForLease(t, lease, []map[string]any{
		{"sequence": 1, "level": "info", "message": "step 1"},
	})

	status, _, resp := postLogs(t, env.agentTaskHTTPEnv, lease.DeploymentID, env.tokens["node-1"], body)
	if status != http.StatusOK {
		t.Fatalf("first submission status = %d; body=%s", status, resp)
	}

	// Exact replay — must succeed.
	status, _, resp2 := postLogs(t, env.agentTaskHTTPEnv, lease.DeploymentID, env.tokens["node-1"], body)
	if status != http.StatusOK {
		t.Fatalf("replay status = %d; body=%s", status, resp2)
	}

	// Only 1 entry must exist.
	page, err := env.logService.GetLogs(env.ctx, lease.DeploymentID, 0, 10)
	if err != nil {
		t.Fatalf("get logs: %v", err)
	}
	if len(page.Entries) != 1 {
		t.Errorf("log count after retry = %d, want 1", len(page.Entries))
	}
}

func TestLogIngestHTTPConflictingDuplicate(t *testing.T) {
	env := setupDeploymentLogHTTPServer(t)

	lease := createHTTPLeasedTask(
		t,
		env.agentTaskHTTPEnv,
		"task-dup-conflict",
		"deploy-dup-conflict",
		"project-1",
		"node-1",
	)

	status, _, resp := postLogs(
		t,
		env.agentTaskHTTPEnv,
		lease.DeploymentID,
		env.tokens["node-1"],
		logBodyForLease(t, lease, []map[string]any{
			{"sequence": 1, "level": "info", "message": "original"},
		}),
	)
	if status != http.StatusOK {
		t.Fatalf("first insertion status = %d; body=%s", status, resp)
	}

	// Same sequence, different content.
	status, _, resp = postLogs(
		t,
		env.agentTaskHTTPEnv,
		lease.DeploymentID,
		env.tokens["node-1"],
		logBodyForLease(t, lease, []map[string]any{
			{"sequence": 1, "level": "warn", "message": "different"},
		}),
	)
	if status != http.StatusConflict {
		t.Errorf("conflict status = %d, want 409; body=%s", status, resp)
	}

	page, err := env.logService.GetLogs(env.ctx, lease.DeploymentID, 0, 10)
	if err != nil {
		t.Fatalf("get logs: %v", err)
	}
	if len(page.Entries) != 1 || page.Entries[0].Message != "original" {
		t.Errorf("unexpected entries after conflict: %+v", page.Entries)
	}
}

// TestLogIngestHTTPConcurrentDuplicateRetry submits the same entry
// concurrently from many goroutines and verifies that all requests return
// 200 and exactly one row is persisted.
func TestLogIngestHTTPConcurrentDuplicateRetry(t *testing.T) {
	env := setupDeploymentLogHTTPServer(t)

	lease := createHTTPLeasedTask(
		t,
		env.agentTaskHTTPEnv,
		"task-concurrent-dup",
		"deploy-concurrent-dup",
		"project-1",
		"node-1",
	)

	body := logBodyForLease(t, lease, []map[string]any{
		{"sequence": 1, "level": "info", "message": "concurrent identical"},
	})

	const goroutines = 10

	var wg sync.WaitGroup
	results := make([]int32, goroutines)

	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			status, _, _ := postLogs(
				t,
				env.agentTaskHTTPEnv,
				lease.DeploymentID,
				env.tokens["node-1"],
				body,
			)
			atomic.StoreInt32(&results[idx], int32(status))
		}(i)
	}

	wg.Wait()

	for i, s := range results {
		if s != http.StatusOK {
			t.Errorf("concurrent request %d status = %d, want 200", i, s)
		}
	}

	page, err := env.logService.GetLogs(env.ctx, lease.DeploymentID, 0, 20)
	if err != nil {
		t.Fatalf("get logs: %v", err)
	}
	if len(page.Entries) != 1 {
		t.Errorf("entries after concurrent duplicates = %d, want 1", len(page.Entries))
	}
}

// TestLogIngestHTTPConcurrentConflictingSubmissions submits different
// messages for sequence 1 concurrently. With a single-writer SQLite
// connection, exactly one write wins and all others return 409.
func TestLogIngestHTTPConcurrentConflictingSubmissions(t *testing.T) {
	env := setupDeploymentLogHTTPServer(t)

	lease := createHTTPLeasedTask(
		t,
		env.agentTaskHTTPEnv,
		"task-concurrent-conflict",
		"deploy-concurrent-conflict",
		"project-1",
		"node-1",
	)

	const goroutines = 10

	var wg sync.WaitGroup
	results := make([]int32, goroutines)

	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			body := logBodyForLease(t, lease, []map[string]any{
				{
					"sequence": 1,
					"level":    "info",
					"message":  fmt.Sprintf("goroutine-%d", idx),
				},
			})
			status, _, _ := postLogs(
				t,
				env.agentTaskHTTPEnv,
				lease.DeploymentID,
				env.tokens["node-1"],
				body,
			)
			atomic.StoreInt32(&results[idx], int32(status))
		}(i)
	}

	wg.Wait()

	okCount := 0
	conflictCount := 0

	for _, s := range results {
		switch s {
		case http.StatusOK:
			okCount++
		case http.StatusConflict:
			conflictCount++
		}
	}

	if okCount != 1 {
		t.Errorf("ok count = %d, want 1 (exactly one write wins)", okCount)
	}
	if conflictCount != goroutines-1 {
		t.Errorf("conflict count = %d, want %d", conflictCount, goroutines-1)
	}

	page, err := env.logService.GetLogs(env.ctx, lease.DeploymentID, 0, 10)
	if err != nil {
		t.Fatalf("get logs: %v", err)
	}
	if len(page.Entries) != 1 {
		t.Errorf("entries after concurrent conflict = %d, want 1", len(page.Entries))
	}
}

// TestLogIngestHTTPStressRepeatedConcurrent exercises repeated concurrent
// identical submissions to verify no duplicate rows accumulate over time.
func TestLogIngestHTTPStressRepeatedConcurrent(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping stress test in short mode")
	}

	env := setupDeploymentLogHTTPServer(t)

	lease := createHTTPLeasedTask(
		t,
		env.agentTaskHTTPEnv,
		"task-stress",
		"deploy-stress",
		"project-1",
		"node-1",
	)

	const (
		sequences  = 20
		goroutines = 5
		repeats    = 3
	)

	for round := 0; round < repeats; round++ {
		var wg sync.WaitGroup

		for g := 0; g < goroutines; g++ {
			wg.Add(1)
			go func() {
				defer wg.Done()

				entries := make([]map[string]any, sequences)
				for i := range entries {
					entries[i] = map[string]any{
						"sequence": i + 1,
						"level":    "info",
						"message":  fmt.Sprintf("round %d seq %d", round, i+1),
					}
				}

				status, _, _ := postLogs(
					t,
					env.agentTaskHTTPEnv,
					lease.DeploymentID,
					env.tokens["node-1"],
					logBodyForLease(t, lease, entries),
				)
				// 200 (write or exact replay) or 409 (conflict from prior
				// round which stored different message text) are both acceptable
				// in a stress context. The important invariant is verified below.
				_ = status
			}()
		}

		wg.Wait()
	}

	page, err := env.logService.GetLogs(env.ctx, lease.DeploymentID, 0, 300)
	if err != nil {
		t.Fatalf("get logs: %v", err)
	}

	// No duplicate sequences.
	seen := make(map[int64]struct{}, len(page.Entries))
	for _, e := range page.Entries {
		if _, dup := seen[e.Sequence]; dup {
			t.Errorf("duplicate sequence %d in stored logs", e.Sequence)
		}
		seen[e.Sequence] = struct{}{}
	}

	// Sequences are contiguous starting from 1.
	for i, e := range page.Entries {
		if e.Sequence != int64(i+1) {
			t.Errorf("entry[%d].sequence = %d, want %d (gap detected)", i, e.Sequence, i+1)
		}
	}
}

func TestLogIngestHTTPMixedExistingAndNewEntries(t *testing.T) {
	env := setupDeploymentLogHTTPServer(t)

	lease := createHTTPLeasedTask(
		t,
		env.agentTaskHTTPEnv,
		"task-mixed-entries",
		"deploy-mixed-entries",
		"project-1",
		"node-1",
	)

	// Insert sequences 1-2.
	status, _, _ := postLogs(
		t,
		env.agentTaskHTTPEnv,
		lease.DeploymentID,
		env.tokens["node-1"],
		logBodyForLease(t, lease, []map[string]any{
			{"sequence": 1, "level": "info", "message": "first"},
			{"sequence": 2, "level": "info", "message": "second"},
		}),
	)
	if status != http.StatusOK {
		t.Fatalf("first insert status = %d", status)
	}

	// Batch with sequences 1-2 (exact replay) and sequences 3-4 (new).
	status, _, body := postLogs(
		t,
		env.agentTaskHTTPEnv,
		lease.DeploymentID,
		env.tokens["node-1"],
		logBodyForLease(t, lease, []map[string]any{
			{"sequence": 1, "level": "info", "message": "first"},
			{"sequence": 2, "level": "info", "message": "second"},
			{"sequence": 3, "level": "info", "message": "third"},
			{"sequence": 4, "level": "info", "message": "fourth"},
		}),
	)
	if status != http.StatusOK {
		t.Fatalf("mixed batch status = %d; body=%s", status, body)
	}

	page, err := env.logService.GetLogs(env.ctx, lease.DeploymentID, 0, 10)
	if err != nil {
		t.Fatalf("get logs: %v", err)
	}
	if len(page.Entries) != 4 {
		t.Errorf("entries after mixed batch = %d, want 4", len(page.Entries))
	}
}

func TestLogIngestHTTPInvalidBatchFullyRejected(t *testing.T) {
	env := setupDeploymentLogHTTPServer(t)

	lease := createHTTPLeasedTask(
		t,
		env.agentTaskHTTPEnv,
		"task-invalid-batch",
		"deploy-invalid-batch",
		"project-1",
		"node-1",
	)

	// Valid entry + invalid entry — entire batch rejected.
	status, _, body := postLogs(
		t,
		env.agentTaskHTTPEnv,
		lease.DeploymentID,
		env.tokens["node-1"],
		logBodyForLease(t, lease, []map[string]any{
			{"sequence": 1, "level": "info", "message": "valid"},
			{"sequence": 2, "level": "unknown-level", "message": "invalid"},
		}),
	)
	if status != http.StatusBadRequest {
		t.Errorf("invalid batch status = %d, want 400; body=%s", status, body)
	}

	page, err := env.logService.GetLogs(env.ctx, lease.DeploymentID, 0, 10)
	if err != nil {
		t.Fatalf("get logs: %v", err)
	}
	if len(page.Entries) != 0 {
		t.Errorf("entries after invalid batch = %d, want 0", len(page.Entries))
	}
}

func TestLogIngestHTTPWrongNode(t *testing.T) {
	env := setupDeploymentLogHTTPServer(t)

	lease := createHTTPLeasedTask(
		t,
		env.agentTaskHTTPEnv,
		"task-wrong-node-log",
		"deploy-wrong-node-log",
		"project-1",
		"node-1",
	)

	status, _, body := postLogs(
		t,
		env.agentTaskHTTPEnv,
		lease.DeploymentID,
		env.tokens["node-2"],
		logBodyForLease(t, lease, []map[string]any{
			{"sequence": 1, "level": "info", "message": "wrong node"},
		}),
	)
	if status != http.StatusConflict {
		t.Errorf("wrong node status = %d, want 409; body=%s", status, body)
	}
}

func TestLogIngestHTTPWrongTask(t *testing.T) {
	env := setupDeploymentLogHTTPServer(t)

	lease := createHTTPLeasedTask(
		t,
		env.agentTaskHTTPEnv,
		"task-wrong-task-log",
		"deploy-wrong-task-log",
		"project-1",
		"node-1",
	)

	status, _, body := postLogs(
		t,
		env.agentTaskHTTPEnv,
		lease.DeploymentID,
		env.tokens["node-1"],
		marshalLogBody(t, map[string]any{
			"task_id":     "no-such-task",
			"lease_token": lease.LeaseToken,
			"entries":     []map[string]any{{"sequence": 1, "level": "info", "message": "x"}},
		}),
	)
	if status != http.StatusConflict {
		t.Errorf("wrong task status = %d, want 409; body=%s", status, body)
	}
}

func TestLogIngestHTTPWrongDeployment(t *testing.T) {
	env := setupDeploymentLogHTTPServer(t)

	lease := createHTTPLeasedTask(
		t,
		env.agentTaskHTTPEnv,
		"task-wrong-deploy-log",
		"deploy-correct-log",
		"project-1",
		"node-1",
	)

	// Create a second deployment in a different project (project-2 → node-2)
	// to avoid the in-progress constraint on project-1.
	createTestDeployment(t, env.deployments, repository.Deployment{
		ID:        "deploy-wrong-target-log",
		ProjectID: "project-2",
		ImageTag:  "v1",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateQueued,
	})

	status, _, body := postLogs(
		t,
		env.agentTaskHTTPEnv,
		"deploy-wrong-target-log",
		env.tokens["node-1"],
		logBodyForLease(t, lease, []map[string]any{
			{"sequence": 1, "level": "info", "message": "wrong deploy"},
		}),
	)
	if status != http.StatusConflict {
		t.Errorf("wrong deployment status = %d, want 409; body=%s", status, body)
	}
}

func TestLogIngestHTTPWrongLeaseToken(t *testing.T) {
	env := setupDeploymentLogHTTPServer(t)

	lease := createHTTPLeasedTask(
		t,
		env.agentTaskHTTPEnv,
		"task-wrong-lease",
		"deploy-wrong-lease",
		"project-1",
		"node-1",
	)

	status, _, body := postLogs(
		t,
		env.agentTaskHTTPEnv,
		lease.DeploymentID,
		env.tokens["node-1"],
		marshalLogBody(t, map[string]any{
			"task_id":     lease.TaskID,
			"lease_token": strings.Repeat("b", 64),
			"entries":     []map[string]any{{"sequence": 1, "level": "info", "message": "x"}},
		}),
	)
	if status != http.StatusConflict {
		t.Errorf("wrong lease token status = %d, want 409; body=%s", status, body)
	}
}

func TestLogIngestHTTPExpiredLease(t *testing.T) {
	env := setupDeploymentLogHTTPServer(t)

	lease := createHTTPLeasedTask(
		t,
		env.agentTaskHTTPEnv,
		"task-expired-lease-log",
		"deploy-expired-lease-log",
		"project-1",
		"node-1",
	)

	env.clock.Advance(3 * time.Minute)

	status, _, body := postLogs(
		t,
		env.agentTaskHTTPEnv,
		lease.DeploymentID,
		env.tokens["node-1"],
		logBodyForLease(t, lease, []map[string]any{
			{"sequence": 1, "level": "info", "message": "too late"},
		}),
	)
	if status != http.StatusConflict {
		t.Errorf("expired lease status = %d, want 409; body=%s", status, body)
	}

	page, err := env.logService.GetLogs(env.ctx, lease.DeploymentID, 0, 10)
	if err != nil {
		t.Fatalf("get logs: %v", err)
	}
	if len(page.Entries) != 0 {
		t.Errorf("entries after expired lease = %d, want 0", len(page.Entries))
	}
}

func TestLogIngestHTTPRequestSizeLimit(t *testing.T) {
	env := setupDeploymentLogHTTPServer(t)

	lease := createHTTPLeasedTask(
		t,
		env.agentTaskHTTPEnv,
		"task-size-limit-log",
		"deploy-size-limit-log",
		"project-1",
		"node-1",
	)

	status, _, body := postLogs(
		t,
		env.agentTaskHTTPEnv,
		lease.DeploymentID,
		env.tokens["node-1"],
		logBodyForLease(t, lease, []map[string]any{
			{"sequence": 1, "level": "info", "message": strings.Repeat("x", 4097)},
		}),
	)
	if status != http.StatusBadRequest {
		t.Errorf("oversized message status = %d, want 400; body=%s", status, body)
	}
}

func TestLogIngestHTTPMessageSizeLimit(t *testing.T) {
	env := setupDeploymentLogHTTPServer(t)

	lease := createHTTPLeasedTask(
		t,
		env.agentTaskHTTPEnv,
		"task-msg-limit",
		"deploy-msg-limit",
		"project-1",
		"node-1",
	)

	// Exactly at the limit — must succeed.
	status, _, body := postLogs(
		t,
		env.agentTaskHTTPEnv,
		lease.DeploymentID,
		env.tokens["node-1"],
		logBodyForLease(t, lease, []map[string]any{
			{"sequence": 1, "level": "info", "message": strings.Repeat("x", 4096)},
		}),
	)
	if status != http.StatusOK {
		t.Errorf("at-limit message status = %d, want 200; body=%s", status, body)
	}

	// One byte over — must fail.
	status, _, body = postLogs(
		t,
		env.agentTaskHTTPEnv,
		lease.DeploymentID,
		env.tokens["node-1"],
		logBodyForLease(t, lease, []map[string]any{
			{"sequence": 2, "level": "info", "message": strings.Repeat("x", 4097)},
		}),
	)
	if status != http.StatusBadRequest {
		t.Errorf("over-limit message status = %d, want 400; body=%s", status, body)
	}
}

func TestLogIngestHTTPInvalidLogLevel(t *testing.T) {
	env := setupDeploymentLogHTTPServer(t)

	lease := createHTTPLeasedTask(
		t,
		env.agentTaskHTTPEnv,
		"task-level-invalid",
		"deploy-level-invalid",
		"project-1",
		"node-1",
	)

	for _, level := range []string{"trace", "FATAL", "verbose", "", "INFO"} {
		status, _, body := postLogs(
			t,
			env.agentTaskHTTPEnv,
			lease.DeploymentID,
			env.tokens["node-1"],
			marshalLogBody(t, map[string]any{
				"task_id":     lease.TaskID,
				"lease_token": lease.LeaseToken,
				"entries":     []map[string]any{{"sequence": 1, "level": level, "message": "x"}},
			}),
		)
		if status != http.StatusBadRequest {
			t.Errorf("level %q status = %d, want 400; body=%s", level, status, body)
		}
	}
}

func TestLogIngestHTTPInvalidSequence(t *testing.T) {
	env := setupDeploymentLogHTTPServer(t)

	lease := createHTTPLeasedTask(
		t,
		env.agentTaskHTTPEnv,
		"task-invalid-seq",
		"deploy-invalid-seq",
		"project-1",
		"node-1",
	)

	for _, seq := range []int{0, -1, -100} {
		status, _, body := postLogs(
			t,
			env.agentTaskHTTPEnv,
			lease.DeploymentID,
			env.tokens["node-1"],
			marshalLogBody(t, map[string]any{
				"task_id":     lease.TaskID,
				"lease_token": lease.LeaseToken,
				"entries":     []map[string]any{{"sequence": seq, "level": "info", "message": "x"}},
			}),
		)
		if status != http.StatusBadRequest {
			t.Errorf("sequence %d status = %d, want 400; body=%s", seq, status, body)
		}
	}
}

func TestLogIngestHTTPControlCharacterValidation(t *testing.T) {
	env := setupDeploymentLogHTTPServer(t)

	lease := createHTTPLeasedTask(
		t,
		env.agentTaskHTTPEnv,
		"task-control-char",
		"deploy-control-char",
		"project-1",
		"node-1",
	)

	for _, msg := range []string{
		"has\nnewline",
		"has\ttab",
		"has\x00nul",
		"has\x1Bescape",
		"has\x7Fdel",
	} {
		status, _, body := postLogs(
			t,
			env.agentTaskHTTPEnv,
			lease.DeploymentID,
			env.tokens["node-1"],
			marshalLogBody(t, map[string]any{
				"task_id":     lease.TaskID,
				"lease_token": lease.LeaseToken,
				"entries":     []map[string]any{{"sequence": 1, "level": "info", "message": msg}},
			}),
		)
		if status != http.StatusBadRequest {
			t.Errorf("control char %q status = %d, want 400; body=%s", msg, status, body)
		}
	}
}

// TestLogIngestHTTPRedactionBehavior verifies that recognisable credential
// patterns are redacted before storage, and that error responses never
// echo back credential values.
func TestLogIngestHTTPRedactionBehavior(t *testing.T) {
	env := setupDeploymentLogHTTPServer(t)

	lease := createHTTPLeasedTask(
		t,
		env.agentTaskHTTPEnv,
		"task-redact-behavior",
		"deploy-redact-behavior",
		"project-1",
		"node-1",
	)

	// A message containing several recognisable credential patterns.
	rawMsg := `connecting with Authorization: Bearer supersecret123 and password=hunter2 and api_key=myapikey456`

	status, _, body := postLogs(
		t,
		env.agentTaskHTTPEnv,
		lease.DeploymentID,
		env.tokens["node-1"],
		logBodyForLease(t, lease, []map[string]any{
			{"sequence": 1, "level": "info", "message": rawMsg},
		}),
	)
	if status != http.StatusOK {
		t.Fatalf("ingest status = %d; body=%s", status, body)
	}

	// Stored message must not contain any of the original secret values.
	page, err := env.logService.GetLogs(env.ctx, lease.DeploymentID, 0, 10)
	if err != nil {
		t.Fatalf("get logs: %v", err)
	}
	if len(page.Entries) != 1 {
		t.Fatalf("log count = %d, want 1", len(page.Entries))
	}

	stored := page.Entries[0].Message

	for _, secret := range []string{"supersecret123", "hunter2", "myapikey456"} {
		if strings.Contains(stored, secret) {
			t.Errorf("stored message contains unreacted secret %q: %q", secret, stored)
		}
	}

	// The non-sensitive parts of the message must be preserved.
	for _, keep := range []string{"connecting with", "[REDACTED]"} {
		if !strings.Contains(stored, keep) {
			t.Errorf("stored message lost non-sensitive content %q: %q", keep, stored)
		}
	}
}

// TestLogIngestHTTPRedactionDoesNotLeakSecretsInErrors verifies that
// credential values submitted in the request body do not appear in HTTP
// error responses.
func TestLogIngestHTTPRedactionDoesNotLeakSecretsInErrors(t *testing.T) {
	env := setupDeploymentLogHTTPServer(t)

	lease := createHTTPLeasedTask(
		t,
		env.agentTaskHTTPEnv,
		"task-redact-errors",
		"deploy-redact-errors",
		"project-1",
		"node-1",
	)

	wrongToken := "wrong-secret-token-do-not-echo"

	status, _, body := postLogs(
		t,
		env.agentTaskHTTPEnv,
		lease.DeploymentID,
		env.tokens["node-1"],
		marshalLogBody(t, map[string]any{
			"task_id":     lease.TaskID,
			"lease_token": wrongToken,
			"entries":     []map[string]any{{"sequence": 1, "level": "info", "message": "x"}},
		}),
	)
	if status == http.StatusOK {
		t.Fatal("expected error for wrong lease token")
	}

	for _, secret := range []string{
		wrongToken,
		lease.LeaseToken,
		env.tokens["node-1"],
	} {
		if strings.Contains(string(body), secret) {
			t.Errorf("response body leaked secret %q", secret)
		}
	}
}

// ---- Sequence contiguity tests ---- //

func TestLogIngestHTTPMissingSequenceReturnsConflict(t *testing.T) {
	env := setupDeploymentLogHTTPServer(t)

	lease := createHTTPLeasedTask(
		t,
		env.agentTaskHTTPEnv,
		"task-gap-seq",
		"deploy-gap-seq",
		"project-1",
		"node-1",
	)

	// Insert sequence 1.
	status, _, _ := postLogs(
		t,
		env.agentTaskHTTPEnv,
		lease.DeploymentID,
		env.tokens["node-1"],
		logBodyForLease(t, lease, []map[string]any{
			{"sequence": 1, "level": "info", "message": "first"},
		}),
	)
	if status != http.StatusOK {
		t.Fatalf("first insert status = %d", status)
	}

	// Try to submit sequence 3 (skipping 2) — must conflict.
	status, _, body := postLogs(
		t,
		env.agentTaskHTTPEnv,
		lease.DeploymentID,
		env.tokens["node-1"],
		logBodyForLease(t, lease, []map[string]any{
			{"sequence": 3, "level": "info", "message": "skipped two"},
		}),
	)
	if status != http.StatusConflict {
		t.Errorf("gap sequence status = %d, want 409; body=%s", status, body)
	}

	// First batch must start at sequence 1.
	// Create a fresh deployment.
	lease2 := createHTTPLeasedTask(
		t,
		env.agentTaskHTTPEnv,
		"task-gap-seq2",
		"deploy-gap-seq2",
		"project-2",
		"node-2",
	)

	status, _, body = postLogs(
		t,
		env.agentTaskHTTPEnv,
		lease2.DeploymentID,
		env.tokens["node-2"],
		logBodyForLease(t, lease2, []map[string]any{
			{"sequence": 2, "level": "info", "message": "should start at 1"},
		}),
	)
	if status != http.StatusConflict {
		t.Errorf("first batch not starting at 1 status = %d, want 409; body=%s", status, body)
	}
}

func TestLogIngestHTTPOutOfOrderNewSequenceReturnsConflict(t *testing.T) {
	env := setupDeploymentLogHTTPServer(t)

	lease := createHTTPLeasedTask(
		t,
		env.agentTaskHTTPEnv,
		"task-ooo-seq",
		"deploy-ooo-seq",
		"project-1",
		"node-1",
	)

	// Insert sequences 1-3.
	status, _, _ := postLogs(
		t,
		env.agentTaskHTTPEnv,
		lease.DeploymentID,
		env.tokens["node-1"],
		logBodyForLease(t, lease, []map[string]any{
			{"sequence": 1, "level": "info", "message": "one"},
			{"sequence": 2, "level": "info", "message": "two"},
			{"sequence": 3, "level": "info", "message": "three"},
		}),
	)
	if status != http.StatusOK {
		t.Fatalf("first insert status = %d", status)
	}

	// Submit 5 before 4 — must conflict because 4 is a gap.
	status, _, body := postLogs(
		t,
		env.agentTaskHTTPEnv,
		lease.DeploymentID,
		env.tokens["node-1"],
		logBodyForLease(t, lease, []map[string]any{
			{"sequence": 5, "level": "info", "message": "five skips four"},
		}),
	)
	if status != http.StatusConflict {
		t.Errorf("out-of-order status = %d, want 409; body=%s", status, body)
	}
}

func TestLogIngestHTTPContiguousBatchAfterExistingEntries(t *testing.T) {
	env := setupDeploymentLogHTTPServer(t)

	lease := createHTTPLeasedTask(
		t,
		env.agentTaskHTTPEnv,
		"task-cont-after",
		"deploy-cont-after",
		"project-1",
		"node-1",
	)

	// Insert sequences 1-3.
	status, _, _ := postLogs(
		t,
		env.agentTaskHTTPEnv,
		lease.DeploymentID,
		env.tokens["node-1"],
		logBodyForLease(t, lease, []map[string]any{
			{"sequence": 1, "level": "info", "message": "one"},
			{"sequence": 2, "level": "info", "message": "two"},
			{"sequence": 3, "level": "info", "message": "three"},
		}),
	)
	if status != http.StatusOK {
		t.Fatalf("first insert status = %d", status)
	}

	// Add sequences 4-6.
	status, _, body := postLogs(
		t,
		env.agentTaskHTTPEnv,
		lease.DeploymentID,
		env.tokens["node-1"],
		logBodyForLease(t, lease, []map[string]any{
			{"sequence": 4, "level": "info", "message": "four"},
			{"sequence": 5, "level": "info", "message": "five"},
			{"sequence": 6, "level": "info", "message": "six"},
		}),
	)
	if status != http.StatusOK {
		t.Errorf("contiguous continuation status = %d, want 200; body=%s", status, body)
	}

	page, err := env.logService.GetLogs(env.ctx, lease.DeploymentID, 0, 20)
	if err != nil {
		t.Fatalf("get logs: %v", err)
	}
	if len(page.Entries) != 6 {
		t.Fatalf("entries = %d, want 6", len(page.Entries))
	}
	for i, e := range page.Entries {
		if e.Sequence != int64(i+1) {
			t.Errorf("entry[%d].sequence = %d, want %d", i, e.Sequence, i+1)
		}
	}
}

// ---- Admin read API tests ---- //

func TestAdminGetDeploymentHTTPUnauthorized(t *testing.T) {
	env := setupDeploymentLogHTTPServer(t)

	status, _, _ := doGet(t, env.agentTaskHTTPEnv, "/api/v1/deployments/some-id", "")
	if status != http.StatusUnauthorized {
		t.Errorf("no auth status = %d, want 401", status)
	}

	status, _, _ = doGet(t, env.agentTaskHTTPEnv, "/api/v1/deployments/some-id", "invalid-bearer")
	if status != http.StatusUnauthorized {
		t.Errorf("invalid bearer status = %d, want 401", status)
	}
}

func TestAdminGetDeploymentHTTPNotFound(t *testing.T) {
	env := setupDeploymentLogHTTPServer(t)

	status, _, _ := doGet(
		t,
		env.agentTaskHTTPEnv,
		"/api/v1/deployments/no-such-deploy",
		env.adminToken,
	)
	if status != http.StatusNotFound {
		t.Errorf("missing deployment status = %d, want 404", status)
	}
}

func TestAdminGetDeploymentHTTPValidDetail(t *testing.T) {
	env := setupDeploymentLogHTTPServer(t)

	createTestDeployment(t, env.deployments, repository.Deployment{
		ID:        "deploy-detail-test",
		ProjectID: "project-1",
		ImageTag:  "v1",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateQueued,
	})

	status, headers, body := doGet(
		t,
		env.agentTaskHTTPEnv,
		"/api/v1/deployments/deploy-detail-test",
		env.adminToken,
	)
	if status != http.StatusOK {
		t.Fatalf("detail status = %d; body=%s", status, body)
	}
	if !strings.Contains(headers.Get("Content-Type"), "application/json") {
		t.Errorf("Content-Type = %q", headers.Get("Content-Type"))
	}
	if headers.Get("Cache-Control") != "no-store" {
		t.Errorf("Cache-Control = %q", headers.Get("Cache-Control"))
	}

	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("decode detail: %v", err)
	}

	for _, key := range []string{"id", "project_id", "image_tag", "kind", "state", "state_version", "node_id", "created_at"} {
		if _, ok := payload[key]; !ok {
			t.Errorf("detail missing field %q", key)
		}
	}

	for _, forbidden := range []string{"password", "value_encrypted", "lease_token"} {
		if _, ok := payload[forbidden]; ok {
			t.Errorf("detail contains forbidden field %q", forbidden)
		}
	}

	if payload["id"] != "deploy-detail-test" {
		t.Errorf("id = %v, want deploy-detail-test", payload["id"])
	}
	if payload["kind"] != "deploy" {
		t.Errorf("kind = %v, want deploy", payload["kind"])
	}
	if payload["state"] != "queued" {
		t.Errorf("state = %v, want queued", payload["state"])
	}
}

// TestAdminGetDeploymentHTTPNodeIDFromTask verifies that the node_id
// in the deployment detail comes from the task record (historical node)
// rather than the project's current node_id.
func TestAdminGetDeploymentHTTPNodeIDFromTask(t *testing.T) {
	env := setupDeploymentLogHTTPServer(t)

	// Create a leased task (which records node-1 as the executor).
	lease := createHTTPLeasedTask(
		t,
		env.agentTaskHTTPEnv,
		"task-node-id-test",
		"deploy-node-id-test",
		"project-1",
		"node-1",
	)

	// Reassign the project to node-2 after execution history exists.
	// Deployment detail must still report the historical executor (node-1),
	// not the project's current node.
	if _, err := env.db.ExecContext(env.ctx, `
		UPDATE projects
		SET node_id = ?
		WHERE id = ?
	`, "node-2", "project-1"); err != nil {
		t.Fatalf("reassign project to node-2: %v", err)
	}

	status, _, body := doGet(
		t,
		env.agentTaskHTTPEnv,
		"/api/v1/deployments/"+lease.DeploymentID,
		env.adminToken,
	)
	if status != http.StatusOK {
		t.Fatalf("detail status = %d; body=%s", status, body)
	}

	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("decode: %v", err)
	}

	if payload["node_id"] != "node-1" {
		t.Errorf(
			"node_id = %v, want historical executor node-1 (project now points to node-2)",
			payload["node_id"],
		)
	}
}

func TestAdminGetDeploymentHTTPFailedDetail(t *testing.T) {
	env := setupDeploymentLogHTTPServer(t)

	createTestDeployment(t, env.deployments, repository.Deployment{
		ID:           "deploy-failed-test",
		ProjectID:    "project-1",
		ImageTag:     "v1",
		Kind:         deployment.KindDeploy,
		State:        deployment.StateFailed,
		ErrorMessage: sqlNullString("image pull failed"),
	})

	status, _, body := doGet(
		t,
		env.agentTaskHTTPEnv,
		"/api/v1/deployments/deploy-failed-test",
		env.adminToken,
	)
	if status != http.StatusOK {
		t.Fatalf("failed detail status = %d; body=%s", status, body)
	}

	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if payload["state"] != "failed" {
		t.Errorf("state = %v, want failed", payload["state"])
	}
	if payload["error_message"] == nil {
		t.Errorf("error_message is nil, want non-nil for failed deployment")
	}
}

func TestAdminGetDeploymentLogsHTTPUnauthorized(t *testing.T) {
	env := setupDeploymentLogHTTPServer(t)

	status, _, _ := doGet(t, env.agentTaskHTTPEnv, "/api/v1/deployments/some-id/logs", "")
	if status != http.StatusUnauthorized {
		t.Errorf("no auth status = %d, want 401", status)
	}
}

func TestAdminGetDeploymentLogsHTTPEmpty(t *testing.T) {
	env := setupDeploymentLogHTTPServer(t)

	createTestDeployment(t, env.deployments, repository.Deployment{
		ID:        "deploy-logs-empty-test",
		ProjectID: "project-1",
		ImageTag:  "v1",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateQueued,
	})

	status, _, body := doGet(
		t,
		env.agentTaskHTTPEnv,
		"/api/v1/deployments/deploy-logs-empty-test/logs",
		env.adminToken,
	)
	if status != http.StatusOK {
		t.Fatalf("empty logs status = %d; body=%s", status, body)
	}

	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("decode: %v", err)
	}

	entries, ok := payload["entries"].([]any)
	if !ok {
		t.Fatalf("entries is not an array: %T %v", payload["entries"], payload["entries"])
	}
	if len(entries) != 0 {
		t.Errorf("entries = %d, want 0", len(entries))
	}
	if payload["next_cursor"] != nil {
		t.Errorf("next_cursor = %v, want null for empty page", payload["next_cursor"])
	}
}

func TestAdminGetDeploymentLogsHTTPOrderedLogs(t *testing.T) {
	env := setupDeploymentLogHTTPServer(t)

	lease := createHTTPLeasedTask(
		t,
		env.agentTaskHTTPEnv,
		"task-ordered-logs",
		"deploy-ordered-logs",
		"project-1",
		"node-1",
	)

	// Insert all entries in one batch (must be contiguous starting at 1).
	status, _, _ := postLogs(
		t,
		env.agentTaskHTTPEnv,
		lease.DeploymentID,
		env.tokens["node-1"],
		logBodyForLease(t, lease, []map[string]any{
			{"sequence": 1, "level": "warn", "message": "first"},
			{"sequence": 2, "level": "debug", "message": "second"},
			{"sequence": 3, "level": "error", "message": "third"},
		}),
	)
	if status != http.StatusOK {
		t.Fatalf("insert status = %d", status)
	}

	status, _, body := doGet(
		t,
		env.agentTaskHTTPEnv,
		"/api/v1/deployments/"+lease.DeploymentID+"/logs",
		env.adminToken,
	)
	if status != http.StatusOK {
		t.Fatalf("logs status = %d; body=%s", status, body)
	}

	var payload struct {
		Entries []map[string]any `json:"entries"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(payload.Entries) != 3 {
		t.Fatalf("entries = %d, want 3", len(payload.Entries))
	}

	wantOrder := []float64{1, 2, 3}
	for i, e := range payload.Entries {
		if e["sequence"] != wantOrder[i] {
			t.Errorf("entry[%d].sequence = %v, want %v", i, e["sequence"], wantOrder[i])
		}
	}
}

func TestAdminGetDeploymentLogsHTTPPagination(t *testing.T) {
	env := setupDeploymentLogHTTPServer(t)

	lease := createHTTPLeasedTask(
		t,
		env.agentTaskHTTPEnv,
		"task-log-paginate",
		"deploy-log-paginate",
		"project-1",
		"node-1",
	)

	entries := make([]map[string]any, 5)
	for i := range entries {
		entries[i] = map[string]any{
			"sequence": i + 1,
			"level":    "info",
			"message":  fmt.Sprintf("msg %d", i+1),
		}
	}
	status, _, _ := postLogs(
		t,
		env.agentTaskHTTPEnv,
		lease.DeploymentID,
		env.tokens["node-1"],
		logBodyForLease(t, lease, entries),
	)
	if status != http.StatusOK {
		t.Fatalf("insert status = %d", status)
	}

	// Page 1: limit 3.
	status, _, body := doGet(
		t,
		env.agentTaskHTTPEnv,
		"/api/v1/deployments/"+lease.DeploymentID+"/logs?limit=3",
		env.adminToken,
	)
	if status != http.StatusOK {
		t.Fatalf("page1 status = %d; body=%s", status, body)
	}

	var page1 struct {
		Entries    []map[string]any `json:"entries"`
		NextCursor *float64         `json:"next_cursor"`
	}
	if err := json.Unmarshal(body, &page1); err != nil {
		t.Fatalf("decode page1: %v", err)
	}
	if len(page1.Entries) != 3 {
		t.Fatalf("page1 entries = %d, want 3", len(page1.Entries))
	}
	if page1.NextCursor == nil {
		t.Fatal("page1 next_cursor is nil, want non-nil")
	}

	// Page 2 using cursor.
	cursor := int64(*page1.NextCursor)
	status, _, body = doGet(
		t,
		env.agentTaskHTTPEnv,
		fmt.Sprintf("/api/v1/deployments/%s/logs?after=%d&limit=3", lease.DeploymentID, cursor),
		env.adminToken,
	)
	if status != http.StatusOK {
		t.Fatalf("page2 status = %d; body=%s", status, body)
	}

	var page2 struct {
		Entries    []map[string]any `json:"entries"`
		NextCursor *float64         `json:"next_cursor"`
	}
	if err := json.Unmarshal(body, &page2); err != nil {
		t.Fatalf("decode page2: %v", err)
	}
	if len(page2.Entries) != 2 {
		t.Fatalf("page2 entries = %d, want 2", len(page2.Entries))
	}
	if page2.NextCursor != nil {
		t.Errorf("page2 next_cursor = %v, want nil (last page)", page2.NextCursor)
	}
}

func TestAdminGetProjectDeploymentsHTTPUnauthorized(t *testing.T) {
	env := setupDeploymentLogHTTPServer(t)

	status, _, _ := doGet(t, env.agentTaskHTTPEnv, "/api/v1/projects/project-1/deployments", "")
	if status != http.StatusUnauthorized {
		t.Errorf("no auth status = %d, want 401", status)
	}
}

func TestAdminGetProjectDeploymentsHTTPEmpty(t *testing.T) {
	env := setupDeploymentLogHTTPServer(t)

	status, _, body := doGet(
		t,
		env.agentTaskHTTPEnv,
		"/api/v1/projects/project-1/deployments",
		env.adminToken,
	)
	if status != http.StatusOK {
		t.Fatalf("empty history status = %d; body=%s", status, body)
	}

	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("decode: %v", err)
	}

	entries, ok := payload["entries"].([]any)
	if !ok {
		t.Fatalf("entries is not an array: %T", payload["entries"])
	}
	if len(entries) != 0 {
		t.Errorf("entries = %d, want 0", len(entries))
	}
}

func TestAdminGetProjectDeploymentsHTTPOrderingAndPagination(t *testing.T) {
	env := setupDeploymentLogHTTPServer(t)

	for i, ts := range []string{
		"2026-01-01 00:00:03",
		"2026-01-01 00:00:02",
		"2026-01-01 00:00:01",
	} {
		createTestDeployment(t, env.deployments, repository.Deployment{
			ID:        fmt.Sprintf("deploy-hist-%d", i+1),
			ProjectID: "project-1",
			ImageTag:  "v1",
			Kind:      deployment.KindDeploy,
			State:     deployment.StateActive,
			CreatedAt: ts,
		})
	}

	// Page 1: limit 2, newest first.
	status, _, body := doGet(
		t,
		env.agentTaskHTTPEnv,
		"/api/v1/projects/project-1/deployments?limit=2",
		env.adminToken,
	)
	if status != http.StatusOK {
		t.Fatalf("history page1 status = %d; body=%s", status, body)
	}

	var page1 struct {
		Entries    []map[string]any `json:"entries"`
		NextCursor *string          `json:"next_cursor"`
	}
	if err := json.Unmarshal(body, &page1); err != nil {
		t.Fatalf("decode page1: %v", err)
	}
	if len(page1.Entries) != 2 {
		t.Fatalf("history page1 entries = %d, want 2", len(page1.Entries))
	}
	if page1.NextCursor == nil {
		t.Fatal("history page1 next_cursor is nil, want cursor")
	}

	if page1.Entries[0]["id"] != "deploy-hist-1" {
		t.Errorf("page1[0].id = %v, want deploy-hist-1", page1.Entries[0]["id"])
	}
	if page1.Entries[1]["id"] != "deploy-hist-2" {
		t.Errorf("page1[1].id = %v, want deploy-hist-2", page1.Entries[1]["id"])
	}

	// Verify safe fields are present and forbidden fields are absent.
	for _, key := range []string{"id", "kind", "state", "image_tag", "created_at"} {
		if _, ok := page1.Entries[0][key]; !ok {
			t.Errorf("history entry missing field %q", key)
		}
	}
	for _, forbidden := range []string{
		"error_message", "value_encrypted", "lease_token",
		"node_id", "replaces_deployment_id", "rollback_target_deployment_id",
		"state_version",
	} {
		if _, ok := page1.Entries[0][forbidden]; ok {
			t.Errorf("history entry contains unexpected field %q", forbidden)
		}
	}

	// Page 2 using valid cursor.
	cursor := *page1.NextCursor
	status, _, body = doGet(
		t,
		env.agentTaskHTTPEnv,
		fmt.Sprintf("/api/v1/projects/project-1/deployments?after=%s&limit=2", cursor),
		env.adminToken,
	)
	if status != http.StatusOK {
		t.Fatalf("history page2 status = %d; body=%s", status, body)
	}

	var page2 struct {
		Entries    []map[string]any `json:"entries"`
		NextCursor *string          `json:"next_cursor"`
	}
	if err := json.Unmarshal(body, &page2); err != nil {
		t.Fatalf("decode page2: %v", err)
	}
	if len(page2.Entries) != 1 {
		t.Fatalf("history page2 entries = %d, want 1", len(page2.Entries))
	}
	if page2.NextCursor != nil {
		t.Errorf("history page2 next_cursor = %v, want nil (last page)", page2.NextCursor)
	}
	if page2.Entries[0]["id"] != "deploy-hist-3" {
		t.Errorf("page2[0].id = %v, want deploy-hist-3", page2.Entries[0]["id"])
	}
}

// TestAdminGetProjectDeploymentsHTTPInvalidCursor verifies that an unknown
// cursor returns 400, not a silent restart from the beginning of the list.
func TestAdminGetProjectDeploymentsHTTPInvalidCursor(t *testing.T) {
	env := setupDeploymentLogHTTPServer(t)

	// Create some deployments so the list is non-empty.
	createTestDeployment(t, env.deployments, repository.Deployment{
		ID:        "deploy-cursor-test",
		ProjectID: "project-1",
		ImageTag:  "v1",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateActive,
	})

	// Unknown deployment ID as cursor.
	status, _, body := doGet(
		t,
		env.agentTaskHTTPEnv,
		"/api/v1/projects/project-1/deployments?after=no-such-deployment-id",
		env.adminToken,
	)
	if status != http.StatusBadRequest {
		t.Errorf("unknown cursor status = %d, want 400; body=%s", status, body)
	}
}

// TestAdminGetProjectDeploymentsHTTPCursorWrongProject verifies that a
// cursor belonging to a different project returns 400.
func TestAdminGetProjectDeploymentsHTTPCursorWrongProject(t *testing.T) {
	env := setupDeploymentLogHTTPServer(t)

	// Create a deployment in project-2.
	createTestDeployment(t, env.deployments, repository.Deployment{
		ID:        "deploy-other-project",
		ProjectID: "project-2",
		ImageTag:  "v1",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateActive,
	})

	// Use that deployment ID as a cursor for project-1.
	status, _, body := doGet(
		t,
		env.agentTaskHTTPEnv,
		"/api/v1/projects/project-1/deployments?after=deploy-other-project",
		env.adminToken,
	)
	if status != http.StatusBadRequest {
		t.Errorf("cross-project cursor status = %d, want 400; body=%s", status, body)
	}
}

// TestAdminGetProjectDeploymentsHTTPValidCursorNoResults verifies that a
// valid cursor with no remaining entries returns 200 with an empty list.
func TestAdminGetProjectDeploymentsHTTPValidCursorNoResults(t *testing.T) {
	env := setupDeploymentLogHTTPServer(t)

	createTestDeployment(t, env.deployments, repository.Deployment{
		ID:        "deploy-last-one",
		ProjectID: "project-1",
		ImageTag:  "v1",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateActive,
	})

	// Use the only deployment as the cursor — no more entries follow.
	status, _, body := doGet(
		t,
		env.agentTaskHTTPEnv,
		"/api/v1/projects/project-1/deployments?after=deploy-last-one",
		env.adminToken,
	)
	if status != http.StatusOK {
		t.Fatalf("empty cursor result status = %d, want 200; body=%s", status, body)
	}

	var payload struct {
		Entries    []map[string]any `json:"entries"`
		NextCursor *string          `json:"next_cursor"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(payload.Entries) != 0 {
		t.Errorf("entries = %d, want 0 (cursor at last item)", len(payload.Entries))
	}
	if payload.NextCursor != nil {
		t.Errorf("next_cursor = %v, want nil", payload.NextCursor)
	}
}

// bytes import helper to build raw oversized body without going through marshal.
func buildOversizedBody(t *testing.T, lease httpLeasedTask) string {
	t.Helper()

	var buf bytes.Buffer

	buf.WriteString(`{"task_id":`)
	jsonStr, _ := json.Marshal(lease.TaskID)
	buf.Write(jsonStr)
	buf.WriteString(`,"lease_token":`)
	jsonStr, _ = json.Marshal(lease.LeaseToken)
	buf.Write(jsonStr)
	buf.WriteString(`,"entries":[{"sequence":1,"level":"info","message":"`)
	buf.WriteString(strings.Repeat("x", 1_300_000))
	buf.WriteString(`"}]}`)

	return buf.String()
}

func TestLogIngestHTTPOversizedBody(t *testing.T) {
	env := setupDeploymentLogHTTPServer(t)

	lease := createHTTPLeasedTask(
		t,
		env.agentTaskHTTPEnv,
		"task-oversized-body",
		"deploy-oversized-body",
		"project-1",
		"node-1",
	)

	status, _, body := postLogs(
		t,
		env.agentTaskHTTPEnv,
		lease.DeploymentID,
		env.tokens["node-1"],
		buildOversizedBody(t, lease),
	)
	if status != http.StatusBadRequest && status != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized body status = %d, want 400 or 413; body=%s", status, body)
	}
}
