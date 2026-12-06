package library

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"sync"
	"time"

	"karaoke/internal/auth"
	"karaoke/internal/catalog"
)

const (
	defaultLibraryLimit = 24
	maximumLibraryLimit = 100
)

var libraryUUIDPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// Store is the actor-scoped persistence boundary used by Service.
type Store interface {
	ListFavorites(ctx context.Context, actorID string, cursor *catalog.KeysetCursor, limit int) (FavoriteList, error)
	AddFavorite(ctx context.Context, actorID, productionID string) (bool, error)
	RemoveFavorite(ctx context.Context, actorID, productionID string) error
	ListHistory(ctx context.Context, actorID string, cursor *catalog.KeysetCursor, limit int) (HistoryList, error)
	RecordOpen(ctx context.Context, actorID, productionID string, openedAt time.Time) (OpenResult, error)
	DeleteHistory(ctx context.Context, actorID, productionID string) error
	ClearHistory(ctx context.Context, actorID string) error
}

type Options struct {
	Now func() time.Time
}

type Service struct {
	repo Store
	now  func() time.Time

	clockMu  sync.Mutex
	lastOpen time.Time
}

func NewService(repo Store, opts Options) *Service {
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	return &Service{repo: repo, now: now}
}

var _ API = (*Service)(nil)

func normalizeLibraryLimit(limit int) (int, error) {
	if limit == 0 {
		return defaultLibraryLimit, nil
	}
	if limit < 1 || limit > maximumLibraryLimit {
		return 0, fmt.Errorf("%w: must be between 1 and %d", ErrInvalidLimit, maximumLibraryLimit)
	}
	return limit, nil
}

func libraryFingerprint(actorID, kind string) string {
	hash := sha256.Sum256([]byte(actorID + "\x00" + kind))
	return hex.EncodeToString(hash[:])
}

func (s *Service) ListFavorites(ctx context.Context, actor auth.User, rawCursor string, limit int) (FavoriteList, error) {
	limit, err := normalizeLibraryLimit(limit)
	if err != nil {
		return FavoriteList{}, err
	}
	var cursor *catalog.KeysetCursor
	if rawCursor != "" {
		decoded, err := catalog.DecodeKeyset(rawCursor, "favorites", libraryFingerprint(actor.ID, "favorites"), 1)
		if err != nil {
			return FavoriteList{}, err
		}
		cursor = &decoded
	}
	result, err := s.repo.ListFavorites(ctx, actor.ID, cursor, limit)
	if err != nil {
		return FavoriteList{}, err
	}
	if result.Items == nil {
		result.Items = []catalog.Item{}
	}
	return result, nil
}

func (s *Service) AddFavorite(ctx context.Context, actor auth.User, productionID string) (bool, error) {
	if !libraryUUIDPattern.MatchString(productionID) {
		return false, ErrNotFound
	}
	return s.repo.AddFavorite(ctx, actor.ID, productionID)
}

func (s *Service) RemoveFavorite(ctx context.Context, actor auth.User, productionID string) error {
	if !libraryUUIDPattern.MatchString(productionID) {
		return nil
	}
	return s.repo.RemoveFavorite(ctx, actor.ID, productionID)
}

func (s *Service) ListHistory(ctx context.Context, actor auth.User, rawCursor string, limit int) (HistoryList, error) {
	limit, err := normalizeLibraryLimit(limit)
	if err != nil {
		return HistoryList{}, err
	}
	var cursor *catalog.KeysetCursor
	if rawCursor != "" {
		decoded, err := catalog.DecodeKeyset(rawCursor, "history", libraryFingerprint(actor.ID, "history"), 1)
		if err != nil {
			return HistoryList{}, err
		}
		cursor = &decoded
	}
	result, err := s.repo.ListHistory(ctx, actor.ID, cursor, limit)
	if err != nil {
		return HistoryList{}, err
	}
	if result.Items == nil {
		result.Items = []HistoryItem{}
	}
	return result, nil
}

func (s *Service) RecordOpen(ctx context.Context, actor auth.User, productionID string) (OpenResult, error) {
	if !libraryUUIDPattern.MatchString(productionID) {
		return OpenResult{}, ErrNotFound
	}
	return s.repo.RecordOpen(ctx, actor.ID, productionID, s.nextOpenTimestamp())
}

// nextOpenTimestamp returns UTC at PostgreSQL timestamp precision and never
// repeats a value within this service, including when the wall clock stalls.
func (s *Service) nextOpenTimestamp() time.Time {
	s.clockMu.Lock()
	defer s.clockMu.Unlock()
	now := s.now().UTC().Truncate(time.Microsecond)
	if !s.lastOpen.IsZero() && !now.After(s.lastOpen) {
		now = s.lastOpen.Add(time.Microsecond)
	}
	s.lastOpen = now
	return now
}

func (s *Service) DeleteHistory(ctx context.Context, actor auth.User, productionID string) error {
	if !libraryUUIDPattern.MatchString(productionID) {
		return nil
	}
	return s.repo.DeleteHistory(ctx, actor.ID, productionID)
}

func (s *Service) ClearHistory(ctx context.Context, actor auth.User) error {
	return s.repo.ClearHistory(ctx, actor.ID)
}
