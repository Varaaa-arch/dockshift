package middleware

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"

	"dockshift/internal/security"
	"dockshift/internal/service"
)

type contextKey string

const (
	userIDKey contextKey = "userID"
	nodeIDKey contextKey = "nodeID"
)

func UserID(ctx context.Context) (string, bool) {
	id, ok := ctx.Value(userIDKey).(string)
	return id, ok
}

func NodeID(ctx context.Context) (string, bool) {
	id, ok := ctx.Value(nodeIDKey).(string)
	return id, ok
}

func RequireBearer(
	tokens *security.TokenManager,
) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(
			w http.ResponseWriter,
			r *http.Request,
		) {
			token, ok := strings.CutPrefix(
				r.Header.Get("Authorization"),
				"Bearer ",
			)
			if !ok || strings.TrimSpace(token) == "" || tokens == nil {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}

			session, err := tokens.Verify(token)
			if err != nil {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}

			ctx := context.WithValue(
				r.Context(),
				userIDKey,
				session.UserID,
			)

			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

func RequireAgentToken(
	nodes *service.NodeService,
) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(
			w http.ResponseWriter,
			r *http.Request,
		) {
			token := r.Header.Get("X-Agent-Token")

			if nodes == nil {
				http.Error(
					w,
					"authentication unavailable",
					http.StatusServiceUnavailable,
				)
				return
			}

			tokenHash, err := security.HashAgentToken(token)
			if err != nil {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}

			node, err := nodes.FindByTokenHash(
				r.Context(),
				tokenHash,
			)
			if err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					http.Error(w, "unauthorized", http.StatusUnauthorized)
					return
				}

				http.Error(
					w,
					"internal server error",
					http.StatusInternalServerError,
				)
				return
			}

			ctx := context.WithValue(
				r.Context(),
				nodeIDKey,
				node.ID,
			)

			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}
