package productions

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"karaoke/internal/auth"
	"karaoke/internal/storage"
)

// Catalog removal: an admin takes a production out of the participant
// catalog (Unpublish), puts it back (Republish) or, once it is out of the
// catalog, deletes it with all its data (Delete). A deleted production's
// storage objects are purged by prefix: immediately and again by the deletion
// janitor until PurgeGrace has passed, so objects a worker was still
// uploading through a presigned URL are removed too.

// PurgeGrace is how long a purge is kept after the deletion. It exceeds every
// presigned upload URL lifetime, so no object can appear under a purged
// prefix after the last sweep.
const PurgeGrace = 30 * time.Minute

// purgeListLimit bounds one listing of one prefix; a larger prefix is
// finished by later sweeps.
const purgeListLimit = 1000

var (
	errNotPublished    = conflict("not_published", "The production has no published package")
	errStillPublished  = conflict("published", "Take the production out of the catalog before deleting it")
	errPurgeInProgress = conflict("production_id_in_use", "This production id is already used by another production")
)

// ObjectLister lists object keys under a prefix. The S3 store implements it;
// purging deleted productions needs it.
type ObjectLister interface {
	List(ctx context.Context, prefix string, limit int) ([]string, error)
}

// PurgePrefixes are the storage key spaces owned by one production.
func PurgePrefixes(productionID string) []string {
	return []string{
		"productions/" + productionID + "/",
		"packages/" + productionID + "/",
		storage.SourcePrefix(productionID),
		CoverUploadPrefix(productionID),
	}
}

// Unpublish (admin only) hides a published production from the participant
// catalog, player, favorites and history. Packages, revisions and files are
// kept. Repeating it is a no-op.
func (s *Service) Unpublish(ctx context.Context, actor auth.User, id string) (Production, error) {
	return s.setUnpublished(ctx, actor, id, true)
}

// Republish (admin only) returns an unpublished production to the catalog
// with its latest package. Repeating it is a no-op.
func (s *Service) Republish(ctx context.Context, actor auth.User, id string) (Production, error) {
	return s.setUnpublished(ctx, actor, id, false)
}

func (s *Service) setUnpublished(ctx context.Context, actor auth.User, id string, hide bool) (Production, error) {
	if actor.Role != auth.RoleAdmin {
		return Production{}, ErrForbidden
	}
	p, err := s.load(ctx, actor, id)
	if err != nil {
		return Production{}, err
	}
	p, err = s.repo.SetUnpublished(ctx, p.ID, hide)
	if errors.Is(err, errNoRows) {
		return Production{}, ErrNotFound
	}
	return p, err
}

// Delete (admin only) removes a production that is not in the participant
// catalog: its revisions, jobs (active ones included, so their workers lose
// the lease), assets, packages, source, covers, favorites and history. The
// storage objects are purged right away; what fails is retried by the
// deletion janitor. A production in the catalog is refused (409 published).
func (s *Service) Delete(ctx context.Context, actor auth.User, id string) (DeleteResult, error) {
	if actor.Role != auth.RoleAdmin {
		return DeleteResult{}, ErrForbidden
	}
	p, err := s.load(ctx, actor, id)
	if err != nil {
		return DeleteResult{}, err
	}
	if err := s.repo.DeleteProduction(ctx, p.ID, actor.ID); err != nil {
		if errors.Is(err, errNoRows) {
			return DeleteResult{}, ErrNotFound
		}
		return DeleteResult{}, err
	}
	// The immediate pass is best effort: the purge row stays until the grace
	// period has passed, and the janitor finishes it.
	if _, err := s.purge(ctx, p.ID, defaultJanitorObjectTimeout, false); err != nil {
		log.Printf("productions: purge %s after delete: %v", p.ID, err)
	}
	return DeleteResult{CleanupPending: true}, nil
}

