package packages

import (
	"archive/zip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"path"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"karaoke/internal/auth"
	"karaoke/internal/jobs"
	"karaoke/internal/storage"
)

const (
	// DefaultMaxSoundFontBytes is the SoundFont size cap (MAX_SOUNDFONT_BYTES).
	DefaultMaxSoundFontBytes = 2 << 30
	// DefaultRendererVersion names the render pipeline in every render
	// configuration hash (RENDERER_VERSION); change it to re-render.
	DefaultRendererVersion = "karaoke-render-2"
	// MaxPreviewMS is the longest preview range.
	MaxPreviewMS = 30_000

	UploadURLTTL = 15 * time.Minute
	SignedURLTTL = 10 * time.Minute

	soundFontUploadPrefix = "soundfonts/uploads/"
	soundFontMIME         = "application/octet-stream"
	maxNameRunes          = 200
	maxVersionRunes       = 100
	maxLicenseBytes       = 64 << 10
	maxRIFFChunks         = 64
)

// ObjectStore is the storage the service needs; *storage.S3 implements it.
type ObjectStore interface {
	VerifierStore
	PresignPut(ctx context.Context, aud storage.Audience, key, contentType string, size int64, ttl time.Duration) (storage.PresignedRequest, error)
	PresignGet(ctx context.Context, aud storage.Audience, key string, ttl time.Duration) (storage.PresignedRequest, error)
	Copy(ctx context.Context, src, dst, ifMatch string) error
	Delete(ctx context.Context, key string) error
	ReadRange(ctx context.Context, key, ifMatch string, offset, length int64) ([]byte, error)
	Open(ctx context.Context, key, ifMatch string) (io.ReadCloser, error)
}

type Options struct {
	MaxSoundFontBytes int64
	RendererVersion   string
}

type Service struct {
	repo  *Repository
	store ObjectStore
	opts  Options
}

var _ API = (*Service)(nil)

func NewService(repo *Repository, store ObjectStore, opts Options) *Service {
	if opts.MaxSoundFontBytes <= 0 {
		opts.MaxSoundFontBytes = DefaultMaxSoundFontBytes
	}
	if opts.RendererVersion == "" {
		opts.RendererVersion = DefaultRendererVersion
	}
	return &Service{repo: repo, store: store, opts: opts}
}

var uuidRe = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

func newUUID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

func isStaff(u auth.User) bool { return u.Role == auth.RoleAdmin || u.Role == auth.RoleEditor }

func canAccess(actor auth.User, owner string) bool {
	return actor.Role == auth.RoleAdmin || owner == actor.ID
}

func notFound(code, msg string) error { return &Error{Kind: KindNotFound, Code: code, Message: msg} }

// ---- SoundFonts ----

func (s *Service) ListSoundFonts(ctx context.Context, actor auth.User) ([]SoundFont, error) {
	if !isStaff(actor) {
		return nil, ErrForbidden
	}
	return s.repo.listSoundFonts(ctx)
}

func cleanText(field, v string, maxRunes int, multiline bool) (string, error) {
	v = strings.TrimSpace(v)
	if v == "" || !utf8.ValidString(v) || utf8.RuneCountInString(v) > maxRunes {
		return "", invalid("validation_failed", fmt.Sprintf("%s must be non-empty text of at most %d characters", field, maxRunes))
	}
	for _, r := range v {
		if unicode.IsControl(r) && !(multiline && (r == '\n' || r == '\t' || r == '\r')) {
			return "", invalid("validation_failed", field+" must not contain control characters")
		}
	}
	return v, nil
}

