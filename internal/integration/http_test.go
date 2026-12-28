package integration

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"dockshift/internal/router"
)

func TestHTTPIntegration(t *testing.T) {
	server := httptest.NewServer(router.New())
	defer server.Close()

	tests := []struct {
		name        string
		method      string
		path        string
		status      int
		contentType string
	}{
		{
			name:        "health endpoint",
			method:      http.MethodGet,
			path:        "/api/v1/health",
			status:      http.StatusOK,
			contentType: "application/json",
		},
		{
			name:        "public login without configured auth",
			method:      http.MethodPost,
			path:        "/api/v1/auth/login",
			status:      http.StatusServiceUnavailable,
			contentType: "text/plain",
		},
		{
			name:   "protected route without authentication",
			method: http.MethodGet,
			path:   "/api/v1/projects",
			status: http.StatusUnauthorized,
		},
		{
			name:        "frontend root",
			method:      http.MethodGet,
			path:        "/",
			status:      http.StatusOK,
			contentType: "text/html",
		},
		{
			name:        "SPA fallback",
			method:      http.MethodGet,
			path:        "/projects",
			status:      http.StatusOK,
			contentType: "text/html",
		},
		{
			name:        "unknown API",
			method:      http.MethodGet,
			path:        "/api/v1/unknown",
			status:      http.StatusNotFound,
			contentType: "text/plain",
		},
		{
			name:   "missing asset",
			method: http.MethodGet,
			path:   "/assets/missing.js",
			status: http.StatusNotFound,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req, err := http.NewRequest(
				tt.method,
				server.URL+tt.path,
				nil,
			)
			if err != nil {
				t.Fatal(err)
			}

			resp, err := server.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()

			if resp.StatusCode != tt.status {
				t.Errorf(
					"expected status %d, got %d",
					tt.status,
					resp.StatusCode,
				)
			}

			if tt.contentType != "" &&
				!strings.Contains(
					resp.Header.Get("Content-Type"),
					tt.contentType,
				) {
				t.Errorf(
					"unexpected content type: %s",
					resp.Header.Get("Content-Type"),
				)
			}
		})
	}
}
