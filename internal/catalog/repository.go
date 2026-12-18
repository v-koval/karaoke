package catalog

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Repository struct{ pool *pgxpool.Pool }

func NewRepository(pool *pgxpool.Pool) *Repository { return &Repository{pool: pool} }

const (
	traversalTTL          = time.Hour
	traversalCleanupLimit = 100
	// traversalsPerUser caps stored snapshots per user, so looping on the first
	// catalog page cannot grow catalog_traversals without bound. Starting a new
	// traversal evicts the user's oldest beyond this count; the five most recent
	// cursors (e.g. a few tabs or filter changes) keep working, and a client
	// holding an evicted cursor gets invalid_cursor and restarts from page 1.
	traversalsPerUser = 5
)

// latestPackageLateral selects a production's latest package. An unpublished
// production (unpublished_at set by an admin) has none here, so it is left
// out of the catalog, the player, favorites and history alike.
const latestPackageLateral = `JOIN LATERAL (
  SELECT pk.id, pk.duration_ms, pk.accompaniment_mode, pk.created_at
  FROM packages pk
  WHERE pk.production_id = p.id AND p.unpublished_at IS NULL
  ORDER BY pk.created_at DESC, pk.id DESC
  LIMIT 1
) latest ON true`

const latestPackageProjection = `
FROM productions p
` + latestPackageLateral + `
LEFT JOIN favorites fav
  ON fav.production_id = p.id AND fav.user_id = $1::uuid`

const catalogItemColumns = `SELECT p.id::text, p.title, p.artist, p.language,
latest.duration_ms, latest.accompaniment_mode, latest.created_at, (fav.user_id IS NOT NULL)`

const traversalEntryColumns = `entry.production_id::text, entry.title, entry.artist, entry.language,
entry.duration_ms, entry.accompaniment_mode, entry.published_at, entry.is_favorite`

const traversalEntryTypes = `jsonb_to_recordset(t.items) AS entry(
  production_id uuid, title text, artist text, language text, duration_ms bigint,
  accompaniment_mode text, published_at timestamptz, is_favorite boolean
)`

type rowScanner interface{ Scan(...any) error }

func scanItem(row rowScanner) (Item, error) {
	var item Item
	err := row.Scan(&item.ProductionID, &item.Title, &item.Artist, &item.Language,
		&item.DurationMS, &item.AccompanimentMode, &item.PublishedAt, &item.IsFavorite)
	return item, err
}

func (r *Repository) List(ctx context.Context, actorID string, filter ListFilter) (ListResult, error) {
	filter, err := normalizeListFilter(filter)
	if err != nil {
		return ListResult{}, err
	}
	if !canonicalUUID(actorID) {
		return ListResult{}, fmt.Errorf("%w: invalid actor ID", ErrInvalidFilter)
	}
	fingerprint := filterFingerprint(filter)
	if filter.Cursor == "" {
		return r.startTraversal(ctx, actorID, filter, fingerprint)
	}
	cursor, err := DecodeKeyset(filter.Cursor, filter.Sort, fingerprint, sortValueCount(filter.Sort))
	if err != nil {
		return ListResult{}, err
	}
	result, err := readTraversalPage(ctx, r.pool, actorID, cursor.TraversalID, fingerprint, filter, &cursor)
	if err != nil {
		return ListResult{}, err
	}
	if len(result.Items) == 0 {
		valid, err := r.traversalValid(ctx, actorID, cursor.TraversalID, fingerprint)
		if err != nil {
			return ListResult{}, err
		}
		if !valid {
			return ListResult{}, fmt.Errorf("%w: traversal is missing, expired, or does not match the actor and filters", ErrInvalidCursor)
		}
	}
	return result, nil
}

func (r *Repository) startTraversal(ctx context.Context, actorID string, filter ListFilter, fingerprint string) (ListResult, error) {
	traversalID, err := newTraversalID()
	if err != nil {
		return ListResult{}, err
	}
	return r.insertTraversalPage(ctx, actorID, traversalID, filter, fingerprint)
}

func newTraversalID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate traversal ID: %w", err)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

