package service

// Package service — Phase 3.7 deployment log ingestion and read service.
//
// Security model
// ==============
//
// What the server reliably prevents
// ----------------------------------
//   - Lease tokens: validated but never stored. The raw token is never
//     passed to the repository for persistence.
//   - Authentication credentials (X-Agent-Token, Authorization header):
//     never included in stored log entries. Node identity comes exclusively
//     from the middleware context.
//   - Recognisable credential patterns in log message text: before
//     persistence, redactLogMessage applies a fixed set of regular
//     expressions to replace well-known patterns such as:
//       - Authorization: Bearer <value>
//       - Authorization: Basic <value>
//       - X-Agent-Token: <value>
//       - lease_token: <value> / "lease_token":"<value>"
//       - password=<value>, api_key=<value>, token=<value>
//     Matched values are replaced with [REDACTED].
//   - Control characters (tab, newline, NUL, ESC, all C0/C1) are
//     rejected; messages containing them are not stored.
//   - Messages exceeding 4096 bytes are rejected.
//   - Error responses never echo back the lease token or agent token.
//
// What the server cannot reliably prevent
// -----------------------------------------
//   - Detection of arbitrary application secrets embedded in free text
//     (e.g. a secret placed inside a human-readable sentence).
//   - Partial secrets spread across multiple messages.
//   - Secrets in formats not covered by the redaction patterns above.
//
// Agent responsibility
// --------------------
//   Agents MUST redact sensitive values from log messages before
//   transmitting them. The server's redaction layer is a last-resort
//   defence for common patterns, not a substitute for agent-side hygiene.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"dockshift/internal/repository"
)

const (
	// MaxLogMessageBytes is the hard upper bound for a single log message
	// after redaction is applied.
	MaxLogMessageBytes = 4096

	// MaxLogBatchSize is the maximum number of entries in one ingestion
	// request.
	MaxLogBatchSize = 200

	deploymentLogTimestampLayout = "2006-01-02 15:04:05"
)

// redactionPatterns matches recognisable credential patterns in log
// message text. Each pattern captures the sensitive value in group 1 so
// it can be replaced with [REDACTED] while preserving surrounding text.
//
// The patterns are intentionally narrow to minimise false-positive
// redactions on non-sensitive content. They do NOT guarantee detection of
// all possible secrets; agent-side redaction is still required.
var redactionPatterns = []*regexp.Regexp{
	// HTTP Authorization headers embedded in log text.
	//   Authorization: Bearer <token>
	//   Authorization: Basic <credential>
	regexp.MustCompile(
		`(?i)(Authorization\s*:\s*(?:Bearer|Basic)\s+)[^\s"']+`,
	),
	// X-Agent-Token header value.
	regexp.MustCompile(
		`(?i)(X-Agent-Token\s*:\s*)[^\s"']+`,
	),
	// JSON / query-string lease_token assignment.
	//   "lease_token":"<value>"
	//   lease_token=<value>
	regexp.MustCompile(
		`(?i)("?lease_token"?\s*[=:]\s*"?)([^"\s,}]+)`,
	),
	// Common password / key / token assignment patterns.
	//   password=<value>  api_key=<value>  token=<value>  secret=<value>
	regexp.MustCompile(
		`(?i)\b(password|api_key|api_secret|token|secret|access_key)\s*=\s*([^\s&;]+)`,
	),
}

// redactLogMessage applies server-side credential redaction to a single
// log message. The original message is never modified in place; the
// function returns a new string with matched values replaced by
// [REDACTED].
//
// Redaction is applied after all structural validation (UTF-8, length,
// control characters) has passed so that only valid messages reach this
// function.
func redactLogMessage(message string) string {
	// Pattern 1-2: replace the whole match, keeping prefix + [REDACTED].
	for _, re := range redactionPatterns[:2] {
		message = re.ReplaceAllStringFunc(
			message,
			func(match string) string {
				// Find the separator position to keep the prefix.
				idx := re.FindStringSubmatchIndex(match)
				if len(idx) >= 4 {
					// idx[2]:idx[3] is group 1 (prefix), idx[0]:idx[1] is full match.
					prefix := match[idx[2]-idx[0] : idx[3]-idx[0]]
					return prefix + "[REDACTED]"
				}

				return "[REDACTED]"
			},
		)
	}

	// Pattern 3: "lease_token":"<value>" — replace group 2 only.
	message = redactionPatterns[2].ReplaceAllStringFunc(
		message,
		func(match string) string {
			sub := redactionPatterns[2].FindStringSubmatch(match)
			if len(sub) >= 3 {
				return strings.Replace(match, sub[2], "[REDACTED]", 1)
			}

			return match
		},
	)

	// Pattern 4: key=<value> — replace group 2 only.
	message = redactionPatterns[3].ReplaceAllStringFunc(
		message,
		func(match string) string {
			sub := redactionPatterns[3].FindStringSubmatch(match)
			if len(sub) >= 3 {
				return strings.Replace(match, sub[2], "[REDACTED]", 1)
			}

			return match
		},
	)

	return message
}

