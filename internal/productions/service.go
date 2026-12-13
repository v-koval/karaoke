package productions

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"karaoke/internal/auth"
	"karaoke/internal/storage"
)

const (
	UploadURLTTL = 5 * time.Minute
	SourceURLTTL = 10 * time.Minute

	maxTextRunes   = 500
	maxFilenameLen = 255
)

// ObjectStore is the subset of storage the service needs.
type ObjectStore interface {
	PresignPut(ctx context.Context, aud storage.Audience, key, contentType string, size int64, ttl time.Duration) (storage.PresignedRequest, error)
	PresignGet(ctx context.Context, aud storage.Audience, key string, ttl time.Duration) (storage.PresignedRequest, error)
	Head(ctx context.Context, key string) (storage.ObjectInfo, error)
	StreamSHA256(ctx context.Context, key, ifMatch string) (storage.Digest, error)
	Copy(ctx context.Context, src, dst, ifMatch string) error
	// Put writes a small object the API itself verified (found covers).
	Put(ctx context.Context, key, contentType string, body []byte) error
	// Open streams a whole object, conditional on ifMatch when non-empty.
	Open(ctx context.Context, key, ifMatch string) (io.ReadCloser, error)
	Delete(ctx context.Context, key string) error
}

type Options struct {
	MaxSourceBytes int64
	// WhisperModel, DemucsModel and ScoreTranscriber become the
	// whisper_model/demucs_model/score_transcriber parameters of new ingest jobs
	// (defaults small, htdemucs and basic_pitch).
	WhisperModel     string
	DemucsModel      string
	ScoreTranscriber string
	// Allowed* are what a manual reprocess may select (default: just the
	// default above).
	AllowedWhisperModels     []string
	AllowedDemucsModels      []string
	AllowedScoreTranscribers []string
}

type Service struct {
	repo  *Repository
	store ObjectStore
	opts  Options
	now   func() time.Time
}

var _ API = (*Service)(nil)

func NewService(repo *Repository, store ObjectStore, opts Options) *Service {
	if opts.WhisperModel == "" {
		opts.WhisperModel = "small"
	}
	if opts.DemucsModel == "" {
		opts.DemucsModel = "htdemucs"
	}
	if opts.ScoreTranscriber == "" {
		opts.ScoreTranscriber = "basic_pitch"
	}
	opts.AllowedWhisperModels = allowedWith(opts.AllowedWhisperModels, opts.WhisperModel)
	opts.AllowedDemucsModels = allowedWith(opts.AllowedDemucsModels, opts.DemucsModel)
	opts.AllowedScoreTranscribers = allowedWith(opts.AllowedScoreTranscribers, opts.ScoreTranscriber)
	return &Service{repo: repo, store: store, opts: opts, now: time.Now}
}

// allowedWith returns a private copy of list that always contains def.
func allowedWith(list []string, def string) []string {
	out := slices.Clone(list)
	if !slices.Contains(out, def) {
		out = append(out, def)
	}
	return out
}

// PipelineOptions lists the reprocess choices (admins and editors).
func (s *Service) PipelineOptions(_ context.Context, actor auth.User) (PipelineOptions, error) {
	if !isStaff(actor) {
		return PipelineOptions{}, ErrForbidden
	}
	return PipelineOptions{
		WhisperModel:     ModelChoice{Default: s.opts.WhisperModel, Allowed: slices.Clone(s.opts.AllowedWhisperModels)},
		DemucsModel:      ModelChoice{Default: s.opts.DemucsModel, Allowed: slices.Clone(s.opts.AllowedDemucsModels)},
		ScoreTranscriber: ModelChoice{Default: s.opts.ScoreTranscriber, Allowed: slices.Clone(s.opts.AllowedScoreTranscribers)},
	}, nil
}

var (
	uuidRe           = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	allowedExts      = map[string]bool{".mp3": true, ".wav": true, ".flac": true, ".ogg": true, ".m4a": true, ".mp4": true, ".mkv": true, ".webm": true}
	errNoSource      = &Error{Kind: KindNotFound, Code: "source_not_found", Message: "Production has no source"}
	errUnknownKey    = invalid("unknown_upload", "Key was not issued for this production")
	errObjectMissing = invalid("object_missing", "Uploaded object was not found")
	errSizeMismatch  = invalid("size_mismatch", "Uploaded object size does not match the declared size")
	errObjectChanged = conflict("object_changed", "Uploaded object changed during verification; upload it again and retry")
)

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

