-- +goose Up
-- +goose NO TRANSACTION
ALTER TYPE user_role ADD VALUE IF NOT EXISTS 'participant';

-- +goose Down
-- +goose StatementBegin
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM users WHERE role = 'participant') THEN
    RAISE EXCEPTION 'cannot downgrade while participant or library data exists';
  END IF;
END $$;
-- +goose StatementEnd
-- PostgreSQL enum values are not removed. This down is intentionally a guarded no-op.