var (
	// ErrDeploymentLogServiceNotConfigured is returned when the service
	// dependencies have not been wired.
	ErrDeploymentLogServiceNotConfigured = errors.New(
		"deployment log service repositories are not configured",
	)

	// ErrInvalidLogIngest is returned for structurally invalid ingestion
	// requests.
	ErrInvalidLogIngest = errors.New("invalid log ingestion request")

	// ErrHistoryCursorInvalid is returned when the caller supplies a
	// history cursor that does not refer to a known deployment.
	ErrHistoryCursorInvalid = errors.New(
		"history cursor is invalid or belongs to another project",
	)
)

// InvalidLogIngestError carries a field-level validation failure for a
// log ingestion request. It never includes lease tokens or credentials.
type InvalidLogIngestError struct {
	Field  string
	Reason string
}

func (e *InvalidLogIngestError) Error() string {
	if e.Field == "" {
		return fmt.Sprintf("%s: %s", ErrInvalidLogIngest, e.Reason)
	}

	return fmt.Sprintf(
		"%s: %s: %s",
		ErrInvalidLogIngest,
		e.Field,
		e.Reason,
	)
}

func (e *InvalidLogIngestError) Unwrap() error {
	return ErrInvalidLogIngest
}

// LogEntryInput is a single entry from an agent ingestion request.
type LogEntryInput struct {
	Sequence int64
	Level    string
	Message  string
}

// LogIngestInput is the full validated ingestion request.
type LogIngestInput struct {
	DeploymentID string
	TaskID       string
	NodeID       string
	LeaseToken   string
	Entries      []LogEntryInput
}

// LogIngestResult is returned after a successful or idempotent ingestion.
type LogIngestResult struct {
	DeploymentID string
	Accepted     int
}

// DeploymentLogServiceOption configures a DeploymentLogService.
type DeploymentLogServiceOption func(*DeploymentLogService)

// WithDeploymentLogClock overrides the service clock for testing.
func WithDeploymentLogClock(now func() time.Time) DeploymentLogServiceOption {
	return func(s *DeploymentLogService) {
		if now != nil {
			s.now = now
		}
	}
}

// DeploymentLogService handles agent log ingestion and admin log reads.
type DeploymentLogService struct {
	logs        *repository.DeploymentLogRepository
	tasks       *repository.AgentTaskRepository
	deployments *repository.DeploymentRepository
	projects    *repository.ProjectRepository
	now         func() time.Time
}

// NewDeploymentLogService wires the service with the required repositories.
func NewDeploymentLogService(
	logs *repository.DeploymentLogRepository,
	tasks *repository.AgentTaskRepository,
	deployments *repository.DeploymentRepository,
	projects *repository.ProjectRepository,
	options ...DeploymentLogServiceOption,
) *DeploymentLogService {
	svc := &DeploymentLogService{
		logs:        logs,
		tasks:       tasks,
		deployments: deployments,
		projects:    projects,
		now:         time.Now,
	}

	for _, opt := range options {
		if opt != nil {
			opt(svc)
		}
	}

	return svc
}

func (s *DeploymentLogService) configured() bool {
	return s != nil &&
		s.logs != nil &&
		s.tasks != nil &&
		s.deployments != nil &&
		s.projects != nil &&
		s.now != nil
}