// insertTraversalPage persists every matching item and reads the first page in
// one statement/implicit transaction. Its single MVCC statement snapshot keeps
// late-committing publications out regardless of their created_at values.
// Persistence is bounded: single-page results are not stored and each user
// keeps at most traversalsPerUser traversals (see the const block).
func (r *Repository) insertTraversalPage(ctx context.Context, actorID, traversalID string,
	filter ListFilter, fingerprint string) (ListResult, error) {
	args := []any{actorID, traversalID, fingerprint, time.Now().UTC().Add(traversalTTL)}
	argument := func(value any) string {
		args = append(args, value)
		return fmt.Sprintf("$%d", len(args))
	}
	where := []string{}
	if filter.Language != "" {
		where = append(where, "p.language = "+argument(filter.Language))
	}
	if filter.AccompanimentMode != "" {
		where = append(where, "latest.accompaniment_mode = "+argument(filter.AccompanimentMode))
	}
	if filter.Query != "" {
		placeholder := argument(escapeLike(filter.Query))
		where = append(where, `(lower(p.title) LIKE '%' || `+placeholder+` || '%' ESCAPE '\' OR `+
			`lower(p.artist) LIKE '%' || `+placeholder+` || '%' ESCAPE '\')`)
	}
	query := `WITH snapshot AS (
SELECT COALESCE(jsonb_agg(jsonb_build_object(
  'production_id', p.id::text, 'title', p.title, 'artist', p.artist, 'language', p.language,
  'duration_ms', latest.duration_ms, 'accompaniment_mode', latest.accompaniment_mode,
  'published_at', latest.created_at, 'is_favorite', (fav.user_id IS NOT NULL)
)), '[]'::jsonb) AS items, count(*) AS total` + latestPackageProjection
	if len(where) != 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	// A result that fits on the first page has no next cursor, so nothing is
	// persisted for it. Otherwise the new traversal replaces the user's oldest
	// ones beyond traversalsPerUser. Every CTE shares one statement snapshot, so
	// the DELETE sees only pre-existing rows and keeps the newest
	// traversalsPerUser-1 of them next to the new one.
	query += `), traversal AS (
INSERT INTO catalog_traversals(id,user_id,filter_fingerprint,items,expires_at)
SELECT $2::uuid, $1::uuid, $3, s.items, $4::timestamptz FROM snapshot s WHERE s.total > ` + argument(filter.Limit) + `
RETURNING id
), pruned AS (
DELETE FROM catalog_traversals old
WHERE old.user_id = $1::uuid AND EXISTS (SELECT 1 FROM traversal) AND old.id IN (
  SELECT id FROM catalog_traversals WHERE user_id = $1::uuid
  ORDER BY created_at DESC, id DESC OFFSET ` + fmt.Sprint(traversalsPerUser-1) + `
)
) SELECT ` + traversalEntryColumns + `
FROM snapshot t CROSS JOIN LATERAL ` + traversalEntryTypes
	query += traversalOrderAndLimit(filter, argument)
	rows, err := r.pool.Query(ctx, query, args...)
	if err != nil {
		return ListResult{}, err
	}
	result, err := scanTraversalRows(rows, traversalID, filter)
	if err == nil && result.NextCursor == nil {
		result.TraversalID = "" // nothing was persisted
	}
	return result, err
}

type queryer interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

func traversalOrderAndLimit(filter ListFilter, argument func(any) string) string {
	query := ""
	switch filter.Sort {
	case "newest":
		query = " ORDER BY entry.published_at DESC, entry.production_id DESC"
	case "title":
		query = " ORDER BY lower(entry.title) ASC, entry.production_id ASC"
	case "artist":
		query = " ORDER BY lower(entry.artist) ASC, lower(entry.title) ASC, entry.production_id ASC"
	}
	return query + " LIMIT " + argument(filter.Limit+1)
}

