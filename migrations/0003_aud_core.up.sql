CREATE SCHEMA IF NOT EXISTS aud;

CREATE TABLE aud.chain_heads (
  tenant_id  uuid PRIMARY KEY,
  last_seq   bigint NOT NULL DEFAULT 0,
  last_hash  bytea  NOT NULL DEFAULT '\x0000000000000000000000000000000000000000000000000000000000000000'
);

CREATE TABLE aud.audit_events (
  tenant_id      uuid        NOT NULL,
  seq            bigint      NOT NULL,
  occurred_at    timestamptz NOT NULL,
  event_id       uuid        NOT NULL,
  type           text        NOT NULL,
  schema_version int         NOT NULL,
  principal_id   uuid,
  run_id         uuid,
  trace_id       text,
  data_class     text        NOT NULL,
  payload        jsonb       NOT NULL,
  prev_hash      bytea       NOT NULL,
  hash           bytea       NOT NULL,
  PRIMARY KEY (tenant_id, seq, occurred_at)
) PARTITION BY RANGE (occurred_at);

CREATE TABLE aud.audit_events_default PARTITION OF aud.audit_events DEFAULT;

CREATE INDEX idx_audit_tenant_time ON aud.audit_events (tenant_id, occurred_at);
CREATE INDEX idx_audit_run ON aud.audit_events (tenant_id, run_id) WHERE run_id IS NOT NULL;

-- 只读写角色：具体 GRANT 在部署手册（E1）里按环境执行，这里先建表结构。