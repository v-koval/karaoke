-- +goose Up
-- Server-issued source upload tickets. source-complete only accepts a key that
-- was issued here for the same production, and verifies the object against
-- the declared size/content type before creating a source row.
CREATE TABLE source_uploads (
  id uuid PRIMARY KEY,
  production_id uuid NOT NULL REFERENCES productions(id) ON DELETE CASCADE,
  storage_key text NOT NULL UNIQUE,
  filename text NOT NULL,
  mime text NOT NULL,
  declared_size bigint NOT NULL CHECK (declared_size > 0),
  requested_by uuid NOT NULL REFERENCES users(id),
  expires_at timestamptz NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX source_uploads_production_idx ON source_uploads (production_id);

-- +goose Down
DROP TABLE IF EXISTS source_uploads;
