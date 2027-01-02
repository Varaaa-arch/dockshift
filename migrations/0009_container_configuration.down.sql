ALTER TABLE deployments DROP COLUMN container_name;
ALTER TABLE deployments DROP COLUMN container_id;
ALTER TABLE projects DROP COLUMN memory_limit_bytes;
ALTER TABLE projects DROP COLUMN cpu_limit_nano;
ALTER TABLE projects DROP COLUMN ports_json;
ALTER TABLE projects DROP COLUMN volumes_json;
