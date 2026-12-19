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
RETURNING t.task_id, t.tenant_id, t.run_id, t.node_id, t.iteration_key, t.attempt, t.payload, t.lease_until, t.run_at;

-- name: ClaimTenantTasks :many
UPDATE wf.tasks t
   SET lease_owner = @worker, lease_until = clock_timestamp() + @lease::interval
 WHERE t.tenant_id = @tenant_id
   AND t.task_id IN (
     SELECT st.task_id FROM wf.tasks st
      WHERE st.tenant_id = @tenant_id
        AND st.queue = @queue
        AND st.run_at <= clock_timestamp()
        AND (st.lease_owner IS NULL OR st.lease_until < clock_timestamp())
      ORDER BY st.run_at, st.task_id
      LIMIT @batch
      FOR UPDATE SKIP LOCKED)
RETURNING t.task_id, t.tenant_id, t.run_id, t.node_id, t.iteration_key, t.attempt, t.payload, t.lease_until, t.run_at;

-- name: RenewTaskLease :one
UPDATE wf.tasks
   SET lease_until = clock_timestamp() + @lease::interval
 WHERE tenant_id = @tenant_id
   AND task_id = @task_id
   AND run_id = @run_id
   AND node_id = @node_id
   AND attempt = @attempt
   AND lease_owner = @worker
   AND lease_until = @expected_lease_until
   AND lease_until > clock_timestamp()
RETURNING lease_until;

-- name: ReleaseTaskLease :execrows
UPDATE wf.tasks
   SET lease_owner = NULL, lease_until = NULL
 WHERE tenant_id = @tenant_id
   AND task_id = @task_id
   AND run_id = @run_id
   AND node_id = @node_id
   AND attempt = @attempt
   AND lease_owner = @worker
   AND lease_until = @expected_lease_until
   AND lease_until > clock_timestamp();

-- name: CompleteTask :execrows
DELETE FROM wf.tasks
 WHERE tenant_id = @tenant_id
   AND task_id = @task_id
   AND run_id = @run_id
   AND node_id = @node_id
   AND attempt = @attempt
   AND lease_owner = @worker
   AND lease_until = @expected_lease_until
   AND lease_until > clock_timestamp();
