package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// DBTX is the common database contract implemented by *sql.DB and
// *sql.Tx. Repositories bound to a transaction use the same query
// methods as repositories bound to the database handle.
type DBTX interface {
	ExecContext(
		ctx context.Context,
		query string,
		args ...any,
	) (sql.Result, error)
	QueryContext(
		ctx context.Context,
		query string,
		args ...any,
	) (*sql.Rows, error)
	QueryRowContext(
		ctx context.Context,
		query string,
		args ...any,
	) *sql.Row
}

var errUnsupportedDBHandle = errors.New(
	"repository: unsupported database handle",
)

func withTransaction(
	ctx context.Context,
	db DBTX,
	fn func(DBTX) error,
) error {
	if tx, ok := db.(*sql.Tx); ok {
		return fn(tx)
	}

	sqlDB, ok := db.(*sql.DB)
	if !ok {
		return errUnsupportedDBHandle
	}

	tx, err := sqlDB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin transaction: %w", err)
	}

	defer tx.Rollback()

	if err := fn(tx); err != nil {
		return err
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit transaction: %w", err)
	}

	return nil
}