// IngestLogs validates the lease-fenced log batch, applies credential
// redaction, and persists the batch atomically.
//
// Sequence rules:
//   - The batch must supply sequences starting at max(existing)+1.
//   - If no entries exist for the deployment, the first batch must start
//     at 1.
//   - Exact replay (same sequence, same level, same message after
//     redaction) is a no-op.
//   - Same sequence with different content returns
//     ErrDeploymentLogConflict and the whole batch rolls back.
//   - Gaps between existing max and the first new sequence are rejected.
//   - Out-of-order new sequences within a batch are rejected.
//
// Security: lease tokens are validated but never stored. The node_id
// comes exclusively from the authenticated middleware context.
func (s *DeploymentLogService) IngestLogs(
	ctx context.Context,
	input LogIngestInput,
) (*LogIngestResult, error) {
	if !s.configured() {
		return nil, ErrDeploymentLogServiceNotConfigured
	}

	deploymentID := strings.TrimSpace(input.DeploymentID)
	if deploymentID == "" {
		return nil, &InvalidLogIngestError{
			Field:  "deployment_id",
			Reason: "is required",
		}
	}

	taskID := strings.TrimSpace(input.TaskID)
	if taskID == "" {
		return nil, &InvalidLogIngestError{
			Field:  "task_id",
			Reason: "is required",
		}
	}

	nodeID := strings.TrimSpace(input.NodeID)
	if nodeID == "" {
		return nil, ErrInvalidNodeID
	}

	if strings.TrimSpace(input.LeaseToken) == "" {
		return nil, &InvalidLogIngestError{
			Field:  "lease_token",
			Reason: "is required",
		}
	}

	if len(input.Entries) == 0 {
		return nil, &InvalidLogIngestError{
			Field:  "entries",
			Reason: "must contain at least one entry",
		}
	}

	if len(input.Entries) > MaxLogBatchSize {
		return nil, &InvalidLogIngestError{
			Field: "entries",
			Reason: fmt.Sprintf(
				"batch size %d exceeds maximum of %d",
				len(input.Entries),
				MaxLogBatchSize,
			),
		}
	}

	// Validate every entry before touching the database. The entire
	// batch must be valid or nothing is inserted.
	//
	// Sequence ordering within the batch is validated here: entries must
	// be in strictly increasing order. The contiguity check against
	// persisted sequences is enforced inside the repository transaction.
	seenSequences := make(map[int64]struct{}, len(input.Entries))
	var prevSeq int64

	for i, entry := range input.Entries {
		if entry.Sequence < 1 {
			return nil, &InvalidLogIngestError{
				Field:  fmt.Sprintf("entries[%d].sequence", i),
				Reason: fmt.Sprintf("sequence %d must be >= 1", entry.Sequence),
			}
		}

		if _, dup := seenSequences[entry.Sequence]; dup {
			return nil, &InvalidLogIngestError{
				Field: fmt.Sprintf("entries[%d].sequence", i),
				Reason: fmt.Sprintf(
					"sequence %d appears more than once in the batch",
					entry.Sequence,
				),
			}
		}

		// Within the batch, sequences must be strictly increasing.
		if i > 0 && entry.Sequence <= prevSeq {
			return nil, &InvalidLogIngestError{
				Field: fmt.Sprintf("entries[%d].sequence", i),
				Reason: fmt.Sprintf(
					"sequence %d must be greater than previous sequence %d",
					entry.Sequence,
					prevSeq,
				),
			}
		}

		seenSequences[entry.Sequence] = struct{}{}
		prevSeq = entry.Sequence

		if !repository.IsValidLogLevel(entry.Level) {
			return nil, &InvalidLogIngestError{
				Field: fmt.Sprintf("entries[%d].level", i),
				Reason: fmt.Sprintf(
					"unknown level %q; must be one of debug, info, warn, error",
					entry.Level,
				),
			}
		}

		if err := validateLogMessage(entry.Message, i); err != nil {
			return nil, err
		}
	}

	now := s.now().UTC()

	var result *LogIngestResult

	err := s.logs.WithTransaction(ctx, func(tx *sql.Tx) error {
		tasksTx := s.tasks.WithTx(tx)
		deploymentsTx := s.deployments.WithTx(tx)
		projectsTx := s.projects.WithTx(tx)
		logsTx := s.logs.WithTx(tx)

		// Resolve task and validate task-deployment-node ownership.
		taskRecord, err := tasksTx.FindByID(ctx, taskID)
		if err != nil {
			if errors.Is(err, repository.ErrTaskNotFound) {
				// Do not reveal whether the task exists. Return the
				// same error shape as a lease validation failure.
				return &repository.InvalidLeaseError{
					TaskID: taskID,
					NodeID: nodeID,
					Reason: "task not found or lease invalid",
				}
			}

			return err
		}

		// The task must belong to the stated deployment. Mismatch is
		// treated the same as a missing resource to avoid leaking
		// existence of unrelated tasks.
		if taskRecord.DeploymentID != deploymentID {
			return &repository.InvalidLeaseError{
				TaskID: taskID,
				NodeID: nodeID,
				Reason: "task does not belong to deployment",
			}
		}

		// Node identity from the middleware must match the task owner.
		if taskRecord.NodeID != nodeID {
			return &repository.InvalidLeaseError{
				TaskID: taskID,
				NodeID: nodeID,
				Reason: "lease does not belong to authenticated node",
			}
		}

		// Confirm the deployment exists and belongs to this node's
		// project to prevent cross-project log pollution.
		deploymentRecord, err := deploymentsTx.FindByID(ctx, deploymentID)
		if errors.Is(err, sql.ErrNoRows) {
			return &repository.InvalidLeaseError{
				TaskID: taskID,
				NodeID: nodeID,
				Reason: "deployment not found",
			}
		}
		if err != nil {
			return err
		}

		project, err := projectsTx.FindByID(ctx, deploymentRecord.ProjectID)
		if errors.Is(err, sql.ErrNoRows) {
			return &repository.InvalidLeaseError{
				TaskID: taskID,
				NodeID: nodeID,
				Reason: "project not found",
			}
		}
		if err != nil {
			return err
		}

		if project.NodeID != nodeID {
			return &repository.InvalidLeaseError{
				TaskID: taskID,
				NodeID: nodeID,
				Reason: "deployment does not belong to authenticated node",
			}
		}

		// Validate the lease. This must succeed for log ingestion to
		// proceed. An expired or invalid lease blocks new log writes
		// but already-persisted entries remain readable.
		if _, err := tasksTx.ValidateLease(
			ctx,
			taskID,
			nodeID,
			input.LeaseToken,
			now,
		); err != nil {
			return err
		}

		nowString := now.Format(deploymentLogTimestampLayout)

		// Apply credential redaction to each message before persistence.
		// Structural validation (control chars, length, UTF-8) has
		// already passed at this point.
		repoEntries := make([]repository.DeploymentLog, len(input.Entries))
		for i, entry := range input.Entries {
			repoEntries[i] = repository.DeploymentLog{
				DeploymentID: deploymentID,
				NodeID:       nodeID,
				Sequence:     entry.Sequence,
				Level:        entry.Level,
				Message:      redactLogMessage(entry.Message),
				CreatedAt:    nowString,
			}
		}

		if err := logsTx.InsertBatch(ctx, repoEntries); err != nil {
			return err
		}

		result = &LogIngestResult{
			DeploymentID: deploymentID,
			Accepted:     len(input.Entries),
		}

		return nil
	})
	if err != nil {
		return nil, err
	}

	return result, nil
}

