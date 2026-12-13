package jobs

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"karaoke/internal/auth"
	"karaoke/internal/contracts"
)

// Repository is the PostgreSQL persistence of the queue. All lease times use
// the database clock (now()), never the API host clock.
//
// Lock order: every transaction that touches both a production and its jobs
// locks the production row first (FOR NO KEY UPDATE), then the job row. Source
// detachment (productions.DetachSource) uses the same order, so worker
// mutations, staff cancel/retry and detachment serialize without deadlocks.
type Repository struct{ pool *pgxpool.Pool }

func NewRepository(pool *pgxpool.Pool) *Repository { return &Repository{pool: pool} }

var errNoRows = errors.New("jobs: no rows")

const jobCols = `id::text, production_id::text, revision_id::text, kind::text, status::text, progress, attempts, max_attempts,
available_at, lease_owner, lease_expires_at, heartbeat_at, warnings, error, output, created_at, updated_at, completed_at`

type rowScanner interface{ Scan(...any) error }

func scanJob(r rowScanner) (Job, error) {
	var j Job
	var warnings, errB, output []byte
	err := r.Scan(&j.ID, &j.ProductionID, &j.RevisionID, &j.Kind, &j.Status, &j.Progress, &j.Attempts, &j.MaxAttempts,
		&j.AvailableAt, &j.LeaseOwner, &j.LeaseExpiresAt, &j.HeartbeatAt, &warnings, &errB, &output, &j.CreatedAt, &j.UpdatedAt, &j.CompletedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Job{}, errNoRows
	}
	j.Warnings = rawOrNull(warnings)
	j.Error = rawOrNull(errB)
	j.Output = rawOrNull(output)
	return j, err
}

func rawOrNull(b []byte) json.RawMessage {
	if b == nil {
		return json.RawMessage("null")
	}
	return json.RawMessage(b)
}

func interval(d time.Duration) float64 { return d.Seconds() }

// claim leases the oldest available queued job whose kind is in kinds; jobs of
// other kinds are not touched. SKIP LOCKED lets concurrent claimers pass over
// a row another transaction is leasing, so no job is ever leased twice and
// claimers never block each other.
func (r *Repository) claim(ctx context.Context, owner string, kinds []string, tokenHash []byte, lease time.Duration) (Claim, bool, error) {
	var c Claim
	var input, params []byte
	err := r.pool.QueryRow(ctx, `
WITH next AS (
  SELECT id FROM jobs
  WHERE status = 'queued' AND available_at <= now() AND kind = ANY($4::job_kind[])
  ORDER BY available_at, created_at, id
  LIMIT 1
  FOR UPDATE SKIP LOCKED
)
UPDATE jobs j SET status = 'leased', attempts = j.attempts + 1, lease_owner = $1, lease_token_hash = $2,
  lease_expires_at = now() + make_interval(secs => $3), heartbeat_at = now(), updated_at = now()
FROM next WHERE j.id = next.id
RETURNING j.id::text, j.kind::text, j.production_id::text, j.revision_id::text, j.input_hash, j.input, j.parameters, j.attempts`,
		owner, tokenHash, interval(lease), kinds).Scan(&c.ID, &c.Kind, &c.ProductionID, &c.RevisionID, &c.InputHash, &input, &params, &c.Attempt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Claim{}, false, nil
	}
	if err != nil {
		return Claim{}, false, err
	}
	c.Input, c.Parameters = json.RawMessage(input), json.RawMessage(params)
	return c, true, nil
}

func leaseExpiredError() json.RawMessage {
	b, _ := json.Marshal(map[string]any{"code": "lease_expired", "message": "The worker stopped heartbeating and the job ran out of attempts", "retryable": false})
	return b
}

// requeueExpired returns expired leases to the queue without touching
// attempts (the next claim counts the attempt). Expired leases that already
// used every attempt fail the job and, for pipeline kinds, the production.
func (r *Repository) requeueExpired(ctx context.Context) (int, error) {
	tag, err := r.pool.Exec(ctx, `
UPDATE jobs SET status = 'queued', lease_owner = NULL, lease_token_hash = NULL, lease_expires_at = NULL,
  heartbeat_at = NULL, available_at = now(), updated_at = now()
WHERE status = 'leased' AND lease_expires_at <= now() AND attempts < max_attempts`)
	if err != nil {
		return 0, err
	}
	n := int(tag.RowsAffected())

	rows, err := r.pool.Query(ctx, `
SELECT id::text, production_id::text FROM jobs
WHERE status = 'leased' AND lease_expires_at <= now() AND attempts >= max_attempts`)
	if err != nil {
		return n, err
	}
	type ref struct{ id, production string }
	var exhausted []ref
	for rows.Next() {
		var x ref
		if err := rows.Scan(&x.id, &x.production); err != nil {
			rows.Close()
			return n, err
		}
		exhausted = append(exhausted, x)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return n, err
	}
	for _, x := range exhausted {
		done, err := r.failExhausted(ctx, x.id, x.production)
		if err != nil {
			return n, err
		}
		if done {
			n++
		}
	}
	return n, nil
}

