package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dockshift/internal/repository"
	"dockshift/internal/router"
	"dockshift/internal/security"
	"dockshift/internal/service"
	"dockshift/internal/storage"
	"dockshift/migrations"
)

func setupAuthServer(t *testing.T) (*httptest.Server, *security.TokenManager) {
	t.Helper()

	return setupAuthServerWithTokenTTL(t, 24*time.Hour)
}

func setupAuthServerWithTokenTTL(
	t *testing.T,
	ttl time.Duration,
) (*httptest.Server, *security.TokenManager) {
	t.Helper()

	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "dockshift.db")

	db, err := storage.OpenSQLite(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		_ = db.Close()
	})

	if err := storage.MigrateUp(ctx, db, migrations.Files); err != nil {
		t.Fatal(err)
	}

	userRepo := repository.NewUserRepository(db)
	userService := service.NewUserService(userRepo)

	if err := userService.SeedAdmin(
		ctx,
		"admin@dockshift.local",
		"test-password-123",
	); err != nil {
		t.Fatal(err)
	}

	tokens := security.NewTokenManager(ttl)

	server := httptest.NewServer(
		router.NewWithAuth(userService, tokens),
	)

	t.Cleanup(server.Close)

	return server, tokens
}

func loginRequest(
	t *testing.T,
	server *httptest.Server,
	body string,
) *http.Response {
	t.Helper()

	resp, err := http.Post(
		server.URL+"/api/v1/auth/login",
		"application/json",
		strings.NewReader(body),
	)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		_ = resp.Body.Close()
	})

	return resp
}

func TestAuthLogin(t *testing.T) {
	server, _ := setupAuthServer(t)

	tests := []struct {
		name       string
		body       string
		wantStatus int
	}{
		{
			name: "valid admin credentials",
			body: `{
				"email": "admin@dockshift.local",
				"password": "test-password-123"
			}`,
			wantStatus: http.StatusOK,
		},
		{
			name: "wrong password",
			body: `{
				"email": "admin@dockshift.local",
				"password": "wrong-password"
			}`,
			wantStatus: http.StatusUnauthorized,
		},
		{
			name: "unknown email",
			body: `{
				"email": "unknown@dockshift.local",
				"password": "test-password-123"
			}`,
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:       "invalid JSON",
			body:       `{invalid-json}`,
			wantStatus: http.StatusBadRequest,
		},
		{
			name: "unknown field",
			body: `{
				"email": "admin@dockshift.local",
				"password": "test-password-123",
				"role": "ADMIN"
			}`,
			wantStatus: http.StatusBadRequest,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp := loginRequest(t, server, tt.body)

			if resp.StatusCode != tt.wantStatus {
				t.Fatalf(
					"expected status %d, got %d",
					tt.wantStatus,
					resp.StatusCode,
				)
			}
		})
	}
}

func TestAuthProtectedEndpoint(t *testing.T) {
	server, tokens := setupAuthServer(t)

	loginResp := loginRequest(t, server, `{
		"email": "admin@dockshift.local",
		"password": "test-password-123"
	}`)

	if loginResp.StatusCode != http.StatusOK {
		t.Fatalf("login failed: %d", loginResp.StatusCode)
	}

	if got := loginResp.Header.Get("Cache-Control"); got != "no-store" {
		t.Fatalf("unexpected Cache-Control: %s", got)
	}

	var result struct {
		AccessToken string `json:"access_token"`
		TokenType   string `json:"token_type"`
		ExpiresAt   string `json:"expires_at"`
	}

	if err := json.NewDecoder(loginResp.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}

	if result.AccessToken == "" {
		t.Fatal("access token is empty")
	}

	if result.TokenType != "Bearer" {
		t.Fatalf("unexpected token type: %s", result.TokenType)
	}

	session, err := tokens.Verify(result.AccessToken)
	if err != nil {
		t.Fatalf("token verification failed: %v", err)
	}

	if session.UserID == "" {
		t.Fatal("session user ID is empty")
	}

	expiresAt, err := time.Parse(time.RFC3339, result.ExpiresAt)
	if err != nil {
		t.Fatalf("invalid expiration time: %v", err)
	}

	if !expiresAt.After(time.Now()) {
		t.Fatal("token already expired")
	}

	tests := []struct {
		name       string
		token      string
		wantStatus int
	}{
		{
			name:       "without token",
			token:      "",
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:       "invalid token",
			token:      "invalid-token",
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:       "valid token",
			token:      result.AccessToken,
			wantStatus: http.StatusNotImplemented,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req, err := http.NewRequest(
				http.MethodGet,
				server.URL+"/api/v1/projects",
				bytes.NewReader(nil),
			)
			if err != nil {
				t.Fatal(err)
			}

			if tt.token != "" {
				req.Header.Set(
					"Authorization",
					"Bearer "+tt.token,
				)
			}

			resp, err := server.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()

			if resp.StatusCode != tt.wantStatus {
				t.Fatalf(
					"expected status %d, got %d",
					tt.wantStatus,
					resp.StatusCode,
				)
			}
		})
	}
}

func TestAuthRejectsExpiredSessionToken(t *testing.T) {
	server, tokens := setupAuthServerWithTokenTTL(t, 0)

	token, err := tokens.Issue("user-1")
	if err != nil {
		t.Fatal(err)
	}

	req, err := http.NewRequest(
		http.MethodGet,
		server.URL+"/api/v1/projects",
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}

	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf(
			"expected status %d, got %d",
			http.StatusUnauthorized,
			resp.StatusCode,
		)
	}
}
