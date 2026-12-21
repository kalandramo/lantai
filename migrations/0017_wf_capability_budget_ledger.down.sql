DROP TABLE IF EXISTS wf.capability_budget_charges;
DROP TABLE IF EXISTS wf.run_budget_balances;
ALTER TABLE wf.runs DROP CONSTRAINT IF EXISTS uq_runs_tenant_run;
