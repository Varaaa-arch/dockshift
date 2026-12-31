package handler

// deployment_log.go — Phase 3.7 agent log ingestion and admin read endpoints.

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	authmiddleware "dockshift/internal/middleware"
	"dockshift/internal/repository"
	"dockshift/internal/service"
)

// maxLogIngestBodyBytes is the hard upper limit on ingest request body
// size. It is set large enough to accommodate MaxLogBatchSize entries of
// MaxLogMessageBytes each plus JSON framing, but not so large that a
// single request can exhaust server memory.
const maxLogIngestBodyBytes = 1_200_000 // ~1.2 MB

// maxLogsQueryLimit is the largest value accepted for the limit query
// parameter on the GET /logs endpoint.
const maxLogsQueryLimit = 200

// maxHistoryQueryLimit is the largest value accepted for the limit query
// parameter on the deployment history endpoint.
const maxHistoryQueryLimit = 100

// DeploymentLogHandler handles both agent log ingestion and admin reads.
type DeploymentLogHandler struct {
	logs *service.DeploymentLogService
}

// NewDeploymentLogHandler creates a handler backed by the given service.
func NewDeploymentLogHandler(
	logs *service.DeploymentLogService,
) *DeploymentLogHandler {
	return &DeploymentLogHandler{logs: logs}
}

// ---- Agent log ingestion ---- //

type logEntryRequest struct {
	Sequence int64  `json:"sequence"`
	Level    string `json:"level"`
	Message  string `json:"message"`
}

type logIngestRequest struct {
	TaskID     string            `json:"task_id"`
	LeaseToken string            `json:"lease_token"`
	Entries    []logEntryRequest `json:"entries"`
}

type logIngestResponse struct {
	DeploymentID string `json:"deployment_id"`
	Accepted     int    `json:"accepted"`
}

// IngestLogs handles POST /api/v1/agent/deployments/{deployment_id}/logs.
// Node identity comes from the agent authentication middleware only.
func (h *DeploymentLogHandler) IngestLogs(
	w http.ResponseWriter,
	r *http.Request,
) {
	nodeID, ok := authmiddleware.NodeID(r.Context())
	if !ok || strings.TrimSpace(nodeID) == "" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	if h.logs == nil {
		http.Error(
			w,
			"log ingestion unavailable",
			http.StatusServiceUnavailable,
		)
		return
	}

	deploymentID := strings.TrimSpace(chi.URLParam(r, "deployment_id"))
	if deploymentID == "" {
		http.Error(w, "deployment_id is required", http.StatusBadRequest)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxLogIngestBodyBytes)

	var req logIngestRequest
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(&req); err != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}

	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}

	entries := make([]service.LogEntryInput, len(req.Entries))
	for i, e := range req.Entries {
		entries[i] = service.LogEntryInput{
			Sequence: e.Sequence,
			Level:    e.Level,
			Message:  e.Message,
		}
	}

	result, err := h.logs.IngestLogs(
		r.Context(),
		service.LogIngestInput{
			DeploymentID: deploymentID,
			TaskID:       req.TaskID,
			NodeID:       nodeID,
			LeaseToken:   req.LeaseToken,
			Entries:      entries,
		},
	)
	if err != nil {
		writeLogIngestError(w, err)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)

	_ = json.NewEncoder(w).Encode(logIngestResponse{
		DeploymentID: result.DeploymentID,
		Accepted:     result.Accepted,
	})
}

// ---- Admin read endpoints ---- //

type deploymentDetailResponse struct {
	ID                         string  `json:"id"`
	ProjectID                  string  `json:"project_id"`
	ImageTag                   string  `json:"image_tag"`
	Kind                       string  `json:"kind"`
	State                      string  `json:"state"`
	StateVersion               uint64  `json:"state_version"`
	NodeID                     string  `json:"node_id"`
	ReplacesDeploymentID       *string `json:"replaces_deployment_id"`
	RollbackTargetDeploymentID *string `json:"rollback_target_deployment_id"`
	ErrorMessage               *string `json:"error_message"`
	CreatedAt                  string  `json:"created_at"`
	StartedAt                  *string `json:"started_at"`
	FinishedAt                 *string `json:"finished_at"`
}

