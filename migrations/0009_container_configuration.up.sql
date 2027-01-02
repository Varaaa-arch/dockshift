-- Phase 4.3 container configuration and execution identity.
--
-- Projects gain optional container configuration used when translating a
-- deployment task into a Docker container:
--   * volumes_json: JSON array of {type,source,target,read_only}
--   * ports_json: JSON array of {container_port,host_port,host_ip}; when
--     empty the legacy container_port is published as <container_port>/tcp
--   * cpu_limit_nano / memory_limit_bytes: basic Docker resource limits,
--     0 means no limit.
--
-- Deployments gain the resulting Docker container identity reported by
-- the agent after a successful start. Both columns are nullable until
-- container creation completes.
ALTER TABLE projects
    ADD COLUMN volumes_json TEXT NOT NULL DEFAULT '[]';

ALTER TABLE projects
    ADD COLUMN ports_json TEXT NOT NULL DEFAULT '[]';

ALTER TABLE projects
    ADD COLUMN cpu_limit_nano INTEGER NOT NULL DEFAULT 0;

ALTER TABLE projects
    ADD COLUMN memory_limit_bytes INTEGER NOT NULL DEFAULT 0;

ALTER TABLE deployments
    ADD COLUMN container_id TEXT;

ALTER TABLE deployments
    ADD COLUMN container_name TEXT;
