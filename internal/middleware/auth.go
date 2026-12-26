package middleware

import (
	"net/http"
	"strings"
)

func RequireBearer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(
		w http.ResponseWriter,
		r *http.Request,
	) {
		token, ok := strings.CutPrefix(
			r.Header.Get("Authorization"),
			"Bearer ",
		)

		if !ok || strings.TrimSpace(token) == "" {
			http.Error(
				w,
				"unauthorized",
				http.StatusUnauthorized,
			)
			return
		}

		// Token validation belum diimplementasikan.
		http.Error(
			w,
			"unauthorized",
			http.StatusUnauthorized,
		)
	})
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