// GetDeployment handles GET /api/v1/deployments/{deployment_id}.
func (h *DeploymentLogHandler) GetDeployment(
	w http.ResponseWriter,
	r *http.Request,
) {
	if h.logs == nil {
		http.Error(
			w,
			"deployment service unavailable",
			http.StatusServiceUnavailable,
		)
		return
	}

	deploymentID := strings.TrimSpace(chi.URLParam(r, "deployment_id"))
	if deploymentID == "" {
		http.Error(w, "deployment_id is required", http.StatusBadRequest)
		return
	}

	detail, err := h.logs.GetDeployment(r.Context(), deploymentID)
	if err != nil {
		writeDeploymentQueryError(w, err)
		return
	}

	resp := deploymentDetailResponse{
		ID:                         detail.ID,
		ProjectID:                  detail.ProjectID,
		ImageTag:                   detail.ImageTag,
		Kind:                       detail.Kind,
		State:                      detail.State,
		StateVersion:               detail.StateVersion,
		NodeID:                     detail.NodeID,
		ReplacesDeploymentID:       detail.ReplacesDeploymentID,
		RollbackTargetDeploymentID: detail.RollbackTargetDeploymentID,
		ErrorMessage:               detail.ErrorMessage,
		CreatedAt:                  detail.CreatedAt,
		StartedAt:                  detail.StartedAt,
		FinishedAt:                 detail.FinishedAt,
	}

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)

	_ = json.NewEncoder(w).Encode(resp)
}

type logPageResponse struct {
	DeploymentID string             `json:"deployment_id"`
	Entries      []service.LogEntry `json:"entries"`
	NextCursor   *int64             `json:"next_cursor"`
}

// GetDeploymentLogs handles GET /api/v1/deployments/{deployment_id}/logs.
// Supports ?after=<sequence>&limit=<n> query parameters.
func (h *DeploymentLogHandler) GetDeploymentLogs(
	w http.ResponseWriter,
	r *http.Request,
) {
	if h.logs == nil {
		http.Error(
			w,
			"log service unavailable",
			http.StatusServiceUnavailable,
		)
		return
	}

	deploymentID := strings.TrimSpace(chi.URLParam(r, "deployment_id"))
	if deploymentID == "" {
		http.Error(w, "deployment_id is required", http.StatusBadRequest)
		return
	}

	afterSequence := int64(0)

	if raw := r.URL.Query().Get("after"); raw != "" {
		parsed, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || parsed < 0 {
			http.Error(
				w,
				"after must be a non-negative integer",
				http.StatusBadRequest,
			)
			return
		}
		afterSequence = parsed
	}

	limit := 50

	if raw := r.URL.Query().Get("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 {
			http.Error(
				w,
				"limit must be a positive integer",
				http.StatusBadRequest,
			)
			return
		}
		if parsed > maxLogsQueryLimit {
			parsed = maxLogsQueryLimit
		}
		limit = parsed
	}

	page, err := h.logs.GetLogs(
		r.Context(),
		deploymentID,
		afterSequence,
		limit,
	)
	if err != nil {
		writeDeploymentQueryError(w, err)
		return
	}

	resp := logPageResponse{
		DeploymentID: page.DeploymentID,
		Entries:      page.Entries,
	}

	if page.NextCursor != 0 {
		cursor := page.NextCursor
		resp.NextCursor = &cursor
	}

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)

	_ = json.NewEncoder(w).Encode(resp)
}

type historyPageResponse struct {
	ProjectID  string                           `json:"project_id"`
	Entries    []service.DeploymentHistoryEntry `json:"entries"`
	NextCursor *string                          `json:"next_cursor"`
}