func scanTraversalRows(rows pgx.Rows, traversalID string, filter ListFilter) (ListResult, error) {
	defer rows.Close()
	items := []Item{}
	for rows.Next() {
		item, err := scanItem(rows)
		if err != nil {
			return ListResult{}, err
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return ListResult{}, err
	}
	return makeTraversalPage(items, traversalID, filter)
}

func readTraversalPage(ctx context.Context, db queryer, actorID, traversalID, fingerprint string,
	filter ListFilter, cursor *KeysetCursor) (ListResult, error) {
	args := []any{actorID, traversalID, fingerprint}
	argument := func(value any) string {
		args = append(args, value)
		return fmt.Sprintf("$%d", len(args))
	}
	// A traversal is a snapshot, but a production unpublished or deleted
	// since then must not be served from it: entries are re-checked against
	// the live catalog state. Keyset paging stays exact (only filtering).
	where := []string{
		"t.user_id = $1::uuid", "t.id = $2::uuid", "t.filter_fingerprint = $3", "t.expires_at > statement_timestamp()",
		"EXISTS (SELECT 1 FROM productions lp WHERE lp.id = entry.production_id AND lp.unpublished_at IS NULL)",
	}
	if cursor != nil {
		id := argument(cursor.ProductionID)
		switch filter.Sort {
		case "newest":
			publishedAt, _ := time.Parse(time.RFC3339Nano, cursor.Values[0])
			where = append(where, "(entry.published_at, entry.production_id) < ("+argument(publishedAt)+"::timestamptz, "+id+"::uuid)")
		case "title":
			where = append(where, "(lower(entry.title), entry.production_id) > ("+argument(cursor.Values[0])+", "+id+"::uuid)")
		case "artist":
			where = append(where, "(lower(entry.artist), lower(entry.title), entry.production_id) > ("+
				argument(cursor.Values[0])+", "+argument(cursor.Values[1])+", "+id+"::uuid)")
		}
	}
	query := `SELECT ` + traversalEntryColumns + `
FROM catalog_traversals t CROSS JOIN LATERAL ` + traversalEntryTypes + `
WHERE ` + strings.Join(where, " AND ")
	query += traversalOrderAndLimit(filter, argument)
	rows, err := db.Query(ctx, query, args...)
	if err != nil {
		return ListResult{}, err
	}
	return scanTraversalRows(rows, traversalID, filter)
}

func makeTraversalPage(items []Item, traversalID string, filter ListFilter) (ListResult, error) {
	result := ListResult{Items: items, TraversalID: traversalID}
	if len(items) <= filter.Limit {
		return result, nil
	}
	result.Items = items[:filter.Limit]
	last := result.Items[len(result.Items)-1]
	var values []string
	switch filter.Sort {
	case "newest":
		values = []string{last.PublishedAt.UTC().Format(time.RFC3339Nano)}
	case "title":
		values = []string{strings.ToLower(last.Title)}
	case "artist":
		values = []string{strings.ToLower(last.Artist), strings.ToLower(last.Title)}
	}
	encoded, err := EncodeKeyset(KeysetCursor{
		Kind: filter.Sort, Values: values, ProductionID: last.ProductionID,
		Fingerprint: filterFingerprint(filter), TraversalID: traversalID,
	})
	if err != nil {
		return ListResult{}, err
	}
	result.NextCursor = &encoded
	return result, nil
}

func (r *Repository) traversalValid(ctx context.Context, actorID, traversalID, fingerprint string) (bool, error) {
	var valid bool
	err := r.pool.QueryRow(ctx, `SELECT EXISTS(
		SELECT 1 FROM catalog_traversals
		WHERE user_id=$1::uuid AND id=$2::uuid AND filter_fingerprint=$3 AND expires_at > statement_timestamp()
	)`, actorID, traversalID, fingerprint).Scan(&valid)
	return valid, err
}

// ListByProductions resolves the current safe latest-package projection for
// the library composer. Productions without any package are omitted.
func (r *Repository) ListByProductions(ctx context.Context, actorID string, ids []string) (map[string]Item, error) {
	result := map[string]Item{}
	if len(ids) == 0 {
		return result, nil
	}
	if !canonicalUUID(actorID) {
		return nil, fmt.Errorf("%w: invalid actor ID", ErrInvalidFilter)
	}
	args := []any{actorID}
	placeholders := make([]string, len(ids))
	for i, id := range ids {
		if !canonicalUUID(id) {
			return nil, fmt.Errorf("%w: invalid production ID", ErrInvalidFilter)
		}
		args = append(args, id)
		placeholders[i] = fmt.Sprintf("$%d::uuid", len(args))
	}
	rows, err := r.pool.Query(ctx, catalogItemColumns+latestPackageProjection+
		" WHERE p.id IN ("+strings.Join(placeholders, ",")+")", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		item, err := scanItem(rows)
		if err != nil {
			return nil, err
		}
		result[item.ProductionID] = item
	}
	return result, rows.Err()
}

// Player returns one latest package and its production metadata from a single
// SQL statement snapshot. Missing, malformed and package-less IDs are all 404.
func (r *Repository) Player(ctx context.Context, productionID string) (PlayerSnapshot, error) {
	if !canonicalUUID(productionID) {
		return PlayerSnapshot{}, ErrNotFound
	}
	var snapshot PlayerSnapshot
	err := r.pool.QueryRow(ctx, `SELECT p.id::text, latest.id::text, p.title, p.artist, p.language,
		latest.duration_ms, latest.accompaniment_mode
	FROM productions p
	`+latestPackageLateral+`
	WHERE p.id = $1::uuid`, productionID).Scan(&snapshot.ProductionID, &snapshot.PackageID,
		&snapshot.Title, &snapshot.Artist, &snapshot.Language, &snapshot.DurationMS, &snapshot.AccompanimentMode)
	if errors.Is(err, pgx.ErrNoRows) {
		return PlayerSnapshot{}, ErrNotFound
	}
	return snapshot, err
}

// SweepTraversals deletes one bounded batch and never touches library rows.
func (r *Repository) SweepTraversals(ctx context.Context, now time.Time) (int64, error) {
	tag, err := r.pool.Exec(ctx, `WITH expired AS (
		SELECT id FROM catalog_traversals WHERE expires_at <= $1 ORDER BY expires_at, id LIMIT `+fmt.Sprint(traversalCleanupLimit)+`
	) DELETE FROM catalog_traversals t USING expired WHERE t.id=expired.id`, now)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

func escapeLike(value string) string {
	value = strings.ReplaceAll(value, `\`, `\\`)
	value = strings.ReplaceAll(value, `%`, `\%`)
	return strings.ReplaceAll(value, `_`, `\_`)
}
