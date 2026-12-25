package storage

import (
	"context"
	"database/sql"
	"fmt"
	"io/fs"
	"regexp"
	"sort"
	"strconv"
)

var migrationPattern = regexp.MustCompile(
	`^([0-9]+)_.+\.(up|down)\.sql$`,
)

type migration struct {
	version  int
	upFile   string
	downFile string
}

func loadMigrations(files fs.FS) ([]migration, error) {
	entries, err := fs.ReadDir(files, ".")
	if err != nil {
		return nil, fmt.Errorf("read migrations: %w", err)
	}

	versions := make(map[int]migration)

	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}

		matches := migrationPattern.FindStringSubmatch(entry.Name())
		if matches == nil {
			continue
		}

		version, err := strconv.Atoi(matches[1])
		if err != nil {
			return nil, fmt.Errorf("invalid migration version: %w", err)
		}

		m := versions[version]
		m.version = version

		switch matches[2] {
		case "up":
			if m.upFile != "" {
				return nil, fmt.Errorf("duplicate up migration: %d", version)
			}
			m.upFile = entry.Name()

		case "down":
			if m.downFile != "" {
				return nil, fmt.Errorf("duplicate down migration: %d", version)
			}
			m.downFile = entry.Name()
		}

		versions[version] = m
	}

	list := make([]migration, 0, len(versions))

	for _, m := range versions {
		if m.upFile == "" || m.downFile == "" {
			return nil, fmt.Errorf(
				"incomplete migration pair: %d",
				m.version,
			)
		}

		list = append(list, m)
	}

	sort.Slice(list, func(i, j int) bool {
		return list[i].version < list[j].version
	})

	return list, nil
}

func prepareMigrations(ctx context.Context, db *sql.DB) error {
	_, err := db.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS schema_migrations (
			version INTEGER PRIMARY KEY,
			applied_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
		)
	`)

	if err != nil {
		return fmt.Errorf("create schema_migrations: %w", err)
	}

	return nil
}

func MigrateUp(
	ctx context.Context,
	db *sql.DB,
	files fs.FS,
) error {
	migrations, err := loadMigrations(files)
	if err != nil {
		return err
	}

	if err := prepareMigrations(ctx, db); err != nil {
		return err
	}

	for _, m := range migrations {
		var applied bool

		err := db.QueryRowContext(ctx, `
			SELECT EXISTS(
				SELECT 1 FROM schema_migrations
				WHERE version = ?
			)
		`, m.version).Scan(&applied)

		if err != nil {
			return fmt.Errorf("check migration %d: %w", m.version, err)
		}

		if applied {
			continue
		}

		if err := applyMigration(
			ctx, db, files, m.version, m.upFile, true,
		); err != nil {
			return err
		}
	}

	return nil
}

func MigrateDown(
	ctx context.Context,
	db *sql.DB,
	files fs.FS,
) error {
	migrations, err := loadMigrations(files)
	if err != nil {
		return err
	}

	if err := prepareMigrations(ctx, db); err != nil {
		return err
	}

	var version int

	err = db.QueryRowContext(ctx, `
		SELECT version FROM schema_migrations
		ORDER BY version DESC
		LIMIT 1
	`).Scan(&version)

	if err == sql.ErrNoRows {
		return nil
	}

	if err != nil {
		return fmt.Errorf("read migration version: %w", err)
	}

	for _, m := range migrations {
		if m.version == version {
			return applyMigration(
				ctx, db, files, m.version, m.downFile, false,
			)
		}
	}

	return fmt.Errorf("down migration not found: %d", version)
}

func applyMigration(
	ctx context.Context,
	db *sql.DB,
	files fs.FS,
	version int,
	filename string,
	up bool,
) error {
	content, err := fs.ReadFile(files, filename)
	if err != nil {
		return fmt.Errorf("read migration %s: %w", filename, err)
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin migration: %w", err)
	}

	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, string(content)); err != nil {
		return fmt.Errorf("execute migration %s: %w", filename, err)
	}

	if up {
		_, err = tx.ExecContext(ctx, `
			INSERT INTO schema_migrations (version)
			VALUES (?)
		`, version)
	} else {
		_, err = tx.ExecContext(ctx, `
			DELETE FROM schema_migrations
			WHERE version = ?
		`, version)
	}

	if err != nil {
		return fmt.Errorf("update migration version: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit migration: %w", err)
	}

	return nil
}
