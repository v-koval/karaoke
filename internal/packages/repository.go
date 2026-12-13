package packages

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"karaoke/internal/jobs"
)

// Repository is the PostgreSQL persistence of SoundFonts, render requests and
// published packages. Transactions that touch a production and its jobs lock
// the production row first (the jobs package lock order).
type Repository struct{ pool *pgxpool.Pool }

func NewRepository(pool *pgxpool.Pool) *Repository { return &Repository{pool: pool} }

var errNoRows = errors.New("packages: no rows")

type rowScanner interface{ Scan(...any) error }

// ---- SoundFonts ----

const soundFontCols = `id::text, name, version, license_text, sha256, size_bytes, created_by::text, created_at, storage_key`

func scanSoundFont(r rowScanner) (SoundFont, error) {
	var s SoundFont
	err := r.Scan(&s.ID, &s.Name, &s.Version, &s.LicenseText, &s.SHA256, &s.SizeBytes, &s.CreatedBy, &s.CreatedAt, &s.storageKey)
	if errors.Is(err, pgx.ErrNoRows) {
		return SoundFont{}, errNoRows
	}
	return s, err
}

func (r *Repository) listSoundFonts(ctx context.Context) ([]SoundFont, error) {
	rows, err := r.pool.Query(ctx, `SELECT `+soundFontCols+` FROM soundfonts ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SoundFont{}
	for rows.Next() {
		s, err := scanSoundFont(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func (r *Repository) soundFont(ctx context.Context, id string) (SoundFont, error) {
	return scanSoundFont(r.pool.QueryRow(ctx, `SELECT `+soundFontCols+` FROM soundfonts WHERE id = $1::uuid`, id))
}

type sfUpload struct {
	ID, Key, Filename, Name, Version, License, MIME, RequestedBy string
	DeclaredSize                                                 int64
	ExpiresAt                                                    time.Time
	ConsumedAt                                                   *time.Time
	SHA256, SoundFontID                                          *string
}

func (r *Repository) createSoundFontUpload(ctx context.Context, u sfUpload) error {
	_, err := r.pool.Exec(ctx, `
INSERT INTO soundfont_uploads (id, storage_key, filename, name, version, license_text, mime, declared_size, requested_by, expires_at)
VALUES ($1::uuid, $2, $3, $4, $5, $6, $7, $8, $9::uuid, $10)`,
		u.ID, u.Key, u.Filename, u.Name, u.Version, u.License, u.MIME, u.DeclaredSize, u.RequestedBy, u.ExpiresAt)
	return err
}

const sfUploadCols = `id::text, storage_key, filename, name, version, license_text, mime, requested_by::text, declared_size, expires_at,
consumed_at, sha256, soundfont_id::text`

func scanUpload(r rowScanner) (sfUpload, error) {
	var u sfUpload
	err := r.Scan(&u.ID, &u.Key, &u.Filename, &u.Name, &u.Version, &u.License, &u.MIME, &u.RequestedBy, &u.DeclaredSize, &u.ExpiresAt,
		&u.ConsumedAt, &u.SHA256, &u.SoundFontID)
	if errors.Is(err, pgx.ErrNoRows) {
		return sfUpload{}, errNoRows
	}
	return u, err
}

func (r *Repository) soundFontUpload(ctx context.Context, key string) (sfUpload, error) {
	return scanUpload(r.pool.QueryRow(ctx, `SELECT `+sfUploadCols+` FROM soundfont_uploads WHERE storage_key = $1`, key))
}

// sfOutcome is the result of completing a SoundFont upload ticket.
type sfOutcome struct {
	SoundFont   SoundFont
	Created     bool
	DuplicateOf string
	// CleanupTask is the deletion task of the mutable upload object, run after commit.
	CleanupTask string
}

// completeSoundFont consumes the ticket in one transaction, serialized per
// ticket (row lock) and per content hash (advisory lock):
//   - an already consumed ticket answers its recorded outcome;
//   - a hash that is already stored consumes the ticket without a SoundFont
//     (DuplicateOf names the existing one);
//   - otherwise copy (the conditional server-side copy to the immutable key)
//     runs inside the transaction before the SoundFont row is inserted.
//
// The mutable upload object gets a durable deletion task either way.
func (r *Repository) completeSoundFont(ctx context.Context, ticketID, sha string, size int64, newID, finalKey string,
	copy func(context.Context) error) (sfOutcome, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return sfOutcome{}, err
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	u, err := scanUpload(tx.QueryRow(ctx, `SELECT `+sfUploadCols+` FROM soundfont_uploads WHERE id = $1::uuid FOR UPDATE`, ticketID))
	if err != nil {
		return sfOutcome{}, err
	}
	if u.ConsumedAt != nil {
		out, err := consumedOutcome(ctx, tx, u)
		if err != nil {
			return sfOutcome{}, err
		}
		return out, tx.Commit(ctx)
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 7114))`, sha); err != nil {
		return sfOutcome{}, err
	}
	var out sfOutcome
	var existing string
	err = tx.QueryRow(ctx, `SELECT id::text FROM soundfonts WHERE sha256 = $1`, sha).Scan(&existing)
	switch {
	case err == nil:
		out.DuplicateOf = existing
		if _, err := tx.Exec(ctx, `UPDATE soundfont_uploads SET consumed_at = now(), sha256 = $2 WHERE id = $1::uuid`, u.ID, sha); err != nil {
			return sfOutcome{}, err
		}
	case errors.Is(err, pgx.ErrNoRows):
		if err := copy(ctx); err != nil {
			return sfOutcome{}, err
		}
		out.SoundFont, err = scanSoundFont(tx.QueryRow(ctx, `
INSERT INTO soundfonts (id, name, version, license_text, storage_key, sha256, size_bytes, created_by)
VALUES ($1::uuid, $2, $3, $4, $5, $6, $7, $8::uuid) RETURNING `+soundFontCols,
			newID, u.Name, u.Version, u.License, finalKey, sha, size, u.RequestedBy))
		if err != nil {
			return sfOutcome{}, err
		}
		out.Created = true
		if _, err := tx.Exec(ctx, `UPDATE soundfont_uploads SET consumed_at = now(), sha256 = $2, soundfont_id = $3::uuid WHERE id = $1::uuid`,
			u.ID, sha, newID); err != nil {
			return sfOutcome{}, err
		}
	default:
		return sfOutcome{}, err
	}
	if err := tx.QueryRow(ctx, `
INSERT INTO deletion_tasks (storage_key, requested_by) VALUES ($1, $2::uuid)
ON CONFLICT (storage_key) DO UPDATE SET storage_key = EXCLUDED.storage_key RETURNING id::text`, u.Key, u.RequestedBy).Scan(&out.CleanupTask); err != nil {
		return sfOutcome{}, err
	}
	return out, tx.Commit(ctx)
}

