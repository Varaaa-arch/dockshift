package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

var (
	// ErrDeploymentLogNotFound is returned when a specific log entry cannot
	// be located.
	ErrDeploymentLogNotFound = errors.New("deployment log not found")

	// ErrDeploymentLogConflict is returned when a batch contains a sequence
	// number that is already persisted with different content.
	ErrDeploymentLogConflict = errors.New(
		"deployment log conflicts with an existing entry",
	)

	// ErrInvalidDeploymentLog is returned for malformed log entry input.
	ErrInvalidDeploymentLog = errors.New("invalid deployment log entry")
)

// ValidLogLevels is the set of level strings accepted by the database
// CHECK constraint. Application validation must match this set exactly.
var ValidLogLevels = map[string]struct{}{
	"debug": {},
	"info":  {},
	"warn":  {},
	"error": {},
}

// DeploymentLogConflictError identifies a log insertion that conflicts
// with an already-persisted entry at the same (deployment_id, sequence).
type DeploymentLogConflictError struct {
	DeploymentID string
	Sequence     int64
	Err          error
}

func (e *DeploymentLogConflictError) Error() string {
	return fmt.Sprintf(
		"deployment log conflict: deployment %q sequence %d already exists with different content",
		e.DeploymentID,
		e.Sequence,
	)
}

func (e *DeploymentLogConflictError) Unwrap() error {
	if e.Err != nil {
		return e.Err
	}

	return ErrDeploymentLogConflict
}

func (e *DeploymentLogConflictError) Is(target error) bool {
	return target == ErrDeploymentLogConflict
}

// InvalidDeploymentLogError identifies malformed log entry input.
type InvalidDeploymentLogError struct {
	Field  string
	Reason string
}

func (e *InvalidDeploymentLogError) Error() string {
	if e.Field == "" {
		return fmt.Sprintf("%s: %s", ErrInvalidDeploymentLog, e.Reason)
	}

	return fmt.Sprintf(
		"%s: %s: %s",
		ErrInvalidDeploymentLog,
		e.Field,
		e.Reason,
	)
}

func (e *InvalidDeploymentLogError) Unwrap() error {
	return ErrInvalidDeploymentLog
}

// DeploymentLog is a single append-only log entry written by an agent.
type DeploymentLog struct {
	ID           int64
	DeploymentID string
	NodeID       string
	Sequence     int64
	Level        string
	Message      string
	CreatedAt    string
}

// DeploymentLogRepository handles all persistence for deployment_logs.
type DeploymentLogRepository struct {
	db DBTX
}

// NewDeploymentLogRepository creates a repository backed by db.
func NewDeploymentLogRepository(db *sql.DB) *DeploymentLogRepository {
	return &DeploymentLogRepository{db: db}
}

// WithTx returns a repository bound to the supplied transaction.
func (r *DeploymentLogRepository) WithTx(
	tx *sql.Tx,
) *DeploymentLogRepository {
	return &DeploymentLogRepository{db: tx}
}

// WithTransaction runs fn inside a transaction using the repository's
// database handle. If already bound to a transaction, that transaction
// is reused without nesting.
func (r *DeploymentLogRepository) WithTransaction(
	ctx context.Context,
	fn func(tx *sql.Tx) error,
) error {
	return withTransaction(ctx, r.db, func(db DBTX) error {
		tx, ok := db.(*sql.Tx)
		if !ok {
			return errUnsupportedDBHandle
		}

		return fn(tx)
	})
}

// maxBatchRetries is the maximum number of times InsertBatch will retry
// the entire transaction on a SQLite BUSY error. The busy_timeout
// pragma handles most transient contention, but an explicit application-
// level retry cap ensures progress under sustained pressure without
// looping forever.
const maxBatchRetries = 3

