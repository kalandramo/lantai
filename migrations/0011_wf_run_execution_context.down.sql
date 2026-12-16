DROP TRIGGER protect_run_execution_context ON wf.runs;
DROP FUNCTION wf.protect_run_execution_context();
ALTER TABLE wf.runs
  DROP CONSTRAINT ck_runs_execution_context_object,
  DROP COLUMN execution_context;
