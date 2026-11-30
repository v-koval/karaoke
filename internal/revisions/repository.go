package revisions

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"karaoke/internal/auth"
	"karaoke/internal/contracts"
)

var errNoRows = errors.New("revisions: no rows")

type Repository struct{ pool *pgxpool.Pool }

func NewRepository(pool *pgxpool.Pool) *Repository { return &Repository{pool: pool} }

const metaCols = `r.id::text, r.production_id::text, r.number, r.version, r.parent_id::text, r.base_version, r.change_summary,
  r.created_by::text, r.created_at, COALESCE(p.current_revision_id = r.id, false), COALESCE(p.published_revision_id = r.id, false)`

type row interface{ Scan(dst ...any) error }

func scanMeta(r row, rev *Revision, extra ...any) error {
	return r.Scan(append([]any{&rev.ID, &rev.ProductionID, &rev.Number, &rev.Version, &rev.ParentID, &rev.BaseVersion,
		&rev.ChangeSummary, &rev.CreatedBy, &rev.CreatedAt, &rev.Current, &rev.Published}, extra...)...)
}

// get returns a revision with its documents and its production's creator.
func (r *Repository) get(ctx context.Context, id string) (Revision, string, error) {
	var rev Revision
	var owner string
	var score, lyrics, vis, settings []byte
	err := scanMeta(r.pool.QueryRow(ctx, `
SELECT `+metaCols+`, r.score, r.lyrics, r.visualizer, r.settings, p.created_by::text
FROM revisions r JOIN productions p ON p.id = r.production_id WHERE r.id = $1::uuid`, id), &rev, &score, &lyrics, &vis, &settings, &owner)
	if errors.Is(err, pgx.ErrNoRows) {
		return Revision{}, "", errNoRows
	}
	rev.Score, rev.Lyrics, rev.Visualizer, rev.Settings = score, lyrics, vis, settings
	return rev, owner, err
}

// owner returns the production and creator of a revision.
func (r *Repository) owner(ctx context.Context, id string) (productionID, owner string, err error) {
	err = r.pool.QueryRow(ctx, `SELECT p.id::text, p.created_by::text FROM revisions r JOIN productions p ON p.id = r.production_id
WHERE r.id = $1::uuid`, id).Scan(&productionID, &owner)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", errNoRows
	}
	return productionID, owner, err
}

func (r *Repository) productionOwner(ctx context.Context, productionID string) (string, error) {
	var owner string
	err := r.pool.QueryRow(ctx, `SELECT created_by::text FROM productions WHERE id = $1::uuid`, productionID).Scan(&owner)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", errNoRows
	}
	return owner, err
}

