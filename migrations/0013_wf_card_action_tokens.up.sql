CREATE TABLE wf.card_action_uses (
  tenant_id     uuid        NOT NULL,
  human_task_id uuid        NOT NULL,
  token_hash    bytea       NOT NULL,
  event_id      uuid        NOT NULL,
  principal_id  uuid        NOT NULL,
  consumed_at   timestamptz NOT NULL,
  applied_at    timestamptz,
  CONSTRAINT pk_card_action_uses PRIMARY KEY (tenant_id, human_task_id),
  CONSTRAINT uq_card_action_token_hash UNIQUE (tenant_id, token_hash),
  CONSTRAINT uq_card_action_event UNIQUE (tenant_id, event_id),
  CONSTRAINT ck_card_action_token_hash CHECK (octet_length(token_hash) = 32)
);

ALTER TABLE wf.card_action_uses ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON wf.card_action_uses
  USING (tenant_id = current_setting('lantai.tenant_id', true)::uuid);
