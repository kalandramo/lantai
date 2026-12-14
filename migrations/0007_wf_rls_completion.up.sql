-- C4 §3 requires RLS on every tenant-owned workflow table. The initial
-- migration enabled only runs, node_executions and human_tasks.
ALTER TABLE wf.run_events ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON wf.run_events
  USING (tenant_id = current_setting('lantai.tenant_id', true)::uuid);
-- Direct queries against a partition use that partition's policy.
ALTER TABLE wf.run_events_default ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON wf.run_events_default
  USING (tenant_id = current_setting('lantai.tenant_id', true)::uuid);
ALTER TABLE wf.tasks ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON wf.tasks
  USING (tenant_id = current_setting('lantai.tenant_id', true)::uuid);
ALTER TABLE wf.timers ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON wf.timers
  USING (tenant_id = current_setting('lantai.tenant_id', true)::uuid);
ALTER TABLE wf.signals ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON wf.signals
  USING (tenant_id = current_setting('lantai.tenant_id', true)::uuid);
ALTER TABLE wf.outbox ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON wf.outbox
  USING (tenant_id = current_setting('lantai.tenant_id', true)::uuid);
ALTER TABLE wf.capability_invocations ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON wf.capability_invocations
  USING (tenant_id = current_setting('lantai.tenant_id', true)::uuid);
