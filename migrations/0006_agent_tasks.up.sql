-- Phase 3.5 persistent agent task queue, leases, and retry tracking.
--
-- One deployment has exactly one agent task (UNIQUE deployment_id). A node
-- can own at most one active lease at a time (partial unique index), and
-- pending work is polled in FIFO order per node.
CREATE TABLE agent_tasks (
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

    FOREIGN KEY (deployment_id)
        REFERENCES deployments(id)
        ON DELETE RESTRICT,

    FOREIGN KEY (node_id)
        REFERENCES nodes(id)
        ON DELETE RESTRICT
);

CREATE INDEX idx_agent_tasks_node_status
    ON agent_tasks(node_id, status);

CREATE UNIQUE INDEX idx_agent_tasks_one_leased_per_node
    ON agent_tasks(node_id)
    WHERE status = 'leased';