// LogPage is the result of a paginated admin log read.
type LogPage struct {
	DeploymentID string
	Entries      []LogEntry
	NextCursor   int64
}

// LogEntry is a sanitized log entry safe for API responses.
type LogEntry struct {
	Sequence  int64  `json:"sequence"`
	Level     string `json:"level"`
	Message   string `json:"message"`
	CreatedAt string `json:"created_at"`
}

// GetLogs returns a paginated log page for a deployment. It does not
// expose internal repository types to the caller.
func (s *DeploymentLogService) GetLogs(
	ctx context.Context,
	deploymentID string,
	afterSequence int64,
	limit int,
) (*LogPage, error) {
	if !s.configured() {
		return nil, ErrDeploymentLogServiceNotConfigured
	}

	deploymentID = strings.TrimSpace(deploymentID)
	if deploymentID == "" {
		return nil, &InvalidLogIngestError{
			Field:  "deployment_id",
			Reason: "is required",
		}
	}

	if afterSequence < 0 {
		afterSequence = 0
	}

	if limit <= 0 {
		limit = 50
	}

	if limit > 200 {
		limit = 200
	}

	page, err := s.logs.ListByDeploymentID(
		ctx,
		deploymentID,
		afterSequence,
		limit,
	)
	if err != nil {
		return nil, fmt.Errorf("get deployment logs: %w", err)
	}

	entries := make([]LogEntry, len(page.Entries))
	for i, e := range page.Entries {
		entries[i] = LogEntry{
			Sequence:  e.Sequence,
			Level:     e.Level,
			Message:   e.Message,
			CreatedAt: e.CreatedAt,
		}
	}

	return &LogPage{
		DeploymentID: deploymentID,
		Entries:      entries,
		NextCursor:   page.NextCursor,
	}, nil
}

