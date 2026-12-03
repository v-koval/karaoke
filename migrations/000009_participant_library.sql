-- +goose Up
CREATE EXTENSION IF NOT EXISTS pg_trgm;
ALTER TABLE users ADD COLUMN must_change_password boolean NOT NULL DEFAULT false;

CREATE TABLE registration_challenges (
  id uuid PRIMARY KEY,
  challenge_hash bytea NOT NULL UNIQUE CHECK (octet_length(challenge_hash) = 32),
  difficulty smallint NOT NULL CHECK (difficulty BETWEEN 18 AND 24),
  expires_at timestamptz NOT NULL,
  consumed_at timestamptz,
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX registration_challenges_cleanup_idx
  ON registration_challenges (expires_at, consumed_at);

CREATE TABLE favorites (
  user_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  production_id uuid NOT NULL REFERENCES productions(id) ON DELETE CASCADE,
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (user_id, production_id)
);
CREATE INDEX favorites_user_created_idx
  ON favorites (user_id, created_at DESC, production_id);

CREATE TABLE history (
  user_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  production_id uuid NOT NULL REFERENCES productions(id) ON DELETE CASCADE,
  last_opened_at timestamptz NOT NULL,
  PRIMARY KEY (user_id, production_id)
);
CREATE INDEX history_user_opened_idx
  ON history (user_id, last_opened_at DESC, production_id);

CREATE INDEX packages_latest_idx ON packages (production_id, created_at DESC, id DESC);
CREATE INDEX productions_title_trgm_idx ON productions USING gin (lower(title) gin_trgm_ops);
CREATE INDEX productions_artist_trgm_idx ON productions USING gin (lower(artist) gin_trgm_ops);

-- +goose Down
-- +goose StatementBegin
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM users WHERE role = 'participant')
     OR EXISTS (SELECT 1 FROM favorites)
     OR EXISTS (SELECT 1 FROM history) THEN
    RAISE EXCEPTION 'cannot downgrade while participant or library data exists';
  END IF;
END $$;
-- +goose StatementEnd
DROP INDEX productions_artist_trgm_idx;
DROP INDEX productions_title_trgm_idx;
DROP INDEX packages_latest_idx;
DROP TABLE history;
DROP TABLE favorites;
DROP TABLE registration_challenges;
ALTER TABLE users DROP COLUMN must_change_password;
-- Keep pg_trgm: IF NOT EXISTS does not prove this migration created it.
