DROP TRIGGER reset_scheduler_current_weight ON cp.tenants;
DROP FUNCTION cp.reset_scheduler_current_weight();
ALTER TABLE cp.tenants DROP CONSTRAINT ck_tenants_scheduler_weight;
ALTER TABLE cp.tenants DROP COLUMN scheduler_current_weight;
ALTER TABLE cp.tenants DROP COLUMN scheduler_weight;
