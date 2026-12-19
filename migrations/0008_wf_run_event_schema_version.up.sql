ALTER TABLE wf.run_events
  ADD COLUMN schema_version smallint NOT NULL DEFAULT 0;
