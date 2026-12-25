CREATE TABLE users (
    id TEXT PRIMARY KEY NOT NULL,
    email TEXT NOT NULL UNIQUE,
    password_hash TEXT NOT NULL,
    role TEXT NOT NULL,
    created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE nodes (
    id TEXT PRIMARY KEY NOT NULL,
    name TEXT NOT NULL,
    agent_token_hash TEXT NOT NULL,
    status TEXT NOT NULL,
    last_seen_at TEXT
);

CREATE TABLE projects (
    id TEXT PRIMARY KEY NOT NULL,
    node_id TEXT NOT NULL,
    name TEXT NOT NULL UNIQUE,
    image_repo TEXT NOT NULL,
    default_tag TEXT NOT NULL,
    container_port INTEGER NOT NULL,
    domain TEXT,
    healthcheck_path TEXT NOT NULL,
    healthcheck_timeout_sec INTEGER NOT NULL,
    created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,

    FOREIGN KEY (node_id)
        REFERENCES nodes(id)
        ON DELETE RESTRICT
);

CREATE TABLE env_vars (
    id TEXT PRIMARY KEY NOT NULL,
    project_id TEXT NOT NULL,
    key_name TEXT NOT NULL,
    value_encrypted TEXT NOT NULL,
    nonce TEXT NOT NULL,
    is_secret INTEGER NOT NULL DEFAULT 0
        CHECK (is_secret IN (0, 1)),

    FOREIGN KEY (project_id)
        REFERENCES projects(id)
        ON DELETE CASCADE,

    UNIQUE (project_id, key_name)
);

CREATE TABLE deployments (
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
        REFERENCES deployments(id)
        ON DELETE RESTRICT
);

CREATE INDEX idx_projects_node_id
    ON projects(node_id);

CREATE INDEX idx_env_vars_project_id
    ON env_vars(project_id);

CREATE INDEX idx_deployments_project_id
    ON deployments(project_id);

