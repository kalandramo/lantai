\set ON_ERROR_STOP on
BEGIN;

DO $$
DECLARE
  pg_version integer := current_setting('server_version_num')::integer;
BEGIN
  IF pg_version < 160000 OR pg_version >= 170000 THEN
    RAISE EXCEPTION 'workflow load requires PostgreSQL 16, got %', pg_version;
  END IF;
END $$;

CREATE TEMP TABLE load_fixture (tenant_id uuid, workspace_id uuid, flow_id uuid) ON COMMIT DROP;
INSERT INTO load_fixture VALUES (
  'f0e00000-0000-4000-8000-000000000001',
  'f0e00000-0000-4000-8000-000000000002',
  'f0e00000-0000-4000-8000-000000000003'
);

INSERT INTO wf.runs (
  tenant_id, run_id, workspace_id, flow_id, flow_version, agent_versions,
  policy_ver, state, context, trigger_id, principal, depth, last_event_seq,
  version, created_at, updated_at
)
SELECT f.tenant_id, md5('lantai-p0-load-run-' || n)::uuid, f.workspace_id,
       f.flow_id, 1, '{}'::jsonb, 'load-test', 'Pending', '{}'::jsonb,
       'load-test', '{"kind":"service","id":"load-test"}'::jsonb,
       0, 0, 0, clock_timestamp(), clock_timestamp()
  FROM generate_series(1, 100000) AS n
 CROSS JOIN load_fixture f;

INSERT INTO wf.tasks (
  task_id, tenant_id, run_id, node_id, iteration_key, attempt, queue,
  payload, run_at, created_at
)
SELECT md5('lantai-p0-load-task-' || n)::uuid, f.tenant_id,
       md5('lantai-p0-load-run-' || n)::uuid, 'load', '', 1, 'capability',
       '{"load_test":true}'::jsonb, clock_timestamp(), clock_timestamp()
  FROM generate_series(1, 100000) AS n
 CROSS JOIN load_fixture f;

ANALYZE wf.tasks;
CREATE TEMP TABLE claim_sample (elapsed_ms double precision NOT NULL) ON COMMIT DROP;

DO $$
DECLARE
  batch_started timestamptz;
  claimed integer;
  total_claimed integer := 0;
BEGIN
  LOOP
    batch_started := clock_timestamp();
    WITH selected AS (
      SELECT task_id
        FROM wf.tasks
       WHERE queue = 'capability'
         AND run_at <= clock_timestamp()
         AND (lease_owner IS NULL OR lease_until < clock_timestamp())
       ORDER BY run_at, task_id
       LIMIT 1000
       FOR UPDATE SKIP LOCKED
    )
    UPDATE wf.tasks t
       SET lease_owner = 'p0-load-worker',
           lease_until = clock_timestamp() + interval '10 minutes'
      FROM selected s
     WHERE t.task_id = s.task_id;
    GET DIAGNOSTICS claimed = ROW_COUNT;
    EXIT WHEN claimed = 0;
    total_claimed := total_claimed + claimed;
    INSERT INTO claim_sample VALUES (extract(epoch FROM clock_timestamp() - batch_started) * 1000.0);
  END LOOP;
  IF total_claimed <> 100000 THEN
    RAISE EXCEPTION 'claimed %, expected 100000', total_claimed;
  END IF;
END $$;

SELECT count(*) AS runs FROM wf.runs
 WHERE tenant_id = 'f0e00000-0000-4000-8000-000000000001';
SELECT count(*) AS tasks_claimed FROM wf.tasks
 WHERE tenant_id = 'f0e00000-0000-4000-8000-000000000001'
   AND lease_owner = 'p0-load-worker';
SELECT count(*) AS batches,
       round((percentile_cont(0.50) WITHIN GROUP (ORDER BY elapsed_ms))::numeric, 3) AS claim_p50_ms,
       round((percentile_cont(0.95) WITHIN GROUP (ORDER BY elapsed_ms))::numeric, 3) AS claim_p95_ms,
       round((max(elapsed_ms))::numeric, 3) AS claim_max_ms,
       round((100000000.0 / nullif(sum(elapsed_ms), 0))::numeric, 1) AS estimated_claims_per_second
  FROM claim_sample;

ROLLBACK;
