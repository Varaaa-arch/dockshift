-- Rollback Phase 3.7 deployment logs.
--
-- This drops all persisted deployment log entries. Back up
-- deployment_logs before applying this down migration if log history
-- must be retained.
DROP INDEX IF EXISTS idx_deployment_logs_deployment_id;

DROP INDEX IF EXISTS idx_deployment_logs_deployment_sequence;

DROP TABLE deployment_logs;
