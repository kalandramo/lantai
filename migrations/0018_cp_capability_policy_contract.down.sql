DO $$
BEGIN
  IF EXISTS (
    SELECT 1
      FROM cp.policies
     GROUP BY policy_id, version
    HAVING count(*) > 1
  ) THEN
    RAISE EXCEPTION 'cannot downgrade capability policy key: duplicate policy_id/version across tenants';
  END IF;
END;
$$;

DROP TRIGGER cp_policies_immutable ON cp.policies;
DROP FUNCTION cp.reject_policy_version_mutation();
ALTER TABLE cp.policies DROP CONSTRAINT policies_pkey;
ALTER TABLE cp.policies ADD CONSTRAINT policies_pkey PRIMARY KEY (policy_id, version);
