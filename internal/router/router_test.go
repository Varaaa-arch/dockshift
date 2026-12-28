package router

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5/middleware"
)

func TestNotFound(t *testing.T) {
	handler := New()

	req := httptest.NewRequest(
		http.MethodGet,
		"/api/v1/unknown",
		nil,
	)

	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Errorf(
			"expected status %d, got %d",
			http.StatusNotFound,
			rec.Code,
		)
	}
}

func TestRequestID(t *testing.T) {
	handler := New()

	req := httptest.NewRequest(
		http.MethodGet,
		"/unknown",
		nil,
	)

	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", rec.Code)
	}
}

func TestRequestIDGenerated(t *testing.T) {
	var requestID string

	handler := middleware.RequestID(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requestID = middleware.GetReqID(r.Context())
			w.WriteHeader(http.StatusOK)
		}),
	)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if requestID == "" {
		t.Fatal("expected generated request ID")
	}

	if rec.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", rec.Code)
	}
}

func TestRouteSeparation(t *testing.T) {
	tests := []struct {
		name       string
		method     string
		path       string
		headerName string
		token      string
		wantStatus int
	}{
		{
			name:       "public login without configured auth",
			method:     http.MethodPost,
			path:       "/api/v1/auth/login",
			wantStatus: http.StatusServiceUnavailable,
		},
		{
			name:       "project without token",
			method:     http.MethodGet,
			path:       "/api/v1/projects",
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:       "project with unverified token",
			method:     http.MethodGet,
			path:       "/api/v1/projects",
			headerName: "Authorization",
			token:      "Bearer dummy-token",
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:       "node without token",
			method:     http.MethodGet,
			path:       "/api/v1/nodes",
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:       "deployment without token",
			method:     http.MethodGet,
			path:       "/api/v1/deployments",
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:       "agent without token",
			method:     http.MethodPost,
			path:       "/api/v1/agent/heartbeat",
			wantStatus: http.StatusServiceUnavailable,
		},
		{
			name:       "agent with unverified token",
			method:     http.MethodPost,
			path:       "/api/v1/agent/heartbeat",
			headerName: "X-Agent-Token",
			token:      "dummy-token",
			wantStatus: http.StatusServiceUnavailable,
		},
	}

	handler := New()

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(
				tt.method,
				tt.path,
				nil,
			)

			if tt.headerName != "" {
				req.Header.Set(
					tt.headerName,
					tt.token,
				)
			}

			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)

			if rec.Code != tt.wantStatus {
				t.Errorf(
					"expected %d, got %d",
					tt.wantStatus,
					rec.Code,
				)
			}
		})
	}
}

func TestHealthRoute(t *testing.T) {
	r := New()

	req := httptest.NewRequest(
		http.MethodGet,
		"/api/v1/health",
		nil,
	)

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("expected status 200, got %d", rec.Code)
	}
}

func TestAPIDoesNotFallbackToSPA(t *testing.T) {
	r := New()

	req := httptest.NewRequest(
		http.MethodGet,
		"/api/v1/unknown",
		nil,
	)

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Errorf(
			"expected 404, got %d",
			rec.Code,
		)
	}

	if strings.Contains(
		rec.Header().Get("Content-Type"),
		"text/html",
	) {
		t.Error("API route must not return SPA HTML")
	}
}
