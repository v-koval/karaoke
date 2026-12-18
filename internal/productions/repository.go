package productions

import (
	"context"
	"errors"
	"log"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Repository is the PostgreSQL persistence for productions, sources, upload
// tickets, ingest jobs and source deletion tasks.
type Repository struct{ pool *pgxpool.Pool }

func NewRepository(pool *pgxpool.Pool) *Repository { return &Repository{pool: pool} }

var errNoRows = errors.New("productions: no rows")

// productionCols ends with the catalog state: unpublished_at and whether any
// package exists (a production with packages and no unpublished_at is in the
// participant catalog).
const productionCols = `id::text, title, artist, language, status::text, created_by::text, source_id::text, created_at, updated_at,
  unpublished_at, EXISTS (SELECT 1 FROM packages pk WHERE pk.production_id = productions.id)`

type rowScanner interface{ Scan(...any) error }

func scanProduction(r rowScanner) (Production, error) {
	var p Production
	err := r.Scan(&p.ID, &p.Title, &p.Artist, &p.Language, &p.Status, &p.CreatedBy, &p.SourceID, &p.CreatedAt, &p.UpdatedAt,
		&p.UnpublishedAt, &p.HasPackages)
	if errors.Is(err, pgx.ErrNoRows) {
		return Production{}, errNoRows
	}
	return p, err
}

var errProductionIDInUse = conflict("production_id_in_use", "This production id is already used by another production")

// Create inserts a production. With a client id it is idempotent: a
// concurrent or repeated insert of the same id finds the committed row
// (ON CONFLICT DO NOTHING waits for it) and returns it only if the same user
// created it with the same metadata; anything else is production_id_in_use,
// which reveals nothing about the existing row.
func (r *Repository) Create(ctx context.Context, createdBy string, in CreateInput) (Production, error) {
	if in.ID == "" {
		return scanProduction(r.pool.QueryRow(ctx, `
INSERT INTO productions (title, artist, language, created_by) VALUES ($1, $2, $3, $4::uuid)
RETURNING `+productionCols, in.Title, in.Artist, in.Language, createdBy))
	}
	// The id of a deleted production stays unusable while its storage purge
	// is pending: the purge owns every key under that id.
	var purging bool
	if err := r.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM production_purges WHERE production_id = $1::uuid)`, in.ID).Scan(&purging); err != nil {
		return Production{}, err
	}
	if purging {
		return Production{}, errPurgeInProgress
	}
	p, err := scanProduction(r.pool.QueryRow(ctx, `
INSERT INTO productions (id, title, artist, language, created_by) VALUES ($1::uuid, $2, $3, $4, $5::uuid)
ON CONFLICT (id) DO NOTHING
RETURNING `+productionCols, in.ID, in.Title, in.Artist, in.Language, createdBy))
	if !errors.Is(err, errNoRows) {
		return p, err
	}
	p, err = scanProduction(r.pool.QueryRow(ctx, `SELECT `+productionCols+` FROM productions WHERE id = $1::uuid`, in.ID))
	if errors.Is(err, errNoRows) {
		return Production{}, errProductionIDInUse
	}
	if err != nil {
		return Production{}, err
	}
	if p.CreatedBy != createdBy || p.Title != in.Title || p.Artist != in.Artist || p.Language != in.Language {
		return Production{}, errProductionIDInUse
	}
	return p, nil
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
	ConsumedAt   *time.Time
	FinalKey     *string
	SHA256       *string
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
	return loadUpload(ctx, r.pool, productionID, key)
}

func loadUpload(ctx context.Context, q querier, productionID, key string) (upload, error) {
	var u upload
	err := q.QueryRow(ctx, `
SELECT id::text, production_id::text, storage_key, filename, mime, declared_size, requested_by::text, expires_at,
       consumed_at, final_key, sha256
FROM source_uploads WHERE production_id = $1::uuid AND storage_key = $2`, productionID, key,
	).Scan(&u.ID, &u.ProductionID, &u.Key, &u.Filename, &u.MIME, &u.DeclaredSize, &u.RequestedBy, &u.ExpiresAt,
		&u.ConsumedAt, &u.FinalKey, &u.SHA256)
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

// latestIngestJob returns the newest ingest job for a production and source
// hash, whatever its status (terminal jobs are history; retry is explicit).
func latestIngestJob(ctx context.Context, q querier, productionID, inputHash string) (Job, error) {
	return scanJob(q.QueryRow(ctx, `
SELECT `+jobCols+` FROM jobs
WHERE production_id = $1::uuid AND revision_id IS NULL AND kind = 'ingest' AND input_hash = $2
ORDER BY created_at DESC, id DESC LIMIT 1`, productionID, inputHash))
}

// ingestParameters are the pipeline job parameters; every later stage copies
// them. language is the production's operator-set language (ru/en), used by
// the worker as the speech-recognition language instead of auto-detection.
func ingestParameters(a attachment, language string) map[string]string {
	return map[string]string{
		"whisper_model": a.WhisperModel, "demucs_model": a.DemucsModel,
		"score_transcriber": a.ScoreTranscriber, "language": language,
	}
}

var (
	errSourceExists   = conflict("source_exists", "Production already has a source; delete it before uploading another")
	errHasPackages    = conflict("has_packages", "Source cannot be deleted while published packages depend on this production")
	errUploadConsumed = conflict("upload_consumed", "This upload was already used and its source is no longer attached; request a new upload")
)

// consumedResult answers a completion for an already-consumed ticket without
// touching storage: the existing job is returned only while the live source is
// exactly the one this ticket attached.
func consumedResult(ctx context.Context, q querier, u upload) (CompleteResult, error) {
	if u.FinalKey == nil || u.SHA256 == nil {
		return CompleteResult{}, errUploadConsumed
	}
	src, err := liveSource(ctx, q, u.ProductionID)
	if errors.Is(err, errNoRows) {
		return CompleteResult{}, errUploadConsumed
	}
	if err != nil {
		return CompleteResult{}, err
	}
	if src.StorageKey != *u.FinalKey || src.SHA256 != *u.SHA256 {
		return CompleteResult{}, errUploadConsumed
	}
	job, err := latestIngestJob(ctx, q, u.ProductionID, src.SHA256)
	if err != nil {
		return CompleteResult{}, err
	}
	return CompleteResult{Job: job, Source: src}, nil
}

// ConsumedResult is the no-rehash fast path for a repeated completion.
func (r *Repository) ConsumedResult(ctx context.Context, u upload) (CompleteResult, error) {
	return consumedResult(ctx, r.pool, u)
}

// attachment is a verified upload ready to become the production's source.
type attachment struct {
	Upload      upload
	FinalKey    string
	SHA256      string
	Size        int64
	RequestedBy string
	// WhisperModel/DemucsModel/ScoreTranscriber are the configured pipeline defaults.
	WhisperModel     string
	DemucsModel      string
	ScoreTranscriber string
	// Copy writes the verified bytes to FinalKey (conditional on the verified
	// ETag). It runs inside the transaction, after the ticket is consumed and
	// any stale deletion task for FinalKey is removed under its row lock.
	Copy func(context.Context) error
}

// CompleteSource attaches a verified upload in one transaction:
//  1. lock the production;
//  2. consume the ticket (UPDATE ... WHERE consumed_at IS NULL); if another
//     request consumed it first, answer from the consumed ticket instead;
//  3. refuse if a different source is attached;
//  4. remove any pending deletion of FinalKey, then copy to FinalKey;
//  5. upsert the source, set the production processing, enqueue ingest (input
//     {"source_key": FinalKey}, never the mutable upload key) through the
//     active-job idempotency index, and record durable cleanup of the mutable
//     upload object.
//
// The returned task (if any) is the upload-object cleanup to run after commit.
func (r *Repository) CompleteSource(ctx context.Context, a attachment) (CompleteResult, *deletionTask, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return CompleteResult{}, nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	u := a.Upload

	var current *string
	var language string
	err = tx.QueryRow(ctx, `SELECT source_id::text, language FROM productions WHERE id = $1::uuid FOR UPDATE`, u.ProductionID).Scan(&current, &language)
	if errors.Is(err, pgx.ErrNoRows) {
		return CompleteResult{}, nil, errNoRows
	}
	if err != nil {
		return CompleteResult{}, nil, err
	}

	tag, err := tx.Exec(ctx, `
UPDATE source_uploads SET consumed_at = now(), final_key = $3, sha256 = $4
WHERE id = $1::uuid AND production_id = $2::uuid AND consumed_at IS NULL`, u.ID, u.ProductionID, a.FinalKey, a.SHA256)
	if err != nil {
		return CompleteResult{}, nil, err
	}
	if tag.RowsAffected() == 0 {
		cur, err := loadUpload(ctx, tx, u.ProductionID, u.Key)
		if err != nil {
			return CompleteResult{}, nil, err
		}
		res, err := consumedResult(ctx, tx, cur)
		if err != nil {
			return CompleteResult{}, nil, err
		}
		return res, nil, tx.Commit(ctx)
	}
	if current != nil {
		return CompleteResult{}, nil, errSourceExists
	}

	if _, err := tx.Exec(ctx, `DELETE FROM deletion_tasks WHERE storage_key = $1`, a.FinalKey); err != nil {
		return CompleteResult{}, nil, err
	}
	if err := a.Copy(ctx); err != nil {
		return CompleteResult{}, nil, err
	}

	src, err := scanSource(tx.QueryRow(ctx, `
INSERT INTO sources (production_id, storage_key, sha256, size_bytes, mime)
VALUES ($1::uuid, $2, $3, $4, $5)
ON CONFLICT (production_id) DO UPDATE SET
  storage_key = EXCLUDED.storage_key, sha256 = EXCLUDED.sha256, size_bytes = EXCLUDED.size_bytes,
  mime = EXCLUDED.mime, media_kind = NULL, duration_ms = NULL, technical = '{}',
  deleted_at = NULL, created_at = now()
WHERE sources.deleted_at IS NOT NULL
RETURNING `+sourceCols, u.ProductionID, a.FinalKey, a.SHA256, a.Size, u.MIME))
	if errors.Is(err, errNoRows) {
		// A live source row exists without being attached; never overwrite it.
		return CompleteResult{}, nil, errSourceExists
	}
	if err != nil {
		return CompleteResult{}, nil, err
	}
	if _, err := tx.Exec(ctx, `UPDATE productions SET source_id = $2::uuid, status = 'processing', updated_at = now() WHERE id = $1::uuid`,
		u.ProductionID, src.ID); err != nil {
		return CompleteResult{}, nil, err
	}
	created := true
	job, err := scanJob(tx.QueryRow(ctx, `
INSERT INTO jobs (production_id, kind, input_hash, input, parameters) VALUES ($1::uuid, 'ingest', $2, $3, $4)
ON CONFLICT DO NOTHING
RETURNING `+jobCols, u.ProductionID, a.SHA256, map[string]string{"source_key": a.FinalKey}, ingestParameters(a, language)))
	if errors.Is(err, errNoRows) {
		created = false
		job, err = scanJob(tx.QueryRow(ctx, `
SELECT `+jobCols+` FROM jobs
WHERE production_id = $1::uuid AND revision_id IS NULL AND kind = 'ingest' AND input_hash = $2 AND status IN ('queued','leased')`,
			u.ProductionID, a.SHA256))
	}
	if err != nil {
		return CompleteResult{}, nil, err
	}
	var task deletionTask
	err = tx.QueryRow(ctx, `
INSERT INTO deletion_tasks (storage_key, requested_by) VALUES ($1, $2::uuid)
ON CONFLICT (storage_key) DO UPDATE SET storage_key = EXCLUDED.storage_key
RETURNING id::text, storage_key`, u.Key, a.RequestedBy).Scan(&task.ID, &task.Key)
	if err != nil {
		return CompleteResult{}, nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return CompleteResult{}, nil, err
	}
	return CompleteResult{Job: job, Source: src, Created: created}, &task, nil
}

// DetachSource, in one transaction: refuses when packages exist; cancels every
// queued/leased job of the production and clears its lease fields (so a stale
// worker lease can never validate); marks the source deleted; clears
// source_id and returns an ingest-stage status to uploaded (a rendering
// production, whose render jobs were just cancelled and which has no
// packages, to needs_editing); and records a
// durable deletion task. The object is deleted only after commit. It reports
// whether a source was detached.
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
	if _, err := tx.Exec(ctx, `
UPDATE jobs SET status = 'cancelled', lease_owner = NULL, lease_token_hash = NULL, lease_expires_at = NULL,
  heartbeat_at = NULL, completed_at = now(), updated_at = now()
WHERE production_id = $1::uuid AND status IN ('queued','leased')`, productionID); err != nil {
		return false, err
	}
	var key string
	if err := tx.QueryRow(ctx, `UPDATE sources SET deleted_at = now() WHERE id = $1::uuid RETURNING storage_key`, *current).Scan(&key); err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, `
UPDATE productions SET source_id = NULL, updated_at = now(),
  status = CASE WHEN status IN ('processing','failed') THEN 'uploaded'::production_status
                WHEN status = 'rendering' THEN 'needs_editing'::production_status ELSE status END
WHERE id = $1::uuid`, productionID); err != nil {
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

const maxDeleteErrLen = 1000

// ProcessDeletion runs one deletion task while holding its row lock, so it is
// serialized with CompleteSource (which removes a task for a key it is about
// to re-create). A task whose key is live again is obsolete and dropped
// without touching storage. On delete failure the attempt and error are kept.
// It reports whether the task is still pending.
func (r *Repository) ProcessDeletion(ctx context.Context, id string, del func(context.Context, string) error) (bool, error) {
	outcome, err := r.processDeletion(ctx, id, del, false)
	return outcome == deletionFailed || outcome == deletionRefused, err
}

type deletionOutcome int

const (
	deletionGone deletionOutcome = iota // no such task (already processed)
	deletionDone
	deletionFailed
	deletionDropped
	deletionRefused
	deletionSkipped
)

const refusedDeletion = "refused: the key is not in a deletable prefix (sources/, cover-uploads/, soundfonts/uploads/)"

// processDeletion is ProcessDeletion's body. With skipLocked a task locked by
// a concurrent request is skipped instead of awaited (background janitor).
// The liveness guard covers every table that names a storage object: a live
// source, any asset (covers, package files) and any stored SoundFont. A key
// outside deletablePrefixes is never deleted: the task keeps an error for an
// operator.
func (r *Repository) processDeletion(ctx context.Context, id string, del func(context.Context, string) error, skipLocked bool) (deletionOutcome, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return deletionGone, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	lock := "FOR UPDATE OF t"
	if skipLocked {
		lock += " SKIP LOCKED"
	}
	var key string
	var live bool
	err = tx.QueryRow(ctx, `
SELECT t.storage_key,
  EXISTS (SELECT 1 FROM sources s WHERE s.storage_key = t.storage_key AND s.deleted_at IS NULL)
  OR EXISTS (SELECT 1 FROM assets a WHERE a.storage_key = t.storage_key)
  OR EXISTS (SELECT 1 FROM soundfonts f WHERE f.storage_key = t.storage_key)
FROM deletion_tasks t WHERE t.id = $1::uuid `+lock, id).Scan(&key, &live)
	if errors.Is(err, pgx.ErrNoRows) {
		if skipLocked {
			// Either processed meanwhile or locked by a request: both are left alone.
			return deletionSkipped, nil
		}
		return deletionGone, nil
	}
	if err != nil {
		return deletionGone, err
	}
	var outcome deletionOutcome
	switch {
	case live:
		outcome = deletionDropped
		_, err = tx.Exec(ctx, `DELETE FROM deletion_tasks WHERE id = $1::uuid`, id)
	case !deletableKey(key):
		outcome = deletionRefused
		log.Printf("productions: deletion task %s refused for key %q", id, key)
		_, err = tx.Exec(ctx, `UPDATE deletion_tasks SET last_error = $2 WHERE id = $1::uuid`, id, refusedDeletion)
	default:
		if derr := del(ctx, key); derr != nil {
			outcome = deletionFailed
			msg := derr.Error()
			if len(msg) > maxDeleteErrLen {
				msg = msg[:maxDeleteErrLen]
			}
			log.Printf("productions: delete object failed (task %s): %v", id, derr)
			_, err = tx.Exec(ctx, `UPDATE deletion_tasks SET attempts = attempts + 1, last_error = $2 WHERE id = $1::uuid`, id, msg)
		} else {
			outcome = deletionDone
			_, err = tx.Exec(ctx, `DELETE FROM deletion_tasks WHERE id = $1::uuid`, id)
		}
	}
	if err != nil {
		return deletionGone, err
	}
	return outcome, tx.Commit(ctx)
}

// deletionCandidates lists up to limit task ids for the janitor: tasks in a
// deletable prefix, least attempted and oldest first, plus tasks outside it
// that have not been refused yet (so they are refused once, not every sweep).
// scope, when non-empty, restricts the keys to those prefixes.
func (r *Repository) deletionCandidates(ctx context.Context, limit int, scope []string) ([]string, error) {
	if scope == nil {
		scope = []string{}
	}
	rows, err := r.pool.Query(ctx, `
SELECT id::text FROM deletion_tasks t
WHERE (cardinality($2::text[]) = 0 OR EXISTS (SELECT 1 FROM unnest($2::text[]) p WHERE starts_with(t.storage_key, p)))
  AND (EXISTS (SELECT 1 FROM unnest($3::text[]) p WHERE starts_with(t.storage_key, p))
       OR t.last_error IS DISTINCT FROM $4)
ORDER BY attempts, created_at, id
LIMIT $1`, limit, scope, deletablePrefixes, refusedDeletion)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// Reprocess enqueues a reprocess ingest job of the live source in one
// transaction holding the production row lock. It refuses a missing source
// (no_source) and an active pipeline or package job (job_active); previews do
// not block. A failed or cancelled production moves to processing so the run
// can finish in needs_editing; other statuses do not change.
func (r *Repository) Reprocess(ctx context.Context, productionID, whisper, demucs, score string, keepLyrics bool) (Job, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return Job{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var status, language string
	err = tx.QueryRow(ctx, `SELECT status::text, language FROM productions WHERE id = $1::uuid FOR UPDATE`, productionID).Scan(&status, &language)
	if errors.Is(err, pgx.ErrNoRows) {
		return Job{}, errNoRows
	}
	if err != nil {
		return Job{}, err
	}
	src, err := liveSource(ctx, tx, productionID)
	if errors.Is(err, errNoRows) {
		return Job{}, errNoLiveSource
	}
	if err != nil {
		return Job{}, err
	}
	var active bool
	if err := tx.QueryRow(ctx, `
SELECT EXISTS (SELECT 1 FROM jobs WHERE production_id = $1::uuid AND status IN ('queued','leased')
  AND kind IN ('ingest','separate','transcribe_lyrics','transcribe_score','render_package'))`, productionID).Scan(&active); err != nil {
		return Job{}, err
	}
	if active {
		return Job{}, errJobActive
	}
	params := ingestParameters(attachment{WhisperModel: whisper, DemucsModel: demucs, ScoreTranscriber: score}, language)
	params["keep_lyrics"] = strconv.FormatBool(keepLyrics)
	params["reprocess"] = "true"
	job, err := scanJob(tx.QueryRow(ctx, `
INSERT INTO jobs (production_id, kind, input_hash, input, parameters) VALUES ($1::uuid, 'ingest', $2, $3, $4)
RETURNING `+jobCols, productionID, src.SHA256, map[string]string{"source_key": src.StorageKey}, params))
	if err != nil {
		var pe *pgconn.PgError
		if errors.As(err, &pe) && pe.Code == "23505" {
			return Job{}, errJobActive
		}
		return Job{}, err
	}
	if status == "failed" || status == "cancelled" {
		if _, err := tx.Exec(ctx, `UPDATE productions SET status = 'processing', last_error = NULL, updated_at = now() WHERE id = $1::uuid`, productionID); err != nil {
			return Job{}, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return Job{}, err
	}
	return job, nil
}

// recognizedLyricsAsset returns the lyrics artifact of the newest succeeded
// transcribe_lyrics job of any reprocess of the live source, provided that job
// kept the edited lyrics. A newer keep_lyrics=false run supersedes older ones
// (the shared working key may have been rewritten), and a job whose output has
// no usable artifact description yields errNoRows.
func (r *Repository) recognizedLyricsAsset(ctx context.Context, productionID string) (key, sha string, size int64, err error) {
	var k, h, n, keep *string
	err = r.pool.QueryRow(ctx, `
SELECT j.output->'lyrics'->>'storage_key', j.output->'lyrics'->>'sha256', j.output->'lyrics'->>'size_bytes', j.parameters->>'keep_lyrics'
FROM jobs j
JOIN productions p ON p.id = j.production_id
JOIN sources s ON s.id = p.source_id AND s.deleted_at IS NULL
WHERE j.production_id = $1::uuid AND j.kind = 'transcribe_lyrics' AND j.status = 'succeeded'
  AND j.parameters->>'reprocess' = 'true'
  AND j.input->>'source_key' = s.storage_key
ORDER BY j.completed_at DESC NULLS LAST, j.created_at DESC, j.id DESC
LIMIT 1`, productionID).Scan(&k, &h, &n, &keep)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", 0, errNoRows
	}
	if err != nil {
		return "", "", 0, err
	}
	if keep == nil || *keep != "true" || k == nil || h == nil || n == nil || len(*n) == 0 || len(*n) > 15 {
		return "", "", 0, errNoRows
	}
	size, perr := strconv.ParseInt(*n, 10, 64)
	if perr != nil || size < 0 || (*n)[0] == '-' || (*n)[0] == '+' {
		return "", "", 0, errNoRows
	}
	return *k, *h, size, nil
}
