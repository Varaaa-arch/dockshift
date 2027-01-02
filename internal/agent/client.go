package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"dockshift/internal/containerconfig"
	"dockshift/internal/deployment"
)

const (
	heartbeatPath = "/api/v1/agent/heartbeat"
	pollPath      = "/api/v1/agent/tasks/poll"
	renewPathFmt  = "/api/v1/agent/tasks/%s/renew"
	statePathFmt  = "/api/v1/agent/deployments/%s/state"
	logsPathFmt   = "/api/v1/agent/deployments/%s/logs"

	maxAPIResponseBytes = 1 << 20
)

var ErrUnexpectedResponse = errors.New("unexpected agent API response")

// HTTPError reports a non-success HTTP response from the control plane.
// It intentionally contains only the method, path, and status code; it
// never includes request credentials or response bodies.
type HTTPError struct {
	Method     string
	Path       string
	StatusCode int
}

func (e *HTTPError) Error() string {
	return fmt.Sprintf(
		"agent API %s %s returned HTTP %d",
		e.Method,
		e.Path,
		e.StatusCode,
	)
}

// Task is the workload metadata returned by POST /api/v1/agent/tasks/poll.
// The lease token is kept separately in TaskClaim so it is not passed to
// task processors accidentally.
type Task struct {
	TaskID                 string                 `json:"task_id"`
	DeploymentID           string                 `json:"deployment_id"`
	ProjectID              string                 `json:"project_id"`
	Kind                   string                 `json:"kind"`
	ImageTag               string                 `json:"image_tag"`
	Attempt                int                    `json:"attempt"`
	LeaseExpiresAt         time.Time              `json:"-"`
	DeploymentState        string                 `json:"deployment_state"`
	DeploymentStateVersion uint64                 `json:"deployment_state_version"`
	Config                 containerconfig.Config `json:"config"`
}

// TaskClaim is a claimed task plus its fencing lease credential.
type TaskClaim struct {
	Task       Task
	LeaseToken string
}

// StateReportRequest mirrors the server contract for
// POST /api/v1/agent/deployments/{deployment_id}/state.
type StateReportRequest struct {
	TaskID          string `json:"task_id"`
	LeaseToken      string `json:"lease_token"`
	State           string `json:"state"`
	ExpectedVersion uint64 `json:"expected_version"`
	ErrorMessage    string `json:"error_message"`
	ContainerID     string `json:"container_id,omitempty"`
	ContainerName   string `json:"container_name,omitempty"`
}

// StateReportResult is the response from the deployment state endpoint.
type StateReportResult struct {
	DeploymentID  string `json:"deployment_id"`
	TaskID        string `json:"task_id"`
	State         string `json:"state"`
	StateVersion  uint64 `json:"state_version"`
	ContainerID   string `json:"container_id,omitempty"`
	ContainerName string `json:"container_name,omitempty"`
}

// LogEntry is one deployment log entry accepted by the server.
type LogEntry struct {
	Sequence int64  `json:"sequence"`
	Level    string `json:"level"`
	Message  string `json:"message"`
}

// LogBatchRequest mirrors the server contract for
// POST /api/v1/agent/deployments/{deployment_id}/logs.
type LogBatchRequest struct {
	TaskID     string     `json:"task_id"`
	LeaseToken string     `json:"lease_token"`
	Entries    []LogEntry `json:"entries"`
}

// LogIngestResult is the response from the deployment log endpoint.
type LogIngestResult struct {
	DeploymentID string `json:"deployment_id"`
	Accepted     int    `json:"accepted"`
}

// Client is the server communication boundary used by Runtime. HTTPClient
// is the production implementation; tests can supply fakes.
type Client interface {
	Heartbeat(ctx context.Context) error
	PollTask(ctx context.Context) (*TaskClaim, error)
	RenewTask(
		ctx context.Context,
		taskID string,
		leaseToken string,
	) (time.Time, error)
	ReportDeploymentState(
		ctx context.Context,
		deploymentID string,
		request StateReportRequest,
	) (*StateReportResult, error)
	IngestDeploymentLogs(
		ctx context.Context,
		deploymentID string,
		request LogBatchRequest,
	) (*LogIngestResult, error)
}

// HTTPClient implements Client using net/http and the Milestone 3 agent
// HTTP contracts.
type HTTPClient struct {
	baseURL    string
	token      string
	httpClient *http.Client
}