func consumedOutcome(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, u sfUpload) (sfOutcome, error) {
	if u.SoundFontID != nil {
		sf, err := scanSoundFont(q.QueryRow(ctx, `SELECT `+soundFontCols+` FROM soundfonts WHERE id = $1::uuid`, *u.SoundFontID))
		return sfOutcome{SoundFont: sf}, err
	}
	var existing string
	if u.SHA256 != nil {
		_ = q.QueryRow(ctx, `SELECT id::text FROM soundfonts WHERE sha256 = $1`, *u.SHA256).Scan(&existing)
	}
	return sfOutcome{DuplicateOf: existing}, nil
}

func (r *Repository) consumedOutcome(ctx context.Context, u sfUpload) (sfOutcome, error) {
	return consumedOutcome(ctx, r.pool, u)
}

// runDeletion deletes the task's object and then the task; a failed delete
// keeps the task with its error for a later attempt.
func (r *Repository) runDeletion(ctx context.Context, taskID string, del func(context.Context, string) error) error {
	var key string
	if err := r.pool.QueryRow(ctx, `SELECT storage_key FROM deletion_tasks WHERE id = $1::uuid`, taskID).Scan(&key); err != nil {
		return err
	}
	if derr := del(ctx, key); derr != nil {
		msg := derr.Error()
		if len(msg) > 1000 {
			msg = msg[:1000]
		}
		_, err := r.pool.Exec(ctx, `UPDATE deletion_tasks SET attempts = attempts + 1, last_error = $2 WHERE id = $1::uuid`, taskID, msg)
		if err != nil {
			return err
		}
		return derr
	}
	_, err := r.pool.Exec(ctx, `DELETE FROM deletion_tasks WHERE id = $1::uuid`, taskID)
	return err
}

