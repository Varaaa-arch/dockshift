-- Phase 3.7 persistent deployment logs.
--
-- Deployment logs are append-only records written by the executing agent
-- during a deployment. They are ordered by their agent-assigned sequence
-- number, which must be unique per deployment.
--
-- Sequence contiguity
-- -------------------
-- Sequences are contiguous integers enforced at the application layer:
--   - The first batch for a deployment must start at 1.
--   - Each subsequent batch must start at max(existing_sequence)+1.
--   - Gaps are not allowed for new entries; a gap returns a conflict.
--   - Exact replay of an existing entry (same sequence, level, message)
--     is a no-op.
--   - Same sequence with different content returns a conflict.
-- This ensures cursor-based pagination by sequence is gap-free.
--
-- Idempotency
-- -----------
-- The UNIQUE constraint on (deployment_id, sequence) prevents duplicate
-- inserts at the database level. Application-level logic distinguishes
-- exact replays (same content) from conflicting duplicates (different
-- content) before inserting, and INSERT OR IGNORE with a post-insert
-- RowsAffected check handles the concurrent-write race window.
--
-- node_id records the agent that wrote the entry and must reference a
-- known node. No foreign key to agent_tasks is included because logs may
-- be queried after tasks are cleaned up; task-ownership validation is
-- enforced at the service layer.
--
-- level is constrained to the four values used throughout the codebase:
-- debug, info, warn, error. Unknown levels are rejected at the database
-- level.
--
-- Raw lease tokens and credentials are never stored. Credential
-- validation and redaction are handled entirely by the service layer
-- before any log entry is persisted.
CREATE TABLE deployment_logs (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    deployment_id TEXT NOT NULL,
    node_id TEXT NOT NULL,
    sequence INTEGER NOT NULL
        CHECK (sequence >= 1),
    level TEXT NOT NULL
        CHECK (level IN ('debug', 'info', 'warn', 'error')),
    message TEXT NOT NULL
        CHECK (length(message) >= 1),
    created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,

    UNIQUE (deployment_id, sequence),

    FOREIGN KEY (deployment_id)
        REFERENCES deployments(id)
        ON DELETE RESTRICT,

    FOREIGN KEY (node_id)
        REFERENCES nodes(id)
        ON DELETE RESTRICT
);

-- Primary retrieval index: list all logs for a deployment ordered by
-- sequence. Because (deployment_id, sequence) is UNIQUE, the id column
-- tiebreak is unreachable but harmless.
CREATE INDEX idx_deployment_logs_deployment_sequence
    ON deployment_logs(deployment_id, sequence);

-- Secondary index supporting cursor-based pagination starting from a
-- given sequence value.
CREATE INDEX idx_deployment_logs_deployment_id
    ON deployment_logs(deployment_id, id);
