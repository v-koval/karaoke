// Package jobs is the durable PostgreSQL job queue and the worker protocol:
// leases, heartbeats, checkpoints, completion with automatic stage
// transitions, failure with bounded retries, and staff cancel/retry.
package jobs

import (
	"context"
	"encoding/json"
	"time"

	"karaoke/internal/auth"
	"karaoke/internal/contracts"
	"karaoke/internal/storage"
)

const (
	// LeaseDuration is how long a claim or heartbeat keeps a job leased.
	LeaseDuration = 15 * time.Minute
	// SignTTL bounds presigned worker URLs; it never outlives a fresh lease.
	SignTTL = 15 * time.Minute
	// ReaperInterval is how often the API requeues expired leases.
	ReaperInterval = 30 * time.Second
	// MaxAttempts is the number of automatic attempts (schema-enforced).
	MaxAttempts = 3
	// MaxBackoff caps the retry delay.
	MaxBackoff = 30 * time.Second
)

// jobKinds is the job_kind enum: the kinds a worker may name in a claim.
var jobKinds = map[string]bool{"ingest": true, "separate": true, "transcribe_lyrics": true, "transcribe_score": true,
	"render_preview": true, "render_package": true}

// DefaultMaxDurationMS bounds ingest durations when Options leaves it unset
// (the MAX_DURATION_MS default).
const DefaultMaxDurationMS = 1_200_000

// Pipeline kinds run automatically after source upload and drive the
// production status. Render kinds never change it, except render_package,
// which moves a production between rendering, needs_editing and published
// (see restoreRenderStatus); previews never touch the production.
var pipelineKinds = map[string]bool{"ingest": true, "separate": true, "transcribe_lyrics": true, "transcribe_score": true}

// nextStage is the automatic transition on completion. transcribe_score has
// no next job: completing it moves the production to needs_editing.
var nextStage = map[string]string{"ingest": "separate", "separate": "transcribe_lyrics", "transcribe_lyrics": "transcribe_score"}

// Job is the staff-visible view of a job row. Lease token hashes are never
// exposed.
type Job struct {
	ID             string          `json:"id"`
	ProductionID   string          `json:"production_id"`
	RevisionID     *string         `json:"revision_id"`
	Kind           string          `json:"kind"`
	Status         string          `json:"status"`
	Progress       int             `json:"progress"`
	Attempts       int             `json:"attempts"`
	MaxAttempts    int             `json:"max_attempts"`
	AvailableAt    time.Time       `json:"available_at"`
	LeaseOwner     *string         `json:"lease_owner"`
	LeaseExpiresAt *time.Time      `json:"lease_expires_at"`
	HeartbeatAt    *time.Time      `json:"heartbeat_at"`
	Warnings       json.RawMessage `json:"warnings"`
	Error          json.RawMessage `json:"error"`
	Output         json.RawMessage `json:"output"`
	CreatedAt      time.Time       `json:"created_at"`
	UpdatedAt      time.Time       `json:"updated_at"`
	CompletedAt    *time.Time      `json:"completed_at"`
}

// Claim is the worker's view of a freshly leased job. LeaseToken is the only
// copy of the raw token; the database stores its SHA-256. InputHash is the
// job's idempotency hash (the source SHA-256 for ingest, the canonical stage
// hash afterwards); workers use it for deterministic artifact keys.
type Claim struct {
	ID           string          `json:"id"`
	Kind         string          `json:"kind"`
	LeaseToken   string          `json:"lease_token"`
	ProductionID string          `json:"production_id"`
	RevisionID   *string         `json:"revision_id"`
	InputHash    string          `json:"input_hash"`
	Input        json.RawMessage `json:"input"`
	Parameters   json.RawMessage `json:"parameters"`
	Attempt      int             `json:"attempt"`
}

type Lease struct {
	LeaseExpiresAt time.Time `json:"lease_expires_at"`
}

// Warning is a structured, non-fatal stage diagnostic.
type Warning struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// AssetInput is metadata for an object the worker wrote under the job
// production's working prefix.
type AssetInput struct {
	Kind       string `json:"kind"`
	StorageKey string `json:"storage_key"`
	MIME       string `json:"mime"`
	SizeBytes  int64  `json:"size_bytes"`
	SHA256     string `json:"sha256"`
}

type CheckpointInput struct {
	LeaseToken string       `json:"lease_token"`
	Progress   int          `json:"progress"`
	Warnings   []Warning    `json:"warnings"`
	Assets     []AssetInput `json:"assets"`
}

type CompleteInput struct {
	LeaseToken string          `json:"lease_token"`
	Output     json.RawMessage `json:"output"`
	Warnings   []Warning       `json:"warnings"`
	Assets     []AssetInput    `json:"assets"`
}

// FailInput is the worker error body.
type FailInput struct {
	LeaseToken string `json:"lease_token"`
	Code       string `json:"code"`
	Message    string `json:"message"`
	Retryable  bool   `json:"retryable"`
}