// ---- revisions and render requests ----

// revisionInfo is a revision with its production's ownership and metadata.
type revisionInfo struct {
	ID, ProductionID, Owner string
	Score                   json.RawMessage
}

func (r *Repository) revision(ctx context.Context, id string) (revisionInfo, error) {
	var ri revisionInfo
	var score []byte
	err := r.pool.QueryRow(ctx, `
SELECT r.id::text, r.production_id::text, p.created_by::text, r.score
FROM revisions r JOIN productions p ON p.id = r.production_id WHERE r.id = $1::uuid`, id).Scan(&ri.ID, &ri.ProductionID, &ri.Owner, &score)
	if errors.Is(err, pgx.ErrNoRows) {
		return revisionInfo{}, errNoRows
	}
	ri.Score = score
	return ri, err
}

func (r *Repository) productionOwner(ctx context.Context, id string) (string, error) {
	var owner string
	err := r.pool.QueryRow(ctx, `SELECT created_by::text FROM productions WHERE id = $1::uuid`, id).Scan(&owner)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", errNoRows
	}
	return owner, err
}

const jobRefCols = `id::text, production_id::text, COALESCE(revision_id::text, ''), kind::text, status::text, input_hash, created_at`

func scanJobRef(r rowScanner) (JobRef, error) {
	var j JobRef
	err := r.Scan(&j.ID, &j.ProductionID, &j.RevisionID, &j.Kind, &j.Status, &j.InputHash, &j.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return JobRef{}, errNoRows
	}
	return j, err
}

// enqueue inserts a render job (id chosen by the caller) unless an identical
// one (production, revision, kind, input hash) is active, which is returned.
func enqueue(ctx context.Context, tx pgx.Tx, id, productionID, revisionID, kind, hash string, input []byte) (JobRef, bool, error) {
	j, err := scanJobRef(tx.QueryRow(ctx, `
INSERT INTO jobs (id, production_id, revision_id, kind, input_hash, input) VALUES ($1::uuid, $2::uuid, $3::uuid, $4::job_kind, $5, $6)
ON CONFLICT DO NOTHING RETURNING `+jobRefCols, id, productionID, revisionID, kind, hash, input))
	if err == nil {
		return j, true, nil
	}
	if !errors.Is(err, errNoRows) {
		return JobRef{}, false, err
	}
	j, err = scanJobRef(tx.QueryRow(ctx, `SELECT `+jobRefCols+` FROM jobs
WHERE production_id = $1::uuid AND revision_id = $2::uuid AND kind = $3::job_kind AND input_hash = $4 AND status IN ('queued','leased')`,
		productionID, revisionID, kind, hash))
	return j, false, err
}

type separationResolver func() (separationSnapshot, error)
type previewPlan func(resolve separationResolver) (hash string, input []byte, err error)

func (r *Repository) enqueuePreview(ctx context.Context, id, productionID, revisionID string, plan previewPlan) (JobRef, bool, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return JobRef{}, false, err
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, `SELECT 1 FROM productions WHERE id = $1::uuid FOR NO KEY UPDATE`, productionID); err != nil {
		return JobRef{}, false, err
	}
	resolve := func() (separationSnapshot, error) {
		return resolveSeparation(ctx, tx, revisionID, productionID)
	}
	hash, input, err := plan(resolve)
	if err != nil {
		return JobRef{}, false, err
	}
	j, created, err := enqueue(ctx, tx, id, productionID, revisionID, "render_preview", hash, input)
	if err != nil {
		return JobRef{}, false, err
	}
	return j, created, tx.Commit(ctx)
}

// renderContext is everything a render request snapshots, read under the
// production row lock.
type renderContext struct {
	ProductionID, Owner, Status, Title, Artist, Language string
	CurrentRevision                                      *string
	DurationMS                                           *int64
	SourceKey, SourceSHA, MediaKind                      *string
	RevisionSHA                                          string
	Score, Visualizer                                    json.RawMessage
	ScoreModel                                           json.RawMessage
	LyricsModel                                          *string
}

// coverAsset is the render job's cover: the image asset, how to draw it
// (style "image" or "overlay") and the attribution to draw (credit, set only
// for Openverse pictures).
type coverAsset struct {
	StorageKey string `json:"storage_key"`
	MIME       string `json:"mime"`
	SizeBytes  int64  `json:"size_bytes"`
	SHA256     string `json:"sha256"`
	Style      string `json:"style"`
	Credit     string `json:"credit"`
}

