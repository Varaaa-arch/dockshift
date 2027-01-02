package handler

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"dockshift/internal/containerconfig"
	authmiddleware "dockshift/internal/middleware"
	"dockshift/internal/repository"
	"dockshift/internal/service"
)

const maxAgentTaskBodyBytes = 4096

type AgentTaskHandler struct {
	tasks *service.AgentTaskService
}

func NewAgentTaskHandler(
	tasks *service.AgentTaskService,
) *AgentTaskHandler {
	return &AgentTaskHandler{tasks: tasks}
}

type pollTaskResponse struct {
	TaskID                 string                 `json:"task_id"`
	DeploymentID           string                 `json:"deployment_id"`
	ProjectID              string                 `json:"project_id"`
	Kind                   string                 `json:"kind"`
	ImageTag               string                 `json:"image_tag"`
	Attempt                int                    `json:"attempt"`
	LeaseToken             string                 `json:"lease_token"`
	LeaseExpiresAt         string                 `json:"lease_expires_at"`
	DeploymentState        string                 `json:"deployment_state"`
	DeploymentStateVersion uint64                 `json:"deployment_state_version"`
	Config                 containerconfig.Config `json:"config"`
}

type renewTaskResponse struct {
	TaskID         string `json:"task_id"`
	LeaseExpiresAt string `json:"lease_expires_at"`
}

// Poll claims the next task for the authenticated node. The node identity
// is taken exclusively from X-Agent-Token middleware context; any request
// body is ignored.
func (h *AgentTaskHandler) Poll(
	w http.ResponseWriter,
	r *http.Request,
) {
	nodeID, ok := authmiddleware.NodeID(r.Context())
	if !ok || strings.TrimSpace(nodeID) == "" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	if h.tasks == nil {
		http.Error(
			w,
			"agent tasks unavailable",
			http.StatusServiceUnavailable,
		)
		return
	}

	assignment, err := h.tasks.Poll(r.Context(), nodeID)
	if err != nil {
		writeAgentTaskError(w, err)
		return
	}

	if assignment == nil {
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusNoContent)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)

	_ = json.NewEncoder(w).Encode(pollTaskResponse{
		TaskID:                 assignment.TaskID,
		DeploymentID:           assignment.DeploymentID,
		ProjectID:              assignment.ProjectID,
		Kind:                   string(assignment.Kind),
		ImageTag:               assignment.ImageTag,
		Attempt:                assignment.Attempt,
		LeaseToken:             assignment.LeaseToken,
		LeaseExpiresAt:         formatLeaseExpiry(assignment.LeaseExpiresAt),
		DeploymentState:        string(assignment.DeploymentState),
		DeploymentStateVersion: assignment.DeploymentStateVersion,
		Config:                 assignment.Config,
	})
}

// Renew extends an active lease belonging to the authenticated node. The
// lease token is supplied in the request body and validated as a fencing
// credential together with task ID, node ID, status, and expiry.
func (h *AgentTaskHandler) Renew(
	w http.ResponseWriter,
	r *http.Request,
) {
	nodeID, ok := authmiddleware.NodeID(r.Context())
	if !ok || strings.TrimSpace(nodeID) == "" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	if h.tasks == nil {
		http.Error(
			w,
			"agent tasks unavailable",
			http.StatusServiceUnavailable,
		)
		return
	}

	taskID := strings.TrimSpace(chi.URLParam(r, "task_id"))
	if taskID == "" {
		http.Error(w, "task ID is required", http.StatusBadRequest)
		return
	}

	var req struct {
		LeaseToken string `json:"lease_token"`
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxAgentTaskBodyBytes)

	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(&req); err != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}

	if strings.TrimSpace(req.LeaseToken) == "" {
		http.Error(w, "lease_token is required", http.StatusBadRequest)
		return
	}

	renewed, err := h.tasks.Renew(
		r.Context(),
		taskID,
		nodeID,
		req.LeaseToken,
	)
	if err != nil {
		writeAgentTaskError(w, err)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)

	_ = json.NewEncoder(w).Encode(renewTaskResponse{
		TaskID:         renewed.ID,
		LeaseExpiresAt: formatLeaseExpiry(renewed.LeaseExpiresAt.String),
	})
}

func writeAgentTaskError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, service.ErrInvalidNodeID):
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	case errors.Is(err, service.ErrAgentTaskServiceNotConfigured):
		http.Error(
			w,
			"agent tasks unavailable",
			http.StatusServiceUnavailable,
		)
	case errors.Is(err, repository.ErrTaskNotFound),
		errors.Is(err, repository.ErrTaskAlreadyLeased):
		http.Error(w, "task not found", http.StatusNotFound)
	case errors.Is(err, repository.ErrInvalidLease),
		errors.Is(err, repository.ErrLeaseExpired):
		http.Error(
			w,
			"invalid or expired lease",
			http.StatusConflict,
		)
	case errors.Is(err, repository.ErrTaskMaxAttemptsExceeded),
		errors.Is(err, repository.ErrConcurrentTaskConflict):
		http.Error(w, "task conflict", http.StatusConflict)
	case errors.Is(err, repository.ErrDatabaseBusy):
		http.Error(
			w,
			"service temporarily unavailable",
			http.StatusServiceUnavailable,
		)
	default:
		http.Error(w, "internal server error", http.StatusInternalServerError)
	}
}

func formatLeaseExpiry(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}

	layouts := []string{
		"2006-01-02 15:04:05",
		time.RFC3339Nano,
		time.RFC3339,
	}

	for _, layout := range layouts {
		parsed, err := time.ParseInLocation(layout, raw, time.UTC)
		if err == nil {
			return parsed.UTC().Format(time.RFC3339)
		}
	}

	return raw
}