// InsertBatch inserts a batch of log entries atomically inside a single
// transaction.
//
// Sequence contiguity
// -------------------
// Sequences must be strictly contiguous starting from one past the
// highest sequence already persisted for the deployment:
//
//   - If no entries exist yet, the batch must start at 1.
//   - If entries exist, the batch must start at max(existing)+1.
//   - Gaps between existing entries and the new batch are rejected.
//   - Exact replay (same sequence, same level and message) is a no-op
//     and continues to the next entry.
//   - Same sequence with different content returns
//     ErrDeploymentLogConflict and the whole batch rolls back.
//
// This guarantees that cursor-based pagination by sequence can never
// permanently skip entries.
//
// Concurrency safety
// ------------------
// The sequence check and all inserts run inside one transaction.
// Because the SQLite connection pool is capped at one open connection
// (MaxOpenConns=1), concurrent transactions from the same process
// serialize at the pool level, so the check-then-insert sequence is
// effectively atomic within a single process.
//
// After each INSERT OR IGNORE, RowsAffected is checked. If zero rows
// were written and no row existed before the insert, a concurrent writer
// must have committed a conflicting row between the phase-1 check and
// the INSERT OR IGNORE. The inserted row is read back and compared; if
// content differs, ErrDeploymentLogConflict is returned. This prevents
// the conflicting value from being silently accepted.
//
// BUSY errors are retried up to maxBatchRetries times with a brief
// sleep between attempts.
func (r *DeploymentLogRepository) InsertBatch(
	ctx context.Context,
	entries []DeploymentLog,
) error {
	if len(entries) == 0 {
		return nil
	}

	var lastErr error

	for attempt := 0; attempt < maxBatchRetries; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(attempt*20) * time.Millisecond):
			}
		}

		err := r.insertBatchOnce(ctx, entries)
		if err == nil {
			return nil
		}

		if IsBusyError(err) {
			lastErr = &DatabaseBusyError{
				Operation: "insert deployment log batch",
				Err:       err,
			}

			continue
		}

		return err
	}

	return lastErr
}

func (r *DeploymentLogRepository) insertBatchOnce(
	ctx context.Context,
	entries []DeploymentLog,
) error {
	return withTransaction(ctx, r.db, func(tx DBTX) error {
		deploymentID := entries[0].DeploymentID

		// Read the highest sequence already persisted for this deployment.
		// This check and all inserts are inside the same transaction so
		// no concurrent writer can change max(sequence) between the read
		// and the final INSERT.
		maxExisting, err := maxPersistedSequence(ctx, tx, deploymentID)
		if err != nil {
			return err
		}

		// Phase 1: validate idempotency and contiguity for every entry
		// before writing any of them.
		for _, entry := range entries {
			expected := maxExisting + 1

			existing, readErr := findDeploymentLogBySequence(
				ctx,
				tx,
				deploymentID,
				entry.Sequence,
			)

			if readErr != nil && !errors.Is(readErr, sql.ErrNoRows) {
				return fmt.Errorf(
					"check log sequence %d: %w",
					entry.Sequence,
					readErr,
				)
			}

			if errors.Is(readErr, sql.ErrNoRows) {
				// Entry does not yet exist. Enforce contiguity: the
				// new sequence must be exactly one past the highest
				// already persisted (or one past the last entry we
				// already validated in this batch).
				if entry.Sequence != expected {
					return &DeploymentLogConflictError{
						DeploymentID: deploymentID,
						Sequence:     entry.Sequence,
						Err: fmt.Errorf(
							"sequence %d is not contiguous: expected %d",
							entry.Sequence,
							expected,
						),
					}
				}

				// Will insert in phase 2; advance the running max.
				maxExisting = entry.Sequence
				continue
			}

			// Row already exists: exact replay check.
			if existing.Level == entry.Level &&
				existing.Message == entry.Message {
				// Exact replay — this sequence is already committed
				// with identical content. Do not advance maxExisting
				// (the row is already counted in the persisted set).
				continue
			}

			// Same sequence, different content.
			return &DeploymentLogConflictError{
				DeploymentID: deploymentID,
				Sequence:     entry.Sequence,
			}
		}

		// Phase 2: insert every entry that does not already exist.
		// Because phase 1 already validated all entries atomically within
		// this transaction, the only new writes here are the new entries.
		for _, entry := range entries {
			res, insertErr := tx.ExecContext(ctx, `
				INSERT OR IGNORE INTO deployment_logs (
					deployment_id,
					node_id,
					sequence,
					level,
					message,
					created_at
				)
				VALUES (
					?,
					?,
					?,
					?,
					?,
					COALESCE(NULLIF(?, ''), CURRENT_TIMESTAMP)
				)
			`,
				entry.DeploymentID,
				entry.NodeID,
				entry.Sequence,
				entry.Level,
				entry.Message,
				entry.CreatedAt,
			)
			if insertErr != nil {
				if IsBusyError(insertErr) {
					return insertErr // bubble up for retry
				}

				return fmt.Errorf(
					"insert deployment log sequence %d: %w",
					entry.Sequence,
					insertErr,
				)
			}

			affected, err := res.RowsAffected()
			if err != nil {
				return fmt.Errorf(
					"deployment log rows affected sequence %d: %w",
					entry.Sequence,
					err,
				)
			}

			if affected == 0 {
				// INSERT OR IGNORE skipped this row. Either a
				// concurrent writer already committed it, or phase 1
				// identified it as an exact replay. Read back and check.
				stored, readErr := findDeploymentLogBySequence(
					ctx,
					tx,
					entry.DeploymentID,
					entry.Sequence,
				)
				if readErr != nil {
					return fmt.Errorf(
						"read back log sequence %d after insert ignore: %w",
						entry.Sequence,
						readErr,
					)
				}

				if stored.Level != entry.Level ||
					stored.Message != entry.Message {
					// A concurrent writer committed different content
					// between our phase-1 check and this INSERT OR IGNORE.
					return &DeploymentLogConflictError{
						DeploymentID: entry.DeploymentID,
						Sequence:     entry.Sequence,
					}
				}
				// Identical content — treat as exact replay.
			}
		}

		return nil
	})
}

