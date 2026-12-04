package catalog

import (
	"context"
	"fmt"
	"strings"

	"karaoke/internal/auth"
	"karaoke/internal/packages"
)

const (
	defaultListLimit = 24
	maximumListLimit = 100
)

// Lister is the persistence boundary used by Service.
type Lister interface {
	List(ctx context.Context, actorID string, filter ListFilter) (ListResult, error)
}

type Service struct{ repo Lister }

func NewService(repo Lister) *Service { return &Service{repo: repo} }

// List validates and normalizes filters before passing them to persistence.
// Authentication and role checks are enforced by auth.RequireUser at the route.
func (s *Service) List(ctx context.Context, actor auth.User, filter ListFilter) (ListResult, error) {
	normalized, err := normalizeListFilter(filter)
	if err != nil {
		return ListResult{}, err
	}
	if normalized.Cursor != "" {
		if _, err := DecodeKeyset(normalized.Cursor, normalized.Sort, filterFingerprint(normalized), sortValueCount(normalized.Sort)); err != nil {
			return ListResult{}, err
		}
	}
	result, err := s.repo.List(ctx, actor.ID, normalized)
	if err != nil {
		return ListResult{}, err
	}
	if result.Items == nil {
		result.Items = []Item{}
	}
	return result, nil
}

func normalizeListFilter(filter ListFilter) (ListFilter, error) {
	filter.Query = strings.ToLower(strings.TrimSpace(filter.Query))
	filter.Language = strings.ToLower(strings.TrimSpace(filter.Language))
	filter.AccompanimentMode = strings.ToLower(strings.TrimSpace(filter.AccompanimentMode))
	filter.Sort = strings.ToLower(strings.TrimSpace(filter.Sort))
	if filter.Sort == "" {
		filter.Sort = "newest"
	}
	if filter.Limit == 0 {
		filter.Limit = defaultListLimit
	}
	if filter.Limit < 0 || filter.Limit > maximumListLimit {
		return ListFilter{}, fmt.Errorf("%w: limit must be between 1 and %d", ErrInvalidFilter, maximumListLimit)
	}
	switch filter.Sort {
	case "newest", "title", "artist":
	default:
		return ListFilter{}, fmt.Errorf("%w: unknown sort", ErrInvalidFilter)
	}
	if filter.Language != "" && filter.Language != "ru" && filter.Language != "en" {
		return ListFilter{}, fmt.Errorf("%w: unknown language", ErrInvalidFilter)
	}
	if filter.AccompanimentMode != "" && filter.AccompanimentMode != packages.AccompanimentSynth &&
		filter.AccompanimentMode != packages.AccompanimentDemucsNoVocals {
		return ListFilter{}, fmt.Errorf("%w: unknown accompaniment mode", ErrInvalidFilter)
	}
	return filter, nil
}

func sortValueCount(sort string) int {
	switch sort {
	case "newest", "title":
		return 1
	case "artist":
		return 2
	default:
		return 0
	}
}
