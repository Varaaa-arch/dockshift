-- Rollback Phase 3.5 agent task queue.
--
-- This drops persisted task status, attempt counters, leases, and retry
-- history. Deployments, deployment requests, projects, and nodes are not
-- modified. Back up agent_tasks before applying this down migration if
-- task history must be retained.
DROP INDEX IF EXISTS idx_agent_tasks_one_leased_per_node;

DROP INDEX IF EXISTS idx_agent_tasks_node_status;

DROP TABLE agent_tasks;
