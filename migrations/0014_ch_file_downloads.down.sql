DROP INDEX IF EXISTS ch.idx_channel_outbox_ready;
DROP TABLE IF EXISTS ch.file_downloads;
ALTER TABLE ch.trigger_outbox DROP COLUMN IF EXISTS ready_at;
