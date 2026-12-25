package storage

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"path/filepath"

	_ "modernc.org/sqlite"
)

const busyTimeout = 5000

func OpenSQLite(ctx context.Context, path string) (*sql.DB, error) {
	var dsn string

	if path == ":memory:" {
		dsn = "file::memory:"
	} else {
		absolutePath, err := filepath.Abs(path)
		if err != nil {
			return nil, fmt.Errorf("resolve database path: %w", err)
		}

		databaseURL := url.URL{
			Scheme: "file",
			Path:   absolutePath,
		}

		dsn = databaseURL.String()
	}

	dsn += fmt.Sprintf(
		"?_pragma=busy_timeout(%d)&_pragma=foreign_keys(1)",
		busyTimeout,
	)

	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}

	// SQLite hanya memiliki satu writer dalam satu waktu.
	// Satu koneksi juga menjaga database in-memory tetap konsisten.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("ping sqlite: %w", err)
	}

	// SQLite in-memory tidak mendukung WAL.
	if path == ":memory:" {
		return db, nil
	}

	var journalMode string

	err = db.QueryRowContext(
		ctx,
		"PRAGMA journal_mode=WAL",
	).Scan(&journalMode)
	if err != nil {
		db.Close()
		return nil, fmt.Errorf("enable WAL: %w", err)
	}

	if journalMode != "wal" {
		db.Close()
		return nil, fmt.Errorf(
			"unexpected journal mode: %s",
			journalMode,
		)
	}

	return db, nil
}
