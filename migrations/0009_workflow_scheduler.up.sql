ALTER TABLE cp.tenants
  ADD COLUMN scheduler_weight integer NOT NULL DEFAULT 1,
  ADD COLUMN scheduler_current_weight bigint NOT NULL DEFAULT 0,
  ADD CONSTRAINT ck_tenants_scheduler_weight CHECK (scheduler_weight BETWEEN 1 AND 1000);

CREATE FUNCTION cp.reset_scheduler_current_weight() RETURNS trigger AS $$
BEGIN
  IF NEW.status IS DISTINCT FROM OLD.status OR NEW.scheduler_weight IS DISTINCT FROM OLD.scheduler_weight THEN
    NEW.scheduler_current_weight := 0;
  END IF;
  RETURN NEW;
END;
$$ LANGUAGE plpgsql;

CREATE TRIGGER reset_scheduler_current_weight
  BEFORE UPDATE OF status, scheduler_weight ON cp.tenants
  FOR EACH ROW EXECUTE FUNCTION cp.reset_scheduler_current_weight();
