package productions

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Repository is the PostgreSQL persistence for productions, sources, upload
// tickets, ingest jobs and source deletion tasks.
type Repository struct{ pool *pgxpool.Pool }

func NewRepository(pool *pgxpool.Pool) *Repository { return &Repository{pool: pool} }

var errNoRows = errors.New("productions: no rows")

const productionCols = `id::text, title, artist, language, status::text, created_by::text, source_id::text, created_at, updated_at`

type rowScanner interface{ Scan(...any) error }

func scanProduction(r rowScanner) (Production, error) {
	var p Production
	err := r.Scan(&p.ID, &p.Title, &p.Artist, &p.Language, &p.Status, &p.CreatedBy, &p.SourceID, &p.CreatedAt, &p.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Production{}, errNoRows
	}
	return p, err
}

func (r *Repository) Create(ctx context.Context, createdBy string, in CreateInput) (Production, error) {
	return scanProduction(r.pool.QueryRow(ctx, `
INSERT INTO productions (title, artist, language, created_by) VALUES ($1, $2, $3, $4::uuid)
RETURNING `+productionCols, in.Title, in.Artist, in.Language, createdBy))
}

// List returns productions newest first; a non-empty createdBy filters to that creator.
func (r *Repository) List(ctx context.Context, createdBy string) ([]Production, error) {
	rows, err := r.pool.Query(ctx, `
SELECT `+productionCols+` FROM productions
WHERE $1 = '' OR created_by = NULLIF($1, '')::uuid
ORDER BY created_at DESC, id`, createdBy)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Production{}
	for rows.Next() {
		p, err := scanProduction(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (r *Repository) Get(ctx context.Context, id string) (Production, error) {
	return scanProduction(r.pool.QueryRow(ctx, `SELECT `+productionCols+` FROM productions WHERE id = $1::uuid`, id))
}

func (r *Repository) Update(ctx context.Context, id string, in UpdateInput) (Production, error) {
	return scanProduction(r.pool.QueryRow(ctx, `
UPDATE productions SET
  title = COALESCE($2, title),
  artist = COALESCE($3, artist),
  language = COALESCE($4, language),
  updated_at = now()
WHERE id = $1::uuid
RETURNING `+productionCols, id, in.Title, in.Artist, in.Language))
}

type upload struct {
	ID           string
	ProductionID string
	Key          string
	Filename     string
	MIME         string
	DeclaredSize int64
	RequestedBy  string
	ExpiresAt    time.Time
}

func (r *Repository) CreateUpload(ctx context.Context, u upload) error {
	_, err := r.pool.Exec(ctx, `
INSERT INTO source_uploads (id, production_id, storage_key, filename, mime, declared_size, requested_by, expires_at)
VALUES ($1::uuid, $2::uuid, $3, $4, $5, $6, $7::uuid, $8)`,
		u.ID, u.ProductionID, u.Key, u.Filename, u.MIME, u.DeclaredSize, u.RequestedBy, u.ExpiresAt)
	return err
}

// Upload finds the ticket issued for exactly this production and key.
func (r *Repository) Upload(ctx context.Context, productionID, key string) (upload, error) {
	var u upload
	err := r.pool.QueryRow(ctx, `
SELECT id::text, production_id::text, storage_key, filename, mime, declared_size, requested_by::text, expires_at
FROM source_uploads WHERE production_id = $1::uuid AND storage_key = $2`, productionID, key,
	).Scan(&u.ID, &u.ProductionID, &u.Key, &u.Filename, &u.MIME, &u.DeclaredSize, &u.RequestedBy, &u.ExpiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return upload{}, errNoRows
	}
	return u, err
}

const sourceCols = `id::text, production_id::text, storage_key, sha256, size_bytes, mime, created_at`

func scanSource(r rowScanner) (Source, error) {
	var s Source
	err := r.Scan(&s.ID, &s.ProductionID, &s.StorageKey, &s.SHA256, &s.SizeBytes, &s.MIME, &s.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Source{}, errNoRows
	}
	return s, err
}

type querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// LiveSource returns the production's current, non-deleted source.
func (r *Repository) LiveSource(ctx context.Context, productionID string) (Source, error) {
	return liveSource(ctx, r.pool, productionID)
}

func liveSource(ctx context.Context, q querier, productionID string) (Source, error) {
	return scanSource(q.QueryRow(ctx, `
SELECT `+sourceCols+` FROM sources s
WHERE s.production_id = $1::uuid AND s.deleted_at IS NULL
  AND s.id = (SELECT source_id FROM productions WHERE id = $1::uuid)`, productionID))
}

const jobCols = `id::text, production_id::text, kind::text, status::text, input_hash, parameters, created_at`

func scanJob(r rowScanner) (Job, error) {
	var j Job
	err := r.Scan(&j.ID, &j.ProductionID, &j.Kind, &j.Status, &j.InputHash, &j.Parameters, &j.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Job{}, errNoRows
	}
	return j, err
}

// IngestJob returns the ingest job for a production and source hash, whatever its status.
func (r *Repository) IngestJob(ctx context.Context, productionID, inputHash string) (Job, error) {
	return ingestJob(ctx, r.pool, productionID, inputHash)
}

func ingestJob(ctx context.Context, q querier, productionID, inputHash string) (Job, error) {
	return scanJob(q.QueryRow(ctx, `
SELECT `+jobCols+` FROM jobs
WHERE production_id = $1::uuid AND revision_id IS NULL AND kind = 'ingest' AND input_hash = $2`, productionID, inputHash))
}

var ingestParameters = map[string]string{"whisper_model": "small", "demucs_model": "htdemucs"}

// CompleteSource atomically records the verified source, attaches it to the
// production (status processing), consumes the upload ticket and enqueues the
// ingest job. The jobs idempotency index makes the enqueue at-most-once.
// If the production already has this source the existing job is returned; a
// different live source yields a source_exists conflict.
func (r *Repository) CompleteSource(ctx context.Context, u upload, sha string, size int64) (CompleteResult, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return CompleteResult{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var current *string
	err = tx.QueryRow(ctx, `SELECT source_id::text FROM productions WHERE id = $1::uuid FOR UPDATE`, u.ProductionID).Scan(&current)
	if errors.Is(err, pgx.ErrNoRows) {
		return CompleteResult{}, errNoRows
	}
	if err != nil {
		return CompleteResult{}, err
	}
	if current != nil {
		src, err := liveSource(ctx, tx, u.ProductionID)
		if err != nil {
			return CompleteResult{}, err
		}
		if src.StorageKey != u.Key || src.SHA256 != sha {
			return CompleteResult{}, errSourceExists
		}
		job, err := ingestJob(ctx, tx, u.ProductionID, src.SHA256)
		if err != nil {
			return CompleteResult{}, err
		}
		return CompleteResult{Job: job, Source: src}, tx.Commit(ctx)
	}

	src, err := scanSource(tx.QueryRow(ctx, `
INSERT INTO sources (production_id, storage_key, sha256, size_bytes, mime)
VALUES ($1::uuid, $2, $3, $4, $5)
ON CONFLICT (production_id) DO UPDATE SET
  storage_key = EXCLUDED.storage_key, sha256 = EXCLUDED.sha256, size_bytes = EXCLUDED.size_bytes,
  mime = EXCLUDED.mime, media_kind = NULL, duration_ms = NULL, technical = '{}',
  deleted_at = NULL, created_at = now()
WHERE sources.deleted_at IS NOT NULL
RETURNING `+sourceCols, u.ProductionID, u.Key, sha, size, u.MIME))
	if errors.Is(err, errNoRows) {
		// A live source row exists without being attached; never overwrite it.
		return CompleteResult{}, errSourceExists
	}
	if err != nil {
		return CompleteResult{}, err
	}
	if _, err := tx.Exec(ctx, `UPDATE productions SET source_id = $2::uuid, status = 'processing', updated_at = now() WHERE id = $1::uuid`,
		u.ProductionID, src.ID); err != nil {
		return CompleteResult{}, err
	}
	created := true
	job, err := scanJob(tx.QueryRow(ctx, `
INSERT INTO jobs (production_id, kind, input_hash, parameters) VALUES ($1::uuid, 'ingest', $2, $3)
ON CONFLICT DO NOTHING
RETURNING `+jobCols, u.ProductionID, sha, ingestParameters))
	if errors.Is(err, errNoRows) {
		created = false
		job, err = ingestJob(ctx, tx, u.ProductionID, sha)
	}
	if err != nil {
		return CompleteResult{}, err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM source_uploads WHERE id = $1::uuid`, u.ID); err != nil {
		return CompleteResult{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return CompleteResult{}, err
	}
	return CompleteResult{Job: job, Source: src, Created: created}, nil
}

var (
	errSourceExists = conflict("source_exists", "Production already has a source; delete it before uploading another")
	errHasPackages  = conflict("has_packages", "Source cannot be deleted while published packages depend on this production")
)

// DetachSource marks the live source deleted, clears the production's
// source_id and records a durable deletion task, all in one transaction, so the
// object is never deleted before its cleanup is recorded. It reports whether a
// source was detached.
func (r *Repository) DetachSource(ctx context.Context, productionID, requestedBy string) (bool, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var current *string
	err = tx.QueryRow(ctx, `SELECT source_id::text FROM productions WHERE id = $1::uuid FOR UPDATE`, productionID).Scan(&current)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, errNoRows
	}
	if err != nil {
		return false, err
	}
	if current == nil {
		return false, tx.Commit(ctx)
	}
	var hasPackages bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM packages WHERE production_id = $1::uuid)`, productionID).Scan(&hasPackages); err != nil {
		return false, err
	}
	if hasPackages {
		return false, errHasPackages
	}
	var key string
	if err := tx.QueryRow(ctx, `UPDATE sources SET deleted_at = now() WHERE id = $1::uuid RETURNING storage_key`, *current).Scan(&key); err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, `UPDATE productions SET source_id = NULL, updated_at = now() WHERE id = $1::uuid`, productionID); err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO deletion_tasks (storage_key, requested_by) VALUES ($1, $2::uuid) ON CONFLICT (storage_key) DO NOTHING`,
		key, requestedBy); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}

type deletionTask struct {
	ID  string
	Key string
}

// PendingDeletions lists outstanding deletion tasks whose key starts with prefix.
func (r *Repository) PendingDeletions(ctx context.Context, prefix string) ([]deletionTask, error) {
	rows, err := r.pool.Query(ctx, `SELECT id::text, storage_key FROM deletion_tasks WHERE starts_with(storage_key, $1) ORDER BY created_at, id`, prefix)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []deletionTask
	for rows.Next() {
		var d deletionTask
		if err := rows.Scan(&d.ID, &d.Key); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (r *Repository) FinishDeletion(ctx context.Context, id string) error {
	_, err := r.pool.Exec(ctx, `DELETE FROM deletion_tasks WHERE id = $1::uuid`, id)
	return err
}

func (r *Repository) FailDeletion(ctx context.Context, id, msg string) error {
	_, err := r.pool.Exec(ctx, `UPDATE deletion_tasks SET attempts = attempts + 1, last_error = $2 WHERE id = $1::uuid`, id, msg)
	return err
}
