-- +goose Up
ALTER TABLE revisions
  ADD COLUMN source_sha256 text CHECK (source_sha256 ~ '^[0-9a-f]{64}$');

ALTER TABLE packages
  ADD COLUMN accompaniment_mode text NOT NULL DEFAULT 'synth'
    CHECK (accompaniment_mode IN ('synth', 'demucs_no_vocals')),
  ALTER COLUMN soundfont_id DROP NOT NULL,
  ADD CONSTRAINT packages_mode_soundfont CHECK (
    (accompaniment_mode = 'synth' AND soundfont_id IS NOT NULL)
    OR (accompaniment_mode = 'demucs_no_vocals' AND soundfont_id IS NULL)
  );

-- +goose Down
-- +goose StatementBegin
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM packages WHERE accompaniment_mode = 'demucs_no_vocals') THEN
    RAISE EXCEPTION 'cannot downgrade while separated packages exist';
  END IF;
END $$;
-- +goose StatementEnd
ALTER TABLE packages
  DROP CONSTRAINT packages_mode_soundfont,
  DROP COLUMN accompaniment_mode,
  ALTER COLUMN soundfont_id SET NOT NULL;
ALTER TABLE revisions DROP COLUMN source_sha256;
