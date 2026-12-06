-- +goose Up
CREATE TABLE catalog_traversals (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  user_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  filter_fingerprint text NOT NULL CHECK (filter_fingerprint ~ '^[0-9a-f]{64}$'),
  items jsonb NOT NULL CHECK (jsonb_typeof(items) = 'array'),
  created_at timestamptz NOT NULL DEFAULT now(),
  expires_at timestamptz NOT NULL
);
CREATE INDEX catalog_traversals_lookup_idx ON catalog_traversals (user_id, id);
CREATE INDEX catalog_traversals_expiry_idx ON catalog_traversals (expires_at);

-- +goose Down
DROP TABLE catalog_traversals;
