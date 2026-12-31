-- Phase 3.4 persistent deployment and rollback idempotency.
--
-- Raw Idempotency-Key values are never stored. Only SHA-256 hex digests
-- are persisted. request_hash is a SHA-256 digest of the canonical
-- operation fingerprint.
--
-- Scope uniqueness and operation_kind are enforced by the database so
-- concurrent requests rely on SQLite transactions and constraints as
-- the source of truth.
CREATE TABLE deployment_requests (
    id TEXT PRIMARY KEY NOT NULL,
    project_id TEXT NOT NULL,
    deployment_id TEXT NOT NULL,
    actor_id TEXT NOT NULL,
    operation_kind TEXT NOT NULL
        CHECK (operation_kind IN ('deploy', 'rollback')),
    idempotency_key_hash TEXT NOT NULL
        CHECK (length(idempotency_key_hash) = 64),
    request_hash TEXT NOT NULL
        CHECK (length(request_hash) = 64),
    created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,

    UNIQUE (project_id, actor_id, operation_kind, idempotency_key_hash),

    FOREIGN KEY (project_id)
        REFERENCES projects(id)
        ON DELETE RESTRICT,

    FOREIGN KEY (deployment_id)
        REFERENCES deployments(id)
        ON DELETE RESTRICT
);

CREATE INDEX idx_deployment_requests_deployment_id
    ON deployment_requests(deployment_id);