// renderPlan computes the job from the locked context; it returns either a
// job to insert (id, hash, input) or an error. Separation resolution uses the
// same transaction and therefore the same production lock.
type renderPlan func(rc renderContext, cover func(id string) (*coverAsset, error), resolve separationResolver) (id, hash string, input []byte, err error)

// requestRender, in one transaction holding the production row lock: loads the
// render context, lets plan validate it and compute the configuration, returns
// the existing package for (revision, config hash) if published, otherwise
// inserts the job (or returns the identical active one) and moves the
// production to rendering.
func (r *Repository) requestRender(ctx context.Context, revisionID string, canAccess func(owner string) bool, plan renderPlan) (RenderResult, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return RenderResult{}, err
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var productionID string
	if err := tx.QueryRow(ctx, `SELECT production_id::text FROM revisions WHERE id = $1::uuid`, revisionID).Scan(&productionID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return RenderResult{}, errNoRows
		}
		return RenderResult{}, err
	}
	rc := renderContext{ProductionID: productionID}
	err = tx.QueryRow(ctx, `
SELECT p.created_by::text, p.status::text, p.title, p.artist, p.language, p.current_revision_id::text, p.duration_ms,
       s.storage_key, s.sha256, s.media_kind
FROM productions p LEFT JOIN sources s ON s.id = p.source_id AND s.deleted_at IS NULL
WHERE p.id = $1::uuid FOR NO KEY UPDATE OF p`, productionID).
		Scan(&rc.Owner, &rc.Status, &rc.Title, &rc.Artist, &rc.Language, &rc.CurrentRevision, &rc.DurationMS, &rc.SourceKey, &rc.SourceSHA, &rc.MediaKind)
	if err != nil {
		return RenderResult{}, err
	}
	if !canAccess(rc.Owner) {
		return RenderResult{}, errNoRows
	}
	var score, vis []byte
	if err := tx.QueryRow(ctx, `
SELECT encode(sha256(convert_to(jsonb_build_object('score', score, 'lyrics', lyrics, 'visualizer', visualizer, 'settings', settings)::text, 'UTF8')), 'hex'),
       score, visualizer
FROM revisions WHERE id = $1::uuid`, revisionID).Scan(&rc.RevisionSHA, &score, &vis); err != nil {
		return RenderResult{}, err
	}
	rc.Score, rc.Visualizer = score, vis
	var model []byte
	err = tx.QueryRow(ctx, `SELECT output->'model' FROM jobs WHERE production_id = $1::uuid AND kind = 'transcribe_score' AND status = 'succeeded'
ORDER BY completed_at DESC NULLS LAST LIMIT 1`, productionID).Scan(&model)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return RenderResult{}, err
	}
	rc.ScoreModel = model
	err = tx.QueryRow(ctx, `SELECT output->>'model' FROM jobs WHERE production_id = $1::uuid AND kind = 'transcribe_lyrics' AND status = 'succeeded'
ORDER BY completed_at DESC NULLS LAST LIMIT 1`, productionID).Scan(&rc.LyricsModel)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return RenderResult{}, err
	}
	cover := func(id string) (*coverAsset, error) {
		var c coverAsset
		err := tx.QueryRow(ctx, `SELECT a.storage_key, a.mime, a.size_bytes, a.sha256, CASE WHEN cs.source = 'openverse' THEN cs.credit ELSE '' END
FROM assets a LEFT JOIN cover_sources cs ON cs.asset_id = a.id
WHERE a.id = $1::uuid AND a.production_id = $2::uuid AND a.mime IN ('image/jpeg', 'image/png') AND starts_with(a.storage_key, 'productions/' || $2 || '/')`,
			id, productionID).Scan(&c.StorageKey, &c.MIME, &c.SizeBytes, &c.SHA256, &c.Credit)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return &c, err
	}
	resolve := func() (separationSnapshot, error) {
		return resolveSeparation(ctx, tx, revisionID, productionID)
	}
	id, hash, input, err := plan(rc, cover, resolve)
	if err != nil {
		return RenderResult{}, err
	}
	res := RenderResult{RenderConfigHash: hash}
	pkg, err := scanPackage(tx.QueryRow(ctx, `SELECT `+packageCols+` FROM packages WHERE revision_id = $1::uuid AND render_config_hash = $2`, revisionID, hash), false)
	if err == nil {
		res.Package = &pkg
		return res, tx.Commit(ctx)
	}
	if !errors.Is(err, errNoRows) {
		return RenderResult{}, err
	}
	j, created, err := enqueue(ctx, tx, id, productionID, revisionID, "render_package", hash, input)
	if err != nil {
		return RenderResult{}, err
	}
	if err := jobs.RestoreRenderStatus(ctx, tx, productionID); err != nil {
		return RenderResult{}, err
	}
	res.Job, res.Created = &j, created
	return res, tx.Commit(ctx)
}

