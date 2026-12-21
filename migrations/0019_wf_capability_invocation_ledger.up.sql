CREATE TABLE wf.capability_invocation_ledger (
  tenant_id       uuid        NOT NULL,
  run_id          uuid        NOT NULL,
  capability      text        NOT NULL,
  idempotency_key text        NOT NULL,
  status          text        NOT NULL,
  input_hash      bytea       NOT NULL,
  principal_id    text        NOT NULL,
  policy_ver      text        NOT NULL,
  lease_until     timestamptz NOT NULL,
  fencing_token   bigint      NOT NULL,
  result          jsonb,
  created_at      timestamptz NOT NULL DEFAULT clock_timestamp(),
  updated_at      timestamptz NOT NULL DEFAULT clock_timestamp(),
  PRIMARY KEY (tenant_id, run_id, capability, idempotency_key),
  CONSTRAINT ck_cap_invocation_status CHECK (status IN ('in_flight','succeeded','retryable','outcome_unknown','failed')),
  CONSTRAINT ck_cap_invocation_hash CHECK (octet_length(input_hash) = 32),
  CONSTRAINT ck_cap_invocation_fence CHECK (fencing_token > 0),
  CONSTRAINT ck_cap_invocation_result CHECK ((status = 'succeeded') = (result IS NOT NULL)),
  CONSTRAINT fk_cap_invocation_run FOREIGN KEY (tenant_id, run_id) REFERENCES wf.runs(tenant_id, run_id)
);

ALTER TABLE wf.capability_invocation_ledger ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON wf.capability_invocation_ledger
  USING (tenant_id = current_setting('lantai.tenant_id', true)::uuid)
  WITH CHECK (tenant_id = current_setting('lantai.tenant_id', true)::uuid);