// SignInput asks for a presigned internal URL for one object of the leased
// job's production. ContentType and Size are required (and signed) for PUT.
type SignInput struct {
	JobID       string `json:"job_id"`
	LeaseToken  string `json:"lease_token"`
	Key         string `json:"key"`
	Operation   string `json:"operation"`
	ContentType string `json:"content_type"`
	Size        int64  `json:"size"`
}

// RevisionSnapshot is the exact immutable revision of a render job, served to
// the worker holding its lease (POST /internal/v1/jobs/{id}/revision).
type RevisionSnapshot struct {
	ID           string          `json:"id"`
	ProductionID string          `json:"production_id"`
	Number       int64           `json:"number"`
	Version      int64           `json:"version"`
	Score        json.RawMessage `json:"score"`
	Lyrics       json.RawMessage `json:"lyrics"`
	Visualizer   json.RawMessage `json:"visualizer"`
	Settings     json.RawMessage `json:"settings"`
}

// PackageJob is the leased render_package job a verifier checks.
type PackageJob struct {
	ID           string
	ProductionID string
	RevisionID   string
	InputHash    string
	Input        json.RawMessage
}

// PackageFile is one verified package object. StorageKey is its final key
// under PackagePrefix; SourceKey/SourceETag name the verified staged object
// it is copied from.
type PackageFile struct {
	Path       string
	MIME       string
	StorageKey string
	SizeBytes  int64
	SHA256     string
	SourceKey  string
	SourceETag string
}

// PackagePublication is a fully verified package ready to be published in the
// completion transaction. Manifest is the canonical manifest JSON.
type PackagePublication struct {
	PackageID         string
	RevisionID        string
	ConfigHash        string
	AccompanimentMode string
	SoundFontID       string
	DurationMS        int64
	RequestedBy       string
	Manifest          json.RawMessage
	ManifestKey       PackageFile
	Files             []PackageFile
	// Finalize copies the verified staged objects to their final keys
	// (conditional on the verified ETags) and verifies the final bytes. It
	// runs after verification with no SQL transaction open, only when no
	// package exists for the revision and configuration, and before the short
	// publication transaction; a failure publishes nothing and is reported as
	// a retryable 500.
	Finalize func(ctx context.Context) error
}

// PackageVerifier re-verifies a render_package output against storage (every
// object's size and SHA-256, the manifest contract and the job input) before
// anything is published. A violation is an *Error (422 invalid_output); other
// errors (storage unavailable) are 500s the worker retries.
type PackageVerifier func(ctx context.Context, job PackageJob, output json.RawMessage) (*PackagePublication, error)

// API is what the HTTP handler needs; *Service implements it.
type API interface {
	List(ctx context.Context, actor auth.User, productionID string) ([]Job, error)
	Cancel(ctx context.Context, actor auth.User, id string) (Job, error)
	Retry(ctx context.Context, actor auth.User, id string) (Job, error)
	Claim(ctx context.Context, workerID string, kinds []string) (Claim, bool, error)
	Heartbeat(ctx context.Context, id, leaseToken string) (Lease, error)
	Checkpoint(ctx context.Context, id string, in CheckpointInput) error
	Complete(ctx context.Context, id string, in CompleteInput) error
	Fail(ctx context.Context, id string, in FailInput) (Job, error)
	Sign(ctx context.Context, in SignInput) (storage.PresignedRequest, error)
	Revision(ctx context.Context, id, leaseToken string) (RevisionSnapshot, error)
}

// Kind classifies service errors for HTTP mapping.
type Kind int

const (
	KindInvalid Kind = iota + 1
	KindNotFound
	KindConflict
	KindForbidden
)

// Error is a client-facing error with a stable code and a safe message.
// Fields, when set, lists contract violations (document, canonical path,
// message) and is returned as "fields" in the problem body.
type Error struct {
	Kind    Kind
	Code    string
	Message string
	Fields  []contracts.FieldError
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

// Is matches errors of the same Kind, and for ErrLeaseLost the same code.
func (e *Error) Is(target error) bool {
	t, ok := target.(*Error)
	if !ok || t.Kind != e.Kind {
		return false
	}
	return t != ErrLeaseLost || e.Code == t.Code
}

var (
	ErrInvalid   = &Error{Kind: KindInvalid, Code: "validation_failed", Message: "Invalid input"}
	ErrNotFound  = &Error{Kind: KindNotFound, Code: "not_found", Message: "Not found"}
	ErrConflict  = &Error{Kind: KindConflict, Code: "conflict", Message: "Conflict"}
	ErrForbidden = &Error{Kind: KindForbidden, Code: "forbidden", Message: "Insufficient permissions"}
	// ErrLeaseLost answers every worker mutation whose job is not leased with
	// the presented token (stale, expired, cancelled, completed or unknown).
	ErrLeaseLost = &Error{Kind: KindConflict, Code: "lease_lost", Message: "The job lease is no longer held by this token"}
)

func invalid(code, msg string) error  { return &Error{Kind: KindInvalid, Code: code, Message: msg} }
func conflict(code, msg string) error { return &Error{Kind: KindConflict, Code: code, Message: msg} }
