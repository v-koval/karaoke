-- +goose Up
-- Upload tickets are consumed, never deleted: consumption records the verified
-- immutable key and hash so a stale or repeated completion can be judged
-- against the live source instead of re-attaching.
ALTER TABLE source_uploads
  ADD COLUMN consumed_at timestamptz,
  ADD COLUMN final_key text,
  ADD COLUMN sha256 text CHECK (sha256 ~ '^[0-9a-f]{64}$'),
  ADD CONSTRAINT source_uploads_consumption_complete CHECK (
    (consumed_at IS NULL AND final_key IS NULL AND sha256 IS NULL) OR
    (consumed_at IS NOT NULL AND final_key IS NOT NULL AND sha256 IS NOT NULL));

-- Idempotency applies to active jobs only. Terminal jobs (succeeded, failed,
-- cancelled) stay as history and do not block a genuinely new attachment.
DROP INDEX jobs_idempotency_idx;
CREATE UNIQUE INDEX jobs_active_idempotency_idx
  ON jobs (production_id, COALESCE(revision_id, '00000000-0000-0000-0000-000000000000'::uuid), kind, input_hash)
  WHERE status IN ('queued','leased');

-- +goose Down
-- Restoring the all-status unique index fails if terminal history now contains
-- duplicates; that is intentional rather than silently deleting job history.
DROP INDEX IF EXISTS jobs_active_idempotency_idx;
CREATE UNIQUE INDEX jobs_idempotency_idx
  ON jobs (production_id, COALESCE(revision_id, '00000000-0000-0000-0000-000000000000'::uuid), kind, input_hash);
ALTER TABLE source_uploads
  DROP CONSTRAINT IF EXISTS source_uploads_consumption_complete,
  DROP COLUMN IF EXISTS sha256,
  DROP COLUMN IF EXISTS final_key,
  DROP COLUMN IF EXISTS consumed_at;
