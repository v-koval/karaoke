// Package library manages only the authenticated actor's favorites and history.
package library

import (
	"context"
	"errors"
	"time"

	"karaoke/internal/auth"
	"karaoke/internal/catalog"
)

type FavoriteList struct {
	Items      []catalog.Item `json:"items"`
	NextCursor *string        `json:"next_cursor"`
}

type HistoryItem struct {
	catalog.Item
	LastOpenedAt time.Time `json:"last_opened_at"`
}

type HistoryList struct {
	Items      []HistoryItem `json:"items"`
	NextCursor *string       `json:"next_cursor"`
}

type OpenResult struct {
	ProductionID string    `json:"production_id"`
	LastOpenedAt time.Time `json:"last_opened_at"`
}

// API is the actor-scoped surface consumed by HTTP routing.
type API interface {
	ListFavorites(ctx context.Context, actor auth.User, cursor string, limit int) (FavoriteList, error)
	AddFavorite(ctx context.Context, actor auth.User, productionID string) (bool, error)
	RemoveFavorite(ctx context.Context, actor auth.User, productionID string) error
	ListHistory(ctx context.Context, actor auth.User, cursor string, limit int) (HistoryList, error)
	RecordOpen(ctx context.Context, actor auth.User, productionID string) (OpenResult, error)
	DeleteHistory(ctx context.Context, actor auth.User, productionID string) error
	ClearHistory(ctx context.Context, actor auth.User) error
}

var (
	ErrInvalidLimit = errors.New("library: invalid limit")
	ErrNotFound     = errors.New("library: production not found")
)
