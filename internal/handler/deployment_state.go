package handler

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"dockshift/internal/deployment"
	authmiddleware "dockshift/internal/middleware"
	"dockshift/internal/repository"
	"dockshift/internal/service"
)

const maxDeploymentStateBodyBytes = 8192

type DeploymentStateHandler struct {
	states *service.DeploymentStateService
}

func NewDeploymentStateHandler(
	states *service.DeploymentStateService,
) *DeploymentStateHandler {
	return &DeploymentStateHandler{states: states}
}

type reportDeploymentStateRequest struct {
	TaskID          string  `json:"task_id"`
	LeaseToken      string  `json:"lease_token"`
	State           string  `json:"state"`
	ExpectedVersion *uint64 `json:"expected_version"`
	ErrorMessage    string  `json:"error_message"`
	ContainerID     string  `json:"container_id"`
	ContainerName   string  `json:"container_name"`
}

type reportDeploymentStateResponse struct {
	DeploymentID  string `json:"deployment_id"`
	TaskID        string `json:"task_id"`
	State         string `json:"state"`
	StateVersion  uint64 `json:"state_version"`
	ContainerID   string `json:"container_id,omitempty"`
	ContainerName string `json:"container_name,omitempty"`
}

// ReportState applies a lease-fenced deployment state report for the
// authenticated node. Node identity comes exclusively from the agent
// authentication middleware context, never from the request body or
// path.
func (h *DeploymentStateHandler) ReportState(
	w http.ResponseWriter,
	r *http.Request,
) {
	nodeID, ok := authmiddleware.NodeID(r.Context())
	if !ok || strings.TrimSpace(nodeID) == "" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	if h.states == nil {
		http.Error(
			w,
			"deployment state reporting unavailable",
			http.StatusServiceUnavailable,
		)
		return
	}

	deploymentID := strings.TrimSpace(
		chi.URLParam(r, "deployment_id"),
	)
	if deploymentID == "" {
		http.Error(
			w,
			"deployment_id is required",
			http.StatusBadRequest,
		)
		return
	}

	r.Body = http.MaxBytesReader(
		w,
		r.Body,
		maxDeploymentStateBodyBytes,
	)

	var req reportDeploymentStateRequest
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

	if req.ExpectedVersion == nil {
		http.Error(
			w,
			"expected_version is required",
			http.StatusBadRequest,
		)
		return
	}

	result, err := h.states.ReportState(
		r.Context(),
		service.DeploymentStateReportInput{
			DeploymentID:    deploymentID,
			TaskID:          req.TaskID,
			NodeID:          nodeID,
			LeaseToken:      req.LeaseToken,
			State:           deployment.State(req.State),
			ExpectedVersion: *req.ExpectedVersion,
			ErrorMessage:    req.ErrorMessage,
			ContainerID:     req.ContainerID,
			ContainerName:   req.ContainerName,
		},
	)
	if err != nil {
		writeDeploymentStateError(w, err)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)

	_ = json.NewEncoder(w).Encode(reportDeploymentStateResponse{
		DeploymentID:  result.DeploymentID,
		TaskID:        result.TaskID,
		State:         string(result.State),
		StateVersion:  result.StateVersion,
		ContainerID:   result.ContainerID,
		ContainerName: result.ContainerName,
	})
}

func writeDeploymentStateError(
	w http.ResponseWriter,
	err error,
) {
	switch {
	case errors.Is(err, service.ErrInvalidNodeID):
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	case errors.Is(
		err,
		service.ErrDeploymentStateServiceNotConfigured,
	):
		http.Error(
			w,
			"deployment state reporting unavailable",
			http.StatusServiceUnavailable,
		)
	case errors.Is(err, service.ErrInvalidDeploymentStateReport):
		http.Error(
			w,
			"invalid state report",
			http.StatusBadRequest,
		)
	case errors.Is(err, deployment.ErrUnknownState):
		http.Error(
			w,
			"invalid deployment state",
			http.StatusBadRequest,
		)
	case errors.Is(err, repository.ErrTaskNotFound),
		errors.Is(err, repository.ErrDeploymentNotFound),
		errors.Is(err, repository.ErrProjectNotFound):
		http.Error(w, "not found", http.StatusNotFound)
	case errors.Is(err, repository.ErrInvalidLease),
		errors.Is(err, repository.ErrLeaseExpired):
		http.Error(
			w,
			"invalid or expired lease",
			http.StatusConflict,
		)
	case errors.Is(err, deployment.ErrInvalidTransition),
		errors.Is(err, deployment.ErrTerminalState),
		errors.Is(err, deployment.ErrServerControlledTransition),
		errors.Is(err, deployment.ErrInvalidSource):
		http.Error(
			w,
			"invalid deployment state transition",
			http.StatusConflict,
		)
	case errors.Is(err, deployment.ErrVersionConflict),
		errors.Is(err, service.ErrDeploymentReportConflict),
		errors.Is(err, service.ErrDeploymentCutover),
		errors.Is(err, service.ErrRollbackCutover),
		errors.Is(err, repository.ErrDeploymentEventConflict),
		errors.Is(err, repository.ErrConcurrentTaskConflict),
		errors.Is(err, repository.ErrTaskDeploymentState),
		errors.Is(err, repository.ErrCrossProjectDeployment),
		errors.Is(err, repository.ErrDeploymentNotActive),
		errors.Is(err, repository.ErrInvalidActiveDeployment),
		errors.Is(err, repository.ErrDeploymentIdentityConflict):
		http.Error(
			w,
			"deployment state conflict",
			http.StatusConflict,
		)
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
