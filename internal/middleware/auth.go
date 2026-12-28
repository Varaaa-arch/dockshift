package middleware

import (
	"context"
	"net/http"
	"strings"

	"dockshift/internal/security"
)

type contextKey string

const userIDKey contextKey = "userID"

func UserID(ctx context.Context) (string, bool) {
	id, ok := ctx.Value(userIDKey).(string)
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

			if !ok || strings.TrimSpace(token) == "" {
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

func RequireAgentToken(next http.Handler) http.Handler {
	return http.HandlerFunc(func(
		w http.ResponseWriter,
		r *http.Request,
	) {
		token := r.Header.Get("X-Agent-Token")

		if strings.TrimSpace(token) == "" {
			http.Error(
				w,
				"unauthorized",
				http.StatusUnauthorized,
			)
			return
		}

		// Agent token validation belum diimplementasikan.
		http.Error(
			w,
			"unauthorized",
			http.StatusUnauthorized,
		)
	})
}
