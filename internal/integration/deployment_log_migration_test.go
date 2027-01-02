package integration_test

import (
	"context"
	"database/sql"
	"reflect"
	"testing"

	"dockshift/internal/storage"
	"dockshift/migrations"
)

func TestDeploymentLogMigrationFreshSchema(t *testing.T) {
	db := setupDatabase(t)
	ctx := context.Background()

	// Verify columns.
	expectedColumns := []string{
		"id",
		"deployment_id",
		"node_id",
		"sequence",
		"level",
		"message",
		"created_at",
	}

	rows, err := db.QueryContext(ctx, `
		SELECT name
		FROM pragma_table_info('deployment_logs')
		ORDER BY cid
	`)
	if err != nil {
		t.Fatalf("deployment_logs columns: %v", err)
	}

	var columns []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			t.Fatalf("scan column: %v", err)
		}
		columns = append(columns, name)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		t.Fatalf("columns rows: %v", err)
	}
	rows.Close()

	if !reflect.DeepEqual(columns, expectedColumns) {
		t.Errorf("deployment_logs columns = %v, want %v", columns, expectedColumns)
	}

	// Verify migration version recorded.
	var migrationCount int
	if err := db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM schema_migrations WHERE version = 8
	`).Scan(&migrationCount); err != nil {
		t.Fatalf("check migration version 8: %v", err)
	}
	if migrationCount != 1 {
		t.Errorf("migration 0008 applied = %d, want 1", migrationCount)
	}

	// Verify indexes.
	wantIndexes := []string{
		"idx_deployment_logs_deployment_id",
		"idx_deployment_logs_deployment_sequence",
	}
	indexRows, err := db.QueryContext(ctx, `
		SELECT name
		FROM sqlite_master
		WHERE type = 'index'
			AND tbl_name = 'deployment_logs'
			AND sql IS NOT NULL
		ORDER BY name
	`)
	if err != nil {
		t.Fatalf("deployment_logs indexes: %v", err)
	}
	var indexes []string
	for indexRows.Next() {
		var name string
		if err := indexRows.Scan(&name); err != nil {
			indexRows.Close()
			t.Fatalf("scan index: %v", err)
		}
		indexes = append(indexes, name)
	}
	if err := indexRows.Err(); err != nil {
		indexRows.Close()
		t.Fatalf("index rows: %v", err)
	}
	indexRows.Close()

	if !reflect.DeepEqual(indexes, wantIndexes) {
		t.Errorf("deployment_logs indexes = %v, want %v", indexes, wantIndexes)
	}

	// Unique constraint on (deployment_id, sequence).
	var uniqueFlag int
	if err := db.QueryRowContext(ctx, `
		SELECT "unique"
		FROM pragma_index_list('deployment_logs')
		WHERE name = 'idx_deployment_logs_deployment_sequence'
			OR (name LIKE '%deployment_logs%' AND "unique" = 1)
	`).Scan(&uniqueFlag); err != nil && err != sql.ErrNoRows {
		t.Fatalf("read unique index: %v", err)
	}
	// Also check via sqlite_master for the actual unique constraint.
	var uniqueConstraintCount int
	if err := db.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM sqlite_master
		WHERE type = 'index'
			AND tbl_name = 'deployment_logs'
			AND sql LIKE '%UNIQUE%'
	`).Scan(&uniqueConstraintCount); err != nil {
		t.Fatalf("check unique constraint: %v", err)
	}
	// There should be a UNIQUE constraint embedded in the table DDL.
	// Verify by trying to insert a duplicate.
	createTestNode(t, db, "node-log-unique")
	createTestProject(t, db, "project-log-unique", "node-log-unique", "app-unique")
	if _, err := db.ExecContext(ctx, `
		INSERT INTO deployments (id, project_id, image_tag, kind, state)
		VALUES ('deploy-log-unique', 'project-log-unique', 'v1', 'deploy', 'queued')
	`); err != nil {
		t.Fatalf("insert deployment for unique test: %v", err)
	}

	if _, err := db.ExecContext(ctx, `
		INSERT INTO deployment_logs (deployment_id, node_id, sequence, level, message)
		VALUES ('deploy-log-unique', 'node-log-unique', 1, 'info', 'first')
	`); err != nil {
		t.Fatalf("insert first log entry: %v", err)
	}

	if _, err := db.ExecContext(ctx, `
		INSERT INTO deployment_logs (deployment_id, node_id, sequence, level, message)
		VALUES ('deploy-log-unique', 'node-log-unique', 1, 'info', 'duplicate')
	`); err == nil {
		t.Error("expected UNIQUE violation for duplicate (deployment_id, sequence)")
	}

	// Different sequence is allowed.
	if _, err := db.ExecContext(ctx, `
		INSERT INTO deployment_logs (deployment_id, node_id, sequence, level, message)
		VALUES ('deploy-log-unique', 'node-log-unique', 2, 'info', 'second')
	`); err != nil {
		t.Errorf("unexpected error for different sequence: %v", err)
	}

	assertForeignKeyCheckEmpty(t, db)
}