func (r *Repository) failExhausted(ctx context.Context, id, productionID string) (bool, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockProduction(ctx, tx, productionID); err != nil {
		return false, err
	}
	var kind string
	var params []byte
	err = tx.QueryRow(ctx, `
UPDATE jobs SET status = 'failed', error = $2, lease_owner = NULL, lease_token_hash = NULL, lease_expires_at = NULL,
  heartbeat_at = NULL, completed_at = now(), updated_at = now()
WHERE id = $1::uuid AND status = 'leased' AND lease_expires_at <= now() AND attempts >= max_attempts
RETURNING kind::text, parameters`, id, leaseExpiredError()).Scan(&kind, &params)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, tx.Commit(ctx)
	}
	if err != nil {
		return false, err
	}
	if pipelineKinds[kind] {
		if err := failProduction(ctx, tx, productionID, leaseExpiredError(), parseReprocess(params).Reprocess == "true"); err != nil {
			return false, err
		}
	}
	if kind == "render_package" {
		if err := restoreRenderStatus(ctx, tx, productionID); err != nil {
			return false, err
		}
	}
	return true, tx.Commit(ctx)
}

func lockProduction(ctx context.Context, tx pgx.Tx, productionID string) error {
	var id string
	err := tx.QueryRow(ctx, `SELECT id::text FROM productions WHERE id = $1::uuid FOR NO KEY UPDATE`, productionID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return errNoRows
	}
	return err
}

// restoreRenderStatus derives a rendering-phase production status after a
// render_package job was created, retried, completed, failed or cancelled:
// rendering while any render_package job is queued or leased; otherwise
// published when the published revision is the current revision, else
// needs_editing (a newer draft, or never published). Other statuses (e.g.
// processing after a new source) are left alone. The production row must be
// locked by the caller.
func restoreRenderStatus(ctx context.Context, tx pgx.Tx, productionID string) error {
	_, err := tx.Exec(ctx, `
UPDATE productions p SET status = CASE
    WHEN EXISTS (SELECT 1 FROM jobs j WHERE j.production_id = p.id AND j.kind = 'render_package' AND j.status IN ('queued','leased'))
      THEN 'rendering'
    WHEN p.published_revision_id IS NOT NULL AND p.published_revision_id = p.current_revision_id THEN 'published'
    ELSE 'needs_editing' END::production_status,
  updated_at = now()
WHERE p.id = $1::uuid AND p.status IN ('rendering','needs_editing','published')`, productionID)
	return err
}

// RestoreRenderStatus is restoreRenderStatus for other packages that create
// render jobs inside their own transaction (the production row locked).
func RestoreRenderStatus(ctx context.Context, tx pgx.Tx, productionID string) error {
	return restoreRenderStatus(ctx, tx, productionID)
}

