-- Phase 4.4.1 health check configuration.
--
-- Projects gain healthcheck_json, a canonical JSON object describing the
-- health check configuration:
--   {enabled,type,timeout_seconds,interval_seconds,failure_threshold,
--    http_path,http_port,http_expected_status,tcp_port}
--
-- The default empty string marks legacy projects without an explicit
-- health check configuration. Those projects remain valid and derive an
-- HTTP health check from the original healthcheck_path,
-- healthcheck_timeout_sec, and container_port columns when task config is
-- assembled. The legacy columns are left untouched for compatibility.
ALTER TABLE projects
    ADD COLUMN healthcheck_json TEXT NOT NULL DEFAULT '';
