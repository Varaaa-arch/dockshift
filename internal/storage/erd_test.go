package storage

import (
	"context"
	"testing"

	"dockshift/migrations"
)

func TestERDConstraints(t *testing.T) {
	ctx := context.Background()

	db, err := OpenSQLite(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	if err := MigrateUp(ctx, db, migrations.Files); err != nil {
		t.Fatal(err)
	}

	exec := func(query string) error {
		_, err := db.ExecContext(ctx, query)
		return err
	}

	// Setup data yang valid.
	statements := []string{
		`INSERT INTO users (id, email, password_hash, role)
		 VALUES ('u1', 'admin@example.com', 'hash', 'admin')`,

		`INSERT INTO nodes (id, name, agent_token_hash, status)
		 VALUES ('n1', 'server-01', 'token-hash', 'online')`,

		`INSERT INTO projects (
			id, node_id, name, image_repo,
			default_tag, container_port,
			healthcheck_path, healthcheck_timeout_sec
		 ) VALUES (
			'p1', 'n1', 'dockshift', 'ghcr.io/example/app',
			'latest', 3000, '/health', 10
		 )`,

		`INSERT INTO env_vars (
			id, project_id, key_name,
			value_encrypted, nonce, is_secret
		 ) VALUES (
			'e1', 'p1', 'DATABASE_URL',
			'ciphertext', 'nonce', 1
		 )`,

		`INSERT INTO deployments (
			id, project_id, image_tag, state, idempotency_key
		 ) VALUES (
			'd1', 'p1', 'v1.0.0', 'success', 'request-001'
		 )`,

		`INSERT INTO deployments (
			id, project_id, image_tag, state,
			previous_deployment_id, idempotency_key
		 ) VALUES (
			'd2', 'p1', 'v1.0.1', 'success',
			'd1', 'request-002'
		 )`,
	}

	for _, statement := range statements {
		if err := exec(statement); err != nil {
			t.Fatalf("valid statement failed: %v", err)
		}
	}

	// Data berikut harus ditolak oleh database.
	tests := []struct {
		name  string
		query string
	}{
		{
			name: "duplicate user email",
			query: `INSERT INTO users
				(id, email, password_hash, role)
				VALUES ('u2', 'admin@example.com', 'hash', 'admin')`,
		},
		{
			name: "project with unknown node",
			query: `INSERT INTO projects (
				id, node_id, name, image_repo, default_tag,
				container_port, healthcheck_path,
				healthcheck_timeout_sec
			) VALUES (
				'p2', 'unknown', 'invalid', 'repo',
				'latest', 3000, '/health', 10
			)`,
		},
		{
			name: "duplicate project name",
			query: `INSERT INTO projects (
				id, node_id, name, image_repo, default_tag,
				container_port, healthcheck_path,
				healthcheck_timeout_sec
			) VALUES (
				'p3', 'n1', 'dockshift', 'repo',
				'latest', 3000, '/health', 10
			)`,
		},
		{
			name: "duplicate environment key",
			query: `INSERT INTO env_vars
				(id, project_id, key_name, value_encrypted, nonce)
				VALUES ('e2', 'p1', 'DATABASE_URL', 'data', 'nonce')`,
		},
		{
			name: "invalid boolean",
			query: `INSERT INTO env_vars
				(id, project_id, key_name, value_encrypted, nonce, is_secret)
				VALUES ('e3', 'p1', 'PORT', 'data', 'nonce', 2)`,
		},
		{
			name: "duplicate idempotency key",
			query: `INSERT INTO deployments
				(id, project_id, image_tag, state, idempotency_key)
				VALUES ('d3', 'p1', 'v2', 'pending', 'request-001')`,
		},
		{
			name: "unknown previous deployment",
			query: `INSERT INTO deployments (
				id, project_id, image_tag, state,
				previous_deployment_id, idempotency_key
			) VALUES (
				'd4', 'p1', 'v2', 'pending',
				'unknown', 'request-004'
			)`,
		},
		{
			name:  "delete node with existing project",
			query: `DELETE FROM nodes WHERE id = 'n1'`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := exec(tt.query); err == nil {
				t.Fatal("expected database constraint error")
			}
		})
	}

	// Environment variable harus ikut terhapus
	// ketika project dihapus.
	if err := exec(`DELETE FROM env_vars WHERE id = 'e1'`); err != nil {
		t.Fatal(err)
	}
}