// NewHTTPClient constructs an agent HTTP client with a bounded request
// timeout. The token is sent only in the X-Agent-Token header.
func NewHTTPClient(
	serverURL string,
	agentToken string,
	timeout time.Duration,
) (*HTTPClient, error) {
	parsed, err := parseServerURL(serverURL)
	if err != nil {
		return nil, &ConfigError{
			Field:  EnvServerURL,
			Reason: err.Error(),
		}
	}

	cfg := Config{
		ServerURL:         serverURL,
		AgentToken:        agentToken,
		PollInterval:      DefaultPollInterval,
		HeartbeatInterval: DefaultHeartbeatInterval,
		RequestTimeout:    timeout,
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}

	baseURL := parsed.Scheme + "://" + parsed.Host

	return &HTTPClient{
		baseURL: baseURL,
		token:   agentToken,
		httpClient: &http.Client{
			Timeout: timeout,
			// Agent endpoints never redirect. Refusing redirects also
			// prevents the X-Agent-Token header from being forwarded to
			// an unexpected target.
			CheckRedirect: func(
				req *http.Request,
				via []*http.Request,
			) error {
				return http.ErrUseLastResponse
			},
		},
	}, nil
}

func (c *HTTPClient) do(
	ctx context.Context,
	method string,
	path string,
	payload any,
) (*http.Response, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	var body io.Reader
	if payload != nil {
		encoded, err := json.Marshal(payload)
		if err != nil {
			return nil, fmt.Errorf(
				"agent API %s %s: encode request: %w",
				method,
				path,
				ErrUnexpectedResponse,
			)
		}
		body = bytes.NewReader(encoded)
	}

	req, err := http.NewRequestWithContext(
		ctx,
		method,
		c.baseURL+path,
		body,
	)
	if err != nil {
		return nil, fmt.Errorf(
			"agent API %s %s: build request",
			method,
			path,
		)
	}

	req.Header.Set("X-Agent-Token", c.token)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf(
			"agent API %s %s: %w",
			method,
			path,
			err,
		)
	}

	return resp, nil
}

func drainResponse(resp *http.Response) {
	if resp == nil || resp.Body == nil {
		return
	}

	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
}

func responseStatusError(
	method string,
	path string,
	resp *http.Response,
) error {
	drainResponse(resp)

	return &HTTPError{
		Method:     method,
		Path:       path,
		StatusCode: resp.StatusCode,
	}
}

func decodeJSONResponse(
	resp *http.Response,
	destination any,
) error {
	if resp == nil || resp.Body == nil {
		return fmt.Errorf(
			"%w: missing response body",
			ErrUnexpectedResponse,
		)
	}

	body, err := io.ReadAll(
		io.LimitReader(resp.Body, maxAPIResponseBytes+1),
	)
	if err != nil {
		return fmt.Errorf(
			"read agent API response: %w",
			err,
		)
	}
	if len(body) > maxAPIResponseBytes {
		return fmt.Errorf(
			"%w: response body too large",
			ErrUnexpectedResponse,
		)
	}

	decoder := json.NewDecoder(bytes.NewReader(body))
	if err := decoder.Decode(destination); err != nil {
		return fmt.Errorf(
			"%w: invalid JSON",
			ErrUnexpectedResponse,
		)
	}

	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return fmt.Errorf(
			"%w: trailing JSON",
			ErrUnexpectedResponse,
		)
	}

	return nil
}

// Heartbeat calls POST /api/v1/agent/heartbeat.
func (c *HTTPClient) Heartbeat(ctx context.Context) error {
	resp, err := c.do(ctx, http.MethodPost, heartbeatPath, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return responseStatusError(http.MethodPost, heartbeatPath, resp)
	}

	var payload struct {
		Status string `json:"status"`
	}
	if err := decodeJSONResponse(resp, &payload); err != nil {
		return err
	}
	if strings.TrimSpace(payload.Status) == "" {
		return fmt.Errorf(
			"%w: heartbeat response missing status",
			ErrUnexpectedResponse,
		)
	}

	return nil
}

