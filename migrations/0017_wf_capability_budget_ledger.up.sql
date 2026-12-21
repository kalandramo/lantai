-- One durable budget balance is created from the immutable Run execution
-- snapshot. Charges and the balance update are committed in one transaction.
ALTER TABLE wf.runs
  ADD CONSTRAINT uq_runs_tenant_run UNIQUE (tenant_id, run_id);

CREATE TABLE wf.run_budget_balances (
  tenant_id                 uuid        NOT NULL,
  run_id                    uuid        NOT NULL,
  remaining_tokens          bigint      NOT NULL,
  remaining_cost_micro_cny  bigint      NOT NULL,
  remaining_calls           bigint      NOT NULL,
  remaining_ms              bigint      NOT NULL,
  version                   bigint      NOT NULL DEFAULT 0,
  created_at                timestamptz NOT NULL,
  updated_at                timestamptz NOT NULL,
  PRIMARY KEY (tenant_id, run_id),
  CONSTRAINT ck_run_budget_nonnegative CHECK (remaining_tokens >= 0 AND remaining_cost_micro_cny >= 0 AND remaining_calls >= 0 AND remaining_ms >= 0),
  CONSTRAINT fk_run_budget_run FOREIGN KEY (tenant_id, run_id) REFERENCES wf.runs(tenant_id, run_id)
);

CREATE TABLE wf.capability_budget_charges (
  charge_id       uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
  tenant_id       uuid        NOT NULL,
  run_id          uuid        NOT NULL,
  capability      text        NOT NULL,
  idempotency_key text        NOT NULL,
  input_hash      bytea       NOT NULL,
  principal_id    text        NOT NULL,
  policy_ver      text        NOT NULL,
  reserved_ms     bigint      NOT NULL,
  lease_until     timestamptz NOT NULL,
  fencing_token   bigint      NOT NULL,
  created_at      timestamptz NOT NULL,
  CONSTRAINT ck_budget_charge_hash CHECK (octet_length(input_hash) = 32),
  CONSTRAINT ck_budget_charge_reserved CHECK (reserved_ms > 0),
  CONSTRAINT uq_budget_charge_key UNIQUE (tenant_id, run_id, capability, idempotency_key),
  CONSTRAINT fk_budget_charge_run FOREIGN KEY (tenant_id, run_id) REFERENCES wf.runs(tenant_id, run_id)
);

CREATE INDEX idx_budget_charges_tenant_run
  ON wf.capability_budget_charges (tenant_id, run_id, created_at);

ALTER TABLE wf.run_budget_balances ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON wf.run_budget_balances
  USING (tenant_id = current_setting('lantai.tenant_id', true)::uuid)
  WITH CHECK (tenant_id = current_setting('lantai.tenant_id', true)::uuid);
ALTER TABLE wf.capability_budget_charges ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON wf.capability_budget_charges
  USING (tenant_id = current_setting('lantai.tenant_id', true)::uuid)
  WITH CHECK (tenant_id = current_setting('lantai.tenant_id', true)::uuid);
