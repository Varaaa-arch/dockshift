-- Rollback Phase 3.6 deployment state transition events.
--
-- This drops persisted deployment event audit history and replay receipts.
-- Deployments, projects, nodes, and agent tasks are not modified. Back up
-- deployment_events before applying this down migration if audit history
-- must be retained.
DROP INDEX IF EXISTS idx_deployment_events_task_id;

DROP INDEX IF EXISTS idx_deployment_events_deployment_id;

DROP INDEX IF EXISTS idx_deployment_events_deployment_version;

DROP TABLE deployment_events;
