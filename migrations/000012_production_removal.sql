-- +goose Up
-- An admin can take a production out of the participant catalog without
-- losing anything: unpublished_at hides its packages from the catalog, the
-- player, favorites and history until an admin puts it back.
ALTER TABLE productions ADD COLUMN unpublished_at timestamptz;

-- A deleted production's storage objects (productions/{id}/, packages/{id}/,
-- sources/{id}/, cover-uploads/{id}/) are purged by prefix. The row is written
-- in the transaction that deletes the production, so a crash or a storage
-- outage never loses the cleanup; the deletion janitor retries it and keeps
-- it until the grace period for in-flight uploads has passed.
CREATE TABLE production_purges (
  production_id uuid PRIMARY KEY,
  requested_by uuid NOT NULL REFERENCES users(id),
  attempts integer NOT NULL DEFAULT 0,
  last_error text,
  last_attempt_at timestamptz,
  created_at timestamptz NOT NULL DEFAULT now()
);

-- Published packages and their assets stay immutable. The one exception is
-- deleting a whole production: that transaction sets the local setting
-- karaoke.deleting_production to the production id, and only rows of that
-- production may then be deleted. Updates are always rejected.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION reject_published_package_change() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  IF TG_OP = 'DELETE' AND OLD.production_id::text = current_setting('karaoke.deleting_production', true) THEN
    RETURN OLD;
  END IF;
  RAISE EXCEPTION 'published packages and their assets are immutable' USING ERRCODE = 'P0001';
END
$$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION reject_published_package_change() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  RAISE EXCEPTION 'published packages and their assets are immutable' USING ERRCODE = 'P0001';
END
$$;
-- +goose StatementEnd
DROP TABLE IF EXISTS production_purges;
ALTER TABLE productions DROP COLUMN IF EXISTS unpublished_at;