// maxPersistedSequence returns the highest sequence number already stored
// for a deployment, or 0 if no entries exist.
func maxPersistedSequence(
	ctx context.Context,
	db DBTX,
	deploymentID string,
) (int64, error) {
	var n sql.NullInt64

	err := db.QueryRowContext(ctx, `
		SELECT MAX(sequence)
		FROM deployment_logs
		WHERE deployment_id = ?
	`, deploymentID).Scan(&n)
	if err != nil {
		if IsBusyError(err) {
			return 0, &DatabaseBusyError{
				Operation: "read max deployment log sequence",
				Err:       err,
			}
		}

		return 0, fmt.Errorf("read max deployment log sequence: %w", err)
	}

	if !n.Valid {
		return 0, nil
	}

	return n.Int64, nil
}

// DeploymentLogPage is the result of a paginated log query.
type DeploymentLogPage struct {
	Entries    []DeploymentLog
	NextCursor int64 // 0 means no further pages
}

// ListByDeploymentID returns a bounded, cursor-paginated page of logs
// for a deployment ordered by sequence ascending. afterSequence of 0
// starts from the first entry.
func (r *DeploymentLogRepository) ListByDeploymentID(
	ctx context.Context,
	deploymentID string,
	afterSequence int64,
	limit int,
) (*DeploymentLogPage, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT
			id,
			deployment_id,
			node_id,
			sequence,
			level,
			message,
			created_at
		FROM deployment_logs
		WHERE deployment_id = ?
			AND sequence > ?
		ORDER BY sequence ASC, id ASC
		LIMIT ?
	`, deploymentID, afterSequence, limit+1)
	if err != nil {
		if IsBusyError(err) {
			return nil, &DatabaseBusyError{
				Operation: "list deployment logs",
				Err:       err,
			}
		}

		return nil, fmt.Errorf("list deployment logs: %w", err)
	}
	defer rows.Close()

	entries := make([]DeploymentLog, 0, limit)

	for rows.Next() {
		entry, err := scanDeploymentLog(rows)
		if err != nil {
			return nil, fmt.Errorf("scan deployment log: %w", err)
		}

		entries = append(entries, *entry)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate deployment logs: %w", err)
	}

	page := &DeploymentLogPage{}

	if len(entries) > limit {
		// There is at least one more entry beyond this page.
		page.NextCursor = entries[limit-1].Sequence
		page.Entries = entries[:limit]
	} else {
		page.Entries = entries
	}

	return page, nil
}

func findDeploymentLogBySequence(
	ctx context.Context,
	db DBTX,
	deploymentID string,
	sequence int64,
) (*DeploymentLog, error) {
	row := db.QueryRowContext(ctx, `
		SELECT
			id,
			deployment_id,
			node_id,
			sequence,
			level,
			message,
			created_at
		FROM deployment_logs
		WHERE deployment_id = ?
			AND sequence = ?
	`, deploymentID, sequence)

	return scanDeploymentLog(row)
}

func scanDeploymentLog(row interface {
	Scan(dest ...any) error
}) (*DeploymentLog, error) {
	var entry DeploymentLog

	err := row.Scan(
		&entry.ID,
		&entry.DeploymentID,
		&entry.NodeID,
		&entry.Sequence,
		&entry.Level,
		&entry.Message,
		&entry.CreatedAt,
	)
	if err != nil {
		return nil, err
	}

	if !isValidLogLevel(entry.Level) {
		return nil, &InvalidDeploymentLogError{
			Field:  "level",
			Reason: fmt.Sprintf("unknown level %q stored in database", entry.Level),
		}
	}

	if strings.TrimSpace(entry.Message) == "" {
		return nil, &InvalidDeploymentLogError{
			Field:  "message",
			Reason: "stored message is empty",
		}
	}

	return &entry, nil
}

// IsValidLogLevel reports whether level is one of the four accepted log
// levels. It is exported so the service layer can reference it without
// duplicating the set.
func IsValidLogLevel(level string) bool {
	return isValidLogLevel(level)
}

func isValidLogLevel(level string) bool {
	_, ok := ValidLogLevels[level]
	return ok
}