func failProduction(ctx context.Context, tx pgx.Tx, productionID string, lastError json.RawMessage, reprocess bool) error {
	if reprocess {
		// A failed reprocess never breaks an editable production: with a revision
		// it returns to needs_editing (the job keeps the error); without one it fails.
		_, err := tx.Exec(ctx, `UPDATE productions SET
  status = CASE WHEN current_revision_id IS NULL THEN 'failed'::production_status ELSE 'needs_editing'::production_status END,
  last_error = CASE WHEN current_revision_id IS NULL THEN $2::jsonb ELSE last_error END, updated_at = now()
WHERE id = $1::uuid AND status = 'processing'`, productionID, []byte(lastError))
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE productions SET status = 'failed', last_error = $2, updated_at = now()
WHERE id = $1::uuid AND status = 'processing'`, productionID, lastError)
	return err
}

// leased is a job row locked for a worker mutation.
type leased struct {
	ID           string
	ProductionID string
	RevisionID   *string
	Kind         string
	InputHash    string
	Input        json.RawMessage
	Parameters   json.RawMessage
	Attempts     int
	MaxAttempts  int
}

// lockLeased locks the job's production and then the job, and verifies that
// the job is leased, unexpired, and that token hashes to the stored lease hash
// (constant-time). Any mismatch, including an unknown job, is ErrLeaseLost.
func lockLeased(ctx context.Context, tx pgx.Tx, id, token string) (leased, error) {
	var productionID string
	err := tx.QueryRow(ctx, `SELECT production_id::text FROM jobs WHERE id = $1::uuid`, id).Scan(&productionID)
	if errors.Is(err, pgx.ErrNoRows) {
		return leased{}, ErrLeaseLost
	}
	if err != nil {
		return leased{}, err
	}
	if err := lockProduction(ctx, tx, productionID); err != nil {
		if errors.Is(err, errNoRows) {
			return leased{}, ErrLeaseLost
		}
		return leased{}, err
	}
	var l leased
	var status string
	var hash []byte
	var live bool
	var input, params []byte
	err = tx.QueryRow(ctx, `
SELECT id::text, production_id::text, revision_id::text, kind::text, status::text, input_hash, input, parameters,
       attempts, max_attempts, lease_token_hash, COALESCE(lease_expires_at > now(), false)
FROM jobs WHERE id = $1::uuid FOR UPDATE`, id).Scan(&l.ID, &l.ProductionID, &l.RevisionID, &l.Kind, &status, &l.InputHash,
		&input, &params, &l.Attempts, &l.MaxAttempts, &hash, &live)
	if errors.Is(err, pgx.ErrNoRows) {
		return leased{}, ErrLeaseLost
	}
	if err != nil {
		return leased{}, err
	}
	presented := auth.HashToken(token)
	if status != "leased" || !live || len(hash) != len(presented) || subtle.ConstantTimeCompare(hash, presented) != 1 || token == "" {
		return leased{}, ErrLeaseLost
	}
	l.Input, l.Parameters = input, params
	return l, nil
}

// withLease runs fn in a transaction holding the verified lease.
func (r *Repository) withLease(ctx context.Context, id, token string, fn func(pgx.Tx, leased) error) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	l, err := lockLeased(ctx, tx, id, token)
	if err != nil {
		return err
	}
	if err := fn(tx, l); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (r *Repository) heartbeat(ctx context.Context, id, token string, lease time.Duration) (Lease, error) {
	var out Lease
	err := r.withLease(ctx, id, token, func(tx pgx.Tx, _ leased) error {
		return tx.QueryRow(ctx, `
UPDATE jobs SET lease_expires_at = now() + make_interval(secs => $2), heartbeat_at = now(), updated_at = now()
WHERE id = $1::uuid RETURNING lease_expires_at`, id, interval(lease)).Scan(&out.LeaseExpiresAt)
	})
	return out, err
}

// leaseView returns the leased job if token is valid (read-only check).
func (r *Repository) leaseView(ctx context.Context, id, token string) (leased, error) {
	var out leased
	err := r.withLease(ctx, id, token, func(_ pgx.Tx, l leased) error {
		out = l
		return nil
	})
	return out, err
}

func upsertAssets(ctx context.Context, tx pgx.Tx, l leased, assets []AssetInput) error {
	for _, a := range assets {
		var id string
		err := tx.QueryRow(ctx, `
INSERT INTO assets (production_id, revision_id, kind, storage_key, mime, size_bytes, sha256)
VALUES ($1::uuid, $2::uuid, $3, $4, $5, $6, $7)
ON CONFLICT (storage_key) DO UPDATE SET kind = EXCLUDED.kind, mime = EXCLUDED.mime,
  size_bytes = EXCLUDED.size_bytes, sha256 = EXCLUDED.sha256
WHERE assets.production_id = EXCLUDED.production_id
RETURNING id::text`, l.ProductionID, l.RevisionID, a.Kind, a.StorageKey, a.MIME, a.SizeBytes, a.SHA256).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return conflict("asset_conflict", "Asset key belongs to another production")
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func appendWarnings(ctx context.Context, tx pgx.Tx, id string, warnings []Warning) error {
	if len(warnings) == 0 {
		return nil
	}
	b, err := json.Marshal(warnings)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE jobs SET warnings = warnings || $2::jsonb, updated_at = now() WHERE id = $1::uuid`, id, b)
	return err
}

