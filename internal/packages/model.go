// Package packages manages SoundFonts, preview and package render requests,
// the verification of rendered packages before publication, and the
// read/download routes of published, immutable karaoke packages.
package packages

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"time"

	"karaoke/internal/auth"
)

// SoundFont is an immutable, hash-addressed SoundFont 2 file.
type SoundFont struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Version     string    `json:"version"`
	LicenseText string    `json:"license_text"`
	SHA256      string    `json:"sha256"`
	SizeBytes   int64     `json:"size_bytes"`
	CreatedBy   string    `json:"created_by"`
	CreatedAt   time.Time `json:"created_at"`
	storageKey  string
}

// SoundFontUploadRequest declares a SoundFont before the direct S3 upload.
type SoundFontUploadRequest struct {
	Filename    string `json:"filename"`
	Size        int64  `json:"size"`
	Name        string `json:"name"`
	Version     string `json:"version"`
	LicenseText string `json:"license_text"`
}

// UploadTicket tells the browser where and how to PUT the file. Headers are
// signed and must be sent verbatim.
type UploadTicket struct {
	Key       string            `json:"key"`
	Method    string            `json:"method"`
	URL       string            `json:"url"`
	Headers   map[string]string `json:"headers"`
	ExpiresAt time.Time         `json:"expires_at"`
}

type SoundFontResult struct {
	SoundFont SoundFont `json:"soundfont"`
	Created   bool      `json:"created"`
}

// Canonical accompaniment modes and separated-stem mix version.
const (
	AccompanimentSynth          = "synth"
	AccompanimentDemucsNoVocals = "demucs_no_vocals"
	DemucsNoVocalsMixVersion    = "demucs-no-vocals-f32sum-alimiter-1db-v1"
)

// PreviewRequest is the body of POST /v1/revisions/{id}/previews.
type PreviewRequest struct {
	StartMS           *int64  `json:"start_ms"`
	EndMS             *int64  `json:"end_ms"`
	SoundFontID       *string `json:"soundfont_id"`
	AccompanimentMode string  `json:"accompaniment_mode"`

	soundFontIDNull       bool
	accompanimentModeNull bool
}

// RenderRequest is the body of POST /v1/revisions/{id}/render.
type RenderRequest struct {
	SoundFontID       *string `json:"soundfont_id"`
	Reviewed          bool    `json:"reviewed"`
	AllowEmptyScore   bool    `json:"allow_empty_score"`
	AccompanimentMode string  `json:"accompaniment_mode"`

	soundFontIDNull       bool
	accompanimentModeNull bool
}

type requestJSONNulls struct {
	soundFontID       bool
	accompanimentMode bool
}

// decodeRequestJSON retains encoding/json's unknown-field behavior while also
// recording explicit nulls, which pointers alone cannot distinguish from an
// omitted field.
func decodeRequestJSON(data []byte, dst any) (requestJSONNulls, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return requestJSONNulls{}, err
	}
	// RawMessage shadow fields deliberately use encoding/json's own
	// case-insensitive key matching and last-value-wins handling.
	var fields struct {
		SoundFontID       json.RawMessage `json:"soundfont_id"`
		AccompanimentMode json.RawMessage `json:"accompaniment_mode"`
	}
	if err := json.Unmarshal(data, &fields); err != nil {
		return requestJSONNulls{}, err
	}
	isNull := func(raw json.RawMessage) bool {
		return raw != nil && bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
	}
	return requestJSONNulls{soundFontID: isNull(fields.SoundFontID), accompanimentMode: isNull(fields.AccompanimentMode)}, nil
}

func (in *PreviewRequest) UnmarshalJSON(data []byte) error {
	type plain PreviewRequest
	var decoded plain
	nulls, err := decodeRequestJSON(data, &decoded)
	if err != nil {
		return err
	}
	*in = PreviewRequest(decoded)
	in.soundFontIDNull = nulls.soundFontID
	in.accompanimentModeNull = nulls.accompanimentMode
	return nil
}

func (in *RenderRequest) UnmarshalJSON(data []byte) error {
	type plain RenderRequest
	var decoded plain
	nulls, err := decodeRequestJSON(data, &decoded)
	if err != nil {
		return err
	}
	*in = RenderRequest(decoded)
	in.soundFontIDNull = nulls.soundFontID
	in.accompanimentModeNull = nulls.accompanimentMode
	return nil
}

func validateRequestJSONNulls(mode string, modeNull, soundFontNull bool) error {
	if modeNull {
		return badRequest("invalid_accompaniment_mode", "accompaniment_mode must be synth or demucs_no_vocals")
	}
	if soundFontNull && mode == AccompanimentDemucsNoVocals {
		return badRequest("soundfont_not_allowed", "soundfont_id must be omitted for demucs_no_vocals accompaniment")
	}
	return nil
}