func (r *Repository) list(ctx context.Context, productionID string) ([]Revision, error) {
	rows, err := r.pool.Query(ctx, `
SELECT `+metaCols+` FROM revisions r JOIN productions p ON p.id = r.production_id
WHERE r.production_id = $1::uuid ORDER BY r.number`, productionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Revision
	for rows.Next() {
		var rev Revision
		if err := scanMeta(rows, &rev); err != nil {
			return nil, err
		}
		out = append(out, rev)
	}
	return out, rows.Err()
}

// mapWriteError turns a PostgreSQL numeric overflow (SQLSTATE 22003, a
// number jsonb cannot store) into a 422 validation error. The contract
// validator rejects out-of-range numbers first; this is only a backstop so
// such a write is never a 500. Other errors pass through unchanged.
func mapWriteError(err error) error {
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == "22003" {
		return &Error{Kind: KindInvalid, Code: "validation_failed", Message: "The revision is invalid",
			Fields: []contracts.FieldError{{Document: "request", Path: "$", Message: "number is out of range"}}}
	}
	return err
}

// createChild inserts a child of parentID in one transaction that locks the
// production row (the same lock the draft-revision completion takes), so
// saves and automatic drafts of a production are serialized:
//   - the actor must still be allowed to see the production (else not found);
//   - the parent must be the production's current revision, else 409
//     stale_revision;
//   - its version must equal base, else 409 version_conflict;
//   - the child gets max(number)+1, max(version)+1, base_version = base,
//     the parent's settings, and becomes current_revision_id;
//   - a published production returns to needs_editing (published_revision_id
//     and its packages are untouched); every other status is kept, so an
//     active render (whose job input is an immutable revision) is unaffected.
//
// The unique (production_id, number|version) constraints are only a backstop:
// a violation is reported as a 409 conflict too.
func (r *Repository) createChild(ctx context.Context, parentID string, base int64, docs contracts.Documents, summary string, actor auth.User) (Revision, error) {
	actorID := actor.ID
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return Revision{}, err
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	var productionID string
	if err := tx.QueryRow(ctx, `SELECT production_id::text FROM revisions WHERE id = $1::uuid`, parentID).Scan(&productionID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Revision{}, errNoRows
		}
		return Revision{}, err
	}
	var current *string
	var owner string
	if err := tx.QueryRow(ctx, `SELECT current_revision_id::text, created_by::text FROM productions WHERE id = $1::uuid FOR UPDATE`, productionID).
		Scan(&current, &owner); err != nil {
		return Revision{}, err
	}
	// Ownership is re-checked under the lock, so a change after the
	// preflight still answers not found.
	if !canAccess(actor, owner) {
		return Revision{}, errNoRows
	}
	var currentVersion int64
	if current != nil {
		if err := tx.QueryRow(ctx, `SELECT version FROM revisions WHERE id = $1::uuid`, *current).Scan(&currentVersion); err != nil {
			return Revision{}, err
		}
	}
	if current == nil || *current != parentID {
		e := &Error{Kind: KindConflict, Code: "stale_revision", CurrentVersion: currentVersion,
			Message: "This revision is no longer the current revision; reload the current revision and edit it"}
		if current != nil {
			e.CurrentRevisionID = *current
		}
		return Revision{}, e
	}
	if currentVersion != base {
		return Revision{}, &Error{Kind: KindConflict, Code: "version_conflict", CurrentRevisionID: parentID, CurrentVersion: currentVersion,
			Message: fmt.Sprintf("base_version %d does not match the current version %d", base, currentVersion)}
	}
	var rev Revision
	var score, lyrics, vis, settings []byte
	err = tx.QueryRow(ctx, `
INSERT INTO revisions (
  production_id, parent_id, number, version, base_version,
  score, lyrics, visualizer, settings, change_summary, created_by, source_sha256
)
SELECT $1::uuid, p.id, m.number + 1, m.version + 1, $3,
       $4::jsonb, $5::jsonb, $6::jsonb, p.settings, $7, $8::uuid, p.source_sha256
FROM revisions p,
  (SELECT max(number) AS number, max(version) AS version
   FROM revisions WHERE production_id = $1::uuid) m
WHERE p.id = $2::uuid
RETURNING id::text, number, version, score, lyrics, visualizer, settings, created_at`,
		productionID, parentID, base, string(docs.Score), string(docs.Lyrics), string(docs.Visualizer), summary, actorID).
		Scan(&rev.ID, &rev.Number, &rev.Version, &score, &lyrics, &vis, &settings, &rev.CreatedAt)
	if err != nil {
		var pe *pgconn.PgError
		if errors.As(err, &pe) && pe.Code == "23505" {
			return Revision{}, &Error{Kind: KindConflict, Code: "version_conflict", CurrentRevisionID: parentID, CurrentVersion: currentVersion,
				Message: "Another save created this version first; reload the current revision"}
		}
		return Revision{}, mapWriteError(err)
	}
	var published bool
	if err := tx.QueryRow(ctx, `
UPDATE productions SET current_revision_id = $2::uuid,
  status = CASE WHEN status = 'published' THEN 'needs_editing'::production_status ELSE status END,
  updated_at = now()
WHERE id = $1::uuid RETURNING published_revision_id IS NOT DISTINCT FROM $2::uuid`, productionID, rev.ID).Scan(&published); err != nil {
		return Revision{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Revision{}, err
	}
	parent, b := parentID, base
	rev.ProductionID, rev.ParentID, rev.BaseVersion = productionID, &parent, &b
	rev.ChangeSummary, rev.CreatedBy, rev.Current, rev.Published = summary, actorID, true, published
	rev.Score, rev.Lyrics, rev.Visualizer, rev.Settings = score, lyrics, vis, settings
	return rev, nil
}
