package repository

import (
	"errors"
	"strings"

	sqlite "modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// IsBusyError reports whether err was caused by SQLite database
// contention (SQLITE_BUSY or SQLITE_LOCKED). Callers must surface this
// condition rather than misclassifying it as an idempotency replay or
// conflict.
func IsBusyError(err error) bool {
	code, ok := sqliteErrorCode(err)
	if !ok {
		return false
	}

	base := code & 0xff

	return base == sqlite3.SQLITE_BUSY ||
		base == sqlite3.SQLITE_LOCKED
}

// IsUniqueConstraintError reports whether err is a SQLite UNIQUE or
// PRIMARY KEY constraint violation.
func IsUniqueConstraintError(err error) bool {
	if err == nil {
		return false
	}

	if isSQLiteUniqueError(err) {
		return true
	}

	return strings.Contains(
		err.Error(),
		"UNIQUE constraint failed",
	)
}

func sqliteErrorCode(err error) (int, bool) {
	var sqliteErr *sqlite.Error
	if errors.As(err, &sqliteErr) {
		return sqliteErr.Code(), true
	}

	return 0, false
}

func isSQLiteUniqueError(err error) bool {
	code, ok := sqliteErrorCode(err)
	if !ok {
		return false
	}

	if code == sqlite3.SQLITE_CONSTRAINT_UNIQUE ||
		code == sqlite3.SQLITE_CONSTRAINT_PRIMARYKEY {
		return true
	}

	if code&0xff != sqlite3.SQLITE_CONSTRAINT {
		return false
	}

	return strings.Contains(
		err.Error(),
		"UNIQUE constraint failed",
	)
}
