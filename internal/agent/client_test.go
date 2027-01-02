package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

const testAgentToken = "agent-token-test-secret"

func newTestHTTPClient(
	t *testing.T,
	serverURL string,
	timeout time.Duration,
) *HTTPClient {
	t.Helper()

	client, err := NewHTTPClient(serverURL, testAgentToken, timeout)
	if err != nil {
		t.Fatalf("NewHTTPClient() error = %v", err)
	}
	return client
}

func TestNewHTTPClientValidation(t *testing.T) {
	tests := []struct {
		name    string
		url     string
		token   string
		timeout time.Duration
	}{
		{name: "missing URL", url: "", token: testAgentToken, timeout: time.Second},
		{name: "relative URL", url: "/api", token: testAgentToken, timeout: time.Second},
		{name: "missing token", url: "http://127.0.0.1:1", token: "", timeout: time.Second},
		{name: "zero timeout", url: "http://127.0.0.1:1", token: testAgentToken, timeout: 0},
		{name: "negative timeout", url: "http://127.0.0.1:1", token: testAgentToken, timeout: -time.Second},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := NewHTTPClient(tt.url, tt.token, tt.timeout); err == nil {
				t.Fatal("expected validation error")
			}
		})
	}
}

func TestHTTPClientHeartbeatSendsAuthHeaderAndParsesResponse(t *testing.T) {
	var requests int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.Method != http.MethodPost {
			t.Errorf("method = %s, want POST", r.Method)
		}
		if r.URL.Path != heartbeatPath {
			t.Errorf("path = %s, want %s", r.URL.Path, heartbeatPath)
		}
		if got := r.Header.Get("X-Agent-Token"); got != testAgentToken {
			t.Errorf("X-Agent-Token = %q", got)
		}
		if got := r.Header.Get("Authorization"); got != "" {
			t.Errorf("unexpected Authorization header %q", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"status":"ONLINE"}`)
	}))
	defer srv.Close()

	client := newTestHTTPClient(t, srv.URL, time.Second)
	if err := client.Heartbeat(context.Background()); err != nil {
		t.Fatalf("Heartbeat() error = %v", err)
	}
	if requests != 1 {
		t.Errorf("request count = %d, want 1", requests)
	}
}

func TestHTTPClientPollNoTaskAndTask(t *testing.T) {
	t.Run("no content returns nil claim", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-Agent-Token") != testAgentToken {
				t.Errorf("missing agent token header")
			}
			w.WriteHeader(http.StatusNoContent)
		}))
		defer srv.Close()

		client := newTestHTTPClient(t, srv.URL, time.Second)
		claim, err := client.PollTask(context.Background())
		if err != nil {
			t.Fatalf("PollTask() error = %v", err)
		}
		if claim != nil {
			t.Fatalf("PollTask() claim = %+v, want nil", claim)
		}
	})

	t.Run("task payload", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != pollPath {
				t.Errorf("path = %s, want %s", r.URL.Path, pollPath)
			}
			if r.Header.Get("X-Agent-Token") != testAgentToken {
				t.Errorf("missing agent token header")
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{
				"task_id":"task-1",
				"deployment_id":"dep-1",
				"project_id":"project-1",
				"kind":"deploy",
				"image_tag":"v1",
				"attempt":1,
				"lease_token":"lease-secret-token",
				"lease_expires_at":"2026-01-02T00:02:00Z",
				"deployment_state":"queued",
				"deployment_state_version":0,
				"config":{
					"image_repo":"ghcr.io/example/app",
					"env":[{"key":"APP_ENV","value":"production"}],
					"ports":[{"container_port":8080,"host_port":0,"host_ip":""}],
					"volumes":[],
					"cpu_limit_nano":0,
					"memory_limit_bytes":0,
					"healthcheck":{"enabled":false,"type":"","timeout_seconds":0,"interval_seconds":0,"failure_threshold":0,"http_path":"","http_port":0,"http_expected_status":0,"tcp_port":0}
				}
			}`)
		}))
		defer srv.Close()

		client := newTestHTTPClient(t, srv.URL, time.Second)
		claim, err := client.PollTask(context.Background())
		if err != nil {
			t.Fatalf("PollTask() error = %v", err)
		}
		if claim == nil {
			t.Fatal("PollTask() returned nil claim")
		}
		if claim.Task.TaskID != "task-1" ||
			claim.Task.DeploymentID != "dep-1" ||
			claim.Task.ProjectID != "project-1" ||
			claim.Task.Kind != "deploy" ||
			claim.Task.ImageTag != "v1" ||
			claim.Task.Attempt != 1 ||
			claim.Task.DeploymentState != "queued" ||
			claim.Task.DeploymentStateVersion != 0 ||
			claim.Task.Config.ImageRepo != "ghcr.io/example/app" ||
			len(claim.Task.Config.Env) != 1 ||
			claim.Task.Config.Env[0].Key != "APP_ENV" ||
			claim.Task.Config.Env[0].Value != "production" ||
			len(claim.Task.Config.Ports) != 1 ||
			claim.Task.Config.Ports[0].ContainerPort != 8080 ||
			claim.LeaseToken != "lease-secret-token" {
			t.Errorf("unexpected claim: %+v", claim)
		}
		wantExpiry := time.Date(2026, 1, 2, 0, 2, 0, 0, time.UTC)
		if !claim.Task.LeaseExpiresAt.Equal(wantExpiry) {
			t.Errorf(
				"LeaseExpiresAt = %s, want %s",
				claim.Task.LeaseExpiresAt,
				wantExpiry,
			)
		}
	})
}