type pollTaskWire struct {
	TaskID                 string                  `json:"task_id"`
	DeploymentID           string                  `json:"deployment_id"`
	ProjectID              string                  `json:"project_id"`
	Kind                   string                  `json:"kind"`
	ImageTag               string                  `json:"image_tag"`
	Attempt                int                     `json:"attempt"`
	LeaseToken             string                  `json:"lease_token"`
	LeaseExpiresAt         string                  `json:"lease_expires_at"`
	DeploymentState        string                  `json:"deployment_state"`
	DeploymentStateVersion *uint64                 `json:"deployment_state_version"`
	Config                 *containerconfig.Config `json:"config"`
}

// PollTask calls POST /api/v1/agent/tasks/poll. HTTP 204 means no task
// is currently available and returns (nil, nil).
func (c *HTTPClient) PollTask(
	ctx context.Context,
) (*TaskClaim, error) {
	resp, err := c.do(ctx, http.MethodPost, pollPath, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNoContent {
		drainResponse(resp)
		return nil, nil
	}

	if resp.StatusCode != http.StatusOK {
		return nil, responseStatusError(http.MethodPost, pollPath, resp)
	}

	var payload pollTaskWire
	if err := decodeJSONResponse(resp, &payload); err != nil {
		return nil, err
	}

	if strings.TrimSpace(payload.TaskID) == "" ||
		strings.TrimSpace(payload.DeploymentID) == "" ||
		strings.TrimSpace(payload.ProjectID) == "" ||
		strings.TrimSpace(payload.Kind) == "" ||
		strings.TrimSpace(payload.ImageTag) == "" ||
		strings.TrimSpace(payload.LeaseToken) == "" {
		return nil, fmt.Errorf(
			"%w: poll response missing required fields",
			ErrUnexpectedResponse,
		)
	}

	if _, err := deployment.ParseKind(payload.Kind); err != nil {
		return nil, fmt.Errorf(
			"%w: poll response has invalid kind",
			ErrUnexpectedResponse,
		)
	}

	if payload.Attempt < 1 {
		return nil, fmt.Errorf(
			"%w: poll response has invalid attempt",
			ErrUnexpectedResponse,
		)
	}

	if _, err := deployment.ParseState(payload.DeploymentState); err != nil {
		return nil, fmt.Errorf(
			"%w: poll response has invalid deployment_state",
			ErrUnexpectedResponse,
		)
	}
	if payload.DeploymentStateVersion == nil {
		return nil, fmt.Errorf(
			"%w: poll response missing deployment_state_version",
			ErrUnexpectedResponse,
		)
	}
	if payload.Config == nil {
		return nil, fmt.Errorf(
			"%w: poll response missing config",
			ErrUnexpectedResponse,
		)
	}
	if err := containerconfig.ValidateConfig(*payload.Config); err != nil {
		return nil, fmt.Errorf(
			"%w: poll response has invalid config",
			ErrUnexpectedResponse,
		)
	}
	if _, err := containerconfig.ComposeImage(
		payload.Config.ImageRepo,
		payload.ImageTag,
	); err != nil {
		return nil, fmt.Errorf(
			"%w: poll response has invalid image configuration",
			ErrUnexpectedResponse,
		)
	}

	expiresAt, err := parseLeaseExpiry(payload.LeaseExpiresAt)
	if err != nil {
		return nil, fmt.Errorf(
			"%w: poll response has invalid lease_expires_at",
			ErrUnexpectedResponse,
		)
	}

	return &TaskClaim{
		Task: Task{
			TaskID:                 payload.TaskID,
			DeploymentID:           payload.DeploymentID,
			ProjectID:              payload.ProjectID,
			Kind:                   payload.Kind,
			ImageTag:               payload.ImageTag,
			Attempt:                payload.Attempt,
			LeaseExpiresAt:         expiresAt,
			DeploymentState:        payload.DeploymentState,
			DeploymentStateVersion: *payload.DeploymentStateVersion,
			Config:                 *payload.Config,
		},
		LeaseToken: payload.LeaseToken,
	}, nil
}

// RenewTask calls POST /api/v1/agent/tasks/{task_id}/renew with the
// lease token in the request body.
func (c *HTTPClient) RenewTask(
	ctx context.Context,
	taskID string,
	leaseToken string,
) (time.Time, error) {
	if strings.TrimSpace(taskID) == "" {
		return time.Time{}, errors.New("renew task: task ID is required")
	}
	if strings.TrimSpace(leaseToken) == "" {
		return time.Time{}, errors.New("renew task: lease token is required")
	}

	path := fmt.Sprintf(renewPathFmt, url.PathEscape(taskID))

	resp, err := c.do(
		ctx,
		http.MethodPost,
		path,
		struct {
			LeaseToken string `json:"lease_token"`
		}{LeaseToken: leaseToken},
	)
	if err != nil {
		return time.Time{}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return time.Time{}, responseStatusError(http.MethodPost, path, resp)
	}

	var payload struct {
		TaskID         string `json:"task_id"`
		LeaseExpiresAt string `json:"lease_expires_at"`
	}
	if err := decodeJSONResponse(resp, &payload); err != nil {
		return time.Time{}, err
	}

	if payload.TaskID != taskID {
		return time.Time{}, fmt.Errorf(
			"%w: renew response task ID mismatch",
			ErrUnexpectedResponse,
		)
	}

	expiresAt, err := parseLeaseExpiry(payload.LeaseExpiresAt)
	if err != nil {
		return time.Time{}, fmt.Errorf(
			"%w: renew response has invalid lease_expires_at",
			ErrUnexpectedResponse,
		)
	}

	return expiresAt, nil
}

// ReportDeploymentState calls
// POST /api/v1/agent/deployments/{deployment_id}/state.
func (c *HTTPClient) ReportDeploymentState(
	ctx context.Context,
	deploymentID string,
	request StateReportRequest,
) (*StateReportResult, error) {
	if strings.TrimSpace(deploymentID) == "" {
		return nil, errors.New(
			"report deployment state: deployment ID is required",
		)
	}

	path := fmt.Sprintf(
		statePathFmt,
		url.PathEscape(deploymentID),
	)

	resp, err := c.do(ctx, http.MethodPost, path, request)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, responseStatusError(http.MethodPost, path, resp)
	}

	var result StateReportResult
	if err := decodeJSONResponse(resp, &result); err != nil {
		return nil, err
	}

	if strings.TrimSpace(result.DeploymentID) == "" ||
		strings.TrimSpace(result.TaskID) == "" ||
		strings.TrimSpace(result.State) == "" {
		return nil, fmt.Errorf(
			"%w: state response missing required fields",
			ErrUnexpectedResponse,
		)
	}
	if result.DeploymentID != deploymentID ||
		result.TaskID != request.TaskID {
		return nil, fmt.Errorf(
			"%w: state response does not match request",
			ErrUnexpectedResponse,
		)
	}
	if (result.ContainerID == "") != (result.ContainerName == "") {
		return nil, fmt.Errorf(
			"%w: state response has incomplete container identity",
			ErrUnexpectedResponse,
		)
	}
	if request.ContainerID != "" &&
		result.ContainerID != "" &&
		result.ContainerID != request.ContainerID {
		return nil, fmt.Errorf(
			"%w: state response container identity does not match request",
			ErrUnexpectedResponse,
		)
	}
	if request.ContainerName != "" &&
		result.ContainerName != "" &&
		result.ContainerName != request.ContainerName {
		return nil, fmt.Errorf(
			"%w: state response container identity does not match request",
			ErrUnexpectedResponse,
		)
	}

	return &result, nil
}

