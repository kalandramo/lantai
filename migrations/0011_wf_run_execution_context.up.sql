-- New Runs persist their complete immutable execution identity. Existing Runs
-- stay NULL because their original trace, budget, and data class cannot be
-- reconstructed safely; capability execution must fail closed for them.
ALTER TABLE wf.runs
  ADD COLUMN execution_context jsonb;

ALTER TABLE wf.runs
  ADD CONSTRAINT ck_runs_execution_context_object
  CHECK (execution_context IS NULL OR jsonb_typeof(execution_context) = 'object');

CREATE FUNCTION wf.protect_run_execution_context() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  IF NEW.execution_context IS DISTINCT FROM OLD.execution_context THEN
    RAISE EXCEPTION 'Run execution context is immutable';
  END IF;
  RETURN NEW;
END;
$$;

CREATE TRIGGER protect_run_execution_context
  BEFORE UPDATE OF execution_context ON wf.runs
  FOR EACH ROW EXECUTE FUNCTION wf.protect_run_execution_context();
