ALTER TABLE aud.chain_heads ENABLE ROW LEVEL SECURITY;
ALTER TABLE aud.audit_events ENABLE ROW LEVEL SECURITY;

CREATE POLICY tenant_isolation ON aud.chain_heads
  USING (tenant_id = current_setting('lantai.tenant_id', true)::uuid)
  WITH CHECK (tenant_id = current_setting('lantai.tenant_id', true)::uuid);
CREATE POLICY tenant_isolation ON aud.audit_events
  USING (tenant_id = current_setting('lantai.tenant_id', true)::uuid)
  WITH CHECK (tenant_id = current_setting('lantai.tenant_id', true)::uuid);
