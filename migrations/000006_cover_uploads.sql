-- +goose Up
-- Production cover upload tickets, following the source/SoundFont integrity
-- pattern: the browser PUTs to the server-issued key
-- cover-uploads/{production}/{ticket} (content type and length are signed);
-- cover-complete verifies size/type, decodes the image bounds, streams the
-- SHA-256 conditionally on the ETag and conditionally copies those exact bytes
-- to the immutable key productions/{production}/covers/{sha256}.{jpg|png},
-- recorded as an assets row of kind 'cover'. No presigned URL ever covers the
-- final key. A consumed ticket records the hash, the image size and the asset.
CREATE TABLE cover_uploads (
  id uuid PRIMARY KEY,
  production_id uuid NOT NULL REFERENCES productions(id) ON DELETE CASCADE,
  storage_key text NOT NULL UNIQUE,
  mime text NOT NULL CHECK (mime IN ('image/jpeg', 'image/png')),
  declared_size bigint NOT NULL CHECK (declared_size > 0 AND declared_size <= 10485760),
  requested_by uuid NOT NULL REFERENCES users(id),
  expires_at timestamptz NOT NULL,
  consumed_at timestamptz,
  sha256 text CHECK (sha256 ~ '^[0-9a-f]{64}$'),
  asset_id uuid REFERENCES assets(id) ON DELETE SET NULL,
  width integer CHECK (width > 0),
  height integer CHECK (height > 0),
  created_at timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT cover_uploads_consumption CHECK (
    (consumed_at IS NULL AND sha256 IS NULL AND asset_id IS NULL AND width IS NULL AND height IS NULL) OR
    (consumed_at IS NOT NULL AND sha256 IS NOT NULL AND width IS NOT NULL AND height IS NOT NULL))
);
CREATE INDEX cover_uploads_production_idx ON cover_uploads (production_id);
CREATE INDEX cover_uploads_asset_idx ON cover_uploads (asset_id);
CREATE INDEX assets_production_kind_idx ON assets (production_id, kind);

-- +goose Down
DROP INDEX IF EXISTS assets_production_kind_idx;
DROP TABLE IF EXISTS cover_uploads;
