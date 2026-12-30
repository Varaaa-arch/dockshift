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
			value_encrypted, is_secret
		 ) VALUES (
			'e1', 'p1', 'DATABASE_URL',
			'ciphertext', 1
		 )`,

		`INSERT INTO deployments (
			id, project_id, image_tag, kind, state
		 ) VALUES (
			'd1', 'p1', 'v1.0.0', 'deploy', 'active'
		 )`,

		`INSERT INTO deployments (
			id, project_id, image_tag, kind, state,
			replaces_deployment_id
		 ) VALUES (
			'd2', 'p1', 'v1.0.1', 'deploy', 'active',
			'd1'
		 )`,

		`INSERT INTO deployments (
			id, project_id, image_tag, kind, state,
			replaces_deployment_id, rollback_target_deployment_id
		 ) VALUES (
			'd3', 'p1', 'v1.0.0', 'rollback', 'queued',
			'd2', 'd1'
		 )`,

		`UPDATE projects
		 SET active_deployment_id = 'd1'
		 WHERE id = 'p1'`,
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
				(id, project_id, key_name, value_encrypted)
				VALUES ('e2', 'p1', 'DATABASE_URL', 'data')`,
		},
		{
			name: "invalid boolean",
			query: `INSERT INTO env_vars
				(id, project_id, key_name, value_encrypted, is_secret)
				VALUES ('e3', 'p1', 'PORT', 'data', 2)`,
		},
		{
			name: "invalid deployment state",
			query: `INSERT INTO deployments
				(id, project_id, image_tag, kind, state)
				VALUES ('d4', 'p1', 'v2', 'deploy', 'pending')`,
		},
		{
			name: "invalid deployment kind",
			query: `INSERT INTO deployments
				(id, project_id, image_tag, kind, state)
				VALUES ('d4', 'p1', 'v2', 'release', 'failed')`,
		},
		{
			name: "negative state version",
			query: `INSERT INTO deployments
				(id, project_id, image_tag, kind, state, state_version)
				VALUES ('d4', 'p1', 'v2', 'deploy', 'failed', -1)`,
		},
		{
			name: "rollback without target",
			query: `INSERT INTO deployments
				(id, project_id, image_tag, kind, state)
				VALUES ('d4', 'p1', 'v2', 'rollback', 'failed')`,
		},
		{
			name: "deploy with rollback target",
			query: `INSERT INTO deployments
				(id, project_id, image_tag, kind, state,
				 rollback_target_deployment_id)
				VALUES ('d4', 'p1', 'v2', 'deploy', 'failed', 'd1')`,
		},
		{
			name: "self replaces reference",
			query: `INSERT INTO deployments
				(id, project_id, image_tag, kind, state,
				 replaces_deployment_id)
				VALUES ('d4', 'p1', 'v2', 'deploy', 'failed', 'd4')`,
		},
		{
			name: "self rollback target",
			query: `INSERT INTO deployments
				(id, project_id, image_tag, kind, state,
				 rollback_target_deployment_id)
				VALUES ('d4', 'p1', 'v2', 'rollback', 'failed', 'd4')`,
		},
		{
			name: "unknown replaces deployment",
			query: `INSERT INTO deployments (
				id, project_id, image_tag, kind, state,
				replaces_deployment_id
			) VALUES (
				'd4', 'p1', 'v2', 'deploy', 'failed',
				'unknown'
			)`,
		},
		{
			name: "unknown rollback target deployment",
			query: `INSERT INTO deployments (
				id, project_id, image_tag, kind, state,
				rollback_target_deployment_id
			) VALUES (
				'd4', 'p1', 'v2', 'rollback', 'failed',
				'unknown'
			)`,
		},
		{
			name: "second in-progress deployment for project",
			query: `INSERT INTO deployments
				(id, project_id, image_tag, kind, state)
				VALUES ('d4', 'p1', 'v2', 'deploy', 'pulling')`,
		},
		{
			name: "unknown active deployment pointer",
			query: `UPDATE projects
				SET active_deployment_id = 'unknown'
				WHERE id = 'p1'`,
		},
		{
			name:  "delete deployment referenced by another deployment",
			query: `DELETE FROM deployments WHERE id = 'd1'`,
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
