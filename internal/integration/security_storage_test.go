package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"dockshift/internal/repository"
	"dockshift/internal/router"
	"dockshift/internal/security"
	"dockshift/internal/service"
)

func TestCredentialAndTokenStorageIntegration(t *testing.T) {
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
		email    = "storage@dockshift.local"
		password = "TestPassword123!"
	)

	if err := users.SeedAdmin(ctx, email, password); err != nil {
		t.Fatalf("seed admin: %v", err)
	}

	server := httptest.NewServer(
		router.NewWithServices(users, tokens, pairings, nodes),
	)
	defer server.Close()

	type result struct {
		status int
		body   map[string]any
	}

	post := func(
		path string,
		body any,
		headers map[string]string,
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

		for key, value := range headers {
			req.Header.Set(key, value)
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

		return result{status: resp.StatusCode, body: data}
	}

	login := post(
		"/api/v1/auth/login",
		map[string]string{
			"email":    email,
			"password": password,
		},
		nil,
	)
	if login.status != http.StatusOK {
		t.Fatalf("login failed: %d", login.status)
	}

	accessToken, ok := login.body["access_token"].(string)
	if !ok || accessToken == "" {
		t.Fatal("access token is missing")
	}

	var passwordHash string
	err := db.QueryRowContext(ctx, `
		SELECT password_hash
		FROM users
		WHERE email = ?
	`, email).Scan(&passwordHash)
	if err != nil {
		t.Fatalf("read stored password hash: %v", err)
	}

	if passwordHash == password ||
		strings.Contains(passwordHash, password) {
		t.Fatal("password stored as plaintext")
	}

	if !strings.HasPrefix(passwordHash, "$2") {
		t.Fatalf("password is not a bcrypt hash: %q", passwordHash)
	}

	if err := security.VerifyPassword(passwordHash, password); err != nil {
		t.Fatalf("stored bcrypt hash does not match password: %v", err)
	}

	if err := security.VerifyPassword(
		passwordHash,
		"wrong-password",
	); err == nil {
		t.Fatal("stored bcrypt hash accepted wrong password")
	}

	create := post(
		"/api/v1/nodes/pairing",
		map[string]string{
			"node_name": "storage-node",
		},
		map[string]string{
			"Authorization": "Bearer " + accessToken,
		},
	)
	if create.status != http.StatusCreated {
		t.Fatalf("create pairing failed: %d", create.status)
	}

	pairingCode, ok := create.body["pairing_code"].(string)
	if !ok || pairingCode == "" {
		t.Fatal("pairing code is missing")
	}

	expectedPairingHash, err := security.HashAgentToken(
		pairingCode,
	)
	if err != nil {
		t.Fatalf("hash pairing code: %v", err)
	}

	var storedPairingHash string
	err = db.QueryRowContext(ctx, `
		SELECT code_hash
		FROM agent_pairings
		WHERE node_name = ?
	`, "storage-node").Scan(&storedPairingHash)
	if err != nil {
		t.Fatalf("read stored pairing hash: %v", err)
	}

	if storedPairingHash == pairingCode ||
		strings.Contains(storedPairingHash, pairingCode) {
		t.Fatal("raw pairing token stored in database")
	}

	if storedPairingHash != expectedPairingHash {
		t.Fatal("stored pairing hash does not match expected hash")
	}

	var rawPairingCount int
	err = db.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM agent_pairings
		WHERE code_hash = ?
	`, pairingCode).Scan(&rawPairingCount)
	if err != nil {
		t.Fatalf("count raw pairing tokens: %v", err)
	}

	if rawPairingCount != 0 {
		t.Fatal("raw pairing token found in SQLite")
	}

	pair := post(
		"/api/v1/agent/pair",
		map[string]string{
			"pairing_code": pairingCode,
		},
		nil,
	)
	if pair.status != http.StatusCreated {
		t.Fatalf("agent pairing failed: %d", pair.status)
	}

	nodeID, ok := pair.body["node_id"].(string)
	if !ok || nodeID == "" {
		t.Fatal("node ID is missing")
	}

	agentToken, ok := pair.body["agent_token"].(string)
	if !ok || agentToken == "" {
		t.Fatal("agent token is missing")
	}

	expectedAgentHash, err := security.HashAgentToken(agentToken)
	if err != nil {
		t.Fatalf("hash agent token: %v", err)
	}

	var storedAgentHash string
	err = db.QueryRowContext(ctx, `
		SELECT agent_token_hash
		FROM nodes
		WHERE id = ?
	`, nodeID).Scan(&storedAgentHash)
	if err != nil {
		t.Fatalf("read stored agent token hash: %v", err)
	}

	if storedAgentHash == agentToken ||
		strings.Contains(storedAgentHash, agentToken) {
		t.Fatal("raw agent token stored in database")
	}

	if storedAgentHash != expectedAgentHash {
		t.Fatal("stored agent token hash does not match expected hash")
	}

	var rawAgentCount int
	err = db.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM nodes
		WHERE agent_token_hash = ?
	`, agentToken).Scan(&rawAgentCount)
	if err != nil {
		t.Fatalf("count raw agent tokens: %v", err)
	}

	if rawAgentCount != 0 {
		t.Fatal("raw agent token found in SQLite")
	}
}