// load returns the production if actor may access it. Unknown, malformed and
// foreign IDs are indistinguishable (ErrNotFound).
func (s *Service) load(ctx context.Context, actor auth.User, id string) (Production, error) {
	if !isStaff(actor) {
		return Production{}, ErrForbidden
	}
	if !uuidRe.MatchString(id) {
		return Production{}, ErrNotFound
	}
	p, err := s.repo.Get(ctx, strings.ToLower(id))
	if errors.Is(err, errNoRows) {
		return Production{}, ErrNotFound
	}
	if err != nil {
		return Production{}, err
	}
	if actor.Role != auth.RoleAdmin && p.CreatedBy != actor.ID {
		return Production{}, ErrNotFound
	}
	return p, nil
}

func cleanText(field, v string, required bool) (string, error) {
	v = strings.TrimSpace(v)
	if required && v == "" {
		return "", invalid("validation_failed", field+" is required")
	}
	if !utf8.ValidString(v) || utf8.RuneCountInString(v) > maxTextRunes {
		return "", invalid("validation_failed", fmt.Sprintf("%s must be valid text of at most %d characters", field, maxTextRunes))
	}
	for _, r := range v {
		if unicode.IsControl(r) {
			return "", invalid("validation_failed", field+" must not contain control characters")
		}
	}
	return v, nil
}

func checkLanguage(v string) error {
	if v != "ru" && v != "en" {
		return invalid("validation_failed", "language must be ru or en")
	}
	return nil
}

func (s *Service) Create(ctx context.Context, actor auth.User, in CreateInput) (Production, error) {
	if !isStaff(actor) {
		return Production{}, ErrForbidden
	}
	var err error
	if in.Title, err = cleanText("title", in.Title, true); err != nil {
		return Production{}, err
	}
	if in.Artist, err = cleanText("artist", in.Artist, false); err != nil {
		return Production{}, err
	}
	if err := checkLanguage(in.Language); err != nil {
		return Production{}, err
	}
	if in.ID != "" {
		if !uuidRe.MatchString(in.ID) {
			return Production{}, invalid("invalid_id", "id must be a UUID")
		}
		in.ID = strings.ToLower(in.ID)
	}
	return s.repo.Create(ctx, actor.ID, in)
}

func (s *Service) List(ctx context.Context, actor auth.User) ([]Production, error) {
	if !isStaff(actor) {
		return nil, ErrForbidden
	}
	owner := actor.ID
	if actor.Role == auth.RoleAdmin {
		owner = ""
	}
	return s.repo.List(ctx, owner)
}

func (s *Service) Get(ctx context.Context, actor auth.User, id string) (Production, error) {
	return s.load(ctx, actor, id)
}

// Update changes only title, artist and language. Published packages carry
// their own manifest copies and are never touched here.
func (s *Service) Update(ctx context.Context, actor auth.User, id string, in UpdateInput) (Production, error) {
	p, err := s.load(ctx, actor, id)
	if err != nil {
		return Production{}, err
	}
	if in.Title == nil && in.Artist == nil && in.Language == nil {
		return Production{}, invalid("validation_failed", "at least one of title, artist, language is required")
	}
	if in.Title != nil {
		v, err := cleanText("title", *in.Title, true)
		if err != nil {
			return Production{}, err
		}
		in.Title = &v
	}
	if in.Artist != nil {
		v, err := cleanText("artist", *in.Artist, false)
		if err != nil {
			return Production{}, err
		}
		in.Artist = &v
	}
	if in.Language != nil {
		if err := checkLanguage(*in.Language); err != nil {
			return Production{}, err
		}
	}
	out, err := s.repo.Update(ctx, p.ID, in)
	if errors.Is(err, errNoRows) {
		return Production{}, ErrNotFound
	}
	return out, err
}

