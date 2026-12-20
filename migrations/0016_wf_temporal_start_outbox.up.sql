CREATE TABLE wf.temporal_start_outbox (
  tenant_id       uuid        NOT NULL,
  run_id          uuid        NOT NULL,
  request         jsonb       NOT NULL,
  request_hash    bytea       NOT NULL,
  attempts        integer     NOT NULL DEFAULT 0,
  next_attempt_at timestamptz NOT NULL,
  lease_owner     text,
  lease_until     timestamptz,
  created_at      timestamptz NOT NULL,
  started_at      timestamptz,
  last_error      text,
  PRIMARY KEY (tenant_id, run_id),
  CONSTRAINT ck_temporal_start_outbox_hash CHECK (octet_length(request_hash) = 32),
  CONSTRAINT ck_temporal_start_outbox_attempts CHECK (attempts >= 0),
  CONSTRAINT ck_temporal_start_outbox_lease CHECK ((lease_owner IS NULL) = (lease_until IS NULL))
);
CREATE INDEX idx_temporal_start_outbox_pending
  ON wf.temporal_start_outbox (tenant_id, next_attempt_at, created_at, run_id)
  WHERE started_at IS NULL;
ALTER TABLE wf.temporal_start_outbox ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON wf.temporal_start_outbox
  USING (tenant_id = current_setting('lantai.tenant_id', true)::uuid)
  WITH CHECK (tenant_id = current_setting('lantai.tenant_id', true)::uuid);
