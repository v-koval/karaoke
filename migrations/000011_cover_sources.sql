-- +goose Up
-- Where a cover found by background search came from: shown in the editor and,
-- for Openverse pictures, drawn as attribution on the published picture.
CREATE TABLE cover_sources (
    asset_id    uuid PRIMARY KEY REFERENCES assets(id) ON DELETE CASCADE,
    source      text NOT NULL CHECK (source IN ('coverartarchive', 'deezer', 'openverse')),
    title       text NOT NULL,
    credit      text NOT NULL,
    license     text NOT NULL,
    landing_url text NOT NULL,
    created_at  timestamptz NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE IF EXISTS cover_sources;