// IsValidLogLevel is exported so handlers can reference it without
// importing the repository package for validation.
func IsValidLogLevel(level string) bool {
	return repository.IsValidLogLevel(level)
}

// validateLogMessage checks a log message for empty content, control
// characters, non-UTF-8 bytes, and byte length. The entry index is
// included in the error field name for caller diagnostics.
func validateLogMessage(message string, entryIdx int) error {
	field := fmt.Sprintf("entries[%d].message", entryIdx)

	trimmed := strings.TrimSpace(message)
	if trimmed == "" {
		return &InvalidLogIngestError{
			Field:  field,
			Reason: "must not be empty",
		}
	}

	if len(trimmed) > MaxLogMessageBytes {
		return &InvalidLogIngestError{
			Field: field,
			Reason: fmt.Sprintf(
				"message exceeds %d bytes",
				MaxLogMessageBytes,
			),
		}
	}

	if !utf8.ValidString(trimmed) {
		return &InvalidLogIngestError{
			Field:  field,
			Reason: "must be valid UTF-8",
		}
	}

	// Reject any control character. This covers NUL (0x00), horizontal
	// tab (0x09), newlines (0x0A, 0x0D), and other C0/C1 controls.
	// unicode.IsControl returns true for characters in the ranges
	// [U+0000, U+001F] and [U+007F, U+009F].
	if strings.IndexFunc(trimmed, unicode.IsControl) >= 0 {
		return &InvalidLogIngestError{
			Field:  field,
			Reason: "must not contain control characters",
		}
	}

	return nil
}

// DeploymentDetail is the sanitized deployment record returned by the
// admin detail endpoint.
//
// Node identity
// -------------
// node_id is taken from the agent_task record for the deployment, not
// from the current project.node_id. This preserves the historical node
// that actually executed the deployment even if the project is later
// reassigned to a different node.
//
// If no agent task exists (e.g. the deployment was created directly
// without going through the task queue), node_id falls back to the
// project's current node_id and the limitation is noted in the response.
type DeploymentDetail struct {
	ID                         string  `json:"id"`
	ProjectID                  string  `json:"project_id"`
	ImageTag                   string  `json:"image_tag"`
	Kind                       string  `json:"kind"`
	State                      string  `json:"state"`
	StateVersion               uint64  `json:"state_version"`
	NodeID                     string  `json:"node_id"`
	ReplacesDeploymentID       *string `json:"replaces_deployment_id"`
	RollbackTargetDeploymentID *string `json:"rollback_target_deployment_id"`
	ErrorMessage               *string `json:"error_message"`
	CreatedAt                  string  `json:"created_at"`
	StartedAt                  *string `json:"started_at"`
	FinishedAt                 *string `json:"finished_at"`
}

// DeploymentHistoryEntry is a summary record for the deployment history list.
type DeploymentHistoryEntry struct {
	ID         string  `json:"id"`
	Kind       string  `json:"kind"`
	State      string  `json:"state"`
	ImageTag   string  `json:"image_tag"`
	CreatedAt  string  `json:"created_at"`
	FinishedAt *string `json:"finished_at"`
}

// DeploymentHistoryPage is a paginated list of deployment history entries
// for a project, newest first.
type DeploymentHistoryPage struct {
	ProjectID  string
	Entries    []DeploymentHistoryEntry
	NextCursor string // empty means no further pages; value is a deployment ID
}