func accompanimentMode(raw string) (string, bool) {
	if raw == "" {
		return AccompanimentSynth, true
	}
	return raw, raw == AccompanimentSynth || raw == AccompanimentDemucsNoVocals
}

// JobRef is a render job as returned by request routes.
type JobRef struct {
	ID           string    `json:"id"`
	ProductionID string    `json:"production_id"`
	RevisionID   string    `json:"revision_id"`
	Kind         string    `json:"kind"`
	Status       string    `json:"status"`
	InputHash    string    `json:"input_hash"`
	CreatedAt    time.Time `json:"created_at"`
}

type PreviewResult struct {
	Job     JobRef `json:"job"`
	Created bool   `json:"created"`
}

// RenderResult holds either the (new or already active) render job or, when
// this revision and render configuration were already published, the
// existing package.
type RenderResult struct {
	Job              *JobRef  `json:"job"`
	Package          *Package `json:"package"`
	Created          bool     `json:"created"`
	RenderConfigHash string   `json:"render_config_hash"`
}

// Package is a published package. Manifest is included by GetPackage only.
type Package struct {
	ID                string          `json:"id"`
	ProductionID      string          `json:"production_id"`
	RevisionID        string          `json:"revision_id"`
	Version           int64           `json:"version"`
	RenderConfigHash  string          `json:"render_config_hash"`
	AccompanimentMode string          `json:"accompaniment_mode"`
	SoundFontID       *string         `json:"soundfont_id,omitempty"`
	DurationMS        int64           `json:"duration_ms"`
	CreatedBy         string          `json:"created_by"`
	CreatedAt         time.Time       `json:"created_at"`
	Manifest          json.RawMessage `json:"manifest,omitempty"`
}

type SignedURL struct {
	URL       string    `json:"url"`
	ExpiresAt time.Time `json:"expires_at"`
}

// Download streams a package ZIP. Write returns an error if any object is
// missing or no longer matches its recorded size and SHA-256; the handler
// then aborts the response so a corrupt archive is never completed.
type Download struct {
	Filename string
	Write    func(ctx context.Context, w io.Writer) error
}

// API is what the HTTP handler needs; *Service implements it.
type API interface {
	ListSoundFonts(ctx context.Context, actor auth.User) ([]SoundFont, error)
	RequestSoundFontUpload(ctx context.Context, actor auth.User, in SoundFontUploadRequest) (UploadTicket, error)
	CompleteSoundFontUpload(ctx context.Context, actor auth.User, key string) (SoundFontResult, error)
	SoundFontURL(ctx context.Context, actor auth.User, id string) (SignedURL, error)
	AuthorizeRevision(ctx context.Context, actor auth.User, revisionID string) error
	RequestPreview(ctx context.Context, actor auth.User, revisionID string, in PreviewRequest) (PreviewResult, error)
	PreviewURL(ctx context.Context, actor auth.User, jobID string) (SignedURL, error)
	RequestRender(ctx context.Context, actor auth.User, revisionID string, in RenderRequest) (RenderResult, error)
	ListPackages(ctx context.Context, actor auth.User, productionID string) ([]Package, error)
	GetPackage(ctx context.Context, actor auth.User, id string) (Package, error)
	FileURL(ctx context.Context, actor auth.User, id, path string) (SignedURL, error)
	Download(ctx context.Context, actor auth.User, id string) (Download, error)
}

// Kind classifies service errors for HTTP mapping.
type Kind int

const (
	KindInvalid Kind = iota + 1
	KindNotFound
	KindConflict
	KindTooLarge
	KindForbidden
	KindBadRequest
)

// Error is a client-facing error with a stable code and a safe message.
// ExistingID names the conflicting SoundFont of a duplicate upload.
type Error struct {
	Kind       Kind
	Code       string
	Message    string
	ExistingID string
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

// Is matches any *Error of the same Kind.
func (e *Error) Is(target error) bool {
	t, ok := target.(*Error)
	return ok && t.Kind == e.Kind
}

var (
	ErrInvalid   = &Error{Kind: KindInvalid, Code: "validation_failed", Message: "Invalid input"}
	ErrNotFound  = &Error{Kind: KindNotFound, Code: "not_found", Message: "Not found"}
	ErrConflict  = &Error{Kind: KindConflict, Code: "conflict", Message: "Conflict"}
	ErrTooLarge  = &Error{Kind: KindTooLarge, Code: "too_large", Message: "The file exceeds the maximum size"}
	ErrForbidden = &Error{Kind: KindForbidden, Code: "forbidden", Message: "Insufficient permissions"}
)

func invalid(code, msg string) error  { return &Error{Kind: KindInvalid, Code: code, Message: msg} }
func conflict(code, msg string) error { return &Error{Kind: KindConflict, Code: code, Message: msg} }
func badRequest(code, msg string) error {
	return &Error{Kind: KindBadRequest, Code: code, Message: msg}
}
