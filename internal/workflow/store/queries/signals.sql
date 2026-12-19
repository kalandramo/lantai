-- name: SignalTargetRun :one
SELECT run_id FROM wf.runs
 WHERE tenant_id = @tenant_id AND run_id = @run_id
 FOR KEY SHARE;

-- name: InsertSignal :execrows
INSERT INTO wf.signals (signal_id, tenant_id, run_id, name, dedup_key, payload, received_at)
VALUES (@signal_id, @tenant_id, @run_id, @name, @dedup_key, @payload, @received_at)
ON CONFLICT (tenant_id, run_id, name, dedup_key) DO NOTHING;
