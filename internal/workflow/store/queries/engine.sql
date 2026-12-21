-- 引擎热路径的全部写入。每条命令对应一条语句，语句本身不做判断（C15 F3）。
-- 所有查询都带 tenant_id 谓词：tenantcheck 会强制这一点。

-- name: SetLocalTenant :exec
SELECT set_config('lantai.tenant_id', @tenant_id::text, true);

-- name: InsertRun :exec
INSERT INTO wf.runs (
  tenant_id, run_id, workspace_id, flow_id, flow_version, agent_versions, policy_ver,
  execution_context, state, context, trigger_id, principal, created_at, updated_at
) VALUES (
  @tenant_id, @run_id, @workspace_id, @flow_id, @flow_version, @agent_versions, @policy_ver,
  @execution_context, 'Pending', @context, @trigger_id, @principal, @created_at, @created_at
);

-- name: LastRunEventHash :one
SELECT hash
  FROM wf.run_events
 WHERE tenant_id = @tenant_id AND run_id = @run_id
 ORDER BY seq DESC
 LIMIT 1;

-- name: CanonicalRunEventPayload :one
SELECT CAST(CAST(@payload AS jsonb) AS text)
  FROM wf.runs
 WHERE tenant_id = @tenant_id AND run_id = @run_id;

-- name: ListRunEventsForReplay :many
SELECT seq, type, schema_version, created_at, payload::text AS payload, prev_hash, hash
  FROM wf.run_events
 WHERE tenant_id = @tenant_id AND run_id = @run_id
 ORDER BY seq;

-- name: InsertRunEvent :exec
INSERT INTO wf.run_events (
  tenant_id, run_id, seq, created_at, type, schema_version, payload, prev_hash, hash
) VALUES (
  @tenant_id, @run_id, @seq, @created_at, @type, @schema_version, @payload, @prev_hash, @hash
)
ON CONFLICT DO NOTHING;

-- name: SetRunState :exec
UPDATE wf.runs
   SET state = @state, updated_at = @updated_at
 WHERE tenant_id = @tenant_id AND run_id = @run_id;

-- name: LockRunForTransition :one
SELECT context, version, last_event_seq, flow_version, workspace_id, state
  FROM wf.runs
 WHERE tenant_id = @tenant_id AND run_id = @run_id
 FOR UPDATE;

-- name: LoadRunForTask :one
SELECT context, version, last_event_seq, flow_version, workspace_id, state, policy_ver, principal, execution_context, agent_versions
  FROM wf.runs
 WHERE tenant_id = @tenant_id
   AND run_id = @run_id;

-- name: UpdateRunSnapshot :execrows
UPDATE wf.runs
   SET context = @context,
       last_event_seq = @last_event_seq,
       version = version + 1,
       updated_at = @updated_at
 WHERE tenant_id = @tenant_id
   AND run_id = @run_id
   AND version = @expected_version;

-- name: StartNodeExecution :exec
INSERT INTO wf.node_executions (
  tenant_id, run_id, node_id, iteration_key, attempt, state, started_at
) VALUES (
  @tenant_id, @run_id, @node_id, '', @attempt, 'Running', @started_at
)
ON CONFLICT (run_id, node_id, iteration_key, attempt) DO NOTHING;

-- name: FinishNodeExecution :exec
UPDATE wf.node_executions
   SET state = @state,
       finished_at = @finished_at,
       error_class = @error_class,
       error_message = @error_message
 WHERE tenant_id = @tenant_id
   AND run_id = @run_id
   AND node_id = @node_id
   AND iteration_key = ''
   AND attempt = @attempt;

-- name: ScheduleTimer :exec
INSERT INTO wf.timers (
  timer_id, tenant_id, run_id, node_id, iteration_key, kind, fire_at
) VALUES (
  @timer_id, @tenant_id, @run_id, @node_id, '', @kind, @fire_at
)
ON CONFLICT (timer_id) DO NOTHING;

-- name: CancelTimer :exec
DELETE FROM wf.timers
 WHERE tenant_id = @tenant_id AND timer_id = @timer_id;

-- name: LockDueTimers :many
SELECT timer_id, run_id, node_id, iteration_key, kind, fire_at
  FROM wf.timers
 WHERE tenant_id = @tenant_id
   AND fired_at IS NULL
   AND fire_at <= clock_timestamp()
 ORDER BY fire_at, timer_id
 LIMIT @batch
 FOR UPDATE SKIP LOCKED;

-- name: MarkTimerFired :execrows
UPDATE wf.timers
   SET fired_at = clock_timestamp()
 WHERE tenant_id = @tenant_id
   AND timer_id = @timer_id
   AND fired_at IS NULL;

