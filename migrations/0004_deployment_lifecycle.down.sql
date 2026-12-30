-- Lossy rollback to the legacy deployments schema.
--
-- Dropped lifecycle data: kind, state_version, rollback_target_deployment_id,
-- and projects.active_deployment_id. Legacy idempotency_key values cannot
-- be recovered; synthetic 'legacy:<id>' keys are used.
-- The copy may fail and roll back the down migration if new data has
-- multiple deployments replacing the same predecessor, because the legacy
-- previous_deployment_id column is UNIQUE.
PRAGMA defer_foreign_keys = ON;

DROP INDEX IF EXISTS idx_projects_active_deployment_id;

ALTER TABLE projects DROP COLUMN active_deployment_id;

CREATE TABLE deployments_legacy (
    id TEXT PRIMARY KEY NOT NULL,
    project_id TEXT NOT NULL,
    image_tag TEXT NOT NULL,
    state TEXT NOT NULL,
    previous_deployment_id TEXT UNIQUE,
    idempotency_key TEXT NOT NULL UNIQUE,
    error_message TEXT,
    started_at TEXT,
    finished_at TEXT,

    FOREIGN KEY (project_id)
        REFERENCES projects(id)
        ON DELETE RESTRICT,

    FOREIGN KEY (previous_deployment_id)
        REFERENCES deployments_legacy(id)
        ON DELETE RESTRICT
);

INSERT INTO deployments_legacy (
    id,
    project_id,
    image_tag,
    state,
    previous_deployment_id,
    idempotency_key,
    error_message,
    started_at,
    finished_at
)
SELECT
    id,
    project_id,
    image_tag,
    state,
    replaces_deployment_id,
    'legacy:' || id,
    error_message,
    started_at,
    finished_at
FROM deployments;

DROP TABLE deployments;

ALTER TABLE deployments_legacy RENAME TO deployments;

CREATE INDEX idx_deployments_project_id
    ON deployments(project_id);
