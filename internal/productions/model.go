// Package productions manages production metadata, direct-to-S3 source uploads and cover images.
package productions

import (
	"context"
	"time"

	"karaoke/internal/auth"
)

type Production struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	Artist    string    `json:"artist"`
	Language  string    `json:"language"`
	Status    string    `json:"status"`
	CreatedBy string    `json:"created_by"`
	SourceID  *string   `json:"source_id"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	// UnpublishedAt is set while an admin has taken the production out of the
	// participant catalog; its packages and data are kept.
	UnpublishedAt *time.Time `json:"unpublished_at"`
	// HasPackages reports whether any package was published. The production is
	// in the catalog when it has packages and UnpublishedAt is nil.
	HasPackages bool `json:"has_packages"`
}

type Source struct {
	ID           string    `json:"id"`
	ProductionID string    `json:"production_id"`
	StorageKey   string    `json:"storage_key"`
	SHA256       string    `json:"sha256"`
	SizeBytes    int64     `json:"size_bytes"`
	MIME         string    `json:"mime"`
	CreatedAt    time.Time `json:"created_at"`
}

type Job struct {
	ID           string            `json:"id"`
	ProductionID string            `json:"production_id"`
	Kind         string            `json:"kind"`
	Status       string            `json:"status"`
	InputHash    string            `json:"input_hash"`
	Parameters   map[string]string `json:"parameters"`
	CreatedAt    time.Time         `json:"created_at"`
}

type CreateInput struct {
	// ID, when set, is a client-generated UUID that makes creation idempotent:
	// a repeated request with the same ID and metadata by the same user returns
	// the production created first (e.g. after a lost response).
	ID       string `json:"id,omitempty"`
	Title    string `json:"title"`
	Artist   string `json:"artist"`
	Language string `json:"language"`
}

// UpdateInput is a partial metadata update; nil fields are left unchanged.
type UpdateInput struct {
	Title    *string `json:"title"`
	Artist   *string `json:"artist"`
	Language *string `json:"language"`
}

// UploadRequest is the client's preliminary declaration. FFprobe (ingest) is
// authoritative about the actual media.
type UploadRequest struct {
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
	Size        int64  `json:"size"`
}

// UploadTicket tells the browser where and how to PUT the source. Headers are
// signed and must be sent verbatim.
type UploadTicket struct {
	ProductionID string            `json:"production_id"`
	Key          string            `json:"key"`
	Method       string            `json:"method"`
	URL          string            `json:"url"`
	Headers      map[string]string `json:"headers"`
	ExpiresAt    time.Time         `json:"expires_at"`
}

type CompleteResult struct {
	Job     Job    `json:"job"`
	Source  Source `json:"source"`
	Created bool   `json:"created"`
}

type DeleteResult struct {
	CleanupPending bool `json:"cleanup_pending"`
}

type SignedURL struct {
	URL       string    `json:"url"`
	ExpiresAt time.Time `json:"expires_at"`
}

// ModelChoice is one reprocess setting: its configured default and what an editor may pick.
type ModelChoice struct {
	Default string   `json:"default"`
	Allowed []string `json:"allowed"`
}

type PipelineOptions struct {
	WhisperModel     ModelChoice `json:"whisper_model"`
	DemucsModel      ModelChoice `json:"demucs_model"`
	ScoreTranscriber ModelChoice `json:"score_transcriber"`
}

// ReprocessInput selects the models of a manual full reprocess; empty fields
// mean the configured default and a nil KeepLyrics means true.
type ReprocessInput struct {
	WhisperModel     string `json:"whisper_model"`
	DemucsModel      string `json:"demucs_model"`
	ScoreTranscriber string `json:"score_transcriber"`
	KeepLyrics       *bool  `json:"keep_lyrics"`
}

// RecognizedLyrics is the plain text of the newest reprocess run that kept
// the edited lyrics: what speech recognition heard, one line per lyrics line.
type RecognizedLyrics struct {
	Text string `json:"text"`
}

// API is the behaviour the HTTP handler needs; *Service implements it.
type API interface {
	PipelineOptions(ctx context.Context, actor auth.User) (PipelineOptions, error)
	Reprocess(ctx context.Context, actor auth.User, id string, in ReprocessInput) (Job, error)
	RecognizedLyrics(ctx context.Context, actor auth.User, id string) (RecognizedLyrics, error)
	Create(ctx context.Context, actor auth.User, in CreateInput) (Production, error)
	List(ctx context.Context, actor auth.User) ([]Production, error)
	Get(ctx context.Context, actor auth.User, id string) (Production, error)
	Update(ctx context.Context, actor auth.User, id string, in UpdateInput) (Production, error)
	RequestUpload(ctx context.Context, actor auth.User, id string, in UploadRequest) (UploadTicket, error)
	CompleteUpload(ctx context.Context, actor auth.User, id, key string) (CompleteResult, error)
	DeleteSource(ctx context.Context, actor auth.User, id string) (DeleteResult, error)
	Unpublish(ctx context.Context, actor auth.User, id string) (Production, error)
	Republish(ctx context.Context, actor auth.User, id string) (Production, error)
	Delete(ctx context.Context, actor auth.User, id string) (DeleteResult, error)
	SourceURL(ctx context.Context, actor auth.User, id string) (SignedURL, error)
	RequestCoverUpload(ctx context.Context, actor auth.User, id string, in CoverUploadRequest) (UploadTicket, error)
	CompleteCoverUpload(ctx context.Context, actor auth.User, id, key string) (CoverResult, error)
	ListCovers(ctx context.Context, actor auth.User, id string) ([]ListedCover, error)
	AttachFoundCover(ctx context.Context, actor auth.User, id string, in FoundCover) (CoverResult, error)
}

// Kind classifies service errors for HTTP mapping.
type Kind int

const (
	KindInvalid Kind = iota + 1
	KindNotFound
	KindConflict
	KindTooLarge
	KindForbidden
)

// Error is a client-facing service error. Code is a stable machine-readable
// identifier; Message is safe to show to users.
type Error struct {
	Kind    Kind
	Code    string
	Message string
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

// Is matches any *Error of the same Kind, so errors.Is(err, ErrInvalid) works
// for every validation error regardless of code.
func (e *Error) Is(target error) bool {
	t, ok := target.(*Error)
	return ok && t.Kind == e.Kind
}

var (
	ErrInvalid   = &Error{Kind: KindInvalid, Code: "validation_failed", Message: "Invalid input"}
	ErrNotFound  = &Error{Kind: KindNotFound, Code: "not_found", Message: "Production not found"}
	ErrConflict  = &Error{Kind: KindConflict, Code: "conflict", Message: "Conflict"}
	ErrTooLarge  = &Error{Kind: KindTooLarge, Code: "too_large", Message: "Source file exceeds the maximum size"}
	ErrForbidden = &Error{Kind: KindForbidden, Code: "forbidden", Message: "Insufficient permissions"}
)

func invalid(code, msg string) error  { return &Error{Kind: KindInvalid, Code: code, Message: msg} }
func conflict(code, msg string) error { return &Error{Kind: KindConflict, Code: code, Message: msg} }