func TestDeploymentLogMigrationConstraints(t *testing.T) {
	db := setupDatabase(t)
	ctx := context.Background()

	createTestNode(t, db, "node-log-con")
	createTestProject(t, db, "project-log-con", "node-log-con", "app-con")

	if _, err := db.ExecContext(ctx, `
		INSERT INTO deployments (id, project_id, image_tag, kind, state)
		VALUES ('deploy-log-con', 'project-log-con', 'v1', 'deploy', 'queued')
	`); err != nil {
		t.Fatalf("insert deployment: %v", err)
	}

	constraintCases := []struct {
		name string
		sql  string
		args []any
	}{
		{
			name: "sequence zero rejected",
			sql: `INSERT INTO deployment_logs
				(deployment_id, node_id, sequence, level, message)
				VALUES (?, ?, 0, 'info', 'msg')`,
			args: []any{"deploy-log-con", "node-log-con"},
		},
		{
			name: "sequence negative rejected",
			sql: `INSERT INTO deployment_logs
				(deployment_id, node_id, sequence, level, message)
				VALUES (?, ?, -1, 'info', 'msg')`,
			args: []any{"deploy-log-con", "node-log-con"},
		},
		{
			name: "unknown level rejected",
			sql: `INSERT INTO deployment_logs
				(deployment_id, node_id, sequence, level, message)
				VALUES (?, ?, 1, 'trace', 'msg')`,
			args: []any{"deploy-log-con", "node-log-con"},
		},
		{
			name: "empty message rejected",
			sql: `INSERT INTO deployment_logs
				(deployment_id, node_id, sequence, level, message)
				VALUES (?, ?, 1, 'info', '')`,
			args: []any{"deploy-log-con", "node-log-con"},
		},
		{
			name: "unknown deployment rejected",
			sql: `INSERT INTO deployment_logs
				(deployment_id, node_id, sequence, level, message)
				VALUES ('no-such-deploy', ?, 1, 'info', 'msg')`,
			args: []any{"node-log-con"},
		},
		{
			name: "unknown node rejected",
			sql: `INSERT INTO deployment_logs
				(deployment_id, node_id, sequence, level, message)
				VALUES (?, 'no-such-node', 1, 'info', 'msg')`,
			args: []any{"deploy-log-con"},
		},
	}

	for _, tc := range constraintCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := db.ExecContext(ctx, tc.sql, tc.args...); err == nil {
				t.Errorf("expected constraint rejection for %s", tc.name)
			}
		})
	}

	// Valid insertions for all accepted levels.
	for seq, level := range []string{"debug", "info", "warn", "error"} {
		if _, err := db.ExecContext(ctx, `
			INSERT INTO deployment_logs
				(deployment_id, node_id, sequence, level, message)
			VALUES (?, ?, ?, ?, ?)
		`, "deploy-log-con", "node-log-con", seq+1, level, "valid message"); err != nil {
			t.Errorf("insert %s entry: %v", level, err)
		}
	}

	assertForeignKeyCheckEmpty(t, db)
}

