-- Tenant-scoped task claiming follows the weighted workflow scheduler and keeps
-- ordinary task access within the selected tenant and its RLS boundary.
CREATE INDEX idx_tasks_tenant_claim
  ON wf.tasks (tenant_id, queue, run_at, task_id)
  WHERE lease_owner IS NULL OR lease_until IS NOT NULL;
