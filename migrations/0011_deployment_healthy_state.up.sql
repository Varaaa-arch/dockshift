-- Phase 4.4 health check engine: add 'healthy' deployment state.
--
-- A successful health check means the new container is ready, but it is NOT
-- yet the active production container (no cutover/routing switch in 4.4).
-- The existing 'active' state remains the production-cutover state.
--
-- SQLite cannot alter CHECK constraints in place, so deployments and
-- deployment_events are rebuilt. Referencing tables are rebuilt to keep
-- foreign key references valid across the table rebuild.
PRAGMA defer_foreign_keys = ON;

CREATE TEMP TABLE _ds_active_pointers AS
SELECT id, active_deployment_id FROM projects WHERE active_deployment_id IS NOT NULL;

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
                'healthy',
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
    started_at TEXT,
    finished_at TEXT,
    container_id TEXT,
    container_name TEXT,
    FOREIGN KEY (project_id)
        REFERENCES projects(id)
        ON DELETE RESTRICT
        ON UPDATE CASCADE,
    FOREIGN KEY (replaces_deployment_id)
        REFERENCES deployments_new(id)
        ON DELETE RESTRICT
        ON UPDATE CASCADE,
    FOREIGN KEY (rollback_target_deployment_id)
        REFERENCES deployments_new(id)
        ON DELETE RESTRICT
        ON UPDATE CASCADE,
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
    )
);

INSERT INTO deployments_new (
    id, project_id, image_tag, kind, state, state_version,
    replaces_deployment_id, rollback_target_deployment_id,
    error_message, created_at, started_at, finished_at,
    container_id, container_name
)
SELECT
    id, project_id, image_tag, kind, state, state_version,
    replaces_deployment_id, rollback_target_deployment_id,
    error_message, created_at, started_at, finished_at,
    container_id, container_name
FROM deployments;

CREATE TABLE agent_tasks_new (
    id TEXT PRIMARY KEY NOT NULL,
    deployment_id TEXT NOT NULL UNIQUE,
    node_id TEXT NOT NULL,
    status TEXT NOT NULL DEFAULT 'pending'
        CHECK (status IN ('pending', 'leased', 'completed', 'failed')),
    attempt INTEGER NOT NULL DEFAULT 0
        CHECK (attempt >= 0),
    max_attempts INTEGER NOT NULL DEFAULT 3
        CHECK (max_attempts > 0),
    lease_token TEXT,
    leased_at TEXT,
    lease_expires_at TEXT,
    created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
    FOREIGN KEY (deployment_id) REFERENCES deployments_new(id) ON DELETE RESTRICT,
    FOREIGN KEY (node_id) REFERENCES nodes(id) ON DELETE RESTRICT
);
INSERT INTO agent_tasks_new (
    id, deployment_id, node_id, status, attempt, max_attempts,
    lease_token, leased_at, lease_expires_at, created_at, updated_at
)
SELECT
    id, deployment_id, node_id, status, attempt, max_attempts,
    lease_token, leased_at, lease_expires_at, created_at, updated_at
FROM agent_tasks;

CREATE TABLE deployment_logs_new (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    deployment_id TEXT NOT NULL,
    node_id TEXT NOT NULL,
    sequence INTEGER NOT NULL CHECK (sequence >= 1),
    level TEXT NOT NULL CHECK (level IN ('debug', 'info', 'warn', 'error')),
    message TEXT NOT NULL CHECK (length(message) >= 1),
    created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
    UNIQUE (deployment_id, sequence),
    FOREIGN KEY (deployment_id) REFERENCES deployments_new(id) ON DELETE RESTRICT,
    FOREIGN KEY (node_id) REFERENCES nodes(id) ON DELETE RESTRICT
);
INSERT INTO deployment_logs_new (id, deployment_id, node_id, sequence, level, message, created_at)
SELECT id, deployment_id, node_id, sequence, level, message, created_at FROM deployment_logs;

