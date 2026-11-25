// Package revisions serves immutable score/lyrics/visualizer revisions and
// optimistic editing: every save creates a new child of the production's
// current revision; existing revision rows are never updated.
package revisions

import (
	"context"
	"encoding/json"
	"time"

	"karaoke/internal/auth"
	"karaoke/internal/contracts"
)

// MaxChangeSummary bounds change_summary, in characters.
const MaxChangeSummary = 1000

// Revision is one immutable revision. List omits the documents (Score,
// Lyrics, Visualizer, Settings); Get and CreateChild include them.
type Revision struct {
	ID            string          `json:"id"`
	ProductionID  string          `json:"production_id"`
	Number        int64           `json:"number"`
	Version       int64           `json:"version"`
	ParentID      *string         `json:"parent_id"`
	BaseVersion   *int64          `json:"base_version"`
	ChangeSummary string          `json:"change_summary"`
	CreatedBy     string          `json:"created_by"`
	CreatedAt     time.Time       `json:"created_at"`
	Current       bool            `json:"current"`
	Published     bool            `json:"published"`
	Score         json.RawMessage `json:"score,omitempty"`
	Lyrics        json.RawMessage `json:"lyrics,omitempty"`
	Visualizer    json.RawMessage `json:"visualizer,omitempty"`
	Settings      json.RawMessage `json:"settings,omitempty"`
}

// ChildInput is the body of POST /v1/revisions/{id}/children. Settings are
// not part of it: a child inherits its parent's settings. Revision IDs,
// numbers, versions, authors and times are assigned by the server.
type ChildInput struct {
	BaseVersion   *int64          `json:"base_version"`
	Score         json.RawMessage `json:"score"`
	Lyrics        json.RawMessage `json:"lyrics"`
	Visualizer    json.RawMessage `json:"visualizer"`
	ChangeSummary string          `json:"change_summary"`
}

// Change is one added, removed or changed track, note or lyric line,
// identified by its UUID. TrackID (notes) is the note's track in the newer
// revision, or in the older one for a removed note. Fields lists the changed
// members; Words lists the positions of changed words of a lyric line (words
// have no IDs and are compared by position).
type Change struct {
	ID      string   `json:"id"`
	TrackID string   `json:"track_id,omitempty"`
	Fields  []string `json:"fields,omitempty"`
	Words   []int    `json:"words,omitempty"`
}

// EntityDiff groups changes of one kind of entity. Added and Changed follow
// the newer revision's order, Removed the older one's.
type EntityDiff struct {
	Added   []Change `json:"added"`
	Removed []Change `json:"removed"`
	Changed []Change `json:"changed"`
}

type ScoreDiff struct {
	// Fields lists changed top-level members other than tracks (e.g. tempos).
	Fields []string   `json:"fields"`
	Tracks EntityDiff `json:"tracks"`
	Notes  EntityDiff `json:"notes"`
}

type LyricsDiff struct {
	Fields []string   `json:"fields"`
	Lines  EntityDiff `json:"lines"`
}

type VisualizerDiff struct {
	Fields []string `json:"fields"`
}

// Diff describes revision RevisionID relative to AgainstID: "added" is in
// RevisionID but not in AgainstID. Array order alone is never a change.
type Diff struct {
	RevisionID string         `json:"revision_id"`
	AgainstID  string         `json:"against_id"`
	Score      ScoreDiff      `json:"score"`
	Lyrics     LyricsDiff     `json:"lyrics"`
	Visualizer VisualizerDiff `json:"visualizer"`
}

// Empty reports whether the two revisions have identical content.
func (d Diff) Empty() bool {
	empty := func(e EntityDiff) bool { return len(e.Added)+len(e.Removed)+len(e.Changed) == 0 }
	return len(d.Score.Fields)+len(d.Lyrics.Fields)+len(d.Visualizer.Fields) == 0 &&
		empty(d.Score.Tracks) && empty(d.Score.Notes) && empty(d.Lyrics.Lines)
}

// API is what the HTTP handler needs; *Service implements it.
type API interface {
	// Authorize is a read-only preflight: nil when actor may see revision id.
	Authorize(ctx context.Context, actor auth.User, id string) error
	List(ctx context.Context, actor auth.User, productionID string) ([]Revision, error)
	Get(ctx context.Context, actor auth.User, id string) (Revision, error)
	CreateChild(ctx context.Context, actor auth.User, parentID string, in ChildInput) (Revision, error)
	Diff(ctx context.Context, actor auth.User, id, against string) (Diff, error)
}

// Kind classifies service errors for HTTP mapping.
type Kind int

const (
	KindInvalid Kind = iota + 1
	KindNotFound
	KindConflict
	KindForbidden
)

// Error is a client-facing error: a stable code and a safe message, plus
// Fields for validation failures and the production's current revision for
// conflicts.
type Error struct {
	Kind              Kind
	Code              string
	Message           string
	Fields            []contracts.FieldError
	CurrentRevisionID string
	CurrentVersion    int64
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

// Is matches any *Error of the same Kind.
func (e *Error) Is(target error) bool {
	t, ok := target.(*Error)
	return ok && t.Kind == e.Kind
}

var (
	ErrInvalid   = &Error{Kind: KindInvalid, Code: "validation_failed", Message: "Invalid input"}
	ErrNotFound  = &Error{Kind: KindNotFound, Code: "not_found", Message: "Revision not found"}
	ErrConflict  = &Error{Kind: KindConflict, Code: "conflict", Message: "Conflict"}
	ErrForbidden = &Error{Kind: KindForbidden, Code: "forbidden", Message: "Insufficient permissions"}
)
