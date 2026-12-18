// Package catalog exposes the participant-safe, latest-package production
// projection with deterministic keyset pagination.
package catalog

import (
	"context"
	"errors"
	"time"

	"karaoke/internal/auth"
	"karaoke/internal/packages"
)

// Item contains only fields that are safe for every authenticated catalog
// reader. Package, revision, manifest, and storage identifiers are deliberately
// absent.
type Item struct {
	ProductionID      string    `json:"production_id"`
	Title             string    `json:"title"`
	Artist            string    `json:"artist"`
	Language          string    `json:"language"`
	DurationMS        int64     `json:"duration_ms"`
	AccompanimentMode string    `json:"accompaniment_mode"`
	PublishedAt       time.Time `json:"published_at"`
	IsFavorite        bool      `json:"is_favorite"`
}

// ListFilter describes a catalog page. Zero Sort and Limit select newest and
// 24 items respectively.
type ListFilter struct {
	Query             string
	Language          string
	AccompanimentMode string
	Sort              string
	Cursor            string
	Limit             int
}

type ListResult struct {
	Items       []Item  `json:"items"`
	NextCursor  *string `json:"next_cursor"`
	TraversalID string  `json:"-"`
}

// PlayerDescriptor is the shared safe DTO used by the participant player
// route. Video, Words and, when the package has them, Original and Waves
// always belong to PackageID.
type PlayerDescriptor struct {
	ProductionID      string              `json:"production_id"`
	PackageID         string              `json:"package_id"`
	Title             string              `json:"title"`
	Artist            string              `json:"artist"`
	Language          string              `json:"language"`
	DurationMS        int64               `json:"duration_ms"`
	AccompanimentMode string              `json:"accompaniment_mode"`
	Video             packages.SignedURL  `json:"video"`
	Words             packages.SignedURL  `json:"words"`
	Original          *packages.SignedURL `json:"original,omitempty"`
	Waves             *packages.SignedURL `json:"waves,omitempty"`
}

// PlayerSnapshot is one server-selected latest package and its safe production
// metadata. It carries no revision, manifest or storage implementation details.
type PlayerSnapshot struct {
	ProductionID      string
	PackageID         string
	Title             string
	Artist            string
	Language          string
	DurationMS        int64
	AccompanimentMode string
}

// ProductionLister resolves safe current projections for a set of stable
// production IDs. The library package uses it without duplicating latest SQL.
type ProductionLister interface {
	ListByProductions(ctx context.Context, actorID string, ids []string) (map[string]Item, error)
}

// API is the read-only catalog list surface consumed by HTTP routing.
type API interface {
	List(ctx context.Context, actor auth.User, filter ListFilter) (ListResult, error)
}

// PlayerAPI is implemented by catalog services configured with a participant
// media signer. Keeping it separate preserves list-only API consumers.
type PlayerAPI interface {
	Player(ctx context.Context, actor auth.User, productionID string, mediaTTL time.Duration) (PlayerDescriptor, error)
}

var (
	ErrInvalidFilter = errors.New("catalog: invalid filter")
	ErrInvalidCursor = errors.New("catalog: invalid cursor")
	ErrNotFound      = errors.New("catalog: production not found")
)