CREATE TABLE deployment_requests_new (
    id TEXT PRIMARY KEY NOT NULL,
    project_id TEXT NOT NULL,
    deployment_id TEXT NOT NULL,
    actor_id TEXT NOT NULL,
    operation_kind TEXT NOT NULL CHECK (operation_kind IN ('deploy', 'rollback')),
    idempotency_key_hash TEXT NOT NULL CHECK (length(idempotency_key_hash) = 64),
    request_hash TEXT NOT NULL CHECK (length(request_hash) = 64),
    created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
    UNIQUE (project_id, actor_id, operation_kind, idempotency_key_hash),
    FOREIGN KEY (project_id) REFERENCES projects(id) ON DELETE RESTRICT,
    FOREIGN KEY (deployment_id) REFERENCES deployments_new(id) ON DELETE RESTRICT
);
INSERT INTO deployment_requests_new (
    id, project_id, deployment_id, actor_id, operation_kind,
    idempotency_key_hash, request_hash, created_at
)
SELECT
    id, project_id, deployment_id, actor_id, operation_kind,
    idempotency_key_hash, request_hash, created_at
FROM deployment_requests;

CREATE TABLE deployment_events_new (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    deployment_id TEXT NOT NULL,
    task_id TEXT NOT NULL,
    node_id TEXT NOT NULL,
    from_state TEXT NOT NULL
        CHECK (
            from_state IN (
                'queued',
                'pulling',
                'starting',
                'healthcheck',
                'healthy',
                'active',
                'failed',
                'rolled_back'
            )
        ),
    to_state TEXT NOT NULL
        CHECK (
            to_state IN (
                'queued',
                'pulling',
                'starting',
                'healthcheck',
                'healthy',
                'active',
                'failed',
                'rolled_back'
            )
        ),
    state_version INTEGER NOT NULL CHECK (state_version >= 1),
    lease_token_hash TEXT NOT NULL CHECK (length(lease_token_hash) = 64),
    error_message TEXT,
    created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CHECK (from_state <> to_state),
    FOREIGN KEY (deployment_id) REFERENCES deployments_new(id) ON DELETE RESTRICT,
    FOREIGN KEY (task_id) REFERENCES agent_tasks_new(id) ON DELETE RESTRICT,
    FOREIGN KEY (node_id) REFERENCES nodes(id) ON DELETE RESTRICT
);
INSERT INTO deployment_events_new (
    id, deployment_id, task_id, node_id, from_state, to_state, state_version,
    lease_token_hash, error_message, created_at
)
SELECT
    id, deployment_id, task_id, node_id, from_state, to_state, state_version,
    lease_token_hash, error_message, created_at
FROM deployment_events;

DROP TABLE deployment_events;
DROP TABLE deployment_requests;
DROP TABLE deployment_logs;
DROP TABLE agent_tasks;
DROP TABLE deployments;

ALTER TABLE deployments_new RENAME TO deployments;
ALTER TABLE agent_tasks_new RENAME TO agent_tasks;
ALTER TABLE deployment_logs_new RENAME TO deployment_logs;
ALTER TABLE deployment_requests_new RENAME TO deployment_requests;
ALTER TABLE deployment_events_new RENAME TO deployment_events;

CREATE INDEX idx_deployments_project_id ON deployments(project_id);
CREATE INDEX idx_deployments_project_created_at ON deployments(project_id, created_at DESC, id DESC);
CREATE INDEX idx_deployments_replaces_deployment_id ON deployments(replaces_deployment_id);
CREATE INDEX idx_deployments_rollback_target_deployment_id ON deployments(rollback_target_deployment_id);
CREATE UNIQUE INDEX idx_deployments_one_in_progress_per_project ON deployments(project_id)
    WHERE state IN ('queued', 'pulling', 'starting', 'healthcheck', 'healthy');

CREATE INDEX idx_agent_tasks_node_status ON agent_tasks(node_id, status);
CREATE UNIQUE INDEX idx_agent_tasks_one_leased_per_node ON agent_tasks(node_id) WHERE status = 'leased';

CREATE INDEX idx_deployment_logs_deployment_sequence ON deployment_logs(deployment_id, sequence);
CREATE INDEX idx_deployment_logs_deployment_id ON deployment_logs(deployment_id, id);

CREATE INDEX idx_deployment_requests_deployment_id ON deployment_requests(deployment_id);

CREATE UNIQUE INDEX idx_deployment_events_deployment_version
    ON deployment_events(deployment_id, state_version);
CREATE INDEX idx_deployment_events_deployment_id
    ON deployment_events(deployment_id, id);
CREATE INDEX idx_deployment_events_task_id
    ON deployment_events(task_id, id);

UPDATE projects
SET active_deployment_id = (
    SELECT active_deployment_id FROM _ds_active_pointers
    WHERE _ds_active_pointers.id = projects.id
)
WHERE id IN (SELECT id FROM _ds_active_pointers);

DROP TABLE _ds_active_pointers;
