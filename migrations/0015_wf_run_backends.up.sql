CREATE TABLE wf.run_backends (
  tenant_id         uuid NOT NULL,
  run_id            uuid NOT NULL,
  execution_backend text NOT NULL,
  created_at        timestamptz NOT NULL,
  PRIMARY KEY (tenant_id, run_id),
  CONSTRAINT ck_run_backends_backend CHECK (execution_backend IN ('postgres', 'temporal'))
);

CREATE INDEX idx_run_backends_run ON wf.run_backends (tenant_id, run_id);

ALTER TABLE wf.run_backends ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON wf.run_backends
  USING (tenant_id = current_setting('lantai.tenant_id', true)::uuid)
  WITH CHECK (tenant_id = current_setting('lantai.tenant_id', true)::uuid);
