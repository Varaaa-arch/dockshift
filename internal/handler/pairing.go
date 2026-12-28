package handler

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"dockshift/internal/service"
)

type PairingHandler struct {
	pairings *service.PairingService
}

func NewPairingHandler(
	pairings *service.PairingService,
) *PairingHandler {
	return &PairingHandler{
		pairings: pairings,
	}
}

func (h *PairingHandler) Create(
	w http.ResponseWriter,
	r *http.Request,
) {
	if h.pairings == nil {
		http.Error(
			w,
			"pairing unavailable",
			http.StatusServiceUnavailable,
		)
		return
	}

	var req struct {
		NodeName string `json:"node_name"`
	}

	r.Body = http.MaxBytesReader(w, r.Body, 4096)

	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(&req); err != nil {
		http.Error(
			w,
			"invalid request",
			http.StatusBadRequest,
		)
		return
	}

	pairing, err := h.pairings.Create(
		r.Context(),
		req.NodeName,
	)
	if err != nil {
		if errors.Is(err, service.ErrInvalidNodeName) {
			http.Error(
				w,
				"invalid node name",
				http.StatusBadRequest,
			)
			return
		}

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
	w.Header().Set(
		"Cache-Control",
		"no-store",
	)
	w.WriteHeader(http.StatusCreated)

	_ = json.NewEncoder(w).Encode(map[string]any{
		"pairing_code": pairing.Code,
		"expires_at": pairing.ExpiresAt.UTC().Format(
			time.RFC3339,
		),
	})
}

func (h *PairingHandler) Pair(
	w http.ResponseWriter,
	r *http.Request,
) {
	if h.pairings == nil {
		http.Error(
			w,
			"pairing unavailable",
			http.StatusServiceUnavailable,
		)
		return
	}

	var req struct {
		PairingCode string `json:"pairing_code"`
	}

	r.Body = http.MaxBytesReader(w, r.Body, 4096)

	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(&req); err != nil {
		http.Error(
			w,
			"invalid request",
			http.StatusBadRequest,
		)
		return
	}

	agent, err := h.pairings.Pair(
		r.Context(),
		req.PairingCode,
	)
	if err != nil {
		if errors.Is(err, service.ErrInvalidPairingCode) {
			http.Error(
				w,
				"invalid or expired pairing code",
				http.StatusUnauthorized,
			)
			return
		}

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
	w.Header().Set(
		"Cache-Control",
		"no-store",
	)
	w.WriteHeader(http.StatusCreated)

	_ = json.NewEncoder(w).Encode(map[string]string{
		"node_id":     agent.NodeID,
		"agent_token": agent.Token,
	})
}
