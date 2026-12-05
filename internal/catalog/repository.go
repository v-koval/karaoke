package catalog

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

type Repository struct{ pool *pgxpool.Pool }

func NewRepository(pool *pgxpool.Pool) *Repository { return &Repository{pool: pool} }

const latestPackageProjection = `
FROM productions p
JOIN LATERAL (
  SELECT pk.id, pk.duration_ms, pk.accompaniment_mode, pk.created_at
  FROM packages pk
  WHERE pk.production_id = p.id
    AND pk.created_at <= COALESCE($2::timestamptz, statement_timestamp())
  ORDER BY pk.created_at DESC, pk.id DESC
  LIMIT 1
) latest ON true
LEFT JOIN favorites fav
  ON fav.production_id = p.id AND fav.user_id = $1::uuid`

const catalogItemColumns = `SELECT p.id::text, p.title, p.artist, p.language,
latest.duration_ms, latest.accompaniment_mode, latest.created_at, (fav.user_id IS NOT NULL), statement_timestamp()`

type rowScanner interface{ Scan(...any) error }

func scanItem(row rowScanner) (Item, time.Time, error) {
	var item Item
	var statementAt time.Time
	err := row.Scan(&item.ProductionID, &item.Title, &item.Artist, &item.Language,
		&item.DurationMS, &item.AccompanimentMode, &item.PublishedAt, &item.IsFavorite, &statementAt)
	return item, statementAt, err
}

func (r *Repository) queryItems(ctx context.Context, query string, args ...any) ([]Item, time.Time, error) {
	rows, err := r.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, time.Time{}, err
	}
	defer rows.Close()
	items := []Item{}
	var statementAt time.Time
	for rows.Next() {
		item, rowStatementAt, err := scanItem(rows)
		if err != nil {
			return nil, time.Time{}, err
		}
		statementAt = rowStatementAt
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, time.Time{}, err
	}
	return items, statementAt, nil
}

func (r *Repository) List(ctx context.Context, actorID string, filter ListFilter) (ListResult, error) {
	filter, err := normalizeListFilter(filter)
	if err != nil {
		return ListResult{}, err
	}
	if !canonicalUUID(actorID) {
		return ListResult{}, fmt.Errorf("%w: invalid actor ID", ErrInvalidFilter)
	}
	args := []any{actorID, nil}
	var snapshotAt time.Time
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
	if filter.Cursor != "" {
		cursor, err := DecodeKeyset(filter.Cursor, filter.Sort, filterFingerprint(filter), sortValueCount(filter.Sort))
		if err != nil {
			return ListResult{}, err
		}
		snapshotAt, _ = time.Parse(time.RFC3339Nano, cursor.SnapshotAt)
		args[1] = snapshotAt
		id := argument(cursor.ProductionID)
		switch filter.Sort {
		case "newest":
			publishedAt, _ := time.Parse(time.RFC3339Nano, cursor.Values[0])
			where = append(where, "(latest.created_at, p.id) < ("+argument(publishedAt)+"::timestamptz, "+id+"::uuid)")
		case "title":
			where = append(where, "(lower(p.title), p.id) > ("+argument(cursor.Values[0])+", "+id+"::uuid)")
		case "artist":
			where = append(where, "(lower(p.artist), lower(p.title), p.id) > ("+
				argument(cursor.Values[0])+", "+argument(cursor.Values[1])+", "+id+"::uuid)")
		}
	}
	var query strings.Builder
	query.WriteString(catalogItemColumns)
	query.WriteString(latestPackageProjection)
	if len(where) != 0 {
		query.WriteString(" WHERE ")
		query.WriteString(strings.Join(where, " AND "))
	}
	switch filter.Sort {
	case "newest":
		query.WriteString(" ORDER BY latest.created_at DESC, p.id DESC")
	case "title":
		query.WriteString(" ORDER BY lower(p.title) ASC, p.id ASC")
	case "artist":
		query.WriteString(" ORDER BY lower(p.artist) ASC, lower(p.title) ASC, p.id ASC")
	}
	query.WriteString(" LIMIT " + argument(filter.Limit+1))
	items, statementAt, err := r.queryItems(ctx, query.String(), args...)
	if err != nil {
		return ListResult{}, err
	}
	result := ListResult{Items: items, SnapshotAt: statementAt}
	if filter.Cursor != "" {
		result.SnapshotAt = snapshotAt
	}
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
		Kind: filter.Sort, Values: values, ProductionID: last.ProductionID, Fingerprint: filterFingerprint(filter),
		SnapshotAt: result.SnapshotAt.UTC().Format(time.RFC3339Nano),
	})
	if err != nil {
		return ListResult{}, err
	}
	result.NextCursor = &encoded
	return result, nil
}

// ListByProductions resolves the same safe latest-package projection for the
// library composer. Productions without any package are omitted.
func (r *Repository) ListByProductions(ctx context.Context, actorID string, ids []string) (map[string]Item, error) {
	result := map[string]Item{}
	if len(ids) == 0 {
		return result, nil
	}
	if !canonicalUUID(actorID) {
		return nil, fmt.Errorf("%w: invalid actor ID", ErrInvalidFilter)
	}
	args := []any{actorID, nil}
	placeholders := make([]string, len(ids))
	for i, id := range ids {
		if !canonicalUUID(id) {
			return nil, fmt.Errorf("%w: invalid production ID", ErrInvalidFilter)
		}
		args = append(args, id)
		placeholders[i] = fmt.Sprintf("$%d::uuid", len(args))
	}
	query := catalogItemColumns + latestPackageProjection + " WHERE p.id IN (" + strings.Join(placeholders, ",") + ")"
	items, _, err := r.queryItems(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	for _, item := range items {
		result[item.ProductionID] = item
	}
	return result, nil
}

func escapeLike(value string) string {
	value = strings.ReplaceAll(value, `\`, `\\`)
	value = strings.ReplaceAll(value, `%`, `\%`)
	return strings.ReplaceAll(value, `_`, `\_`)
}
