-- Rollback Phase 3.4 deployment request idempotency.
--
-- This drops persisted deployment request records and their idempotency
-- scope history. Deployments, projects, and their lifecycle state are
-- not modified. Back up deployment_requests before applying this down
-- migration if replay history must be retained.
DROP INDEX IF EXISTS idx_deployment_requests_deployment_id;

DROP TABLE deployment_requests;
