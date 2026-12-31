-- Phase 3.6 persistent deployment state transition events.
--
-- Events are append-only audit records for deployment state changes. Every
-- state-changing agent report and rollback cutover writes its event in the
-- same SQLite transaction as the deployment/state/pointer/task updates.
--
-- lease_token_hash is a SHA-256 hex digest of the lease token used for the
-- report. The raw lease token is never stored or logged. The hash lets an
-- identical retry be recognized safely after a terminal report clears the
-- task lease.
--
-- A deployment can change state at most once per state_version, so the unique
-- index on (deployment_id, state_version) prevents duplicate events.
CREATE TABLE deployment_events (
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
                'active',
                'failed',
                'rolled_back'
            )
        ),
    state_version INTEGER NOT NULL
        CHECK (state_version >= 1),
    lease_token_hash TEXT NOT NULL
        CHECK (length(lease_token_hash) = 64),
    error_message TEXT,
    created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,

    CHECK (from_state <> to_state),

    FOREIGN KEY (deployment_id)
        REFERENCES deployments(id)
        ON DELETE RESTRICT,

    FOREIGN KEY (task_id)
        REFERENCES agent_tasks(id)
        ON DELETE RESTRICT,

    FOREIGN KEY (node_id)
        REFERENCES nodes(id)
        ON DELETE RESTRICT
);

CREATE UNIQUE INDEX idx_deployment_events_deployment_version
    ON deployment_events(deployment_id, state_version);

CREATE INDEX idx_deployment_events_deployment_id
    ON deployment_events(deployment_id, id);

CREATE INDEX idx_deployment_events_task_id
    ON deployment_events(task_id, id);
