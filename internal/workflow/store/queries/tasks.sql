-- tenant-isolation: cross-tenant-by-design
-- name: ClaimTasks :many
UPDATE wf.tasks t
   SET lease_owner = @worker, lease_until = now() + @lease::interval
 WHERE t.task_id IN (
   SELECT st.task_id FROM wf.tasks st
    WHERE st.queue = @queue
      AND st.run_at <= now()
      AND (st.lease_owner IS NULL OR st.lease_until < now())
    ORDER BY st.run_at
    LIMIT @batch
    FOR UPDATE SKIP LOCKED)
RETURNING t.task_id, t.tenant_id, t.run_id, t.node_id, t.iteration_key, t.attempt, t.payload;