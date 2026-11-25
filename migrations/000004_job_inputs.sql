-- +goose Up
-- Every job carries its deterministic stage input explicitly. Ingest input is
-- {"source_key": <immutable sources/{production}/{sha256} key>}; each later
-- automatic stage receives the previous stage's input plus that stage's output
-- under its kind (see internal/jobs). Inputs never reference mutable upload keys.
ALTER TABLE jobs ADD COLUMN input jsonb NOT NULL DEFAULT '{}'
  CONSTRAINT jobs_input_object CHECK (jsonb_typeof(input) = 'object');

-- Existing ingest jobs were keyed by the source SHA-256, and the immutable
-- source key is derived from it, so their input can be reconstructed exactly.
-- Other existing jobs keep the default {}.
UPDATE jobs SET input = jsonb_build_object('source_key', 'sources/' || production_id::text || '/' || input_hash)
WHERE kind = 'ingest' AND revision_id IS NULL AND input_hash ~ '^[0-9a-f]{64}$';

-- +goose Down
ALTER TABLE jobs DROP COLUMN IF EXISTS input;
