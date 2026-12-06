ALTER TABLE wf.timers DROP CONSTRAINT ck_timer_kind;
ALTER TABLE wf.timers ADD CONSTRAINT ck_timer_kind
  CHECK (kind IN ('wait','node_timeout','sla_due','sla_escalate','run_timeout','retry'));