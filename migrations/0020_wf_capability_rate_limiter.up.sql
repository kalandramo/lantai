CREATE TABLE wf.capability_tenant_rate_buckets (
  tenant_id       uuid          NOT NULL,
  capability      text          NOT NULL,
  available_tokens numeric(20,9) NOT NULL,
  refilled_at     timestamptz   NOT NULL,
  PRIMARY KEY (tenant_id, capability),
  CONSTRAINT ck_capability_tenant_rate_tokens CHECK (available_tokens >= 0)
);

CREATE TABLE wf.capability_run_call_counts (
  tenant_id  uuid   NOT NULL,
  run_id     uuid   NOT NULL,
  capability text   NOT NULL,
  call_count bigint NOT NULL,
  PRIMARY KEY (tenant_id, run_id, capability),
  CONSTRAINT ck_capability_run_call_count CHECK (call_count > 0),
  CONSTRAINT fk_capability_run_call_run FOREIGN KEY (tenant_id, run_id)
    REFERENCES wf.runs (tenant_id, run_id)
);

ALTER TABLE wf.capability_tenant_rate_buckets ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON wf.capability_tenant_rate_buckets
  USING (tenant_id = current_setting('lantai.tenant_id', true)::uuid)
  WITH CHECK (tenant_id = current_setting('lantai.tenant_id', true)::uuid);
ALTER TABLE wf.capability_run_call_counts ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON wf.capability_run_call_counts
  USING (tenant_id = current_setting('lantai.tenant_id', true)::uuid)
  WITH CHECK (tenant_id = current_setting('lantai.tenant_id', true)::uuid);
