-- Phase 3.3 deployment lifecycle migration.
--
-- WARNING: this rebuild removes the legacy deployments.idempotency_key
-- column. Legacy idempotency key values/records cannot be recovered
-- after the migration and must be backed up separately before upgrade.
-- Back up populated production databases before applying.
--
-- Legacy states outside the new CHECK constraint fail the entire
-- migration transaction rather than being rewritten or discarded.
--
-- Concurrency assumption: a single dockshift-server instance backed by
-- SQLite single-writer semantics (MaxOpenConns=1).
PRAGMA defer_foreign_keys = ON;

CREATE TABLE deployments_new (
    id TEXT PRIMARY KEY NOT NULL,
    project_id TEXT NOT NULL,
    image_tag TEXT NOT NULL,
    kind TEXT NOT NULL DEFAULT 'deploy'
        CHECK (kind IN ('deploy', 'rollback')),
    state TEXT NOT NULL
        CHECK (
            state IN (
                'queued',
                'pulling',
                'starting',
                'healthcheck',
                'active',
                'failed',
                'rolled_back'
            )
        ),
    state_version INTEGER NOT NULL DEFAULT 0
        CHECK (state_version >= 0),
    replaces_deployment_id TEXT,
    rollback_target_deployment_id TEXT,
    error_message TEXT,
    created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
    -- Beginning of deployment execution (set when entering pulling).
    started_at TEXT,
    -- Completion of the original deployment execution (activation or
    -- failure). active -> rolled_back preserves this value; future
    -- deployment events will record the rollback cutover time.
    finished_at TEXT,

    CHECK (
        replaces_deployment_id IS NULL
        OR replaces_deployment_id <> id
    ),
    CHECK (
        rollback_target_deployment_id IS NULL
        OR rollback_target_deployment_id <> id
    ),
    CHECK (
        (kind = 'deploy' AND rollback_target_deployment_id IS NULL)
        OR (kind = 'rollback' AND rollback_target_deployment_id IS NOT NULL)
    ),

    FOREIGN KEY (project_id)
        REFERENCES projects(id)
        ON DELETE RESTRICT,

    FOREIGN KEY (replaces_deployment_id)
        REFERENCES deployments_new(id)
        ON DELETE RESTRICT,

    FOREIGN KEY (rollback_target_deployment_id)
        REFERENCES deployments_new(id)
        ON DELETE RESTRICT
);

INSERT INTO deployments_new (
    id,
    project_id,
    image_tag,
    kind,
    state,
    state_version,
    replaces_deployment_id,
    rollback_target_deployment_id,
    error_message,
    created_at,
    started_at,
    finished_at
)
SELECT
    id,
    project_id,
    image_tag,
    'deploy',
    state,
    0,
    previous_deployment_id,
    NULL,
    error_message,
    COALESCE(started_at, finished_at, CURRENT_TIMESTAMP),
    started_at,
    finished_at
FROM deployments;

DROP TABLE deployments;

ALTER TABLE deployments_new RENAME TO deployments;

CREATE INDEX idx_deployments_project_id
    ON deployments(project_id);

CREATE INDEX idx_deployments_project_created_at
    ON deployments(project_id, created_at DESC, id DESC);

CREATE INDEX idx_deployments_replaces_deployment_id
    ON deployments(replaces_deployment_id);

CREATE INDEX idx_deployments_rollback_target_deployment_id
    ON deployments(rollback_target_deployment_id);

CREATE UNIQUE INDEX idx_deployments_one_in_progress_per_project
    ON deployments(project_id)
    WHERE state IN ('queued', 'pulling', 'starting', 'healthcheck');

ALTER TABLE projects
    ADD COLUMN active_deployment_id TEXT
        REFERENCES deployments(id)
        ON DELETE SET NULL;

CREATE INDEX idx_projects_active_deployment_id
    ON projects(active_deployment_id);
