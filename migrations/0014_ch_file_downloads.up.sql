ALTER TABLE ch.trigger_outbox
  ADD COLUMN ready_at timestamptz DEFAULT now();

CREATE TABLE ch.file_downloads (
  tenant_id       uuid        NOT NULL,
  event_id        uuid        NOT NULL,
  message_id      text        NOT NULL,
  file_index      integer     NOT NULL,
  file_key        text        NOT NULL,
  filename        text        NOT NULL DEFAULT '',
  mime            text        NOT NULL DEFAULT '',
  expected_bytes  bigint      NOT NULL DEFAULT 0,
  status          text        NOT NULL DEFAULT 'pending',
  object_id       text,
  object_uri      text,
  encryption_key_id text,
  sha256          bytea,
  size_bytes      bigint,
  error_code      text,
  attempts        integer     NOT NULL DEFAULT 0,
  next_attempt_at timestamptz NOT NULL,
  lease_owner     text,
  lease_until     timestamptz,
  created_at      timestamptz NOT NULL,
  updated_at      timestamptz NOT NULL,
  PRIMARY KEY (tenant_id, event_id, file_index),
  CONSTRAINT ck_file_download_status CHECK (status IN ('pending','downloading','completed','failed')),
  CONSTRAINT ck_file_download_attempts CHECK (attempts >= 0),
  CONSTRAINT ck_file_download_lease CHECK ((lease_owner IS NULL) = (lease_until IS NULL)),
  CONSTRAINT ck_file_download_size CHECK (expected_bytes >= 0 AND (size_bytes IS NULL OR size_bytes >= 0)),
  CONSTRAINT ck_file_download_sha CHECK (sha256 IS NULL OR octet_length(sha256) = 32),
  CONSTRAINT ck_file_download_completion CHECK (
    (status = 'completed' AND object_id IS NOT NULL AND object_uri IS NOT NULL AND sha256 IS NOT NULL AND size_bytes IS NOT NULL)
    OR status <> 'completed'
  )
);
CREATE INDEX idx_file_downloads_pending
  ON ch.file_downloads (tenant_id, next_attempt_at, created_at, event_id, file_index)
  WHERE status IN ('pending','downloading');
ALTER TABLE ch.file_downloads ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON ch.file_downloads
  USING (tenant_id = current_setting('lantai.tenant_id', true)::uuid)
  WITH CHECK (tenant_id = current_setting('lantai.tenant_id', true)::uuid);

CREATE INDEX idx_channel_outbox_ready
  ON ch.trigger_outbox (tenant_id, ready_at, next_attempt_at, created_at, event_id)
  WHERE delivered_at IS NULL;