func (r *Repository) checkpoint(ctx context.Context, id string, in CheckpointInput) error {
	return r.withLease(ctx, id, in.LeaseToken, func(tx pgx.Tx, l leased) error {
		if err := upsertAssets(ctx, tx, l, in.Assets); err != nil {
			return err
		}
		if err := appendWarnings(ctx, tx, id, in.Warnings); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE jobs SET progress = $2, updated_at = now() WHERE id = $1::uuid`, id, in.Progress)
		return err
	})
}

// next is the job the completion of l enqueues.
type next struct {
	Kind      string
	InputHash string
	Input     json.RawMessage
}

func (r *Repository) complete(ctx context.Context, id string, in CompleteInput, ingest func(leased, json.RawMessage) (ingestMeta, error),
	plan func(leased) (*next, error), draft *revisionDraft, pub *PackagePublication) error {
	return r.withLease(ctx, id, in.LeaseToken, func(tx pgx.Tx, l leased) error {
		if l.Kind == "ingest" {
			meta, err := ingest(l, in.Output)
			if err != nil {
				return err
			}
			if err := persistIngest(ctx, tx, l, meta); err != nil {
				return err
			}
		}
		if err := upsertAssets(ctx, tx, l, in.Assets); err != nil {
			return err
		}
		if err := appendWarnings(ctx, tx, id, in.Warnings); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
UPDATE jobs SET status = 'succeeded', progress = 100, output = $2, error = NULL, lease_owner = NULL,
  lease_token_hash = NULL, lease_expires_at = NULL, heartbeat_at = NULL, completed_at = now(), updated_at = now()
WHERE id = $1::uuid`, id, []byte(in.Output)); err != nil {
			return err
		}
		n, err := plan(l)
		if err != nil {
			return err
		}
		if n != nil {
			// The active-job index makes this idempotent: an identical active
			// job (same production, revision, kind and input hash) is reused.
			if _, err := tx.Exec(ctx, `
INSERT INTO jobs (production_id, revision_id, kind, input_hash, input, parameters)
VALUES ($1::uuid, $2::uuid, $3::job_kind, $4, $5, $6)
ON CONFLICT DO NOTHING`, l.ProductionID, l.RevisionID, n.Kind, n.InputHash, []byte(n.Input), []byte(l.Parameters)); err != nil {
				return err
			}
		}
		if l.Kind == "render_package" {
			if err := checkLiveSource(ctx, tx, l); err != nil {
				return err
			}
			packageID, err := publishPackage(ctx, tx, l, pub)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE jobs SET output = output || jsonb_build_object('published_package_id', $2::text) WHERE id = $1::uuid`,
				id, packageID); err != nil {
				return err
			}
			return restoreRenderStatus(ctx, tx, l.ProductionID)
		}
		if l.Kind == "transcribe_score" {
			if draft == nil {
				return errInvalidScoreOutput
			}
			if err := attachDraftRevision(ctx, tx, l, *draft); err != nil {
				return err
			}
			// A published production whose current revision is now a newer draft
			// goes back to needs_editing; the published revision is untouched.
			_, err = tx.Exec(ctx, `UPDATE productions SET
  status = 'needs_editing'::production_status,
  last_error = CASE WHEN status = 'processing' THEN NULL ELSE last_error END,
  updated_at = now()
WHERE id = $1::uuid AND (status = 'processing'
  OR (status = 'published' AND published_revision_id IS DISTINCT FROM current_revision_id))`, l.ProductionID)
		}
		return err
	})
}

// checkLiveSource requires the render job's input source to still be the
// production's live source (it is re-checked under the row locks because
// finalization runs before the transaction).
func checkLiveSource(ctx context.Context, tx pgx.Tx, l leased) error {
	var in struct {
		SourceKey string `json:"source_key"`
	}
	_ = json.Unmarshal(l.Input, &in)
	var live string
	err := tx.QueryRow(ctx, `
SELECT s.storage_key FROM productions p JOIN sources s ON s.id = p.source_id AND s.deleted_at IS NULL
WHERE p.id = $1::uuid`, l.ProductionID).Scan(&live)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && (in.SourceKey == "" || in.SourceKey != live)) {
		return errSourceChanged
	}
	return err
}

// packageFor returns the package published for (revision, render config), or "".
func (r *Repository) packageFor(ctx context.Context, revisionID, configHash string) (string, error) {
	var id string
	err := r.pool.QueryRow(ctx, `SELECT id::text FROM packages WHERE revision_id = $1::uuid AND render_config_hash = $2`, revisionID, configHash).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// publishPackage records a verified, already finalized package inside the
// short completion transaction (production and job rows locked; no object
// storage calls): its manifest and file assets (final keys),
// the packages row (version = the production's next package version) and the
// published revision. Publication is idempotent by (revision, render config):
// if that package already exists (an earlier identical job), it is returned
// and nothing new is written. published_revision_id only moves forward (to a
// revision with a number at least the current published one), and
// current_revision_id is never touched.
func publishPackage(ctx context.Context, tx pgx.Tx, l leased, p *PackagePublication) (string, error) {
	if l.RevisionID == nil {
		return "", errInvalidPackageOutput
	}
	var existing string
	err := tx.QueryRow(ctx, `SELECT id::text FROM packages WHERE revision_id = $1::uuid AND render_config_hash = $2`, *l.RevisionID, l.InputHash).Scan(&existing)
	if err == nil {
		return existing, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}
	if p == nil || p.PackageID != l.ID || p.RevisionID != *l.RevisionID || p.ConfigHash != l.InputHash ||
		len(p.Files) == 0 || p.ManifestKey.StorageKey != PackagePrefix(l.ProductionID, l.ID)+"manifest.json" {
		return "", errInvalidPackageOutput
	}
	mode := p.AccompanimentMode
	if mode == "" {
		mode = "synth" // legacy verifier fakes predate the explicit mode.
	}
	if (mode == "synth" && p.SoundFontID == "") || (mode == "demucs_no_vocals" && p.SoundFontID != "") ||
		(mode != "synth" && mode != "demucs_no_vocals") {
		return "", errInvalidPackageOutput
	}
	insert := func(kind string, f PackageFile) (string, error) {
		var id string
		err := tx.QueryRow(ctx, `
INSERT INTO assets (production_id, revision_id, kind, storage_key, mime, size_bytes, sha256)
VALUES ($1::uuid, $2::uuid, $3, $4, $5, $6, $7) RETURNING id::text`,
			l.ProductionID, p.RevisionID, kind, f.StorageKey, f.MIME, f.SizeBytes, f.SHA256).Scan(&id)
		var pe *pgconn.PgError
		if errors.As(err, &pe) && pe.Code == "23505" {
			return "", conflict("asset_conflict", "A package object is already recorded")
		}
		return id, err
	}
	manifestAsset, err := insert("package_manifest", p.ManifestKey)
	if err != nil {
		return "", err
	}
	for _, f := range p.Files {
		if _, err := insert("package_file", f); err != nil {
			return "", err
		}
	}
	createdBy := p.RequestedBy
	if createdBy == "" {
		if err := tx.QueryRow(ctx, `SELECT created_by::text FROM productions WHERE id = $1::uuid`, l.ProductionID).Scan(&createdBy); err != nil {
			return "", err
		}
	}
	var soundfont *string
	if p.SoundFontID != "" {
		soundfont = &p.SoundFontID
	}
	if _, err := tx.Exec(ctx, `
INSERT INTO packages (id, production_id, revision_id, version, render_config_hash, manifest_asset_id, created_by, soundfont_id, duration_ms, manifest, accompaniment_mode)
SELECT $1::uuid, $2::uuid, $3::uuid, COALESCE(max(version), 0) + 1, $4, $5::uuid, $6::uuid, $7::uuid, $8, $9::jsonb, $10
FROM packages WHERE production_id = $2::uuid`,
		p.PackageID, l.ProductionID, p.RevisionID, p.ConfigHash, manifestAsset, createdBy, soundfont, p.DurationMS, string(p.Manifest), mode); err != nil {
		return "", err
	}
	_, err = tx.Exec(ctx, `
UPDATE productions p SET published_revision_id = $2::uuid, updated_at = now()
WHERE p.id = $1::uuid AND (p.published_revision_id IS NULL OR
  (SELECT number FROM revisions WHERE id = p.published_revision_id) <= (SELECT number FROM revisions WHERE id = $2::uuid))`,
		l.ProductionID, p.RevisionID)
	return p.PackageID, err
}

// revisionSnapshot reads one revision of productionID.
func (r *Repository) revisionSnapshot(ctx context.Context, revisionID, productionID string) (RevisionSnapshot, error) {
	var rev RevisionSnapshot
	var score, lyrics, vis, settings []byte
	err := r.pool.QueryRow(ctx, `
SELECT id::text, production_id::text, number, version, score, lyrics, visualizer, settings
FROM revisions WHERE id = $1::uuid AND production_id = $2::uuid`, revisionID, productionID).
		Scan(&rev.ID, &rev.ProductionID, &rev.Number, &rev.Version, &score, &lyrics, &vis, &settings)
	if errors.Is(err, pgx.ErrNoRows) {
		return RevisionSnapshot{}, ErrNotFound
	}
	rev.Score, rev.Lyrics, rev.Visualizer, rev.Settings = score, lyrics, vis, settings
	return rev, err
}

// DefaultVisualizer is the visualizer document of automatic draft revisions.
const DefaultVisualizer = `{"schema_version":1,"theme":"dark","background":"#101828","foreground":"#F4F4F5","show_wave":true}`

const (
	initialDraftSummary = "Automatic draft"
	newSourceSummary    = "Automatic draft from new source"
)

// draftWriteError turns a PostgreSQL numeric overflow (SQLSTATE 22003, a
// number jsonb cannot store) into a 422 invalid_output; the contract validator
// rejects such numbers first, so this is only a backstop against a retryable
// 500. Other errors pass through unchanged.
func draftWriteError(err error) error {
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == "22003" {
		return &Error{Kind: KindInvalid, Code: "invalid_output", Message: "The score or lyrics draft violates its contract",
			Fields: []contracts.FieldError{{Document: "draft", Path: "$", Message: "number is out of range"}}}
	}
	return err
}

// reprocessParams are the job parameters attachDraftRevision and cancel read.
type reprocessParams struct {
	Reprocess        string `json:"reprocess"`
	KeepLyrics       string `json:"keep_lyrics"`
	DemucsModel      string `json:"demucs_model"`
	ScoreTranscriber string `json:"score_transcriber"`
	WhisperModel     string `json:"whisper_model"`
}

// parseReprocess reads the job parameters, which are always strings (written by productions.Reprocess).
func parseReprocess(raw json.RawMessage) reprocessParams {
	var p reprocessParams
	_ = json.Unmarshal(raw, &p)
	return p
}

func reprocessSummary(p reprocessParams) string {
	lyrics := "текст новый"
	if p.KeepLyrics == "true" {
		lyrics = "текст сохранён"
	}
	return fmt.Sprintf("Повторная обработка: demucs=%s, score=%s, whisper=%s, %s", p.DemucsModel, p.ScoreTranscriber, p.WhisperModel, lyrics)
}

// attachDraftRevision makes the score/lyrics draft the production's current
// revision inside the completion transaction (the production row is locked):
//   - no current revision: revision 1 (number 1, version 1, no parent/base);
//   - the current revision already holds the same score, lyrics and source
//     SHA-256 (jsonb equality, e.g. identical media re-attached): nothing
//     changes;
//   - otherwise: a new child of the current revision with the next number and
//     version and base_version = the parent's version. Existing revisions,
//     edits included, are never modified.
//
// A reprocess job (parameters reprocess=true) uses a summary naming its models,
// and with keep_lyrics=true it takes the lyrics of the current revision instead
// of the recognized lyrics.
//
// Draft revisions are authored by the production's creator, with the default
// visualizer and empty settings.
func attachDraftRevision(ctx context.Context, tx pgx.Tx, l leased, d revisionDraft) error {
	productionID := l.ProductionID
	var in struct {
		SourceKey string `json:"source_key"`
	}
	_ = json.Unmarshal(l.Input, &in)
	if err := tx.QueryRow(ctx, `
SELECT s.sha256 FROM productions p JOIN sources s ON s.id = p.source_id AND s.deleted_at IS NULL
WHERE p.id = $1::uuid AND s.storage_key = $2`, productionID, in.SourceKey).Scan(&d.SourceSHA256); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return errSourceChanged
		}
		return err
	}
	var owner string
	var current *string
	if err := tx.QueryRow(ctx, `SELECT created_by::text, current_revision_id::text FROM productions WHERE id = $1::uuid`, productionID).
		Scan(&owner, &current); err != nil {
		return err
	}
	rp := parseReprocess(l.Parameters)
	summary := newSourceSummary
	if rp.Reprocess == "true" {
		if rp.KeepLyrics == "true" {
			// Lyrics are kept only from a revision made from the same source audio.
			var kept []byte
			if current != nil {
				err := tx.QueryRow(ctx, `SELECT lyrics FROM revisions WHERE id = $1::uuid AND source_sha256 IS NOT DISTINCT FROM $2`,
					*current, d.SourceSHA256).Scan(&kept)
				if err != nil && !errors.Is(err, pgx.ErrNoRows) {
					return err
				}
			}
			if kept != nil {
				d.Lyrics = kept
			} else {
				rp.KeepLyrics = "false"
			}
		}
		summary = reprocessSummary(rp)
	}
	var id string
	if current == nil {
		if err := tx.QueryRow(ctx, `
INSERT INTO revisions (production_id, number, version, score, lyrics, visualizer, settings, change_summary, created_by, source_sha256)
VALUES ($1::uuid, 1, 1, $2::jsonb, $3::jsonb, $4::jsonb, '{}'::jsonb, $5, $6::uuid, $7)
RETURNING id::text`, productionID, string(d.Score), string(d.Lyrics), DefaultVisualizer, initialDraftSummary, owner, d.SourceSHA256).Scan(&id); err != nil {
			return draftWriteError(err)
		}
	} else {
		var same bool
		if err := tx.QueryRow(ctx, `SELECT score = $2::jsonb AND lyrics = $3::jsonb AND source_sha256 IS NOT DISTINCT FROM $4 FROM revisions WHERE id = $1::uuid`,
			*current, string(d.Score), string(d.Lyrics), d.SourceSHA256).Scan(&same); err != nil {
			return draftWriteError(err)
		}
		if same {
			return nil
		}
		if err := tx.QueryRow(ctx, `
INSERT INTO revisions (production_id, parent_id, number, version, base_version, score, lyrics, visualizer, settings, change_summary, created_by, source_sha256)
SELECT $1::uuid, p.id, m.number + 1, m.version + 1, p.version, $3::jsonb, $4::jsonb, $5::jsonb, '{}'::jsonb, $6, $7::uuid, $8
FROM revisions p,
     (SELECT max(number) AS number, max(version) AS version FROM revisions WHERE production_id = $1::uuid) m
WHERE p.id = $2::uuid
RETURNING id::text`, productionID, *current, string(d.Score), string(d.Lyrics), DefaultVisualizer, summary, owner, d.SourceSHA256).Scan(&id); err != nil {
			return draftWriteError(err)
		}
	}
	_, err := tx.Exec(ctx, `UPDATE productions SET current_revision_id = $2::uuid, updated_at = now() WHERE id = $1::uuid`, productionID, id)
	return err
}

// persistIngest stores the probed duration on the production, and duration,
// media kind and technical summary on the live source the ingest job read
// (input.source_key), inside the completion transaction.
func persistIngest(ctx context.Context, tx pgx.Tx, l leased, meta ingestMeta) error {
	var in struct {
		SourceKey string `json:"source_key"`
	}
	_ = json.Unmarshal(l.Input, &in)
	tag, err := tx.Exec(ctx, `
UPDATE sources s SET duration_ms = $2, media_kind = $3, technical = $4
FROM productions p
WHERE p.id = $1::uuid AND s.id = p.source_id AND s.production_id = p.id AND s.deleted_at IS NULL AND s.storage_key = $5`,
		l.ProductionID, meta.DurationMS, meta.MediaKind, []byte(meta.Technical), in.SourceKey)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errSourceChanged
	}
	_, err = tx.Exec(ctx, `UPDATE productions SET duration_ms = $2, updated_at = now() WHERE id = $1::uuid`, l.ProductionID, meta.DurationMS)
	return err
}

func (r *Repository) fail(ctx context.Context, id string, in FailInput, backoff func(int) time.Duration) (Job, error) {
	var out Job
	errBody, err := json.Marshal(map[string]any{"code": in.Code, "message": in.Message, "retryable": in.Retryable})
	if err != nil {
		return Job{}, err
	}
	err = r.withLease(ctx, id, in.LeaseToken, func(tx pgx.Tx, l leased) error {
		if in.Retryable && l.Attempts < l.MaxAttempts {
			out, err = scanJob(tx.QueryRow(ctx, `
UPDATE jobs SET status = 'queued', error = $2, available_at = now() + make_interval(secs => $3),
  lease_owner = NULL, lease_token_hash = NULL, lease_expires_at = NULL, heartbeat_at = NULL, updated_at = now()
WHERE id = $1::uuid RETURNING `+jobCols, id, errBody, interval(backoff(l.Attempts))))
			return err
		}
		out, err = scanJob(tx.QueryRow(ctx, `
UPDATE jobs SET status = 'failed', error = $2, lease_owner = NULL, lease_token_hash = NULL, lease_expires_at = NULL,
  heartbeat_at = NULL, completed_at = now(), updated_at = now()
WHERE id = $1::uuid RETURNING `+jobCols, id, errBody))
		if err != nil {
			return err
		}
		if pipelineKinds[l.Kind] {
			return failProduction(ctx, tx, l.ProductionID, errBody, parseReprocess(l.Parameters).Reprocess == "true")
		}
		if l.Kind == "render_package" {
			return restoreRenderStatus(ctx, tx, l.ProductionID)
		}
		return nil
	})
	return out, err
}

// productionOwner returns the creator of a production.
func (r *Repository) productionOwner(ctx context.Context, productionID string) (string, error) {
	var owner string
	err := r.pool.QueryRow(ctx, `SELECT created_by::text FROM productions WHERE id = $1::uuid`, productionID).Scan(&owner)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", errNoRows
	}
	return owner, err
}

// jobOwner returns a job's production and that production's creator.
func (r *Repository) jobOwner(ctx context.Context, id string) (productionID, owner string, err error) {
	err = r.pool.QueryRow(ctx, `SELECT j.production_id::text, p.created_by::text FROM jobs j JOIN productions p ON p.id = j.production_id WHERE j.id = $1::uuid`, id).
		Scan(&productionID, &owner)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", errNoRows
	}
	return productionID, owner, err
}

func (r *Repository) list(ctx context.Context, productionID string) ([]Job, error) {
	rows, err := r.pool.Query(ctx, `SELECT `+jobCols+` FROM jobs WHERE production_id = $1::uuid ORDER BY created_at, id`, productionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Job{}
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// staffTx locks the production, then the job (verifying it still belongs to
// that production), and runs fn.
func (r *Repository) staffTx(ctx context.Context, id, productionID string, fn func(tx pgx.Tx, kind, status string, input json.RawMessage) (Job, error)) (Job, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return Job{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockProduction(ctx, tx, productionID); err != nil {
		return Job{}, err
	}
	var kind, status string
	var input []byte
	err = tx.QueryRow(ctx, `SELECT kind::text, status::text, input FROM jobs WHERE id = $1::uuid AND production_id = $2::uuid FOR UPDATE`, id, productionID).
		Scan(&kind, &status, &input)
	if errors.Is(err, pgx.ErrNoRows) {
		return Job{}, errNoRows
	}
	if err != nil {
		return Job{}, err
	}
	j, err := fn(tx, kind, status, input)
	if err != nil {
		return Job{}, err
	}
	return j, tx.Commit(ctx)
}

var (
	errNotCancellable = conflict("not_cancellable", "Only queued or running jobs can be cancelled")
	errNotRetryable   = conflict("not_retryable", "Only failed jobs can be retried")
	errAlreadyActive  = conflict("already_active", "An identical job is already queued or running")
	errSourceChanged  = conflict("source_changed", "The job's source is no longer attached to the production")
	// errStaleJob: a newer pipeline job exists for the production, so this
	// failed row belongs to a superseded chain and must stay history.
	errStaleJob = conflict("stale_job", "A newer pipeline job supersedes this job")
	// errProductionState: pipeline retries need a failed production.
	errProductionState = conflict("invalid_production_state", "Pipeline jobs can be retried only while the production is failed")
)

func (r *Repository) cancel(ctx context.Context, id, productionID string) (Job, error) {
	return r.staffTx(ctx, id, productionID, func(tx pgx.Tx, kind, status string, _ json.RawMessage) (Job, error) {
		if status != "queued" && status != "leased" {
			return Job{}, errNotCancellable
		}
		j, err := scanJob(tx.QueryRow(ctx, `
UPDATE jobs SET status = 'cancelled', lease_owner = NULL, lease_token_hash = NULL, lease_expires_at = NULL,
  heartbeat_at = NULL, completed_at = now(), updated_at = now()
WHERE id = $1::uuid RETURNING `+jobCols, id))
		if err != nil {
			return Job{}, err
		}
		if pipelineKinds[kind] {
			var params []byte
			if err := tx.QueryRow(ctx, `SELECT parameters FROM jobs WHERE id = $1::uuid`, id).Scan(&params); err != nil {
				return Job{}, err
			}
			if parseReprocess(params).Reprocess == "true" {
				// A reprocess never cancels an editable production: one it revived
				// to processing goes back to needs_editing (or cancelled without any revision).
				if _, err := tx.Exec(ctx, `
UPDATE productions SET status = CASE WHEN current_revision_id IS NULL THEN 'cancelled'::production_status ELSE 'needs_editing'::production_status END,
  updated_at = now()
WHERE id = $1::uuid AND status = 'processing'`, productionID); err != nil {
					return Job{}, err
				}
			} else if _, err := tx.Exec(ctx, `UPDATE productions SET status = 'cancelled', updated_at = now() WHERE id = $1::uuid AND status <> 'published'`, productionID); err != nil {
				return Job{}, err
			}
		}
		if kind == "render_package" {
			if err := restoreRenderStatus(ctx, tx, productionID); err != nil {
				return Job{}, err
			}
		}
		return j, nil
	})
}

// retry requeues the same failed row with a fresh attempt budget. A pipeline
// job is retried only if no newer pipeline job exists for the production
// (stale_job), the production is failed (invalid_production_state; also the
// predicate of the production UPDATE), and its input source is still the live
// source (source_changed). Render jobs skip these pipeline checks.
func (r *Repository) retry(ctx context.Context, id, productionID string) (Job, error) {
	return r.staffTx(ctx, id, productionID, func(tx pgx.Tx, kind, status string, input json.RawMessage) (Job, error) {
		if status != "failed" {
			return Job{}, errNotRetryable
		}
		if pipelineKinds[kind] {
			// Both locks are held: no pipeline job can be inserted and the
			// production status cannot change until commit.
			var newer bool
			if err := tx.QueryRow(ctx, `
SELECT EXISTS (
  SELECT 1 FROM jobs n, jobs o
  WHERE o.id = $1::uuid AND n.production_id = o.production_id AND n.id <> o.id
    AND n.kind IN ('ingest','separate','transcribe_lyrics','transcribe_score')
    AND n.created_at > o.created_at)`, id).Scan(&newer); err != nil {
				return Job{}, err
			}
			if newer {
				return Job{}, errStaleJob
			}
			var prodStatus string
			if err := tx.QueryRow(ctx, `SELECT status::text FROM productions WHERE id = $1::uuid`, productionID).Scan(&prodStatus); err != nil {
				return Job{}, err
			}
			if prodStatus != "failed" {
				return Job{}, errProductionState
			}
			var in struct {
				SourceKey string `json:"source_key"`
			}
			_ = json.Unmarshal(input, &in)
			var live string
			err := tx.QueryRow(ctx, `
SELECT s.storage_key FROM productions p JOIN sources s ON s.id = p.source_id AND s.deleted_at IS NULL
WHERE p.id = $1::uuid`, productionID).Scan(&live)
			if errors.Is(err, pgx.ErrNoRows) || (err == nil && (in.SourceKey == "" || in.SourceKey != live)) {
				return Job{}, errSourceChanged
			}
			if err != nil {
				return Job{}, err
			}
		}
		j, err := scanJob(tx.QueryRow(ctx, `
UPDATE jobs SET status = 'queued', attempts = 0, progress = 0, error = NULL, output = NULL, available_at = now(),
  lease_owner = NULL, lease_token_hash = NULL, lease_expires_at = NULL, heartbeat_at = NULL, completed_at = NULL,
  updated_at = now()
WHERE id = $1::uuid RETURNING `+jobCols, id))
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return Job{}, errAlreadyActive
		}
		if err != nil {
			return Job{}, fmt.Errorf("retry job: %w", err)
		}
		if pipelineKinds[kind] {
			tag, err := tx.Exec(ctx, `UPDATE productions SET status = 'processing', last_error = NULL, updated_at = now()
WHERE id = $1::uuid AND status = 'failed'`, productionID)
			if err != nil {
				return Job{}, err
			}
			if tag.RowsAffected() != 1 {
				return Job{}, errProductionState
			}
		}
		if kind == "render_package" {
			if err := restoreRenderStatus(ctx, tx, productionID); err != nil {
				return Job{}, err
			}
		}
		return j, nil
	})
}
