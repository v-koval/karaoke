-- +goose Up
-- SoundFont upload tickets, following the source integrity pattern: the
-- browser PUTs to the server-issued key soundfonts/uploads/{ticket}; the API
-- verifies size/type/RIFF sfbk structure, streams the SHA-256 conditionally on
-- the ETag, conditionally copies those bytes to soundfonts/{uuid}/{sha256}.sf2
-- and consumes the ticket. A consumed ticket records the hash and, when it
-- created one, the SoundFont (a duplicate-hash upload is consumed without one).
CREATE TABLE soundfont_uploads (
  id uuid PRIMARY KEY,
  storage_key text NOT NULL UNIQUE,
  filename text NOT NULL,
  name text NOT NULL,
  version text NOT NULL,
  license_text text NOT NULL,
  mime text NOT NULL,
  declared_size bigint NOT NULL CHECK (declared_size > 0),
  requested_by uuid NOT NULL REFERENCES users(id),
  expires_at timestamptz NOT NULL,
  consumed_at timestamptz,
  sha256 text CHECK (sha256 ~ '^[0-9a-f]{64}$'),
  soundfont_id uuid REFERENCES soundfonts(id),
  created_at timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT soundfont_uploads_consumption CHECK (
    (consumed_at IS NULL AND sha256 IS NULL AND soundfont_id IS NULL) OR
    (consumed_at IS NOT NULL AND sha256 IS NOT NULL))
);

-- No code wrote soundfonts or packages before this migration, so the new
-- NOT NULL columns and checks cannot meet existing rows.
ALTER TABLE soundfonts
  ADD COLUMN size_bytes bigint NOT NULL CHECK (size_bytes > 0),
  ADD CONSTRAINT soundfonts_text_nonempty CHECK (
    length(trim(name)) > 0 AND length(trim(version)) > 0 AND length(trim(license_text)) > 0);

-- A package is the verified, immutable result of one render_package job: its
-- id is the job id, manifest is the verified canonical manifest (the file list
-- the API serves), soundfont_id/duration_ms are copied from it.
ALTER TABLE packages
  ADD COLUMN soundfont_id uuid NOT NULL REFERENCES soundfonts(id),
  ADD COLUMN duration_ms bigint NOT NULL CHECK (duration_ms > 0),
  ADD COLUMN manifest jsonb NOT NULL CONSTRAINT packages_manifest_object CHECK (jsonb_typeof(manifest) = 'object');
CREATE INDEX packages_production_idx ON packages (production_id, version);

-- Published packages and their assets are immutable.
-- +goose StatementBegin
CREATE FUNCTION reject_published_package_change() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  RAISE EXCEPTION 'published packages and their assets are immutable' USING ERRCODE = 'P0001';
END
$$;
-- +goose StatementEnd
CREATE TRIGGER packages_immutable BEFORE UPDATE OR DELETE ON packages
  FOR EACH ROW EXECUTE FUNCTION reject_published_package_change();
CREATE TRIGGER package_assets_immutable BEFORE UPDATE OR DELETE ON assets
  FOR EACH ROW WHEN (OLD.storage_key LIKE 'packages/%') EXECUTE FUNCTION reject_published_package_change();

-- +goose Down
DROP TRIGGER IF EXISTS package_assets_immutable ON assets;
DROP TRIGGER IF EXISTS packages_immutable ON packages;
DROP FUNCTION IF EXISTS reject_published_package_change();
DROP INDEX IF EXISTS packages_production_idx;
ALTER TABLE packages
  DROP CONSTRAINT IF EXISTS packages_manifest_object,
  DROP COLUMN IF EXISTS manifest,
  DROP COLUMN IF EXISTS duration_ms,
  DROP COLUMN IF EXISTS soundfont_id;
ALTER TABLE soundfonts
  DROP CONSTRAINT IF EXISTS soundfonts_text_nonempty,
  DROP COLUMN IF EXISTS size_bytes;
DROP TABLE IF EXISTS soundfont_uploads;