// GetProjectDeployments handles GET /api/v1/projects/{project_id}/deployments.
// Supports ?after=<deployment_id>&limit=<n> query parameters.
func (h *DeploymentLogHandler) GetProjectDeployments(
	w http.ResponseWriter,
	r *http.Request,
) {
	if h.logs == nil {
		http.Error(
			w,
			"deployment history service unavailable",
			http.StatusServiceUnavailable,
		)
		return
	}

	projectID := strings.TrimSpace(chi.URLParam(r, "project_id"))
	if projectID == "" {
		http.Error(w, "project_id is required", http.StatusBadRequest)
		return
	}

	afterID := r.URL.Query().Get("after")

	limit := 20

	if raw := r.URL.Query().Get("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 {
			http.Error(
				w,
				"limit must be a positive integer",
				http.StatusBadRequest,
			)
			return
		}
		if parsed > maxHistoryQueryLimit {
			parsed = maxHistoryQueryLimit
		}
		limit = parsed
	}

	page, err := h.logs.GetDeploymentHistory(
		r.Context(),
		projectID,
		afterID,
		limit,
	)
	if err != nil {
		writeDeploymentQueryError(w, err)
		return
	}

	resp := historyPageResponse{
		ProjectID: page.ProjectID,
		Entries:   page.Entries,
	}

	if page.NextCursor != "" {
		cursor := page.NextCursor
		resp.NextCursor = &cursor
	}

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)

	_ = json.NewEncoder(w).Encode(resp)
}

// ---- Error writers ---- //

func writeLogIngestError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, service.ErrInvalidNodeID):
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	case errors.Is(err, service.ErrDeploymentLogServiceNotConfigured):
		http.Error(w, "log ingestion unavailable", http.StatusServiceUnavailable)
	case errors.Is(err, service.ErrInvalidLogIngest):
		http.Error(w, "invalid log ingestion request", http.StatusBadRequest)
	case errors.Is(err, repository.ErrInvalidDeploymentLog):
		http.Error(w, "invalid log entry", http.StatusBadRequest)
	case errors.Is(err, repository.ErrTaskNotFound),
		errors.Is(err, repository.ErrDeploymentNotFound),
		errors.Is(err, repository.ErrProjectNotFound):
		// Return 404 only for missing deployment or project; task not
		// found is returned as 409 to avoid revealing task existence.
		http.Error(w, "not found", http.StatusNotFound)
	case errors.Is(err, repository.ErrInvalidLease),
		errors.Is(err, repository.ErrLeaseExpired):
		http.Error(w, "invalid or expired lease", http.StatusConflict)
	case errors.Is(err, repository.ErrDeploymentLogConflict):
		http.Error(
			w,
			"log sequence conflict",
			http.StatusConflict,
		)
	case errors.Is(err, repository.ErrDatabaseBusy):
		http.Error(w, "service temporarily unavailable", http.StatusServiceUnavailable)
	default:
		http.Error(w, "internal server error", http.StatusInternalServerError)
	}
}

func writeDeploymentQueryError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, service.ErrDeploymentLogServiceNotConfigured):
		http.Error(w, "service unavailable", http.StatusServiceUnavailable)
	case errors.Is(err, repository.ErrDeploymentNotFound),
		errors.Is(err, repository.ErrProjectNotFound):
		http.Error(w, "not found", http.StatusNotFound)
	case errors.Is(err, service.ErrHistoryCursorInvalid):
		http.Error(
			w,
			"invalid or unknown pagination cursor",
			http.StatusBadRequest,
		)
	case errors.Is(err, repository.ErrDatabaseBusy):
		http.Error(w, "service temporarily unavailable", http.StatusServiceUnavailable)
	default:
		http.Error(w, "internal server error", http.StatusInternalServerError)
	}
}
