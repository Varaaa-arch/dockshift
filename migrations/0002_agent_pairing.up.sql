CREATE TABLE agent_pairings (
    code_hash TEXT PRIMARY KEY NOT NULL,
    node_name TEXT NOT NULL,
    expires_at INTEGER NOT NULL,
    consumed_at INTEGER,
    created_at INTEGER NOT NULL
);

CREATE INDEX idx_agent_pairings_expires_at
    ON agent_pairings(expires_at);

CREATE UNIQUE INDEX idx_nodes_agent_token_hash
    ON nodes(agent_token_hash);
