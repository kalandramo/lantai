CREATE SCHEMA IF NOT EXISTS wf;

CREATE TABLE wf.runs (
  tenant_id       uuid        NOT NULL,
  run_id          uuid        PRIMARY KEY,
  workspace_id    uuid        NOT NULL,
  flow_id         uuid        NOT NULL,
  flow_version    bigint      NOT NULL,
  agent_versions  jsonb       NOT NULL DEFAULT '{}'::jsonb,
  policy_ver      text        NOT NULL,
  state           text        NOT NULL,
  context         jsonb       NOT NULL DEFAULT '{}'::jsonb,
  trigger_id      text        NOT NULL,
  principal       jsonb       NOT NULL,
  session_id      uuid,
  parent_run_id   uuid,
  parent_node_id  text,
  depth           int         NOT NULL DEFAULT 0,
  last_event_seq  bigint      NOT NULL DEFAULT 0,
  version         bigint      NOT NULL DEFAULT 0,
  created_at      timestamptz NOT NULL,
  updated_at      timestamptz NOT NULL,
  CONSTRAINT ck_runs_state CHECK (state IN
    ('Pending','Running','Waiting','Succeeded','Failed','TimedOut',
     'Cancelling','Cancelled','Compensating','Compensated','CompensationFailed')),
  CONSTRAINT ck_runs_depth CHECK (depth >= 0 AND depth <= 8)
);
CREATE INDEX idx_runs_tenant_state ON wf.runs (tenant_id, state, updated_at);
CREATE INDEX idx_runs_session      ON wf.runs (tenant_id, session_id) WHERE session_id IS NOT NULL;
CREATE INDEX idx_runs_parent       ON wf.runs (tenant_id, parent_run_id) WHERE parent_run_id IS NOT NULL;

CREATE TABLE wf.run_events (
  tenant_id   uuid        NOT NULL,
  run_id      uuid        NOT NULL,
  seq         bigint      NOT NULL,
  created_at  timestamptz NOT NULL,
  type        text        NOT NULL,
  payload     jsonb       NOT NULL,
  prev_hash   bytea       NOT NULL,
  hash        bytea       NOT NULL,
  PRIMARY KEY (run_id, seq, created_at)
) PARTITION BY RANGE (created_at);
CREATE INDEX idx_run_events_tenant ON wf.run_events (tenant_id, run_id, seq);

-- 初始分区，之后由运维作业（pg_partman 或定时脚本）按月创建
CREATE TABLE wf.run_events_default PARTITION OF wf.run_events DEFAULT;

CREATE TABLE wf.node_executions (
  tenant_id      uuid        NOT NULL,
  run_id         uuid        NOT NULL,
  node_id        text        NOT NULL,
  iteration_key  text        NOT NULL DEFAULT '',
  attempt        int         NOT NULL,
  state          text        NOT NULL,
  started_at     timestamptz,
  finished_at    timestamptz,
  error_class    text,
  error_message  text,
  PRIMARY KEY (run_id, node_id, iteration_key, attempt),
  CONSTRAINT ck_node_state CHECK (state IN
    ('Scheduled','Running','Succeeded','Retrying','Failed','Skipped','Compensated')),
  CONSTRAINT ck_node_error_class CHECK (error_class IS NULL OR error_class IN
    ('retryable','fatal','policy_denied','outcome_unknown'))
);
CREATE INDEX idx_node_exec_tenant ON wf.node_executions (tenant_id, run_id);

CREATE TABLE wf.tasks (
  task_id        uuid        PRIMARY KEY,
  tenant_id      uuid        NOT NULL,
  run_id         uuid        NOT NULL,
  node_id        text        NOT NULL,
  iteration_key  text        NOT NULL DEFAULT '',
  attempt        int         NOT NULL,
  queue          text        NOT NULL,
  payload        jsonb       NOT NULL,
  run_at         timestamptz NOT NULL,
  lease_owner    text,
  lease_until    timestamptz,
  created_at     timestamptz NOT NULL,
  CONSTRAINT uq_tasks_identity UNIQUE (run_id, node_id, iteration_key, attempt)
);
CREATE INDEX idx_tasks_claim ON wf.tasks (queue, run_at)
  WHERE lease_owner IS NULL OR lease_until IS NOT NULL;

CREATE TABLE wf.timers (
  timer_id      uuid        PRIMARY KEY,
  tenant_id     uuid        NOT NULL,
  run_id        uuid        NOT NULL,
  node_id       text        NOT NULL,
  iteration_key text        NOT NULL DEFAULT '',
  kind          text        NOT NULL,
  fire_at       timestamptz NOT NULL,
  fired_at      timestamptz,
  CONSTRAINT ck_timer_kind CHECK (kind IN ('wait','node_timeout','sla_due','sla_escalate','run_timeout'))
);
CREATE INDEX idx_timers_due ON wf.timers (fire_at) WHERE fired_at IS NULL;

CREATE TABLE wf.signals (
  signal_id   uuid        PRIMARY KEY,
  tenant_id   uuid        NOT NULL,
  run_id      uuid        NOT NULL,
  name        text        NOT NULL,
  dedup_key   text        NOT NULL,
  payload     jsonb       NOT NULL,
  received_at timestamptz NOT NULL,
  consumed_at timestamptz,
  CONSTRAINT uq_signals_dedup UNIQUE (tenant_id, run_id, name, dedup_key)
);

CREATE TABLE wf.outbox (
  outbox_id    uuid        PRIMARY KEY,
  tenant_id    uuid        NOT NULL,
  topic        text        NOT NULL,
  payload      jsonb       NOT NULL,
  created_at   timestamptz NOT NULL,
  published_at timestamptz
);
CREATE INDEX idx_outbox_pending ON wf.outbox (created_at) WHERE published_at IS NULL;

CREATE TABLE wf.human_tasks (
  human_task_id uuid        PRIMARY KEY,
  tenant_id     uuid        NOT NULL,
  run_id        uuid        NOT NULL,
  node_id       text        NOT NULL,
  assignee      jsonb       NOT NULL,
  form_ref      text        NOT NULL,
  status        text        NOT NULL,
  due_at        timestamptz NOT NULL,
  escalated_to  jsonb,
  result        jsonb,
  decided_by    uuid,
  created_at    timestamptz NOT NULL,
  completed_at  timestamptz,
  CONSTRAINT ck_ht_status CHECK (status IN ('open','escalated','completed','rejected','timed_out'))
);

CREATE TABLE wf.capability_invocations (
  tenant_id       uuid        NOT NULL,
  capability      text        NOT NULL,
  idempotency_key text        NOT NULL,
  status          text        NOT NULL,
  result          jsonb,
  created_at      timestamptz NOT NULL,
  completed_at    timestamptz,
  PRIMARY KEY (tenant_id, capability, idempotency_key)
);

-- RLS（C4 §3）
ALTER TABLE wf.runs ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON wf.runs
  USING (tenant_id = current_setting('lantai.tenant_id', true)::uuid);

ALTER TABLE wf.node_executions ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON wf.node_executions
  USING (tenant_id = current_setting('lantai.tenant_id', true)::uuid);

ALTER TABLE wf.human_tasks ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON wf.human_tasks
  USING (tenant_id = current_setting('lantai.tenant_id', true)::uuid);

-- tasks 的领取由独立角色 bypass RLS，见迁移 0005 的角色授权