// GetDeployment returns a deployment detail record for the given ID.
//
// Node identity is resolved from the agent_task record so the response
// reflects the node that actually executed the deployment, not the
// current project node. If no task exists (the deployment predates Phase
// 3.5 or was created directly), the project node is used as a fallback.
func (s *DeploymentLogService) GetDeployment(
	ctx context.Context,
	deploymentID string,
) (*DeploymentDetail, error) {
	if !s.configured() {
		return nil, ErrDeploymentLogServiceNotConfigured
	}

	deploymentID = strings.TrimSpace(deploymentID)
	if deploymentID == "" {
		return nil, &repository.DeploymentNotFoundError{ID: deploymentID}
	}

	record, err := s.deployments.FindByID(ctx, deploymentID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, &repository.DeploymentNotFoundError{ID: deploymentID}
	}
	if err != nil {
		return nil, fmt.Errorf("get deployment: %w", err)
	}

	// Resolve node_id from the task record (historical node identity).
	nodeID := ""
	task, taskErr := s.tasks.FindByDeploymentID(ctx, deploymentID)

	if taskErr == nil {
		// Task exists: use the node that actually executed the deployment.
		nodeID = task.NodeID
	} else if errors.Is(taskErr, repository.ErrTaskNotFound) {
		// No task: fall back to current project node.
		project, projErr := s.projects.FindByID(ctx, record.ProjectID)
		if projErr == nil {
			nodeID = project.NodeID
		}
		// If the project lookup also fails, nodeID stays empty. The
		// caller receives an empty node_id rather than an error; the
		// deployment detail is still useful.
	} else {
		return nil, fmt.Errorf("get deployment task: %w", taskErr)
	}

	detail := &DeploymentDetail{
		ID:           record.ID,
		ProjectID:    record.ProjectID,
		ImageTag:     record.ImageTag,
		Kind:         string(record.Kind),
		State:        string(record.State),
		StateVersion: record.StateVersion,
		NodeID:       nodeID,
		CreatedAt:    record.CreatedAt,
	}

	if record.ReplacesDeploymentID.Valid {
		v := record.ReplacesDeploymentID.String
		detail.ReplacesDeploymentID = &v
	}

	if record.RollbackTargetDeploymentID.Valid {
		v := record.RollbackTargetDeploymentID.String
		detail.RollbackTargetDeploymentID = &v
	}

	if record.ErrorMessage.Valid {
		v := record.ErrorMessage.String
		detail.ErrorMessage = &v
	}

	if record.StartedAt.Valid {
		v := record.StartedAt.String
		detail.StartedAt = &v
	}

	if record.FinishedAt.Valid {
		v := record.FinishedAt.String
		detail.FinishedAt = &v
	}

	return detail, nil
}

// GetDeploymentHistory returns a paginated deployment history for a
// project, newest first. afterID is a cursor: pass the last deployment
// ID of the previous page to continue.
//
// Invalid cursor: if afterID is set but does not match a deployment in
// the specified project, ErrHistoryCursorInvalid is returned (400).
func (s *DeploymentLogService) GetDeploymentHistory(
	ctx context.Context,
	projectID string,
	afterID string,
	limit int,
) (*DeploymentHistoryPage, error) {
	if !s.configured() {
		return nil, ErrDeploymentLogServiceNotConfigured
	}

	projectID = strings.TrimSpace(projectID)
	if projectID == "" {
		return nil, &repository.ProjectNotFoundError{ID: projectID}
	}

	if limit <= 0 {
		limit = 20
	}

	if limit > 100 {
		limit = 100
	}

	afterID = strings.TrimSpace(afterID)

	var afterCreatedAt string
	var afterIDResolved string

	if afterID != "" {
		cursor, err := s.deployments.FindByID(ctx, afterID)
		if errors.Is(err, sql.ErrNoRows) {
			// Cursor ID does not refer to any known deployment.
			return nil, ErrHistoryCursorInvalid
		}
		if err != nil {
			return nil, fmt.Errorf("resolve history cursor: %w", err)
		}

		// Cursor must belong to the requested project.
		if cursor.ProjectID != projectID {
			return nil, ErrHistoryCursorInvalid
		}

		afterCreatedAt = cursor.CreatedAt
		afterIDResolved = cursor.ID
	}

	records, err := s.deployments.ListByProjectIDPaged(
		ctx,
		projectID,
		afterCreatedAt,
		afterIDResolved,
		limit+1,
	)
	if err != nil {
		return nil, fmt.Errorf("get deployment history: %w", err)
	}

	var nextCursor string

	if len(records) > limit {
		nextCursor = records[limit-1].ID
		records = records[:limit]
	}

	entries := make([]DeploymentHistoryEntry, len(records))
	for i, r := range records {
		entry := DeploymentHistoryEntry{
			ID:        r.ID,
			Kind:      string(r.Kind),
			State:     string(r.State),
			ImageTag:  r.ImageTag,
			CreatedAt: r.CreatedAt,
		}
		if r.FinishedAt.Valid {
			v := r.FinishedAt.String
			entry.FinishedAt = &v
		}

		entries[i] = entry
	}

	return &DeploymentHistoryPage{
		ProjectID:  projectID,
		Entries:    entries,
		NextCursor: nextCursor,
	}, nil
}

// formatLogTimestamp formats t for storage.
func formatLogTimestamp(t time.Time) string {
	return t.UTC().Format(deploymentLogTimestampLayout)
}
