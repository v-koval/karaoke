-- +goose Up
CREATE EXTENSION IF NOT EXISTS pgcrypto;
CREATE TYPE production_status AS ENUM
  ('uploaded','processing','needs_editing','rendering','published','failed','cancelled');
CREATE TYPE job_status AS ENUM ('queued','leased','succeeded','failed','cancelled');
CREATE TYPE job_kind AS ENUM
  ('ingest','separate','transcribe_lyrics','transcribe_score','render_preview','render_package');
CREATE TYPE user_role AS ENUM ('admin','editor');

CREATE TABLE users (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  email text NOT NULL,
  password_hash text NOT NULL,
  role user_role NOT NULL,
  active boolean NOT NULL DEFAULT true,
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX users_email_unique ON users (lower(email));

CREATE TABLE sessions (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  user_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  token_hash bytea NOT NULL UNIQUE CHECK (octet_length(token_hash) = 32),
  csrf_hash bytea NOT NULL CHECK (octet_length(csrf_hash) = 32),
  expires_at timestamptz NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE productions (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  title text NOT NULL CHECK (length(trim(title)) > 0),
  artist text NOT NULL DEFAULT '',
  language text NOT NULL CHECK (language IN ('ru','en')),
  status production_status NOT NULL DEFAULT 'uploaded',
  created_by uuid NOT NULL REFERENCES users(id),
  current_revision_id uuid,
  published_revision_id uuid,
  source_id uuid,
  duration_ms bigint CHECK (duration_ms > 0),
  last_error jsonb,
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE sources (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  production_id uuid NOT NULL UNIQUE REFERENCES productions(id) ON DELETE CASCADE,
  storage_key text NOT NULL UNIQUE,
  sha256 text NOT NULL CHECK (sha256 ~ '^[0-9a-f]{64}$'),
  size_bytes bigint NOT NULL CHECK (size_bytes > 0),
  mime text NOT NULL,
  media_kind text CHECK (media_kind IN ('audio','video')),
  duration_ms bigint CHECK (duration_ms > 0),
  technical jsonb NOT NULL DEFAULT '{}',
  deleted_at timestamptz,
  created_at timestamptz NOT NULL DEFAULT now()
);
ALTER TABLE productions ADD CONSTRAINT productions_source_fk
  FOREIGN KEY (source_id) REFERENCES sources(id);

CREATE TABLE soundfonts (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  name text NOT NULL,
  version text NOT NULL,
  license_text text NOT NULL,
  storage_key text NOT NULL UNIQUE,
  sha256 text NOT NULL UNIQUE CHECK (sha256 ~ '^[0-9a-f]{64}$'),
  created_by uuid NOT NULL REFERENCES users(id),
  created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE revisions (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  production_id uuid NOT NULL REFERENCES productions(id) ON DELETE CASCADE,
  parent_id uuid REFERENCES revisions(id),
  number bigint NOT NULL,
  version bigint NOT NULL,
  base_version bigint,
  score jsonb NOT NULL,
  lyrics jsonb NOT NULL,
  visualizer jsonb NOT NULL,
  settings jsonb NOT NULL DEFAULT '{}',
  change_summary text NOT NULL DEFAULT '',
  created_by uuid NOT NULL REFERENCES users(id),
  created_at timestamptz NOT NULL DEFAULT now(),
  UNIQUE (production_id, number),
  UNIQUE (production_id, version)
);
ALTER TABLE productions ADD CONSTRAINT productions_current_revision_fk
  FOREIGN KEY (current_revision_id) REFERENCES revisions(id);
ALTER TABLE productions ADD CONSTRAINT productions_published_revision_fk
  FOREIGN KEY (published_revision_id) REFERENCES revisions(id);

CREATE TABLE jobs (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  production_id uuid NOT NULL REFERENCES productions(id) ON DELETE CASCADE,
  revision_id uuid REFERENCES revisions(id),
  kind job_kind NOT NULL,
  status job_status NOT NULL DEFAULT 'queued',
  input_hash text NOT NULL,
  parameters jsonb NOT NULL DEFAULT '{}',
  progress integer NOT NULL DEFAULT 0 CHECK (progress BETWEEN 0 AND 100),
  attempts integer NOT NULL DEFAULT 0,
  max_attempts integer NOT NULL DEFAULT 3 CHECK (max_attempts = 3),
  available_at timestamptz NOT NULL DEFAULT now(),
  lease_owner text,
  lease_token_hash bytea,
  lease_expires_at timestamptz,
  heartbeat_at timestamptz,
  warnings jsonb NOT NULL DEFAULT '[]',
  error jsonb,
  output jsonb,
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now(),
  completed_at timestamptz
);
CREATE UNIQUE INDEX jobs_idempotency_idx
  ON jobs (production_id, COALESCE(revision_id, '00000000-0000-0000-0000-000000000000'::uuid), kind, input_hash);
CREATE INDEX jobs_claim_idx ON jobs (status, available_at, created_at) WHERE status = 'queued';

CREATE TABLE assets (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  production_id uuid NOT NULL REFERENCES productions(id) ON DELETE CASCADE,
  revision_id uuid REFERENCES revisions(id),
  kind text NOT NULL,
  storage_key text NOT NULL UNIQUE,
  mime text NOT NULL,
  size_bytes bigint NOT NULL CHECK (size_bytes >= 0),
  sha256 text NOT NULL CHECK (sha256 ~ '^[0-9a-f]{64}$'),
  created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE packages (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  production_id uuid NOT NULL REFERENCES productions(id),
  revision_id uuid NOT NULL REFERENCES revisions(id),
  version bigint NOT NULL,
  render_config_hash text NOT NULL CHECK (render_config_hash ~ '^[0-9a-f]{64}$'),
  manifest_asset_id uuid NOT NULL REFERENCES assets(id),
  created_by uuid NOT NULL REFERENCES users(id),
  created_at timestamptz NOT NULL DEFAULT now(),
  UNIQUE (production_id, version)
);
CREATE UNIQUE INDEX packages_revision_config_idx ON packages (revision_id, render_config_hash);

CREATE TABLE deletion_tasks (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  storage_key text NOT NULL UNIQUE,
  requested_by uuid NOT NULL REFERENCES users(id),
  attempts integer NOT NULL DEFAULT 0,
  last_error text,
  created_at timestamptz NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE IF EXISTS deletion_tasks;
DROP TABLE IF EXISTS packages;
DROP TABLE IF EXISTS assets;
DROP TABLE IF EXISTS jobs;
ALTER TABLE productions DROP CONSTRAINT IF EXISTS productions_current_revision_fk;
ALTER TABLE productions DROP CONSTRAINT IF EXISTS productions_published_revision_fk;
ALTER TABLE productions DROP CONSTRAINT IF EXISTS productions_source_fk;
DROP TABLE IF EXISTS revisions;
DROP TABLE IF EXISTS soundfonts;
DROP TABLE IF EXISTS sources;
DROP TABLE IF EXISTS productions;
DROP TABLE IF EXISTS sessions;
DROP TABLE IF EXISTS users;
DROP TYPE IF EXISTS user_role;
DROP TYPE IF EXISTS job_kind;
DROP TYPE IF EXISTS job_status;
DROP TYPE IF EXISTS production_status;