func checkSoundFontFilename(name string) error {
	bad := invalid("invalid_filename", "Filename must be a plain name ending in .sf2")
	if name == "" || len(name) > 255 || !utf8.ValidString(name) || strings.ContainsAny(name, `/\`) {
		return bad
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return bad
		}
	}
	ext := path.Ext(name)
	if !strings.EqualFold(ext, ".sf2") || strings.TrimSpace(strings.TrimSuffix(name, ext)) == "" || strings.HasPrefix(name, ".") {
		return bad
	}
	return nil
}

// RequestSoundFontUpload (admin) issues a presigned PUT for the server key
// soundfonts/uploads/{ticket}; size and content type are signed.
func (s *Service) RequestSoundFontUpload(ctx context.Context, actor auth.User, in SoundFontUploadRequest) (UploadTicket, error) {
	if actor.Role != auth.RoleAdmin {
		return UploadTicket{}, ErrForbidden
	}
	if err := checkSoundFontFilename(in.Filename); err != nil {
		return UploadTicket{}, err
	}
	if in.Size <= 0 {
		return UploadTicket{}, invalid("invalid_size", "size must be a positive number of bytes")
	}
	if in.Size > s.opts.MaxSoundFontBytes {
		return UploadTicket{}, ErrTooLarge
	}
	name, err := cleanText("name", in.Name, maxNameRunes, false)
	if err != nil {
		return UploadTicket{}, err
	}
	version, err := cleanText("version", in.Version, maxVersionRunes, false)
	if err != nil {
		return UploadTicket{}, err
	}
	if len(in.LicenseText) > maxLicenseBytes {
		return UploadTicket{}, invalid("validation_failed", "license_text is too long")
	}
	license, err := cleanText("license_text", in.LicenseText, maxLicenseBytes, true)
	if err != nil {
		return UploadTicket{}, err
	}
	id, err := newUUID()
	if err != nil {
		return UploadTicket{}, err
	}
	key := soundFontUploadPrefix + id
	req, err := s.store.PresignPut(ctx, storage.Public, key, soundFontMIME, in.Size, UploadURLTTL)
	if err != nil {
		return UploadTicket{}, err
	}
	if err := s.repo.createSoundFontUpload(ctx, sfUpload{ID: id, Key: key, Filename: in.Filename, Name: name, Version: version,
		License: license, MIME: soundFontMIME, DeclaredSize: in.Size, RequestedBy: actor.ID, ExpiresAt: req.ExpiresAt}); err != nil {
		return UploadTicket{}, err
	}
	return UploadTicket{Key: key, Method: req.Method, URL: req.URL, Headers: req.Headers, ExpiresAt: req.ExpiresAt}, nil
}

var (
	errInvalidSoundFont = invalid("invalid_soundfont", "The file is not a SoundFont 2 (RIFF sfbk) file")
	errObjectChanged    = conflict("object_changed", "The uploaded object changed during verification; upload it again and retry")
	errObjectMissing    = invalid("object_missing", "Uploaded object was not found")
	errSizeMismatch     = invalid("size_mismatch", "Uploaded object size does not match the declared size")
)

// checkSoundFontObject validates the RIFF sfbk top-level structure with ranged
// reads conditional on etag: the RIFF size must cover exactly the object, and
// the top-level chunks must tile it and include the INFO, sdta and pdta lists.
func (s *Service) checkSoundFontObject(ctx context.Context, key, etag string, size int64) error {
	read := func(off, n int64) ([]byte, error) {
		b, err := s.store.ReadRange(ctx, key, etag, off, n)
		if errors.Is(err, storage.ErrPreconditionFailed) || errors.Is(err, storage.ErrNotFound) {
			return nil, errObjectChanged
		}
		return b, err
	}
	if size < 12 {
		return errInvalidSoundFont
	}
	head, err := read(0, 12)
	if err != nil {
		return err
	}
	if len(head) != 12 || string(head[:4]) != "RIFF" || string(head[8:12]) != "sfbk" || int64(binary.LittleEndian.Uint32(head[4:8]))+8 != size {
		return errInvalidSoundFont
	}
	lists := map[string]bool{}
	off := int64(12)
	for i := 0; off < size; i++ {
		if i >= maxRIFFChunks || size-off < 8 {
			return errInvalidSoundFont
		}
		hdr, err := read(off, 12)
		if err != nil {
			return err
		}
		if len(hdr) < 8 {
			return errInvalidSoundFont
		}
		n := int64(binary.LittleEndian.Uint32(hdr[4:8]))
		end := off + 8 + n + n%2
		if end > size {
			return errInvalidSoundFont
		}
		if string(hdr[:4]) == "LIST" && len(hdr) == 12 {
			lists[string(hdr[8:12])] = true
		}
		off = end
	}
	if !lists["INFO"] || !lists["sdta"] || !lists["pdta"] {
		return errInvalidSoundFont
	}
	return nil
}

func duplicateError(existing string) error {
	return &Error{Kind: KindConflict, Code: "duplicate_soundfont", Message: "A SoundFont with the same content already exists", ExistingID: existing}
}

// CompleteSoundFontUpload (admin) verifies the uploaded object against its
// ticket (size, content type, RIFF sfbk structure), streams its SHA-256
// conditionally on the HEAD ETag, rejects a hash that is already stored and
// otherwise conditionally copies those exact bytes to the immutable key
// soundfonts/{uuid}/{sha256}.sf2. The ticket is consumed and the mutable
// upload object deleted (a durable deletion task covers failures).
func (s *Service) CompleteSoundFontUpload(ctx context.Context, actor auth.User, key string) (SoundFontResult, error) {
	if actor.Role != auth.RoleAdmin {
		return SoundFontResult{}, ErrForbidden
	}
	if storage.ValidateKey(key) != nil || !strings.HasPrefix(key, soundFontUploadPrefix) || !uuidRe.MatchString(strings.TrimPrefix(key, soundFontUploadPrefix)) {
		return SoundFontResult{}, invalid("invalid_key", "Key is not a SoundFont upload key")
	}
	up, err := s.repo.soundFontUpload(ctx, key)
	if errors.Is(err, errNoRows) {
		return SoundFontResult{}, invalid("unknown_upload", "Key was not issued for a SoundFont upload")
	}
	if err != nil {
		return SoundFontResult{}, err
	}
	if up.ConsumedAt != nil {
		out, err := s.repo.consumedOutcome(ctx, up)
		if err != nil {
			return SoundFontResult{}, err
		}
		if out.SoundFont.ID != "" {
			return SoundFontResult{SoundFont: out.SoundFont}, nil
		}
		return SoundFontResult{}, duplicateError(out.DuplicateOf)
	}
	info, err := s.store.Head(ctx, key)
	if errors.Is(err, storage.ErrNotFound) {
		return SoundFontResult{}, errObjectMissing
	}
	if err != nil {
		return SoundFontResult{}, err
	}
	if info.Size != up.DeclaredSize {
		return SoundFontResult{}, errSizeMismatch
	}
	if info.ContentType != up.MIME {
		return SoundFontResult{}, invalid("content_type_mismatch", "Uploaded object content type does not match the ticket")
	}
	if err := s.checkSoundFontObject(ctx, key, info.ETag, info.Size); err != nil {
		return SoundFontResult{}, err
	}
	d, err := s.store.StreamSHA256(ctx, key, info.ETag)
	if errors.Is(err, storage.ErrPreconditionFailed) || errors.Is(err, storage.ErrNotFound) {
		return SoundFontResult{}, errObjectChanged
	}
	if err != nil {
		return SoundFontResult{}, err
	}
	if d.Size != up.DeclaredSize {
		return SoundFontResult{}, errSizeMismatch
	}
	id, err := newUUID()
	if err != nil {
		return SoundFontResult{}, err
	}
	finalKey := "soundfonts/" + id + "/" + d.SHA256 + ".sf2"
	out, err := s.repo.completeSoundFont(ctx, up.ID, d.SHA256, d.Size, id, finalKey, func(ctx context.Context) error {
		err := s.store.Copy(ctx, key, finalKey, info.ETag)
		if errors.Is(err, storage.ErrPreconditionFailed) || errors.Is(err, storage.ErrNotFound) {
			return errObjectChanged
		}
		return err
	})
	if err != nil {
		return SoundFontResult{}, err
	}
	if out.CleanupTask != "" {
		if err := s.repo.runDeletion(ctx, out.CleanupTask, s.store.Delete); err != nil {
			log.Printf("packages: SoundFont upload cleanup pending (task %s): %v", out.CleanupTask, err)
		}
	}
	if out.SoundFont.ID == "" {
		return SoundFontResult{}, duplicateError(out.DuplicateOf)
	}
	return SoundFontResult{SoundFont: out.SoundFont, Created: out.Created}, nil
}

// SoundFontURL (admin) signs a ten-minute public GET of the SoundFont.
func (s *Service) SoundFontURL(ctx context.Context, actor auth.User, id string) (SignedURL, error) {
	if actor.Role != auth.RoleAdmin {
		return SignedURL{}, ErrForbidden
	}
	sf, err := s.soundFont(ctx, id, func(string) error { return ErrNotFound })
	if err != nil {
		return SignedURL{}, err
	}
	req, err := s.store.PresignGet(ctx, storage.Public, sf.storageKey, SignedURLTTL)
	if err != nil {
		return SignedURL{}, err
	}
	return SignedURL{URL: req.URL, ExpiresAt: req.ExpiresAt}, nil
}

// soundFont resolves a SoundFont ID; missing or malformed IDs become missing(id).
func (s *Service) soundFont(ctx context.Context, id string, missing func(string) error) (SoundFont, error) {
	if !uuidRe.MatchString(id) {
		return SoundFont{}, missing(id)
	}
	sf, err := s.repo.soundFont(ctx, strings.ToLower(id))
	if errors.Is(err, errNoRows) {
		return SoundFont{}, missing(id)
	}
	return sf, err
}

func invalidSoundFontRef(string) error {
	return invalid("invalid_soundfont", "soundfont_id must name an existing SoundFont")
}

func validateAccompanimentRequest(rawMode string, soundFontID *string) (string, error) {
	mode, ok := accompanimentMode(rawMode)
	if !ok {
		return "", badRequest("invalid_accompaniment_mode", "accompaniment_mode must be synth or demucs_no_vocals")
	}
	if mode == AccompanimentSynth {
		if soundFontID == nil || *soundFontID == "" {
			return "", badRequest("soundfont_required", "soundfont_id is required for synth accompaniment")
		}
	} else if soundFontID != nil {
		return "", badRequest("soundfont_not_allowed", "soundfont_id must be omitted for demucs_no_vocals accompaniment")
	}
	return mode, nil
}

func soundFontInput(sf SoundFont) map[string]any {
	return map[string]any{"id": sf.ID, "version": sf.Version, "sha256": sf.SHA256, "storage_key": sf.storageKey}
}

// ---- revisions, previews and renders ----

func (s *Service) authorizeRevision(ctx context.Context, actor auth.User, id string) (revisionInfo, error) {
	if !isStaff(actor) {
		return revisionInfo{}, ErrForbidden
	}
	if !uuidRe.MatchString(id) {
		return revisionInfo{}, ErrNotFound
	}
	ri, err := s.repo.revision(ctx, strings.ToLower(id))
	if errors.Is(err, errNoRows) {
		return revisionInfo{}, ErrNotFound
	}
	if err != nil {
		return revisionInfo{}, err
	}
	if !canAccess(actor, ri.Owner) {
		return revisionInfo{}, ErrNotFound
	}
	return ri, nil
}

// AuthorizeRevision is the read-only preflight of the revision POST routes,
// so foreign, unknown and malformed IDs are 404 before the body is read.
func (s *Service) AuthorizeRevision(ctx context.Context, actor auth.User, id string) error {
	_, err := s.authorizeRevision(ctx, actor, id)
	return err
}

func inputHash(kind string, input map[string]any) (string, []byte, error) {
	in, err := json.Marshal(input)
	if err != nil {
		return "", nil, err
	}
	hashed, err := json.Marshal(map[string]any{"kind": kind, "input": input})
	if err != nil {
		return "", nil, err
	}
	sum := sha256.Sum256(hashed)
	return hex.EncodeToString(sum[:]), in, nil
}

func addSeparationFields(input map[string]any, snapshot separationSnapshot) {
	input["accompaniment_mode"] = AccompanimentDemucsNoVocals
	input["source_sha256"] = snapshot.SourceSHA256
	input["demucs_model"] = snapshot.DemucsModel
	input["mix_version"] = DemucsNoVocalsMixVersion
	input["stems"] = snapshot.Stems
}

// RequestPreview queues a render_preview job of the exact revision for the
// range [start_ms, end_ms) (at most 30 s, inside the score) with the requested
// accompaniment. Identical active requests return the same job. The production
// status is never changed.
func (s *Service) RequestPreview(ctx context.Context, actor auth.User, revisionID string, in PreviewRequest) (PreviewResult, error) {
	ri, err := s.authorizeRevision(ctx, actor, revisionID)
	if err != nil {
		return PreviewResult{}, err
	}
	var score struct {
		DurationMS int64 `json:"duration_ms"`
	}
	if err := json.Unmarshal(ri.Score, &score); err != nil {
		return PreviewResult{}, err
	}
	if in.StartMS == nil || in.EndMS == nil {
		return PreviewResult{}, invalid("invalid_range", "start_ms and end_ms are required")
	}
	start, end := *in.StartMS, *in.EndMS
	if start < 0 || start >= end || end > score.DurationMS || end-start > MaxPreviewMS {
		return PreviewResult{}, invalid("invalid_range", "The preview range must satisfy 0 <= start_ms < end_ms <= duration and last at most 30 s")
	}
	mode, err := validateAccompanimentRequest(in.AccompanimentMode, in.SoundFontID)
	if err != nil {
		return PreviewResult{}, err
	}
	input := map[string]any{"revision_id": ri.ID, "start_ms": start, "end_ms": end, "renderer_version": s.opts.RendererVersion}
	if mode == AccompanimentSynth {
		sf, err := s.soundFont(ctx, *in.SoundFontID, invalidSoundFontRef)
		if err != nil {
			return PreviewResult{}, err
		}
		input["soundfont"] = soundFontInput(sf)
	}
	id, err := newUUID()
	if err != nil {
		return PreviewResult{}, err
	}
	plan := func(resolve separationResolver) (string, []byte, error) {
		if mode == AccompanimentDemucsNoVocals {
			snapshot, err := resolve()
			if err != nil {
				return "", nil, err
			}
			addSeparationFields(input, snapshot)
		}
		return inputHash("render_preview", input)
	}
	j, created, err := s.repo.enqueuePreview(ctx, id, ri.ProductionID, ri.ID, plan)
	if err != nil {
		return PreviewResult{}, err
	}
	return PreviewResult{Job: j, Created: created}, nil
}

// PreviewURL signs a public GET of a succeeded preview's audio. Other kinds,
// foreign, unknown and malformed IDs are 404; previews that are not (yet)
// succeeded are 409.
func (s *Service) PreviewURL(ctx context.Context, actor auth.User, jobID string) (SignedURL, error) {
	if !isStaff(actor) {
		return SignedURL{}, ErrForbidden
	}
	if !uuidRe.MatchString(jobID) {
		return SignedURL{}, ErrNotFound
	}
	j, err := s.repo.job(ctx, strings.ToLower(jobID))
	if errors.Is(err, errNoRows) {
		return SignedURL{}, ErrNotFound
	}
	if err != nil {
		return SignedURL{}, err
	}
	if !canAccess(actor, j.Owner) || j.Kind != "render_preview" {
		return SignedURL{}, ErrNotFound
	}
	if j.Status != "succeeded" {
		return SignedURL{}, conflict("preview_unavailable", "Only a succeeded preview has audio (this one is "+j.Status+")")
	}
	var out struct {
		Preview struct {
			StorageKey string `json:"storage_key"`
		} `json:"preview"`
	}
	_ = json.Unmarshal(j.Output, &out)
	if out.Preview.StorageKey != jobs.PreviewPrefix(j.ProductionID, j.InputHash)+jobs.PreviewName {
		return SignedURL{}, conflict("preview_unavailable", "The preview has no audio")
	}
	req, err := s.store.PresignGet(ctx, storage.Public, out.Preview.StorageKey, SignedURLTTL)
	if err != nil {
		return SignedURL{}, err
	}
	return SignedURL{URL: req.URL, ExpiresAt: req.ExpiresAt}, nil
}

// audibleNotes counts notes of unmuted tracks with a non-zero volume.
func audibleNotes(score json.RawMessage) (int, error) {
	var doc struct {
		Tracks []struct {
			Muted  bool              `json:"muted"`
			Volume float64           `json:"volume"`
			Notes  []json.RawMessage `json:"notes"`
		} `json:"tracks"`
	}
	if err := json.Unmarshal(score, &doc); err != nil {
		return 0, err
	}
	n := 0
	for _, t := range doc.Tracks {
		if !t.Muted && t.Volume > 0 {
			n += len(t.Notes)
		}
	}
	return n, nil
}

// modelVersions flattens the draft's recorded tool versions (latest succeeded
// transcribe_score output.model and transcribe_lyrics output.model) into
// string values; they are reported in the manifest, not hashed.
func modelVersions(scoreModel json.RawMessage, lyricsModel *string) map[string]string {
	out := map[string]string{}
	var m map[string]any
	if len(scoreModel) > 0 && json.Unmarshal(scoreModel, &m) == nil {
		for k, v := range m {
			switch x := v.(type) {
			case string:
				out[k] = x
			case float64:
				out[k] = fmt.Sprint(x)
			}
		}
	}
	if lyricsModel != nil && *lyricsModel != "" {
		out["whisper"] = *lyricsModel
	}
	return out
}

var renderableStatus = map[string]bool{"needs_editing": true, "published": true, "rendering": true}

// RequestRender queues the production render of the current revision. See
// renderPlan for the configuration hash; the same revision and configuration
// is idempotent (the active job, or the already published package).
func (s *Service) RequestRender(ctx context.Context, actor auth.User, revisionID string, in RenderRequest) (RenderResult, error) {
	ri, err := s.authorizeRevision(ctx, actor, revisionID)
	if err != nil {
		return RenderResult{}, err
	}
	if !in.Reviewed {
		return RenderResult{}, invalid("review_required", "Confirm that the score and lyrics were reviewed (reviewed: true)")
	}
	mode, err := validateAccompanimentRequest(in.AccompanimentMode, in.SoundFontID)
	if err != nil {
		return RenderResult{}, err
	}
	var sf SoundFont
	if mode == AccompanimentSynth {
		sf, err = s.soundFont(ctx, *in.SoundFontID, invalidSoundFontRef)
		if err != nil {
			return RenderResult{}, err
		}
	}
	res, err := s.repo.requestRender(ctx, ri.ID, func(owner string) bool { return canAccess(actor, owner) },
		func(rc renderContext, cover func(string) (*coverAsset, error), resolve separationResolver) (string, string, []byte, error) {
			return s.plan(actor, ri.ID, mode, sf, in.AllowEmptyScore, rc, cover, resolve)
		})
	if errors.Is(err, errNoRows) {
		return RenderResult{}, ErrNotFound
	}
	return res, err
}

// plan validates the locked render context and computes the job:
//   - the revision must be the production's current revision (historical
//     revisions are 409 stale_revision) and the production renderable
//     (needs_editing, published or rendering) with a live source and duration;
//   - a synth score without audible notes needs allow_empty_score (422 empty_score);
//   - a visualizer cover_asset must be an image asset of this production;
//     the job's cover style is "overlay" only when cover_style says so and a
//     cover is set (else "image"), and its credit is the Openverse attribution.
//
// render_config_hash = SHA-256 of the canonical JSON of the revision ID and
// content hash, the source hash, the SoundFont or separated-stem snapshot, the
// production metadata, the cover hash, style and credit (only with a cover)
// and the renderer version.
func (s *Service) plan(actor auth.User, revisionID, mode string, sf SoundFont, allowEmpty bool, rc renderContext,
	coverOf func(string) (*coverAsset, error), resolve separationResolver) (string, string, []byte, error) {
	if rc.CurrentRevision == nil || *rc.CurrentRevision != revisionID {
		return "", "", nil, conflict("stale_revision", "Only the production's current revision can be rendered")
	}
	if !renderableStatus[rc.Status] {
		return "", "", nil, conflict("invalid_production_state", "The production cannot be rendered while it is "+rc.Status)
	}
	if rc.SourceKey == nil || rc.SourceSHA == nil || rc.MediaKind == nil || rc.DurationMS == nil {
		if mode == AccompanimentDemucsNoVocals {
			_, err := separationUnavailable()
			return "", "", nil, err
		}
		return "", "", nil, conflict("source_missing", "The production has no ingested source")
	}
	if mode == AccompanimentSynth {
		n, err := audibleNotes(rc.Score)
		if err != nil {
			return "", "", nil, err
		}
		if n == 0 && !allowEmpty {
			return "", "", nil, invalid("empty_score", "The score has no audible notes; confirm intentional silence with allow_empty_score")
		}
	}
	var vis struct {
		CoverAsset string `json:"cover_asset"`
		CoverStyle string `json:"cover_style"`
	}
	_ = json.Unmarshal(rc.Visualizer, &vis)
	var cover *coverAsset
	var err error
	if vis.CoverAsset != "" {
		if cover, err = coverOf(vis.CoverAsset); err != nil {
			return "", "", nil, err
		}
		if cover == nil {
			return "", "", nil, invalid("invalid_cover", "The visualizer cover_asset is not an image asset of this production")
		}
		cover.Style = "image"
		if vis.CoverStyle == "overlay" {
			cover.Style = "overlay"
		}
	}
	var snapshot separationSnapshot
	if mode == AccompanimentDemucsNoVocals {
		snapshot, err = resolve()
		if err != nil {
			return "", "", nil, err
		}
	}
	production := map[string]any{"title": rc.Title, "artist": rc.Artist, "language": rc.Language, "duration_ms": *rc.DurationMS}
	var coverSHA any
	if cover != nil {
		coverSHA = cover.SHA256
	}
	configInput := map[string]any{"revision_id": revisionID, "revision_sha256": rc.RevisionSHA, "source_sha256": *rc.SourceSHA,
		"production": production, "cover_sha256": coverSHA, "renderer_version": s.opts.RendererVersion}
	if cover != nil {
		configInput["cover_style"], configInput["cover_credit"] = cover.Style, cover.Credit
	}
	if mode == AccompanimentSynth {
		configInput["soundfont"] = map[string]any{"id": sf.ID, "version": sf.Version, "sha256": sf.SHA256}
	} else {
		addSeparationFields(configInput, snapshot)
	}
	config, err := json.Marshal(configInput)
	if err != nil {
		return "", "", nil, err
	}
	sum := sha256.Sum256(config)
	hash := hex.EncodeToString(sum[:])
	id, err := newUUID()
	if err != nil {
		return "", "", nil, err
	}
	jobInput := map[string]any{
		"package_id": id, "revision_id": revisionID, "revision_sha256": rc.RevisionSHA, "render_config_hash": hash,
		"renderer_version": s.opts.RendererVersion, "source_key": *rc.SourceKey,
		"source":     map[string]any{"key": *rc.SourceKey, "sha256": *rc.SourceSHA, "media_kind": *rc.MediaKind, "duration_ms": *rc.DurationMS},
		"production": production, "cover": cover, "allow_empty_score": allowEmpty,
		"model_versions": modelVersions(rc.ScoreModel, rc.LyricsModel), "requested_by": actor.ID,
	}
	if mode == AccompanimentSynth {
		jobInput["soundfont"] = soundFontInput(sf)
	} else {
		addSeparationFields(jobInput, snapshot)
	}
	input, err := json.Marshal(jobInput)
	return id, hash, input, err
}

// ---- packages ----

func (s *Service) ListPackages(ctx context.Context, actor auth.User, productionID string) ([]Package, error) {
	if !isStaff(actor) {
		return nil, ErrForbidden
	}
	if !uuidRe.MatchString(productionID) {
		return nil, ErrNotFound
	}
	productionID = strings.ToLower(productionID)
	owner, err := s.repo.productionOwner(ctx, productionID)
	if errors.Is(err, errNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if !canAccess(actor, owner) {
		return nil, ErrNotFound
	}
	return s.repo.listPackages(ctx, productionID)
}

func (s *Service) load(ctx context.Context, actor auth.User, id string) (Package, jobs.PackageFile, error) {
	if !isStaff(actor) {
		return Package{}, jobs.PackageFile{}, ErrForbidden
	}
	if !uuidRe.MatchString(id) {
		return Package{}, jobs.PackageFile{}, ErrNotFound
	}
	p, owner, m, err := s.repo.pkg(ctx, strings.ToLower(id))
	if errors.Is(err, errNoRows) {
		return Package{}, jobs.PackageFile{}, ErrNotFound
	}
	if err != nil {
		return Package{}, jobs.PackageFile{}, err
	}
	if !canAccess(actor, owner) {
		return Package{}, jobs.PackageFile{}, ErrNotFound
	}
	return p, m, nil
}

func (s *Service) GetPackage(ctx context.Context, actor auth.User, id string) (Package, error) {
	p, _, err := s.load(ctx, actor, id)
	return p, err
}

// files lists the package's verified files in manifest order.
func files(p Package) ([]jobs.PackageFile, error) {
	var doc manifestDoc
	if err := json.Unmarshal(p.Manifest, &doc); err != nil {
		return nil, err
	}
	out := make([]jobs.PackageFile, 0, len(doc.Files))
	for _, f := range doc.Files {
		out = append(out, jobs.PackageFile{Path: f.Path, MIME: f.MIME, StorageKey: jobs.PackagePrefix(p.ProductionID, p.ID) + f.Path,
			SizeBytes: f.SizeBytes, SHA256: f.SHA256})
	}
	return out, nil
}

// FileURL signs a public GET of one manifest-listed file; any other path is 404.
func (s *Service) FileURL(ctx context.Context, actor auth.User, id, filePath string) (SignedURL, error) {
	p, _, err := s.load(ctx, actor, id)
	if err != nil {
		return SignedURL{}, err
	}
	fs, err := files(p)
	if err != nil {
		return SignedURL{}, err
	}
	for _, f := range fs {
		if f.Path == filePath && safePath(filePath) {
			req, err := s.store.PresignGet(ctx, storage.Public, f.StorageKey, SignedURLTTL)
			if err != nil {
				return SignedURL{}, err
			}
			return SignedURL{URL: req.URL, ExpiresAt: req.ExpiresAt}, nil
		}
	}
	return SignedURL{}, notFound("file_not_found", "The package has no such file")
}

// storedCompression: already-compressed media are stored, text is deflated.
func storedCompression(mimeType string) uint16 {
	mt, _, _ := mime.ParseMediaType(mimeType)
	if strings.HasPrefix(mt, "audio/") || strings.HasPrefix(mt, "video/") || strings.HasPrefix(mt, "image/") {
		if mt != "audio/midi" {
			return zip.Store
		}
	}
	return zip.Deflate
}

// Download streams a ZIP of manifest.json and the manifest-listed files read
// from storage (no second stored copy). Each entry is hashed while streaming;
// a size or SHA-256 mismatch aborts the archive with an error.
func (s *Service) Download(ctx context.Context, actor auth.User, id string) (Download, error) {
	p, manifest, err := s.load(ctx, actor, id)
	if err != nil {
		return Download{}, err
	}
	fs, err := files(p)
	if err != nil {
		return Download{}, err
	}
	entries := append([]jobs.PackageFile{manifest}, fs...)
	return Download{
		Filename: "karaoke-package-" + p.ID + ".zip",
		Write: func(ctx context.Context, w io.Writer) error {
			zw := zip.NewWriter(w)
			for _, e := range entries {
				if err := s.writeEntry(ctx, zw, e, p.CreatedAt); err != nil {
					return err
				}
			}
			return zw.Close()
		},
	}, nil
}

func (s *Service) writeEntry(ctx context.Context, zw *zip.Writer, f jobs.PackageFile, modified time.Time) error {
	rc, err := s.store.Open(ctx, f.StorageKey, "")
	if err != nil {
		return fmt.Errorf("packages: open %s: %w", f.Path, err)
	}
	defer rc.Close()
	fw, err := zw.CreateHeader(&zip.FileHeader{Name: f.Path, Method: storedCompression(f.MIME), Modified: modified.UTC()})
	if err != nil {
		return err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(fw, h), io.LimitReader(rc, f.SizeBytes+1))
	if err != nil {
		return fmt.Errorf("packages: stream %s: %w", f.Path, err)
	}
	if n != f.SizeBytes || hex.EncodeToString(h.Sum(nil)) != f.SHA256 {
		return fmt.Errorf("packages: %s no longer matches its recorded size and SHA-256", f.Path)
	}
	return nil
}