func TestDeploymentLogMigrationDownAndReapply(t *testing.T) {
	db := setupDatabase(t)
	ctx := context.Background()

	// Insert a log entry before rolling back.
	createTestNode(t, db, "node-log-down")
	createTestProject(t, db, "project-log-down", "node-log-down", "app-down")

	if _, err := db.ExecContext(ctx, `
		INSERT INTO deployments (id, project_id, image_tag, kind, state)
		VALUES ('deploy-log-down', 'project-log-down', 'v1', 'deploy', 'queued')
	`); err != nil {
		t.Fatalf("insert deployment: %v", err)
	}

	if _, err := db.ExecContext(ctx, `
		INSERT INTO deployment_logs
			(deployment_id, node_id, sequence, level, message)
		VALUES ('deploy-log-down', 'node-log-down', 1, 'info', 'hello')
	`); err != nil {
		t.Fatalf("insert log entry: %v", err)
	}

	// Roll back migration 0011 first, then 0010, 0009 and 0008.
	if err := storage.MigrateDown(ctx, db, migrations.Files); err != nil {
		t.Fatalf("migrate down 0011: %v", err)
	}

	if err := storage.MigrateDown(ctx, db, migrations.Files); err != nil {
		t.Fatalf("migrate down 0010: %v", err)
	}

	if err := storage.MigrateDown(ctx, db, migrations.Files); err != nil {
		t.Fatalf("migrate down 0009: %v", err)
	}

	if err := storage.MigrateDown(ctx, db, migrations.Files); err != nil {
		t.Fatalf("migrate down 0008: %v", err)
	}

	var logTableCount int
	if err := db.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM sqlite_master
		WHERE type = 'table' AND name = 'deployment_logs'
	`).Scan(&logTableCount); err != nil {
		t.Fatalf("check deployment_logs after down: %v", err)
	}
	if logTableCount != 0 {
		t.Errorf("deployment_logs table remains after down: %d", logTableCount)
	}

	var logIndexCount int
	if err := db.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM sqlite_master
		WHERE type = 'index' AND tbl_name = 'deployment_logs'
	`).Scan(&logIndexCount); err != nil {
		t.Fatalf("check deployment_logs indexes after down: %v", err)
	}
	if logIndexCount != 0 {
		t.Errorf("deployment_logs indexes remain after down: %d", logIndexCount)
	}

	var latestVersion int
	if err := db.QueryRowContext(ctx, `
		SELECT COALESCE(MAX(version), 0) FROM schema_migrations
	`).Scan(&latestVersion); err != nil {
		t.Fatalf("read version after down: %v", err)
	}
	if latestVersion != 7 {
		t.Errorf("version after down = %d, want 7", latestVersion)
	}

	// Other tables must be intact.
	for _, table := range []string{
		"deployments", "nodes", "agent_tasks", "deployment_events",
	} {
		count := countTestRows(t, db, table)
		if table == "deployments" && count != 1 {
			t.Errorf("%s count after down = %d, want 1", table, count)
		}
	}

	// Reapply.
	if err := storage.MigrateUp(ctx, db, migrations.Files); err != nil {
		t.Fatalf("reapply 0008: %v", err)
	}

	if err := db.QueryRowContext(ctx, `
		SELECT COALESCE(MAX(version), 0) FROM schema_migrations
	`).Scan(&latestVersion); err != nil {
		t.Fatalf("read version after reapply: %v", err)
	}
	if latestVersion != 11 {
		t.Errorf("version after reapply = %d, want 11", latestVersion)
	}

	// Table is empty after reapply (down migration drops all data).
	if count := countTestRows(t, db, "deployment_logs"); count != 0 {
		t.Errorf("deployment_logs after reapply = %d, want 0 (down dropped data)", count)
	}

	// New insertions work after reapply.
	if _, err := db.ExecContext(ctx, `
		INSERT INTO deployment_logs
			(deployment_id, node_id, sequence, level, message)
		VALUES ('deploy-log-down', 'node-log-down', 1, 'info', 'after reapply')
	`); err != nil {
		t.Errorf("insert after reapply: %v", err)
	}

	assertForeignKeyCheckEmpty(t, db)
}

func TestDeploymentLogMigrationForeignKeyDelete(t *testing.T) {
	db := setupDatabase(t)
	ctx := context.Background()

	createTestNode(t, db, "node-log-fk")
	createTestProject(t, db, "project-log-fk", "node-log-fk", "app-fk")

	if _, err := db.ExecContext(ctx, `
		INSERT INTO deployments (id, project_id, image_tag, kind, state)
		VALUES ('deploy-log-fk', 'project-log-fk', 'v1', 'deploy', 'queued')
	`); err != nil {
		t.Fatalf("insert deployment: %v", err)
	}

	if _, err := db.ExecContext(ctx, `
		INSERT INTO deployment_logs
			(deployment_id, node_id, sequence, level, message)
		VALUES ('deploy-log-fk', 'node-log-fk', 1, 'info', 'entry')
	`); err != nil {
		t.Fatalf("insert log entry: %v", err)
	}

	// ON DELETE RESTRICT: cannot delete a deployment that has logs.
	if _, err := db.ExecContext(ctx, `
		DELETE FROM deployments WHERE id = 'deploy-log-fk'
	`); err == nil {
		t.Error("expected RESTRICT when deleting deployment with logs")
	}

	// ON DELETE RESTRICT: cannot delete a node that owns logs.
	if _, err := db.ExecContext(ctx, `
		DELETE FROM nodes WHERE id = 'node-log-fk'
	`); err == nil {
		t.Error("expected RESTRICT when deleting node with logs")
	}

	assertForeignKeyCheckEmpty(t, db)
}
