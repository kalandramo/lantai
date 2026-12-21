ALTER TABLE cp.policies DROP CONSTRAINT policies_pkey;
ALTER TABLE cp.policies ADD CONSTRAINT policies_pkey PRIMARY KEY (tenant_id, policy_id, version);

CREATE OR REPLACE FUNCTION cp.reject_policy_version_mutation()
RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
  RAISE EXCEPTION 'published capability policy versions are immutable' USING ERRCODE = '55000';
END;
$$;

CREATE TRIGGER cp_policies_immutable
BEFORE UPDATE OR DELETE ON cp.policies
FOR EACH ROW EXECUTE FUNCTION cp.reject_policy_version_mutation();