// IngestDeploymentLogs calls
// POST /api/v1/agent/deployments/{deployment_id}/logs.
func (c *HTTPClient) IngestDeploymentLogs(
	ctx context.Context,
	deploymentID string,
	request LogBatchRequest,
) (*LogIngestResult, error) {
	if strings.TrimSpace(deploymentID) == "" {
		return nil, errors.New(
			"ingest deployment logs: deployment ID is required",
		)
	}

	path := fmt.Sprintf(logsPathFmt, url.PathEscape(deploymentID))

	resp, err := c.do(ctx, http.MethodPost, path, request)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, responseStatusError(http.MethodPost, path, resp)
	}

	var result LogIngestResult
	if err := decodeJSONResponse(resp, &result); err != nil {
		return nil, err
	}

	if strings.TrimSpace(result.DeploymentID) == "" ||
		result.Accepted < 0 {
		return nil, fmt.Errorf(
			"%w: log ingest response missing required fields",
			ErrUnexpectedResponse,
		)
	}
	if result.DeploymentID != deploymentID {
		return nil, fmt.Errorf(
			"%w: log ingest response does not match request",
			ErrUnexpectedResponse,
		)
	}

	return &result, nil
}

func parseLeaseExpiry(raw string) (time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, errors.New("lease_expires_at is required")
	}

	parsed, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}, err
	}

	return parsed.UTC(), nil
}
