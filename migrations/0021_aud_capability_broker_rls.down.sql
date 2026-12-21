DROP POLICY IF EXISTS tenant_isolation ON aud.audit_events;
DROP POLICY IF EXISTS tenant_isolation ON aud.chain_heads;
ALTER TABLE aud.audit_events DISABLE ROW LEVEL SECURITY;
ALTER TABLE aud.chain_heads DISABLE ROW LEVEL SECURITY;
