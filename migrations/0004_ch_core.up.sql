CREATE SCHEMA IF NOT EXISTS ch;

CREATE TABLE ch.inbound_events (
  tenant_id          uuid        NOT NULL,
  channel            text        NOT NULL,
  external_event_id  text        NOT NULL,
  received_at        timestamptz NOT NULL,
  status             text        NOT NULL,
  event_id           uuid,
  PRIMARY KEY (tenant_id, channel, external_event_id),
  CONSTRAINT ck_inbound_status CHECK (status IN ('accepted','rejected'))
);
CREATE INDEX idx_inbound_received ON ch.inbound_events (received_at);

CREATE TABLE ch.identity_bindings (
  tenant_id         uuid NOT NULL,
  channel           text NOT NULL,
  external_user_id  text NOT NULL,
  principal_id      uuid NOT NULL,
  bound_by          uuid NOT NULL,
  bound_at          timestamptz NOT NULL,
  PRIMARY KEY (tenant_id, channel, external_user_id)
);

ALTER TABLE ch.inbound_events ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON ch.inbound_events USING (tenant_id = current_setting('lantai.tenant_id', true)::uuid);
ALTER TABLE ch.identity_bindings ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON ch.identity_bindings USING (tenant_id = current_setting('lantai.tenant_id', true)::uuid);