func checkFilename(name string) error {
	bad := invalid("invalid_filename", "Filename must be a plain name ending in .mp3, .wav, .flac, .ogg, .m4a, .mp4, .mkv or .webm")
	if name == "" || len(name) > maxFilenameLen || !utf8.ValidString(name) || strings.ContainsAny(name, `/\`) {
		return bad
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return bad
		}
	}
	ext := strings.ToLower(path.Ext(name))
	if !allowedExts[ext] || strings.TrimSpace(strings.TrimSuffix(name, path.Ext(name))) == "" {
		return bad
	}
	return nil
}

// checkContentType is a preliminary check only; FFprobe during ingest is authoritative.
func checkContentType(ct string) (string, error) {
	mt, _, err := mime.ParseMediaType(ct)
	if err == nil && (strings.HasPrefix(mt, "audio/") || strings.HasPrefix(mt, "video/") || mt == "application/octet-stream") {
		return mt, nil
	}
	return "", invalid("invalid_content_type", "Content type must be audio/*, video/* or application/octet-stream")
}

// RequestUpload issues a five-minute presigned PUT for a fresh server-generated
// key sources/{production}/{uuid}. Size and content type are signed, so S3
// rejects an upload that differs from the declaration.
func (s *Service) RequestUpload(ctx context.Context, actor auth.User, id string, in UploadRequest) (UploadTicket, error) {
	p, err := s.load(ctx, actor, id)
	if err != nil {
		return UploadTicket{}, err
	}
	if err := checkFilename(in.Filename); err != nil {
		return UploadTicket{}, err
	}
	ct, err := checkContentType(in.ContentType)
	if err != nil {
		return UploadTicket{}, err
	}
	if in.Size <= 0 {
		return UploadTicket{}, invalid("invalid_size", "size must be a positive number of bytes")
	}
	if in.Size > s.opts.MaxSourceBytes {
		return UploadTicket{}, ErrTooLarge
	}
	if p.SourceID != nil {
		return UploadTicket{}, errSourceExists
	}
	objID, err := newUUID()
	if err != nil {
		return UploadTicket{}, err
	}
	key := storage.SourceUploadKey(p.ID, objID)
	req, err := s.store.PresignPut(ctx, storage.Public, key, ct, in.Size, UploadURLTTL)
	if err != nil {
		return UploadTicket{}, err
	}
	if err := s.repo.CreateUpload(ctx, upload{
		ID: objID, ProductionID: p.ID, Key: key, Filename: in.Filename, MIME: ct,
		DeclaredSize: in.Size, RequestedBy: actor.ID, ExpiresAt: req.ExpiresAt,
	}); err != nil {
		return UploadTicket{}, err
	}
	return UploadTicket{ProductionID: p.ID, Key: key, Method: req.Method, URL: req.URL, Headers: req.Headers, ExpiresAt: req.ExpiresAt}, nil
}

// CompleteUpload verifies the mutable upload object against its ticket
// (existence, size, content type), streams its SHA-256 conditionally on the
// HEAD ETag, and attaches it by conditionally copying those exact bytes to the
// immutable key sources/{production}/{sha256}. A consumed ticket is answered
// from the database without rehashing: the existing job is returned only while
// the live source is the one this ticket attached.
func (s *Service) CompleteUpload(ctx context.Context, actor auth.User, id, key string) (CompleteResult, error) {
	p, err := s.load(ctx, actor, id)
	if err != nil {
		return CompleteResult{}, err
	}
	if storage.ValidateKey(key) != nil || !strings.HasPrefix(key, storage.SourceUploadPrefix(p.ID)) {
		return CompleteResult{}, invalid("invalid_key", "Key does not belong to this production")
	}
	up, err := s.repo.Upload(ctx, p.ID, key)
	if errors.Is(err, errNoRows) {
		return CompleteResult{}, errUnknownKey
	}
	if err != nil {
		return CompleteResult{}, err
	}
	if up.ConsumedAt != nil {
		return s.repo.ConsumedResult(ctx, up)
	}
	if p.SourceID != nil {
		return CompleteResult{}, errSourceExists
	}
	info, err := s.store.Head(ctx, key)
	if errors.Is(err, storage.ErrNotFound) {
		return CompleteResult{}, errObjectMissing
	}
	if err != nil {
		return CompleteResult{}, err
	}
	if info.Size != up.DeclaredSize {
		return CompleteResult{}, errSizeMismatch
	}
	if info.ContentType != up.MIME {
		return CompleteResult{}, invalid("content_type_mismatch", "Uploaded object content type does not match the declared type")
	}
	d, err := s.store.StreamSHA256(ctx, key, info.ETag)
	if err != nil {
		return CompleteResult{}, mapObjectErr(err)
	}
	if d.Size != up.DeclaredSize {
		return CompleteResult{}, errSizeMismatch
	}
	finalKey := storage.SourceFinalKey(p.ID, d.SHA256)
	res, task, err := s.repo.CompleteSource(ctx, attachment{
		Upload: up, FinalKey: finalKey, SHA256: d.SHA256, Size: d.Size, RequestedBy: actor.ID,
		WhisperModel: s.opts.WhisperModel, DemucsModel: s.opts.DemucsModel, ScoreTranscriber: s.opts.ScoreTranscriber,
		Copy: func(ctx context.Context) error { return s.store.Copy(ctx, key, finalKey, info.ETag) },
	})
	if errors.Is(err, errNoRows) {
		return CompleteResult{}, ErrNotFound
	}
	if err != nil {
		return CompleteResult{}, mapObjectErr(err)
	}
	if task != nil {
		// The attachment is committed; a failed cleanup stays as a durable task.
		if _, err := s.repo.ProcessDeletion(ctx, task.ID, s.store.Delete); err != nil {
			log.Printf("productions: upload cleanup bookkeeping failed (task %s): %v", task.ID, err)
		}
	}
	return res, nil
}

func mapObjectErr(err error) error {
	switch {
	case errors.Is(err, storage.ErrPreconditionFailed):
		return errObjectChanged
	case errors.Is(err, storage.ErrNotFound):
		return errObjectMissing
	}
	return err
}

// DeleteSource (admin only) detaches the source, cancels active jobs and
// records a deletion task in one transaction, then deletes the object. On S3
// failure the task keeps the attempt count and error; a later call retries it.
func (s *Service) DeleteSource(ctx context.Context, actor auth.User, id string) (DeleteResult, error) {
	if actor.Role != auth.RoleAdmin {
		return DeleteResult{}, ErrForbidden
	}
	p, err := s.load(ctx, actor, id)
	if err != nil {
		return DeleteResult{}, err
	}
	detached, err := s.repo.DetachSource(ctx, p.ID, actor.ID)
	if errors.Is(err, errNoRows) {
		return DeleteResult{}, ErrNotFound
	}
	if err != nil {
		return DeleteResult{}, err
	}
	tasks, err := s.repo.PendingDeletions(ctx, storage.SourcePrefix(p.ID))
	if err != nil {
		return DeleteResult{}, err
	}
	if !detached && len(tasks) == 0 {
		return DeleteResult{}, errNoSource
	}
	var res DeleteResult
	for _, t := range tasks {
		pending, err := s.repo.ProcessDeletion(ctx, t.ID, s.store.Delete)
		if err != nil {
			return DeleteResult{}, err
		}
		res.CleanupPending = res.CleanupPending || pending
	}
	return res, nil
}

// SourceURL returns a ten-minute public GET URL for the live source.
func (s *Service) SourceURL(ctx context.Context, actor auth.User, id string) (SignedURL, error) {
	p, err := s.load(ctx, actor, id)
	if err != nil {
		return SignedURL{}, err
	}
	if p.SourceID == nil {
		return SignedURL{}, errNoSource
	}
	src, err := s.repo.LiveSource(ctx, p.ID)
	if errors.Is(err, errNoRows) {
		return SignedURL{}, errNoSource
	}
	if err != nil {
		return SignedURL{}, err
	}
	req, err := s.store.PresignGet(ctx, storage.Public, src.StorageKey, SourceURLTTL)
	if err != nil {
		return SignedURL{}, err
	}
	return SignedURL{URL: req.URL, ExpiresAt: req.ExpiresAt}, nil
}

var (
	errNoLiveSource = conflict("no_source", "The production has no source to reprocess")
	errJobActive    = conflict("job_active", "The production is already being processed")
	modelNameRe     = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
)

func pick(value, def string, allowed []string) (string, error) {
	if value == "" {
		value = def
	}
	if !slices.Contains(allowed, value) {
		name := "the chosen model"
		if modelNameRe.MatchString(value) {
			name = "Model " + value
		}
		return "", invalid("invalid_model", name+" is not allowed for reprocessing")
	}
	return value, nil
}

// Reprocess queues a full pipeline run of the live source with the chosen
// models. The result becomes a new draft revision (see jobs attachDraftRevision).
func (s *Service) Reprocess(ctx context.Context, actor auth.User, id string, in ReprocessInput) (Job, error) {
	p, err := s.load(ctx, actor, id)
	if err != nil {
		return Job{}, err
	}
	whisper, err := pick(in.WhisperModel, s.opts.WhisperModel, s.opts.AllowedWhisperModels)
	if err != nil {
		return Job{}, err
	}
	demucs, err := pick(in.DemucsModel, s.opts.DemucsModel, s.opts.AllowedDemucsModels)
	if err != nil {
		return Job{}, err
	}
	score, err := pick(in.ScoreTranscriber, s.opts.ScoreTranscriber, s.opts.AllowedScoreTranscribers)
	if err != nil {
		return Job{}, err
	}
	if score == "stem_ensemble" && demucs != "htdemucs_6s" {
		return Job{}, invalid("invalid_combination", "stem_ensemble needs the htdemucs_6s separation")
	}
	keep := in.KeepLyrics == nil || *in.KeepLyrics
	job, err := s.repo.Reprocess(ctx, p.ID, whisper, demucs, score, keep)
	if errors.Is(err, errNoRows) {
		return Job{}, ErrNotFound
	}
	return job, err
}

const maxRecognizedLyricsBytes = 16 << 20

var errNoRecognizedLyrics = &Error{Kind: KindNotFound, Code: "recognized_lyrics_not_found", Message: "No reprocess has kept edited lyrics yet"}

// recognizedLyricsKeyRe is the worker's layout of a lyrics artifact:
// productions/<id>/working/transcribe_lyrics/<sha256>/lyrics.json.
var recognizedLyricsKeyRe = regexp.MustCompile(`^productions/([0-9a-f-]{36})/working/transcribe_lyrics/[0-9a-f]{64}/lyrics\.json$`)

// RecognizedLyrics returns what speech recognition heard in the newest
// reprocess that kept the edited lyrics. The artifact is read locally from
// storage, bounded and verified against its recorded size and SHA-256.
func (s *Service) RecognizedLyrics(ctx context.Context, actor auth.User, id string) (RecognizedLyrics, error) {
	p, err := s.load(ctx, actor, id)
	if err != nil {
		return RecognizedLyrics{}, err
	}
	key, sum, size, err := s.repo.recognizedLyricsAsset(ctx, p.ID)
	if errors.Is(err, errNoRows) {
		return RecognizedLyrics{}, errNoRecognizedLyrics
	}
	if err != nil {
		return RecognizedLyrics{}, err
	}
	if m := recognizedLyricsKeyRe.FindStringSubmatch(key); m == nil || m[1] != p.ID || size <= 0 || size > maxRecognizedLyricsBytes {
		log.Printf("productions: recognized lyrics of %s: artifact description rejected", p.ID)
		return RecognizedLyrics{}, errNoRecognizedLyrics
	}
	rc, err := s.store.Open(ctx, key, "")
	if errors.Is(err, storage.ErrNotFound) {
		return RecognizedLyrics{}, errNoRecognizedLyrics
	}
	if err != nil {
		return RecognizedLyrics{}, err
	}
	defer rc.Close()
	body, err := io.ReadAll(io.LimitReader(rc, maxRecognizedLyricsBytes+1))
	if err != nil {
		return RecognizedLyrics{}, err
	}
	digest := sha256.Sum256(body)
	if int64(len(body)) != size || hex.EncodeToString(digest[:]) != sum {
		log.Printf("productions: recognized lyrics of %s: integrity mismatch", p.ID)
		return RecognizedLyrics{}, errNoRecognizedLyrics
	}
	var doc struct {
		Lines []struct {
			Text string `json:"text"`
		} `json:"lines"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		log.Printf("productions: recognized lyrics of %s: invalid document", p.ID)
		return RecognizedLyrics{}, errNoRecognizedLyrics
	}
	lines := make([]string, 0, len(doc.Lines))
	for _, l := range doc.Lines {
		lines = append(lines, strings.ReplaceAll(strings.TrimSpace(l.Text), "\n", " "))
	}
	return RecognizedLyrics{Text: strings.Join(lines, "\n")}, nil
}
