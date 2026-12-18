CREATE TABLE ch.trigger_outbox (
  tenant_id       uuid        NOT NULL,
  event_id        uuid        NOT NULL,
  payload         jsonb       NOT NULL,
  attempts        integer     NOT NULL DEFAULT 0,
  next_attempt_at timestamptz NOT NULL,
  lease_owner     text,
  lease_until     timestamptz,
  created_at      timestamptz NOT NULL,
  delivered_at    timestamptz,
  PRIMARY KEY (tenant_id, event_id),
  CONSTRAINT ck_channel_outbox_attempts CHECK (attempts >= 0),
  CONSTRAINT ck_channel_outbox_lease CHECK ((lease_owner IS NULL) = (lease_until IS NULL))
);
CREATE INDEX idx_channel_outbox_pending
  ON ch.trigger_outbox (tenant_id, next_attempt_at, created_at, event_id)
  WHERE delivered_at IS NULL;
ALTER TABLE ch.trigger_outbox ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON ch.trigger_outbox
  USING (tenant_id = current_setting('lantai.tenant_id', true)::uuid)
  WITH CHECK (tenant_id = current_setting('lantai.tenant_id', true)::uuid);

CREATE TABLE wf.trigger_inbox (
  tenant_id        uuid        NOT NULL,
  event_id         uuid        NOT NULL,
  payload_hash     bytea       NOT NULL,
  run_ids          jsonb       NOT NULL,
  received_at      timestamptz NOT NULL,
  PRIMARY KEY (tenant_id, event_id),
  CONSTRAINT ck_trigger_inbox_payload_hash CHECK (octet_length(payload_hash) = 32),
  CONSTRAINT ck_trigger_inbox_run_ids CHECK (jsonb_typeof(run_ids) = 'array')
);
ALTER TABLE wf.trigger_inbox ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON wf.trigger_inbox
  USING (tenant_id = current_setting('lantai.tenant_id', true)::uuid)
  WITH CHECK (tenant_id = current_setting('lantai.tenant_id', true)::uuid);