-- name: UnmarkTimerFired :execrows
UPDATE wf.timers
   SET fired_at = NULL
 WHERE tenant_id = @tenant_id
   AND timer_id = @timer_id
   AND fired_at IS NOT NULL;

-- name: HasTimelyHumanTaskAction :one
SELECT EXISTS (
  SELECT 1
    FROM wf.signals AS s
   WHERE s.tenant_id = @tenant_id
     AND s.run_id = @run_id
     AND s.name = 'human_task.completed'
     AND s.consumed_at IS NULL
     AND s.received_at <= @fire_at
     AND s.payload->>'kind' = 'human_task_action'
     AND s.payload->>'human_task_id' = @human_task_id::text
);

-- name: PublishOutbox :exec
INSERT INTO wf.outbox (
  outbox_id, tenant_id, topic, payload, created_at
) VALUES (
  @outbox_id, @tenant_id, @topic, @payload, @created_at
)
ON CONFLICT (outbox_id) DO NOTHING;

-- name: LockPendingOutbox :many
SELECT outbox_id, topic, payload
  FROM wf.outbox
 WHERE tenant_id = @tenant_id
   AND published_at IS NULL
 ORDER BY created_at, outbox_id
 LIMIT @batch
 FOR UPDATE SKIP LOCKED;

-- name: MarkOutboxPublished :execrows
UPDATE wf.outbox
   SET published_at = clock_timestamp()
 WHERE tenant_id = @tenant_id
   AND outbox_id = @outbox_id
   AND published_at IS NULL;

-- name: CreateHumanTask :exec
INSERT INTO wf.human_tasks (
  human_task_id, tenant_id, run_id, node_id, assignee, form_ref, status, due_at, created_at
) VALUES (
  @human_task_id, @tenant_id, @run_id, @node_id, @assignee, @form_ref, 'open', @due_at, @created_at
)
ON CONFLICT (human_task_id) DO NOTHING;

-- name: EscalateHumanTask :exec
UPDATE wf.human_tasks
   SET status = 'escalated', escalated_to = @escalated_to
 WHERE tenant_id = @tenant_id
   AND human_task_id = @human_task_id
   AND status = 'open';

-- name: CloseHumanTask :exec
UPDATE wf.human_tasks
   SET status = @status,
       result = @result,
       decided_by = @decided_by,
       completed_at = @completed_at
 WHERE tenant_id = @tenant_id
   AND human_task_id = @human_task_id
   AND status IN ('open', 'escalated');

-- name: ConsumeSignal :exec
UPDATE wf.signals
   SET consumed_at = @consumed_at
 WHERE tenant_id = @tenant_id
   AND signal_id = @signal_id
   AND consumed_at IS NULL;

-- name: LockPendingSignals :many
SELECT s.signal_id, s.run_id, s.name, s.dedup_key, s.payload, s.received_at
  FROM wf.signals AS s
  JOIN wf.runs AS r
    ON r.tenant_id = s.tenant_id AND r.run_id = s.run_id
 WHERE s.tenant_id = @tenant_id
   AND r.tenant_id = @tenant_id
   AND r.state = 'Waiting'
   AND s.consumed_at IS NULL
   AND (
     r.context->>'pending_signal' = s.name
     OR (s.name = 'human_task.completed'
         AND s.payload->>'kind' = 'human_task_action'
         AND r.context->>'pending_human_task_id' = s.payload->>'human_task_key')
   )
 ORDER BY s.received_at, s.signal_id
 LIMIT @batch
 FOR UPDATE OF s SKIP LOCKED;

-- name: MarkCardActionApplied :execrows
UPDATE wf.card_action_uses
   SET applied_at = @applied_at
 WHERE tenant_id = @tenant_id
   AND human_task_id = @human_task_id
   AND applied_at IS NULL;

-- name: RecordCapabilityInvocation :exec
INSERT INTO wf.capability_invocations (
  tenant_id, capability, idempotency_key, status, created_at
) VALUES (
  @tenant_id, @capability, @idempotency_key, 'pending', @created_at
)
ON CONFLICT (tenant_id, capability, idempotency_key) DO NOTHING;

-- name: EnqueueTask :exec
INSERT INTO wf.tasks (
  task_id, tenant_id, run_id, node_id, iteration_key, attempt, queue, payload, run_at, created_at
) VALUES (
  @task_id, @tenant_id, @run_id, @node_id, '', @attempt, @queue, @payload, @run_at, @created_at
)
ON CONFLICT (run_id, node_id, iteration_key, attempt) DO NOTHING;