// SetUnpublished sets or clears unpublished_at under the production row lock.
// Hiding requires a published package. updated_at changes only with the state.
func (r *Repository) SetUnpublished(ctx context.Context, id string, hide bool) (Production, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return Production{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var hasPackages bool
	err = tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM packages WHERE production_id = $1::uuid)
FROM productions WHERE id = $1::uuid FOR UPDATE`, id).Scan(&hasPackages)
	if errors.Is(err, pgx.ErrNoRows) {
		return Production{}, errNoRows
	}
	if err != nil {
		return Production{}, err
	}
	if hide && !hasPackages {
		return Production{}, errNotPublished
	}
	p, err := scanProduction(tx.QueryRow(ctx, `
UPDATE productions SET
  unpublished_at = CASE WHEN $2 THEN COALESCE(unpublished_at, now()) ELSE NULL END,
  updated_at = CASE WHEN (unpublished_at IS NOT NULL) = $2 THEN updated_at ELSE now() END
WHERE id = $1::uuid
RETURNING `+productionCols, id, hide))
	if err != nil {
		return Production{}, err
	}
	return p, tx.Commit(ctx)
}

// DeleteProduction deletes the production and every row that belongs to it in
// dependency order and records its storage purge, in one transaction under
// the production row lock. A production in the catalog (packages and no
// unpublished_at) is refused.
func (r *Repository) DeleteProduction(ctx context.Context, id, requestedBy string) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var inCatalog bool
	err = tx.QueryRow(ctx, `SELECT unpublished_at IS NULL AND EXISTS (SELECT 1 FROM packages WHERE production_id = $1::uuid)
FROM productions WHERE id = $1::uuid FOR UPDATE`, id).Scan(&inCatalog)
	if errors.Is(err, pgx.ErrNoRows) {
		return errNoRows
	}
	if err != nil {
		return err
	}
	if inCatalog {
		return errStillPublished
	}
	// Packages and their assets are immutable (triggers); this transaction-local
	// setting lets exactly this production's rows be deleted (migration 12).
	if _, err := tx.Exec(ctx, `SELECT set_config('karaoke.deleting_production', $1, true)`, id); err != nil {
		return err
	}
	for _, stmt := range []string{
		`UPDATE productions SET current_revision_id = NULL, published_revision_id = NULL, source_id = NULL WHERE id = $1::uuid`,
		`DELETE FROM packages WHERE production_id = $1::uuid`,
		`DELETE FROM jobs WHERE production_id = $1::uuid`,
		`DELETE FROM assets WHERE production_id = $1::uuid`,
		`DELETE FROM revisions WHERE production_id = $1::uuid`,
		// Sources, upload tickets, favorites and history cascade.
		`DELETE FROM productions WHERE id = $1::uuid`,
	} {
		if _, err := tx.Exec(ctx, stmt, id); err != nil {
			return fmt.Errorf("delete production: %w", err)
		}
	}
	if _, err := tx.Exec(ctx, `
INSERT INTO production_purges (production_id, requested_by) VALUES ($1::uuid, $2::uuid)
ON CONFLICT (production_id) DO NOTHING`, id, requestedBy); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

type purgeOutcome int

const (
	purgeSkipped purgeOutcome = iota // locked by a concurrent pass or already finished
	purgeDone                        // nothing left and the grace period passed: row removed
	purgeWaiting                     // pass succeeded; kept for the grace period or more objects
	purgeFailed                      // storage failed; attempt and error recorded
	purgeDropped                     // the production exists again: nothing deleted, row removed
)

// purge runs one pass over a deleted production's prefixes while holding its
// purge row lock: it lists and deletes every object found. The row is removed
// once a pass found nothing to delete and PurgeGrace has passed since the
// deletion. A production row with the same id (never expected: Create refuses
// an id with a pending purge) stops the purge without touching storage.
func (s *Service) purge(ctx context.Context, productionID string, objectTimeout time.Duration, skipLocked bool) (purgeOutcome, error) {
	lister, ok := s.store.(ObjectLister)
	if !ok {
		return purgeSkipped, errors.New("object store cannot list objects")
	}
	tx, err := s.repo.pool.Begin(ctx)
	if err != nil {
		return purgeSkipped, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	lock := "FOR UPDATE"
	if skipLocked {
		lock += " SKIP LOCKED"
	}
	var created time.Time
	var exists bool
	err = tx.QueryRow(ctx, `SELECT created_at, EXISTS (SELECT 1 FROM productions WHERE id = $1::uuid)
FROM production_purges WHERE production_id = $1::uuid `+lock, productionID).Scan(&created, &exists)
	if errors.Is(err, pgx.ErrNoRows) {
		return purgeSkipped, nil
	}
	if err != nil {
		return purgeSkipped, err
	}
	if exists {
		log.Printf("productions: purge %s dropped: the production exists", productionID)
		if _, err := tx.Exec(ctx, `DELETE FROM production_purges WHERE production_id = $1::uuid`, productionID); err != nil {
			return purgeSkipped, err
		}
		return purgeDropped, tx.Commit(ctx)
	}
	found, perr := s.purgePass(ctx, lister, productionID, objectTimeout)
	switch {
	case perr != nil:
		msg := perr.Error()
		if len(msg) > maxDeleteErrLen {
			msg = msg[:maxDeleteErrLen]
		}
		_, err = tx.Exec(ctx, `UPDATE production_purges SET attempts = attempts + 1, last_error = $2, last_attempt_at = now()
WHERE production_id = $1::uuid`, productionID, msg)
		if err == nil {
			err = tx.Commit(ctx)
		}
		return purgeFailed, err
	case found == 0 && s.now().Sub(created) >= PurgeGrace:
		if _, err := tx.Exec(ctx, `DELETE FROM production_purges WHERE production_id = $1::uuid`, productionID); err != nil {
			return purgeSkipped, err
		}
		return purgeDone, tx.Commit(ctx)
	default:
		if _, err := tx.Exec(ctx, `UPDATE production_purges SET last_error = NULL, last_attempt_at = now() WHERE production_id = $1::uuid`, productionID); err != nil {
			return purgeSkipped, err
		}
		return purgeWaiting, tx.Commit(ctx)
	}
}

// purgePass deletes what one listing of each prefix returns and reports how
// many objects it found.
func (s *Service) purgePass(ctx context.Context, lister ObjectLister, productionID string, objectTimeout time.Duration) (int, error) {
	found := 0
	for _, prefix := range PurgePrefixes(productionID) {
		lctx, cancel := context.WithTimeout(ctx, objectTimeout)
		keys, err := lister.List(lctx, prefix, purgeListLimit)
		cancel()
		if err != nil {
			return found, fmt.Errorf("list %s: %w", prefix, err)
		}
		for _, key := range keys {
			if !strings.HasPrefix(key, prefix) {
				return found, fmt.Errorf("list %s returned foreign key %q", prefix, key)
			}
			found++
			dctx, cancel := context.WithTimeout(ctx, objectTimeout)
			err := s.store.Delete(dctx, key)
			cancel()
			if err != nil {
				return found, fmt.Errorf("delete %s: %w", key, err)
			}
		}
	}
	return found, nil
}

// purgeCandidates lists up to limit pending purges, least attempted and
// oldest first.
func (r *Repository) purgeCandidates(ctx context.Context, limit int) ([]string, error) {
	rows, err := r.pool.Query(ctx, `SELECT production_id::text FROM production_purges
ORDER BY attempts, created_at, production_id LIMIT $1`, limit)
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

// PurgeResult counts what one sweep did with pending production purges.
type PurgeResult struct {
	Done    int // finished and removed
	Waiting int // pass succeeded, kept for the grace period or more objects
	Failed  int // storage failed; retried by the next sweep
	Dropped int // the production exists; removed without deleting anything
	Skipped int // locked by a concurrent pass
}

// SweepPurges runs one pass over up to Batch pending production purges.
func (s *Service) SweepPurges(ctx context.Context, opts JanitorOptions) (PurgeResult, error) {
	opts = opts.withDefaults()
	ids, err := s.repo.purgeCandidates(ctx, opts.Batch)
	if err != nil {
		return PurgeResult{}, err
	}
	var res PurgeResult
	for _, id := range ids {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		outcome, err := s.purge(ctx, id, opts.ObjectTimeout, true)
		if err != nil {
			return res, err
		}
		switch outcome {
		case purgeDone:
			res.Done++
		case purgeWaiting:
			res.Waiting++
		case purgeFailed:
			res.Failed++
		case purgeDropped:
			res.Dropped++
		case purgeSkipped:
			res.Skipped++
		}
	}
	return res, nil
}
