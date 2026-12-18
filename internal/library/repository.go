package library

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"karaoke/internal/catalog"
)

// Repository composes actor-scoped library rows with the catalog's single
// latest-package projection. It never queries another actor's library rows.
type Repository struct {
	pool    *pgxpool.Pool
	catalog catalog.ProductionLister
}

func NewRepository(pool *pgxpool.Pool, projections catalog.ProductionLister) *Repository {
	return &Repository{pool: pool, catalog: projections}
}

func committedPackage(ctx context.Context, tx pgx.Tx, productionID string) error {
	var exists bool
	// An unpublished production is not in the catalog, so it cannot be
	// favorited or opened either.
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM packages k JOIN productions p ON p.id = k.production_id
WHERE k.production_id=$1::uuid AND p.unpublished_at IS NULL)`, productionID).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return ErrNotFound
	}
	return nil
}

func (r *Repository) AddFavorite(ctx context.Context, actorID, productionID string) (bool, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := committedPackage(ctx, tx, productionID); err != nil {
		return false, err
	}
	tag, err := tx.Exec(ctx, `INSERT INTO favorites(user_id,production_id) VALUES($1::uuid,$2::uuid)
		ON CONFLICT (user_id,production_id) DO NOTHING`, actorID, productionID)
	if err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

func (r *Repository) RemoveFavorite(ctx context.Context, actorID, productionID string) error {
	_, err := r.pool.Exec(ctx, `DELETE FROM favorites WHERE user_id=$1::uuid AND production_id=$2::uuid`, actorID, productionID)
	return err
}

func (r *Repository) RecordOpen(ctx context.Context, actorID, productionID string, openedAt time.Time) (OpenResult, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return OpenResult{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := committedPackage(ctx, tx, productionID); err != nil {
		return OpenResult{}, err
	}
	var stored time.Time
	err = tx.QueryRow(ctx, `INSERT INTO history(user_id,production_id,last_opened_at) VALUES($1::uuid,$2::uuid,$3)
		ON CONFLICT (user_id,production_id)
		DO UPDATE SET last_opened_at = CASE
		  WHEN EXCLUDED.last_opened_at > history.last_opened_at THEN EXCLUDED.last_opened_at
		  ELSE history.last_opened_at + interval '1 microsecond'
		END
		RETURNING last_opened_at`, actorID, productionID, openedAt).Scan(&stored)
	if err != nil {
		return OpenResult{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return OpenResult{}, err
	}
	return OpenResult{ProductionID: productionID, LastOpenedAt: stored.UTC()}, nil
}

func (r *Repository) DeleteHistory(ctx context.Context, actorID, productionID string) error {
	_, err := r.pool.Exec(ctx, `DELETE FROM history WHERE user_id=$1::uuid AND production_id=$2::uuid`, actorID, productionID)
	return err
}

func (r *Repository) ClearHistory(ctx context.Context, actorID string) error {
	_, err := r.pool.Exec(ctx, `DELETE FROM history WHERE user_id=$1::uuid`, actorID)
	return err
}

type favoriteEntry struct {
	productionID string
	createdAt    time.Time
}

type historyEntry struct {
	productionID string
	lastOpenedAt time.Time
}

func libraryCursorTimestamp(cursor *catalog.KeysetCursor) (time.Time, error) {
	encoded, err := catalog.EncodeKeyset(*cursor)
	if err != nil {
		return time.Time{}, err
	}
	decoded, err := catalog.DecodeKeyset(encoded, cursor.Kind, cursor.Fingerprint, 1)
	if err != nil {
		return time.Time{}, err
	}
	// DecodeKeyset has already enforced syntax and PostgreSQL's year range.
	return time.Parse(time.RFC3339Nano, decoded.Values[0])
}

func (r *Repository) ListFavorites(ctx context.Context, actorID string, cursor *catalog.KeysetCursor, limit int) (FavoriteList, error) {
	args := []any{actorID}
	query := `SELECT production_id::text, created_at FROM favorites WHERE user_id=$1::uuid`
	if cursor != nil {
		createdAt, err := libraryCursorTimestamp(cursor)
		if err != nil {
			return FavoriteList{}, err
		}
		args = append(args, createdAt, cursor.ProductionID)
		query += ` AND (created_at,production_id) < ($2::timestamptz,$3::uuid)`
	}
	args = append(args, limit+1)
	query += ` ORDER BY created_at DESC, production_id DESC LIMIT $` + fmt.Sprint(len(args))
	rows, err := r.pool.Query(ctx, query, args...)
	if err != nil {
		return FavoriteList{}, err
	}
	entries := []favoriteEntry{}
	for rows.Next() {
		var entry favoriteEntry
		if err := rows.Scan(&entry.productionID, &entry.createdAt); err != nil {
			rows.Close()
			return FavoriteList{}, err
		}
		entries = append(entries, entry)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return FavoriteList{}, err
	}
	ids := make([]string, len(entries))
	for i, entry := range entries {
		ids[i] = entry.productionID
	}
	projections, err := r.catalog.ListByProductions(ctx, actorID, ids)
	if err != nil {
		return FavoriteList{}, err
	}
	count := len(entries)
	if count > limit {
		count = limit
	}
	result := FavoriteList{Items: make([]catalog.Item, 0, count)}
	for _, entry := range entries[:count] {
		if item, ok := projections[entry.productionID]; ok {
			result.Items = append(result.Items, item)
		}
	}
	if len(entries) > limit {
		last := entries[limit-1]
		next, err := encodeLibraryCursor(actorID, "favorites", last.createdAt, last.productionID)
		if err != nil {
			return FavoriteList{}, err
		}
		result.NextCursor = &next
	}
	return result, nil
}

func (r *Repository) ListHistory(ctx context.Context, actorID string, cursor *catalog.KeysetCursor, limit int) (HistoryList, error) {
	args := []any{actorID}
	query := `SELECT production_id::text, last_opened_at FROM history WHERE user_id=$1::uuid`
	if cursor != nil {
		lastOpenedAt, err := libraryCursorTimestamp(cursor)
		if err != nil {
			return HistoryList{}, err
		}
		args = append(args, lastOpenedAt, cursor.ProductionID)
		query += ` AND (last_opened_at,production_id) < ($2::timestamptz,$3::uuid)`
	}
	args = append(args, limit+1)
	query += ` ORDER BY last_opened_at DESC, production_id DESC LIMIT $` + fmt.Sprint(len(args))
	rows, err := r.pool.Query(ctx, query, args...)
	if err != nil {
		return HistoryList{}, err
	}
	entries := []historyEntry{}
	for rows.Next() {
		var entry historyEntry
		if err := rows.Scan(&entry.productionID, &entry.lastOpenedAt); err != nil {
			rows.Close()
			return HistoryList{}, err
		}
		entries = append(entries, entry)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return HistoryList{}, err
	}
	ids := make([]string, len(entries))
	for i, entry := range entries {
		ids[i] = entry.productionID
	}
	projections, err := r.catalog.ListByProductions(ctx, actorID, ids)
	if err != nil {
		return HistoryList{}, err
	}
	count := len(entries)
	if count > limit {
		count = limit
	}
	result := HistoryList{Items: make([]HistoryItem, 0, count)}
	for _, entry := range entries[:count] {
		if item, ok := projections[entry.productionID]; ok {
			result.Items = append(result.Items, HistoryItem{Item: item, LastOpenedAt: entry.lastOpenedAt.UTC()})
		}
	}
	if len(entries) > limit {
		last := entries[limit-1]
		next, err := encodeLibraryCursor(actorID, "history", last.lastOpenedAt, last.productionID)
		if err != nil {
			return HistoryList{}, err
		}
		result.NextCursor = &next
	}
	return result, nil
}

func encodeLibraryCursor(actorID, kind string, timestamp time.Time, productionID string) (string, error) {
	return catalog.EncodeKeyset(catalog.KeysetCursor{
		Kind: kind, Values: []string{timestamp.UTC().Format(time.RFC3339Nano)},
		ProductionID: productionID, Fingerprint: libraryFingerprint(actorID, kind),
	})
}
