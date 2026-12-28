package handler

import (
	"encoding/json"
	"net/http"

	authmiddleware "dockshift/internal/middleware"
	"dockshift/internal/service"
)

type HeartbeatHandler struct {
	nodes *service.NodeService
}

func NewHeartbeatHandler(
	nodes *service.NodeService,
) *HeartbeatHandler {
	return &HeartbeatHandler{
		nodes: nodes,
	}
}

func (h *HeartbeatHandler) Handle(
	w http.ResponseWriter,
	r *http.Request,
) {
	nodeID, ok := authmiddleware.NodeID(r.Context())
	if !ok {
		http.Error(
			w,
			"unauthorized",
			http.StatusUnauthorized,
		)
		return
	}

	if err := h.nodes.UpdateHeartbeat(
		r.Context(),
		nodeID,
		"ONLINE",
	); err != nil {
		http.Error(
			w,
			"internal server error",
			http.StatusInternalServerError,
		)
		return
	}

	w.Header().Set(
		"Content-Type",
		"application/json",
	)

	_ = json.NewEncoder(w).Encode(map[string]string{
		"status": "ONLINE",
	})
}
