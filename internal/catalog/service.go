package catalog

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"karaoke/internal/auth"
	"karaoke/internal/packages"
)

const (
	defaultListLimit      = 24
	maximumListLimit      = 100
	defaultPlayerMediaTTL = 25 * time.Minute
)

// Lister is the persistence boundary used by Service.
type Lister interface {
	List(ctx context.Context, actorID string, filter ListFilter) (ListResult, error)
}

// PlayerRepository resolves one latest package atomically with its safe
// production metadata. It is separate from Lister for list-only test consumers.
type PlayerRepository interface {
	Player(ctx context.Context, productionID string) (PlayerSnapshot, error)
}

// PlayerSigner is the narrow package capability used by the player. The
// catalog constructs the Package itself from the server-selected snapshot.
type PlayerSigner interface {
	ParticipantMedia(context.Context, auth.User, packages.Package, time.Duration) (packages.ParticipantMedia, error)
}

// Options configures participant playback without changing list-only callers.
type Options struct {
	PlayerSigner   PlayerSigner
	PlayerMediaTTL time.Duration
}

type Service struct {
	repo       Lister
	playerRepo PlayerRepository
	signer     PlayerSigner
	mediaTTL   time.Duration
}

func NewService(repo Lister, options ...Options) *Service {
	s := &Service{repo: repo, mediaTTL: defaultPlayerMediaTTL}
	if playerRepo, ok := repo.(PlayerRepository); ok {
		s.playerRepo = playerRepo
	}
	if len(options) != 0 {
		s.signer = options[0].PlayerSigner
		if options[0].PlayerMediaTTL > 0 {
			s.mediaTTL = options[0].PlayerMediaTTL
		}
	}
	return s
}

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

// Player resolves one latest snapshot, then signs exactly that snapshot. A
// publication during signing cannot mix package IDs, metadata or media URLs;
// the next call resolves the newer package.
func (s *Service) Player(ctx context.Context, actor auth.User, productionID string, mediaTTL time.Duration) (PlayerDescriptor, error) {
	if s.playerRepo == nil || s.signer == nil {
		return PlayerDescriptor{}, fmt.Errorf("catalog: player is not configured")
	}
	if mediaTTL == 0 {
		mediaTTL = s.mediaTTL
	}
	if mediaTTL <= 0 {
		return PlayerDescriptor{}, fmt.Errorf("catalog: player media TTL must be positive")
	}
	snapshot, err := s.playerRepo.Player(ctx, productionID)
	if err != nil {
		return PlayerDescriptor{}, err
	}
	media, err := s.signer.ParticipantMedia(ctx, actor, packages.Package{
		ID: snapshot.PackageID, ProductionID: snapshot.ProductionID,
	}, mediaTTL)
	if errors.Is(err, packages.ErrNotFound) {
		return PlayerDescriptor{}, ErrNotFound
	}
	if err != nil {
		return PlayerDescriptor{}, err
	}
	return PlayerDescriptor{
		ProductionID: snapshot.ProductionID, PackageID: snapshot.PackageID,
		Title: snapshot.Title, Artist: snapshot.Artist, Language: snapshot.Language,
		DurationMS: snapshot.DurationMS, AccompanimentMode: snapshot.AccompanimentMode,
		Video: media.Video, Words: media.Words, Original: media.Original, Waves: media.Waves,
	}, nil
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