// previewJob is a job with its production owner, for the preview URL route.
type previewJob struct {
	JobRef
	Owner  string
	Output json.RawMessage
}

func (r *Repository) job(ctx context.Context, id string) (previewJob, error) {
	var j previewJob
	var out []byte
	err := r.pool.QueryRow(ctx, `
SELECT j.id::text, j.production_id::text, COALESCE(j.revision_id::text, ''), j.kind::text, j.status::text, j.input_hash, j.created_at,
       p.created_by::text, j.output
FROM jobs j JOIN productions p ON p.id = j.production_id WHERE j.id = $1::uuid`, id).
		Scan(&j.ID, &j.ProductionID, &j.RevisionID, &j.Kind, &j.Status, &j.InputHash, &j.CreatedAt, &j.Owner, &out)
	if errors.Is(err, pgx.ErrNoRows) {
		return previewJob{}, errNoRows
	}
	j.Output = out
	return j, err
}

// ---- packages ----

const packageCols = `id::text, production_id::text, revision_id::text, version, render_config_hash, accompaniment_mode, soundfont_id::text, duration_ms,
created_by::text, created_at, manifest`

func scanPackage(r rowScanner, withManifest bool) (Package, error) {
	var p Package
	var manifest []byte
	var soundFontID *string
	err := r.Scan(&p.ID, &p.ProductionID, &p.RevisionID, &p.Version, &p.RenderConfigHash, &p.AccompanimentMode, &soundFontID, &p.DurationMS,
		&p.CreatedBy, &p.CreatedAt, &manifest)
	if errors.Is(err, pgx.ErrNoRows) {
		return Package{}, errNoRows
	}
	p.SoundFontID = soundFontID
	if withManifest {
		p.Manifest = manifest
	}
	return p, err
}

func (r *Repository) listPackages(ctx context.Context, productionID string) ([]Package, error) {
	rows, err := r.pool.Query(ctx, `SELECT `+packageCols+` FROM packages WHERE production_id = $1::uuid ORDER BY version`, productionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Package{}
	for rows.Next() {
		p, err := scanPackage(rows, false)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// pkg returns a package with its manifest, its production's owner and its
// manifest asset (storage key, size, SHA-256).
func (r *Repository) pkg(ctx context.Context, id string) (Package, string, jobs.PackageFile, error) {
	var p Package
	var owner string
	var m jobs.PackageFile
	var manifest []byte
	var soundFontID *string
	err := r.pool.QueryRow(ctx, `
SELECT k.id::text, k.production_id::text, k.revision_id::text, k.version, k.render_config_hash, k.accompaniment_mode, k.soundfont_id::text, k.duration_ms,
       k.created_by::text, k.created_at, k.manifest, p.created_by::text, a.storage_key, a.mime, a.size_bytes, a.sha256
FROM packages k JOIN productions p ON p.id = k.production_id JOIN assets a ON a.id = k.manifest_asset_id
WHERE k.id = $1::uuid`, id).Scan(&p.ID, &p.ProductionID, &p.RevisionID, &p.Version, &p.RenderConfigHash, &p.AccompanimentMode, &soundFontID, &p.DurationMS,
		&p.CreatedBy, &p.CreatedAt, &manifest, &owner, &m.StorageKey, &m.MIME, &m.SizeBytes, &m.SHA256)
	if errors.Is(err, pgx.ErrNoRows) {
		return Package{}, "", jobs.PackageFile{}, errNoRows
	}
	p.SoundFontID = soundFontID
	p.Manifest = manifest
	m.Path = ManifestName
	return p, owner, m, err
}

func isUniqueViolation(err error) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && pe.Code == "23505"
}