func TestHTTPClientRenewStateAndLogsContracts(t *testing.T) {
	const leaseSecret = "lease-token-secret-value"
	const deploymentID = "dep-1"

	var mu sync.Mutex
	var requests []string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("method = %s, want POST", r.Method)
		}
		if r.Header.Get("X-Agent-Token") != testAgentToken {
			t.Errorf("missing agent token header on %s", r.URL.Path)
		}
		if ct := r.Header.Get("Content-Type"); ct != "application/json" {
			t.Errorf("Content-Type = %q, want application/json", ct)
		}

		var payload map[string]any
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatalf("read request body: %v", err)
		}
		if len(body) > 0 {
			if err := json.Unmarshal(body, &payload); err != nil {
				t.Fatalf("decode request body %q: %v", body, err)
			}
		}

		mu.Lock()
		requests = append(requests, r.URL.Path)
		mu.Unlock()

		switch r.URL.Path {
		case "/api/v1/agent/tasks/task-1/renew":
			if payload["lease_token"] != leaseSecret || len(payload) != 1 {
				t.Errorf("renew payload = %v", payload)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{
				"task_id":"task-1",
				"lease_expires_at":"2026-01-02T00:04:00Z"
			}`)
		case "/api/v1/agent/deployments/" + deploymentID + "/state":
			if payload["task_id"] != "task-1" ||
				payload["lease_token"] != leaseSecret ||
				payload["state"] != "pulling" ||
				payload["expected_version"] != float64(0) ||
				payload["error_message"] != "" {
				t.Errorf("state payload = %v", payload)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{
				"deployment_id":"dep-1",
				"task_id":"task-1",
				"state":"pulling",
				"state_version":1
			}`)
		case "/api/v1/agent/deployments/" + deploymentID + "/logs":
			if payload["task_id"] != "task-1" ||
				payload["lease_token"] != leaseSecret {
				t.Errorf("logs payload fields = %v", payload)
			}
			entries, ok := payload["entries"].([]any)
			if !ok || len(entries) != 2 {
				t.Fatalf("logs entries = %#v", payload["entries"])
			}
			first, _ := entries[0].(map[string]any)
			if first["sequence"] != float64(1) ||
				first["level"] != "info" ||
				first["message"] != "pulling" {
				t.Errorf("first log entry = %v", first)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"deployment_id":"dep-1","accepted":2}`)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client := newTestHTTPClient(t, srv.URL, time.Second)
	ctx := context.Background()

	expiresAt, err := client.RenewTask(ctx, "task-1", leaseSecret)
	if err != nil {
		t.Fatalf("RenewTask() error = %v", err)
	}
	wantRenew := time.Date(2026, 1, 2, 0, 4, 0, 0, time.UTC)
	if !expiresAt.Equal(wantRenew) {
		t.Errorf("renewed expiry = %s, want %s", expiresAt, wantRenew)
	}

	stateResult, err := client.ReportDeploymentState(
		ctx,
		deploymentID,
		StateReportRequest{
			TaskID:          "task-1",
			LeaseToken:      leaseSecret,
			State:           "pulling",
			ExpectedVersion: 0,
			ErrorMessage:    "",
		},
	)
	if err != nil {
		t.Fatalf("ReportDeploymentState() error = %v", err)
	}
	if stateResult.DeploymentID != deploymentID ||
		stateResult.TaskID != "task-1" ||
		stateResult.State != "pulling" ||
		stateResult.StateVersion != 1 {
		t.Errorf("unexpected state result: %+v", stateResult)
	}

	logResult, err := client.IngestDeploymentLogs(
		ctx,
		deploymentID,
		LogBatchRequest{
			TaskID:     "task-1",
			LeaseToken: leaseSecret,
			Entries: []LogEntry{
				{Sequence: 1, Level: "info", Message: "pulling"},
				{Sequence: 2, Level: "info", Message: "started"},
			},
		},
	)
	if err != nil {
		t.Fatalf("IngestDeploymentLogs() error = %v", err)
	}
	if logResult.DeploymentID != deploymentID || logResult.Accepted != 2 {
		t.Errorf("unexpected log result: %+v", logResult)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(requests) != 3 {
		t.Errorf("request paths = %v, want 3 requests", requests)
	}
}

func TestHTTPClientHTTPErrorDoesNotLeakSecrets(t *testing.T) {
	const leaseSecret = "lease-secret-should-not-leak"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(
			w,
			"denied for "+testAgentToken+" "+leaseSecret,
			http.StatusConflict,
		)
	}))
	defer srv.Close()

	client := newTestHTTPClient(t, srv.URL, time.Second)
	err := client.Heartbeat(context.Background())
	if err == nil {
		t.Fatal("expected error")
	}
	var httpErr *HTTPError
	if !errors.As(err, &httpErr) {
		t.Fatalf("error = %T %v, want *HTTPError", err, err)
	}
	if httpErr.StatusCode != http.StatusConflict {
		t.Errorf("StatusCode = %d, want 409", httpErr.StatusCode)
	}
	if strings.Contains(err.Error(), testAgentToken) ||
		strings.Contains(err.Error(), leaseSecret) {
		t.Errorf("error leaked secret: %v", err)
	}

	_, renewErr := client.RenewTask(
		context.Background(),
		"task-1",
		leaseSecret,
	)
	if renewErr == nil {
		t.Fatal("expected renew error")
	}
	if strings.Contains(renewErr.Error(), testAgentToken) ||
		strings.Contains(renewErr.Error(), leaseSecret) {
		t.Errorf("renew error leaked secret: %v", renewErr)
	}
}

func TestHTTPClientRejectsMalformedSuccessResponses(t *testing.T) {
	tests := []struct {
		name    string
		status  int
		body    string
		call    func(context.Context, *HTTPClient) error
		wantErr error
	}{
		{
			name:   "heartbeat no content",
			status: http.StatusNoContent,
			call: func(ctx context.Context, c *HTTPClient) error {
				return c.Heartbeat(ctx)
			},
		},
		{
			name:   "heartbeat invalid json",
			status: http.StatusOK,
			body:   `{`,
			call: func(ctx context.Context, c *HTTPClient) error {
				return c.Heartbeat(ctx)
			},
			wantErr: ErrUnexpectedResponse,
		},
		{
			name:   "heartbeat missing status",
			status: http.StatusOK,
			body:   `{}`,
			call: func(ctx context.Context, c *HTTPClient) error {
				return c.Heartbeat(ctx)
			},
			wantErr: ErrUnexpectedResponse,
		},
		{
			name:   "poll invalid expiry",
			status: http.StatusOK,
			body: `{
				"task_id":"t","deployment_id":"d","project_id":"p",
				"kind":"deploy","image_tag":"v1","attempt":1,
				"lease_token":"l","lease_expires_at":"not-a-time",
				"deployment_state":"queued","deployment_state_version":0,
				"config":{"image_repo":"ghcr.io/example/app","env":[],"ports":[],"volumes":[],"cpu_limit_nano":0,"memory_limit_bytes":0,"healthcheck":{"enabled":false,"type":"","timeout_seconds":0,"interval_seconds":0,"failure_threshold":0,"http_path":"","http_port":0,"http_expected_status":0,"tcp_port":0}}
			}`,
			call: func(ctx context.Context, c *HTTPClient) error {
				_, err := c.PollTask(ctx)
				return err
			},
			wantErr: ErrUnexpectedResponse,
		},
		{
			name:   "poll invalid kind",
			status: http.StatusOK,
			body: `{
				"task_id":"t","deployment_id":"d","project_id":"p",
				"kind":"unknown","image_tag":"v1","attempt":1,
				"lease_token":"l","lease_expires_at":"2026-01-02T00:02:00Z",
				"deployment_state":"queued","deployment_state_version":0,
				"config":{"image_repo":"ghcr.io/example/app","env":[],"ports":[],"volumes":[],"cpu_limit_nano":0,"memory_limit_bytes":0,"healthcheck":{"enabled":false,"type":"","timeout_seconds":0,"interval_seconds":0,"failure_threshold":0,"http_path":"","http_port":0,"http_expected_status":0,"tcp_port":0}}
			}`,
			call: func(ctx context.Context, c *HTTPClient) error {
				_, err := c.PollTask(ctx)
				return err
			},
			wantErr: ErrUnexpectedResponse,
		},
		{
			name:   "poll missing deployment state",
			status: http.StatusOK,
			body: `{
				"task_id":"t","deployment_id":"d","project_id":"p",
				"kind":"deploy","image_tag":"v1","attempt":1,
				"lease_token":"l","lease_expires_at":"2026-01-02T00:02:00Z",
				"config":{"image_repo":"ghcr.io/example/app","env":[],"ports":[],"volumes":[],"cpu_limit_nano":0,"memory_limit_bytes":0,"healthcheck":{"enabled":false,"type":"","timeout_seconds":0,"interval_seconds":0,"failure_threshold":0,"http_path":"","http_port":0,"http_expected_status":0,"tcp_port":0}}
			}`,
			call: func(ctx context.Context, c *HTTPClient) error {
				_, err := c.PollTask(ctx)
				return err
			},
			wantErr: ErrUnexpectedResponse,
		},
		{
			name:   "poll missing config",
			status: http.StatusOK,
			body: `{
				"task_id":"t","deployment_id":"d","project_id":"p",
				"kind":"deploy","image_tag":"v1","attempt":1,
				"lease_token":"l","lease_expires_at":"2026-01-02T00:02:00Z",
				"deployment_state":"queued","deployment_state_version":0
			}`,
			call: func(ctx context.Context, c *HTTPClient) error {
				_, err := c.PollTask(ctx)
				return err
			},
			wantErr: ErrUnexpectedResponse,
		},
		{
			name:   "poll invalid config secret not leaked",
			status: http.StatusOK,
			body: `{
				"task_id":"t","deployment_id":"d","project_id":"p",
				"kind":"deploy","image_tag":"v1","attempt":1,
				"lease_token":"l","lease_expires_at":"2026-01-02T00:02:00Z",
				"deployment_state":"queued","deployment_state_version":0,
				"config":{"image_repo":"ghcr.io/example/app","env":[{"key":"BAD-KEY","value":"super-secret-value"}],"ports":[],"volumes":[],"cpu_limit_nano":0,"memory_limit_bytes":0}
			}`,
			call: func(ctx context.Context, c *HTTPClient) error {
				_, err := c.PollTask(ctx)
				return err
			},
			wantErr: ErrUnexpectedResponse,
		},
		{
			name:   "poll unexpected status",
			status: http.StatusCreated,
			call: func(ctx context.Context, c *HTTPClient) error {
				_, err := c.PollTask(ctx)
				return err
			},
		},
		{
			name:   "renew task id mismatch",
			status: http.StatusOK,
			body: `{
				"task_id":"other",
				"lease_expires_at":"2026-01-02T00:02:00Z"
			}`,
			call: func(ctx context.Context, c *HTTPClient) error {
				_, err := c.RenewTask(ctx, "task-1", "lease-token")
				return err
			},
			wantErr: ErrUnexpectedResponse,
		},
		{
			name:   "state missing fields",
			status: http.StatusOK,
			body:   `{"deployment_id":"d"}`,
			call: func(ctx context.Context, c *HTTPClient) error {
				_, err := c.ReportDeploymentState(
					ctx,
					"d",
					StateReportRequest{TaskID: "t", LeaseToken: "l", State: "pulling"},
				)
				return err
			},
			wantErr: ErrUnexpectedResponse,
		},
		{
			name:   "state mismatched task id",
			status: http.StatusOK,
			body: `{
				"deployment_id":"d",
				"task_id":"other",
				"state":"pulling",
				"state_version":1
			}`,
			call: func(ctx context.Context, c *HTTPClient) error {
				_, err := c.ReportDeploymentState(
					ctx,
					"d",
					StateReportRequest{TaskID: "t", LeaseToken: "l", State: "pulling"},
				)
				return err
			},
			wantErr: ErrUnexpectedResponse,
		},
		{
			name:   "state mismatched deployment id",
			status: http.StatusOK,
			body: `{
				"deployment_id":"other",
				"task_id":"t",
				"state":"pulling",
				"state_version":1
			}`,
			call: func(ctx context.Context, c *HTTPClient) error {
				_, err := c.ReportDeploymentState(
					ctx,
					"d",
					StateReportRequest{TaskID: "t", LeaseToken: "l", State: "pulling"},
				)
				return err
			},
			wantErr: ErrUnexpectedResponse,
		},
		{
			name:   "logs negative accepted",
			status: http.StatusOK,
			body:   `{"deployment_id":"d","accepted":-1}`,
			call: func(ctx context.Context, c *HTTPClient) error {
				_, err := c.IngestDeploymentLogs(
					ctx,
					"d",
					LogBatchRequest{TaskID: "t", LeaseToken: "l"},
				)
				return err
			},
			wantErr: ErrUnexpectedResponse,
		},
		{
			name:   "logs mismatched deployment id",
			status: http.StatusOK,
			body:   `{"deployment_id":"other","accepted":1}`,
			call: func(ctx context.Context, c *HTTPClient) error {
				_, err := c.IngestDeploymentLogs(
					ctx,
					"d",
					LogBatchRequest{TaskID: "t", LeaseToken: "l"},
				)
				return err
			},
			wantErr: ErrUnexpectedResponse,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tt.body != "" {
					w.Header().Set("Content-Type", "application/json")
				}
				w.WriteHeader(tt.status)
				if tt.body != "" {
					_, _ = io.WriteString(w, tt.body)
				}
			}))
			defer srv.Close()

			client := newTestHTTPClient(t, srv.URL, time.Second)
			err := tt.call(context.Background(), client)
			if err == nil {
				t.Fatal("expected error")
			}
			if tt.wantErr != nil && !errors.Is(err, tt.wantErr) {
				t.Errorf("error = %v, want %v", err, tt.wantErr)
			}
			if tt.wantErr == nil {
				var httpErr *HTTPError
				if !errors.As(err, &httpErr) {
					t.Errorf("error = %T %v, want *HTTPError", err, err)
				}
			}
		})
	}
}

func TestHTTPClientTimeoutAndContextCancellation(t *testing.T) {
	blocking := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer blocking.Close()

	t.Run("request timeout", func(t *testing.T) {
		client := newTestHTTPClient(t, blocking.URL, 30*time.Millisecond)
		start := time.Now()
		err := client.Heartbeat(context.Background())
		if err == nil {
			t.Fatal("expected timeout error")
		}
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Fatalf("timeout took too long: %s", elapsed)
		}
		if strings.Contains(err.Error(), testAgentToken) {
			t.Errorf("timeout error leaked token: %v", err)
		}
	})

	t.Run("context cancellation", func(t *testing.T) {
		client := newTestHTTPClient(t, blocking.URL, time.Second)
		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			time.Sleep(20 * time.Millisecond)
			cancel()
		}()
		_, err := client.PollTask(ctx)
		if err == nil {
			t.Fatal("expected cancellation error")
		}
	})
}

func TestHTTPClientDoesNotFollowRedirectsWithToken(t *testing.T) {
	var redirectedRequests int
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirectedRequests++
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()

	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Agent-Token") != testAgentToken {
			t.Errorf("missing agent token on initial request")
		}
		http.Redirect(w, r, target.URL+"/steal", http.StatusFound)
	}))
	defer redirector.Close()

	client := newTestHTTPClient(t, redirector.URL, time.Second)
	err := client.Heartbeat(context.Background())
	if err == nil {
		t.Fatal("expected redirect response to be rejected")
	}
	var httpErr *HTTPError
	if !errors.As(err, &httpErr) {
		t.Fatalf("error = %T %v, want *HTTPError", err, err)
	}
	if httpErr.StatusCode != http.StatusFound {
		t.Errorf("StatusCode = %d, want 302", httpErr.StatusCode)
	}
	if redirectedRequests != 0 {
		t.Errorf("redirect target received %d requests, want 0", redirectedRequests)
	}
}

func TestHTTPClientServerUnavailable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	url := srv.URL
	srv.Close()

	client := newTestHTTPClient(t, url, 200*time.Millisecond)
	if err := client.Heartbeat(context.Background()); err == nil {
		t.Fatal("expected error for unavailable server")
	}
}
