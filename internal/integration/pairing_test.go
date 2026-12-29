package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"dockshift/internal/repository"
	"dockshift/internal/router"
	"dockshift/internal/security"
	"dockshift/internal/service"
)

func TestPairingIntegration(t *testing.T) {
	db := setupDatabase(t)
	ctx := context.Background()

	users := service.NewUserService(
		repository.NewUserRepository(db),
	)

	nodes := service.NewNodeService(
		repository.NewNodeRepository(db),
	)

	pairings := service.NewPairingService(
		repository.NewPairingRepository(db),
	)

	tokens := security.NewTokenManager(24 * time.Hour)

	const (
		email    = "pairing@dockshift.local"
		password = "TestPassword123!"
	)

	if err := users.SeedAdmin(ctx, email, password); err != nil {
		t.Fatalf("seed admin: %v", err)
	}

	server := httptest.NewServer(
		router.NewWithServices(
			users,
			tokens,
			pairings,
			nodes,
		),
	)
	defer server.Close()

	type result struct {
		status int
		body   map[string]any
	}

	post := func(
		path string,
		body any,
		header string,
		token string,
	) result {
		t.Helper()

		var payload bytes.Buffer

		if body != nil {
			if err := json.NewEncoder(&payload).Encode(body); err != nil {
				t.Fatal(err)
			}
		}

		req, err := http.NewRequest(
			http.MethodPost,
			server.URL+path,
			&payload,
		)
		if err != nil {
			t.Fatal(err)
		}

		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}

		if header != "" {
			req.Header.Set(header, token)
		}

		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()

		data := make(map[string]any)

		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			if err := json.NewDecoder(resp.Body).Decode(&data); err != nil {
				t.Fatalf("decode response: %v", err)
			}
		}

		return result{
			status: resp.StatusCode,
			body:   data,
		}
	}

	assertStatus := func(got, want int) {
		t.Helper()

		if got != want {
			t.Fatalf("expected HTTP %d, got %d", want, got)
		}
	}

	t.Run("login admin", func(t *testing.T) {
		login := post(
			"/api/v1/auth/login",
			map[string]string{
				"email":    email,
				"password": password,
			},
			"",
			"",
		)

		assertStatus(login.status, http.StatusOK)

		accessToken, ok := login.body["access_token"].(string)
		if !ok || accessToken == "" {
			t.Fatal("access token is missing")
		}

		t.Run("create pairing requires authentication", func(t *testing.T) {
			got := post(
				"/api/v1/nodes/pairing",
				map[string]string{
					"node_name": "test-node",
				},
				"",
				"",
			)

			assertStatus(
				got.status,
				http.StatusUnauthorized,
			)
		})

		create := post(
			"/api/v1/nodes/pairing",
			map[string]string{
				"node_name": "test-node",
			},
			"Authorization",
			"Bearer "+accessToken,
		)

		assertStatus(create.status, http.StatusCreated)

		code, ok := create.body["pairing_code"].(string)
		if !ok || code == "" {
			t.Fatal("pairing code is missing")
		}

		expiresAt, ok := create.body["expires_at"].(string)
		if !ok || expiresAt == "" {
			t.Fatal("pairing expiration is missing")
		}

		expiry, err := time.Parse(time.RFC3339, expiresAt)
		if err != nil || !expiry.After(time.Now()) {
			t.Fatalf("invalid pairing expiration: %s", expiresAt)
		}

		pair := post(
			"/api/v1/agent/pair",
			map[string]string{
				"pairing_code": code,
			},
			"",
			"",
		)

		assertStatus(pair.status, http.StatusCreated)

		nodeID, ok := pair.body["node_id"].(string)
		if !ok || nodeID == "" {
			t.Fatal("node ID is missing")
		}

		agentToken, ok := pair.body["agent_token"].(string)
		if !ok || agentToken == "" {
			t.Fatal("agent token is missing")
		}

		if agentToken == code {
			t.Fatal("agent token must differ from pairing code")
		}

		t.Run("paired node is offline initially", func(t *testing.T) {
			node, err := nodes.FindByID(ctx, nodeID)
			if err != nil {
				t.Fatalf("find node: %v", err)
			}

			if node.Name != "test-node" {
				t.Errorf("unexpected node name: %s", node.Name)
			}

			if node.Status != "OFFLINE" {
				t.Errorf("expected OFFLINE, got %s", node.Status)
			}

			if node.AgentTokenHash == agentToken {
				t.Error("raw agent token stored in database")
			}

			hash, err := security.HashAgentToken(agentToken)
			if err != nil {
				t.Fatal(err)
			}

			if node.AgentTokenHash != hash {
				t.Error("stored agent token hash does not match")
			}
		})

		t.Run("user token cannot authenticate as agent", func(t *testing.T) {
			cases := []struct {
				name   string
				header string
				value  string
			}{
				{
					name:   "as agent token header",
					header: "X-Agent-Token",
					value:  accessToken,
				},
				{
					name:   "as bearer header",
					header: "Authorization",
					value:  "Bearer " + accessToken,
				},
			}

			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					got := post(
						"/api/v1/agent/heartbeat",
						nil,
						tc.header,
						tc.value,
					)

					assertStatus(
						got.status,
						http.StatusUnauthorized,
					)
				})
			}
		})

		t.Run("agent token cannot authenticate as user", func(t *testing.T) {
			cases := []struct {
				name   string
				header string
				value  string
			}{
				{
					name:   "as bearer header",
					header: "Authorization",
					value:  "Bearer " + agentToken,
				},
				{
					name:   "as agent token header",
					header: "X-Agent-Token",
					value:  agentToken,
				},
			}

			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					got := post(
						"/api/v1/nodes/pairing",
						map[string]string{
							"node_name": "unauthorized-node",
						},
						tc.header,
						tc.value,
					)

					assertStatus(
						got.status,
						http.StatusUnauthorized,
					)
				})
			}
		})

		t.Run("pairing code cannot be reused", func(t *testing.T) {
			got := post(
				"/api/v1/agent/pair",
				map[string]string{
					"pairing_code": code,
				},
				"",
				"",
			)

			assertStatus(
				got.status,
				http.StatusUnauthorized,
			)
		})

		t.Run("invalid pairing code rejected", func(t *testing.T) {
			got := post(
				"/api/v1/agent/pair",
				map[string]string{
					"pairing_code": "invalid-code",
				},
				"",
				"",
			)

			assertStatus(
				got.status,
				http.StatusUnauthorized,
			)
		})

		t.Run("invalid agent token rejected", func(t *testing.T) {
			got := post(
				"/api/v1/agent/heartbeat",
				nil,
				"X-Agent-Token",
				"invalid-token",
			)

			assertStatus(
				got.status,
				http.StatusUnauthorized,
			)
		})

		t.Run("missing agent token rejected", func(t *testing.T) {
			got := post(
				"/api/v1/agent/heartbeat",
				nil,
				"",
				"",
			)

			assertStatus(
				got.status,
				http.StatusUnauthorized,
			)
		})

		t.Run("valid heartbeat updates node", func(t *testing.T) {
			got := post(
				"/api/v1/agent/heartbeat",
				nil,
				"X-Agent-Token",
				agentToken,
			)

			assertStatus(got.status, http.StatusOK)

			node, err := nodes.FindByID(ctx, nodeID)
			if err != nil {
				t.Fatalf("find node: %v", err)
			}

			if node.Status != "ONLINE" {
				t.Errorf("expected ONLINE, got %s", node.Status)
			}

			if !node.LastSeenAt.Valid || node.LastSeenAt.String == "" {
				t.Error("last_seen_at was not updated")
			}
		})
	})
}
