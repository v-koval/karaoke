package jobs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"mime"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"karaoke/internal/auth"
	"karaoke/internal/contracts"
	"karaoke/internal/storage"
)

// Signer is the subset of storage used to sign worker object URLs.
type Signer interface {
	PresignPut(ctx context.Context, aud storage.Audience, key, contentType string, size int64, ttl time.Duration) (storage.PresignedRequest, error)
	PresignGet(ctx context.Context, aud storage.Audience, key string, ttl time.Duration) (storage.PresignedRequest, error)
}

// ObjectReader reads small worker artifacts (the score and lyrics JSON drafts)
// through the internal storage client; *storage.S3 implements it.
type ObjectReader interface {
	ReadSmall(ctx context.Context, key string, max int64) ([]byte, error)
}

// DraftValidator checks the score and lyrics documents that become a draft
// revision. The default is the full Go contract validation
// (contracts.Default().ValidateDraft: JSON Schema, semantic invariants, no NUL
// text). A *contracts.ValidationError becomes a 422 invalid_output carrying
// the field paths; an *Error is returned as is; anything else is a 500.
type DraftValidator func(score, lyrics json.RawMessage) error

// DefaultMaxDraftBytes caps each JSON draft read on score completion.
const DefaultMaxDraftBytes = 16 << 20

type Options struct {
	// LeaseDuration defaults to LeaseDuration (15 minutes).
	LeaseDuration time.Duration
	// SignTTL defaults to SignTTL and is capped at it.
	SignTTL time.Duration
	// MaxDurationMS bounds the duration an ingest completion may report; it
	// defaults to DefaultMaxDurationMS.
	MaxDurationMS int64
	// MaxDraftBytes caps each score/lyrics JSON draft read on score
	// completion; it defaults to DefaultMaxDraftBytes.
	MaxDraftBytes int64
	// Objects reads drafts; when nil, the signer is used if it implements
	// ObjectReader.
	Objects ObjectReader
	// ValidateDraft defaults to full contract validation (see DraftValidator).
	ValidateDraft DraftValidator
	// VerifyPackage re-verifies render_package outputs against storage before
	// publication (packages.Verifier). Without it render_package completions
	// fail with a 500 and nothing is published.
	VerifyPackage PackageVerifier
}

type Service struct {
	repo   *Repository
	signer Signer
	opts   Options
}

var _ API = (*Service)(nil)

func NewService(repo *Repository, signer Signer, opts Options) *Service {
	if opts.LeaseDuration <= 0 {
		opts.LeaseDuration = LeaseDuration
	}
	if opts.SignTTL <= 0 || opts.SignTTL > SignTTL {
		opts.SignTTL = SignTTL
	}
	if opts.MaxDurationMS <= 0 {
		opts.MaxDurationMS = DefaultMaxDurationMS
	}
	if opts.MaxDraftBytes <= 0 {
		opts.MaxDraftBytes = DefaultMaxDraftBytes
	}
	if opts.Objects == nil {
		if r, ok := signer.(ObjectReader); ok {
			opts.Objects = r
		}
	}
	if opts.ValidateDraft == nil {
		opts.ValidateDraft = contracts.Default().ValidateDraft
	}
	return &Service{repo: repo, signer: signer, opts: opts}
}

// Backoff is the delay before automatic retry number attempts+1:
// 2^attempts seconds, capped at MaxBackoff.
func Backoff(attempts int) time.Duration {
	if attempts < 0 {
		attempts = 0
	}
	if attempts >= 5 {
		return MaxBackoff
	}
	d := time.Duration(1<<attempts) * time.Second
	if d > MaxBackoff {
		return MaxBackoff
	}
	return d
}

var (
	uuidRe      = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	sha256Re    = regexp.MustCompile(`^[0-9a-f]{64}$`)
	codeRe      = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
	workerIDRe  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:@-]{0,127}$`)
	sourceKeyRe = regexp.MustCompile(`^sources/[0-9a-f-]{36}/[0-9a-f]{64}$`)
	// SoundFontKeyRe matches the immutable SoundFont key soundfonts/{uuid}/{sha256}.sf2.
	SoundFontKeyRe = regexp.MustCompile(`^soundfonts/[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}/[0-9a-f]{64}\.sf2$`)
)

// PreviewName is the file name of a rendered preview.
const PreviewName = "preview.m4a"

const (
	maxMessageLen = 2000
	maxWarnings   = 100
	maxAssets     = 100
	maxMIMELen    = 255
	maxOutputLen  = 1 << 20
)

// ---- worker protocol ----

// Claim requeues expired leases, then leases the oldest available job of one
// of kinds (the worker's supported kinds) for workerID with a fresh random
// 256-bit token. Queued jobs of other kinds stay queued, untouched, for a
// worker that supports them. Only the token's SHA-256 is stored; the raw
// token exists solely in the returned Claim.
func (s *Service) Claim(ctx context.Context, workerID string, kinds []string) (Claim, bool, error) {
	if !workerIDRe.MatchString(workerID) {
		return Claim{}, false, invalid("invalid_worker_id", "worker_id must be 1-128 characters of letters, digits and ._:@-")
	}
	if len(kinds) == 0 || len(kinds) > 2*len(jobKinds) {
		return Claim{}, false, invalid("invalid_kinds", "kinds must list at least one supported job kind")
	}
	for _, k := range kinds {
		if !jobKinds[k] {
			return Claim{}, false, invalid("invalid_kinds", "kinds must contain only known job kinds")
		}
	}
	if _, err := s.RequeueExpired(ctx); err != nil {
		return Claim{}, false, err
	}
	raw, hash, err := auth.NewToken()
	if err != nil {
		return Claim{}, false, err
	}
	c, ok, err := s.repo.claim(ctx, workerID, kinds, hash, s.opts.LeaseDuration)
	if err != nil || !ok {
		return Claim{}, false, err
	}
	c.LeaseToken = raw
	return c, true, nil
}

func validJobID(id string) bool { return uuidRe.MatchString(id) }

func (s *Service) Heartbeat(ctx context.Context, id, leaseToken string) (Lease, error) {
	if !validJobID(id) {
		return Lease{}, ErrLeaseLost
	}
	return s.repo.heartbeat(ctx, strings.ToLower(id), leaseToken, s.opts.LeaseDuration)
}

func checkText(field, v string, max int) error {
	if strings.TrimSpace(v) == "" || len(v) > max || !utf8.ValidString(v) {
		return invalid("validation_failed", fmt.Sprintf("%s must be non-empty text of at most %d bytes", field, max))
	}
	for _, r := range v {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return invalid("validation_failed", field+" must not contain control characters")
		}
	}
	return nil
}

func checkWarnings(ws []Warning) error {
	if len(ws) > maxWarnings {
		return invalid("validation_failed", "too many warnings")
	}
	for _, w := range ws {
		if !codeRe.MatchString(w.Code) {
			return invalid("validation_failed", "warning code must be snake_case")
		}
		if err := checkText("warning message", w.Message, maxMessageLen); err != nil {
			return err
		}
	}
	return nil
}

// WorkingPrefix is the prefix pipeline workers write for a production.
func WorkingPrefix(productionID string) string { return "productions/" + productionID + "/working/" }

// PreviewPrefix is the only prefix a render_preview job may write.
func PreviewPrefix(productionID, inputHash string) string {
	return WorkingPrefix(productionID) + "render_preview/" + inputHash + "/"
}

// PackagePrefix is the immutable final prefix of a published package
// packages/{production}/{package_id}/ (package_id = job id). Only the API's
// server-side copy writes it; no presigned URL ever covers it.
func PackagePrefix(productionID, packageID string) string {
	return "packages/" + productionID + "/" + packageID + "/"
}

// StagingPrefix is the only prefix a render_package job may write:
// productions/{production}/working/render_package/{job id}/. Staged objects
// are verified and then copied to PackagePrefix by the API.
func StagingPrefix(productionID, jobID string) string {
	return WorkingPrefix(productionID) + "render_package/" + jobID + "/"
}

// underPrefix reports whether key is a valid key strictly below prefix.
func underPrefix(key, prefix string) bool {
	return storage.ValidateKey(key) == nil && strings.HasPrefix(key, prefix) && len(key) > len(prefix)
}

// checkAssets validates worker asset metadata. productionID comes from the
// verified lease, so keys of other productions are rejected here.
func checkAssets(productionID string, as []AssetInput) error {
	if len(as) > maxAssets {
		return invalid("validation_failed", "too many assets")
	}
	for _, a := range as {
		if !codeRe.MatchString(a.Kind) {
			return invalid("invalid_asset", "asset kind must be snake_case")
		}
		if !underPrefix(a.StorageKey, WorkingPrefix(productionID)) {
			return invalid("invalid_asset", "asset key must be a safe key under the production's working prefix")
		}
		if len(a.MIME) > maxMIMELen {
			return invalid("invalid_asset", "asset mime is too long")
		}
		if _, _, err := mime.ParseMediaType(a.MIME); err != nil || !strings.Contains(a.MIME, "/") {
			return invalid("invalid_asset", "asset mime must be a media type")
		}
		if a.SizeBytes < 0 {
			return invalid("invalid_asset", "asset size must not be negative")
		}
		if !sha256Re.MatchString(a.SHA256) {
			return invalid("invalid_asset", "asset sha256 must be 64 lowercase hex characters")
		}
	}
	return nil
}

// Checkpoint records progress, appends warnings and upserts assets in one
// transaction under a verified lease.
func (s *Service) Checkpoint(ctx context.Context, id string, in CheckpointInput) error {
	if !validJobID(id) {
		return ErrLeaseLost
	}
	if in.Progress < 0 || in.Progress > 100 {
		return invalid("validation_failed", "progress must be between 0 and 100")
	}
	if err := checkWarnings(in.Warnings); err != nil {
		return err
	}
	id = strings.ToLower(id)
	return s.withProduction(ctx, id, in.LeaseToken, in.Assets, func() error {
		return s.repo.checkpoint(ctx, id, in)
	})
}

// withProduction validates assets against the leased job's production before
// running the mutation. The lease is re-verified inside the mutation's own
// transaction, so a lease lost in between still fails.
func (s *Service) withProduction(ctx context.Context, id, token string, assets []AssetInput, fn func() error) error {
	if len(assets) > 0 {
		l, err := s.repo.leaseView(ctx, id, token)
		if err != nil {
			return err
		}
		if err := checkAssets(l.ProductionID, assets); err != nil {
			return err
		}
	}
	return fn()
}

// canonical re-encodes JSON with sorted object keys and exact numbers.
func canonical(raw json.RawMessage) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	return v, nil
}

// pipelineParamKeys are the job parameters that change what a later pipeline
// stage produces. They join the next stage's input hash, so different model
// choices never share deterministic working keys (and never overwrite the
// stems an older revision's separation snapshot is bound to). keep_lyrics and
// reprocess are deliberately absent: they only steer revision attachment.
var pipelineParamKeys = []string{"demucs_model", "language", "score_transcriber", "whisper_model"}

// paramFingerprint returns the pipelineParamKeys present (non-empty) in raw.
// It decodes like canonical, so numbers keep their exact value.
func paramFingerprint(raw json.RawMessage) (map[string]any, error) {
	var params map[string]any
	if len(bytes.TrimSpace(raw)) > 0 {
		v, err := canonical(raw)
		if err != nil {
			return nil, fmt.Errorf("job parameters: %w", err)
		}
		if v != nil {
			var ok bool
			if params, ok = v.(map[string]any); !ok {
				return nil, fmt.Errorf("job parameters must be a JSON object")
			}
		}
	}
	out := map[string]any{}
	for _, k := range pipelineParamKeys {
		if v, ok := params[k]; ok && v != nil && v != "" {
			out[k] = v
		}
	}
	return out, nil
}

// nextJob composes the next stage's input: the completed stage's input with
// its output added under the completed kind, e.g. separate receives
// {"source_key": ..., "ingest": <ingest output>}. Its input hash is the
// SHA-256 of the canonical JSON {"input": ..., "kind": ..., "parameters":
// <model fingerprint>}, so identical inputs collide on the active-job index.
func nextJob(l leased, output json.RawMessage) (*next, error) {
	kind, ok := nextStage[l.Kind]
	if !ok {
		return nil, nil
	}
	prev, err := canonical(l.Input)
	if err != nil {
		return nil, err
	}
	in, ok := prev.(map[string]any)
	if !ok {
		in = map[string]any{}
	}
	out, err := canonical(output)
	if err != nil {
		return nil, err
	}
	in[l.Kind] = out
	inputJSON, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	fp, err := paramFingerprint(l.Parameters)
	if err != nil {
		return nil, err
	}
	hashed, err := json.Marshal(map[string]any{"kind": kind, "input": in, "parameters": fp})
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(hashed)
	return &next{Kind: kind, InputHash: hex.EncodeToString(sum[:]), Input: inputJSON}, nil
}

// Complete stores the output, marks the job succeeded (progress 100, lease
// cleared) and performs the automatic stage transition in one transaction.
func (s *Service) Complete(ctx context.Context, id string, in CompleteInput) error {
	if !validJobID(id) {
		return ErrLeaseLost
	}
	trimmed := bytes.TrimSpace(in.Output)
	if len(trimmed) == 0 || len(trimmed) > maxOutputLen || trimmed[0] != '{' || !json.Valid(trimmed) {
		return invalid("invalid_output", "output must be a JSON object")
	}
	in.Output = trimmed
	if err := checkWarnings(in.Warnings); err != nil {
		return err
	}
	id = strings.ToLower(id)
	// The lease is verified (and the kind learned) before any storage read,
	// and verified again inside the completion transaction.
	l, err := s.repo.leaseView(ctx, id, in.LeaseToken)
	if err != nil {
		return err
	}
	if err := checkAssets(l.ProductionID, in.Assets); err != nil {
		return err
	}
	var draft *revisionDraft
	var pub *PackagePublication
	switch l.Kind {
	case "transcribe_score":
		if draft, err = s.loadDraft(ctx, l, in.Output); err != nil {
			return err
		}
	case "render_preview":
		if err := checkPreviewOutput(l, in.Output); err != nil {
			return err
		}
	case "render_package":
		if pub, err = s.preparePackage(ctx, l, in.Output); err != nil {
			return err
		}
	}
	return s.repo.complete(ctx, id, in, s.ingestMetadata, func(l leased) (*next, error) { return nextJob(l, in.Output) }, draft, pub)
}

var errInvalidPackageOutput = invalid("invalid_output", "render_package output does not describe this job's package")

// preparePackage does all external I/O of a render_package completion with
// no SQL transaction open and no row locked: the lease was verified just
// before (leaseView); the verifier re-reads every staged object and Finalize
// copies them to the job-scoped final keys and re-hashes the final bytes,
// which can take minutes for large media. Only the leased job can reach this
// for its own final prefix. If a package for the revision and render
// configuration already exists, nothing is verified or copied and nil is
// returned (the completion transaction records the existing package). The
// completion transaction afterwards re-verifies the lease, job status and
// live source under the row locks, so a cancel, source deletion or lost lease
// during finalization publishes nothing; the job's unpublished final objects
// are then unreferenced orphans, and a retry of the same job verifies and
// reuses (or replaces) them.
func (s *Service) preparePackage(ctx context.Context, l leased, output json.RawMessage) (*PackagePublication, error) {
	if s.opts.VerifyPackage == nil {
		return nil, errors.New("jobs: no package verifier configured")
	}
	if l.RevisionID == nil {
		return nil, errInvalidPackageOutput
	}
	existing, err := s.repo.packageFor(ctx, *l.RevisionID, l.InputHash)
	if err != nil || existing != "" {
		return nil, err
	}
	pub, err := s.opts.VerifyPackage(ctx, PackageJob{ID: l.ID, ProductionID: l.ProductionID, RevisionID: *l.RevisionID,
		InputHash: l.InputHash, Input: l.Input}, output)
	if err != nil {
		return nil, err
	}
	if pub == nil || pub.Finalize == nil {
		return nil, errInvalidPackageOutput
	}
	if err := pub.Finalize(ctx); err != nil {
		return nil, err
	}
	return pub, nil
}

// checkPreviewOutput requires {"preview": artifact} of kind preview, MIME
// audio/mp4, at the job's deterministic preview key.
func checkPreviewOutput(l leased, output json.RawMessage) error {
	var out struct {
		Preview *AssetInput `json:"preview"`
	}
	bad := invalid("invalid_output", "render_preview output needs a preview artifact at this job's preview key")
	if err := json.Unmarshal(output, &out); err != nil || out.Preview == nil {
		return bad
	}
	a := *out.Preview
	if a.Kind != "preview" || a.MIME != "audio/mp4" || a.StorageKey != PreviewPrefix(l.ProductionID, l.InputHash)+PreviewName ||
		checkAssets(l.ProductionID, []AssetInput{a}) != nil {
		return bad
	}
	return nil
}

// Revision returns the exact revision of the leased render job (never the
// production's newer current revision).
func (s *Service) Revision(ctx context.Context, id, leaseToken string) (RevisionSnapshot, error) {
	if !validJobID(id) {
		return RevisionSnapshot{}, ErrLeaseLost
	}
	l, err := s.repo.leaseView(ctx, strings.ToLower(id), leaseToken)
	if err != nil {
		return RevisionSnapshot{}, err
	}
	if (l.Kind != "render_preview" && l.Kind != "render_package") || l.RevisionID == nil {
		return RevisionSnapshot{}, invalid("no_revision", "Only render jobs have a revision")
	}
	return s.repo.revisionSnapshot(ctx, *l.RevisionID, l.ProductionID)
}

// revisionDraft is the score and lyrics a transcribe_score completion turns
// into a draft revision.
type revisionDraft struct {
	Score        json.RawMessage
	Lyrics       json.RawMessage
	SourceSHA256 string
}

var errInvalidScoreOutput = invalid("invalid_output",
	"transcribe_score output needs score, midi and musicxml artifacts under this job's transcribe_score working prefix")

// loadDraft validates a transcribe_score output of the leased job l and reads
// the score (output.score) and lyrics (input.transcribe_lyrics.lyrics) drafts
// from storage. Malformed outputs, missing objects, and contents that do not
// match their recorded size/SHA-256 or are not UTF-8 JSON objects are
// invalid_output (422); any other storage failure is returned as an internal
// error (500), so the worker's retryable failure path applies.
func (s *Service) loadDraft(ctx context.Context, l leased, output json.RawMessage) (*revisionDraft, error) {
	var out struct {
		Score    *AssetInput `json:"score"`
		MIDI     *AssetInput `json:"midi"`
		MusicXML *AssetInput `json:"musicxml"`
	}
	if err := json.Unmarshal(output, &out); err != nil {
		return nil, errInvalidScoreOutput
	}
	prefix := WorkingPrefix(l.ProductionID) + "transcribe_score/" + l.InputHash + "/"
	for _, x := range []struct {
		kind string
		a    *AssetInput
	}{{"score", out.Score}, {"midi", out.MIDI}, {"musicxml", out.MusicXML}} {
		if x.a == nil || x.a.Kind != x.kind || !underPrefix(x.a.StorageKey, prefix) || checkAssets(l.ProductionID, []AssetInput{*x.a}) != nil {
			return nil, errInvalidScoreOutput
		}
	}
	var in struct {
		Stage *struct {
			Lyrics *AssetInput `json:"lyrics"`
		} `json:"transcribe_lyrics"`
	}
	_ = json.Unmarshal(l.Input, &in)
	if in.Stage == nil || in.Stage.Lyrics == nil || in.Stage.Lyrics.Kind != "lyrics" ||
		!underPrefix(in.Stage.Lyrics.StorageKey, WorkingPrefix(l.ProductionID)+"transcribe_lyrics/") ||
		checkAssets(l.ProductionID, []AssetInput{*in.Stage.Lyrics}) != nil {
		return nil, invalid("invalid_output", "transcribe_score input has no transcribe_lyrics lyrics artifact")
	}
	score, err := s.readDraft(ctx, "score", *out.Score)
	if err != nil {
		return nil, err
	}
	lyrics, err := s.readDraft(ctx, "lyrics", *in.Stage.Lyrics)
	if err != nil {
		return nil, err
	}
	if err := s.opts.ValidateDraft(score, lyrics); err != nil {
		var ve *contracts.ValidationError
		if errors.As(err, &ve) {
			return nil, &Error{Kind: KindInvalid, Code: "invalid_output", Message: "The score or lyrics draft violates its contract", Fields: ve.Fields}
		}
		return nil, err
	}
	return &revisionDraft{Score: score, Lyrics: lyrics}, nil
}

// readDraft reads one JSON draft artifact, at most MaxDraftBytes.
func (s *Service) readDraft(ctx context.Context, what string, a AssetInput) (json.RawMessage, error) {
	if s.opts.Objects == nil {
		return nil, errors.New("jobs: no object reader configured for score drafts")
	}
	if a.SizeBytes > s.opts.MaxDraftBytes {
		return nil, invalid("invalid_output", what+" draft is larger than the allowed size")
	}
	b, err := s.opts.Objects.ReadSmall(ctx, a.StorageKey, s.opts.MaxDraftBytes)
	switch {
	case errors.Is(err, storage.ErrNotFound):
		return nil, invalid("invalid_output", what+" draft object does not exist")
	case errors.Is(err, storage.ErrTooLarge):
		return nil, invalid("invalid_output", what+" draft is larger than the allowed size")
	case err != nil:
		return nil, fmt.Errorf("jobs: read %s draft: %w", what, err)
	}
	sum := sha256.Sum256(b)
	if int64(len(b)) != a.SizeBytes || hex.EncodeToString(sum[:]) != a.SHA256 {
		return nil, invalid("invalid_output", what+" draft does not match its recorded size and SHA-256")
	}
	trimmed := bytes.TrimSpace(b)
	if !utf8.Valid(b) || len(trimmed) == 0 || trimmed[0] != '{' || !json.Valid(trimmed) {
		return nil, invalid("invalid_output", what+" draft must be a UTF-8 JSON object")
	}
	return json.RawMessage(trimmed), nil
}

// ingestMeta is what an ingest completion persists on the production and its
// source.
type ingestMeta struct {
	DurationMS int64
	MediaKind  string
	Technical  json.RawMessage
}

var errInvalidIngestOutput = invalid("invalid_output",
	"ingest output needs working_wav (an artifact under the working prefix), duration_ms (a positive integer within the limit), media_kind (audio or video) and technical (an object)")

// ingestMetadata validates the ingest output of the leased job l:
// {"working_wav": artifact, "duration_ms": 0 < int <= MaxDurationMS,
// "media_kind": "audio"|"video", "technical": object}.
func (s *Service) ingestMetadata(l leased, output json.RawMessage) (ingestMeta, error) {
	var out struct {
		WorkingWAV *AssetInput      `json:"working_wav"`
		DurationMS *json.RawMessage `json:"duration_ms"`
		MediaKind  string           `json:"media_kind"`
		Technical  *json.RawMessage `json:"technical"`
	}
	if err := json.Unmarshal(output, &out); err != nil || out.WorkingWAV == nil || out.DurationMS == nil || out.Technical == nil {
		return ingestMeta{}, errInvalidIngestOutput
	}
	// A plain JSON integer only: strings, fractions and exponents are refused.
	ms, err := strconv.ParseInt(string(bytes.TrimSpace(*out.DurationMS)), 10, 64)
	if err != nil || ms <= 0 || ms > s.opts.MaxDurationMS {
		return ingestMeta{}, errInvalidIngestOutput
	}
	if out.MediaKind != "audio" && out.MediaKind != "video" {
		return ingestMeta{}, errInvalidIngestOutput
	}
	tech := bytes.TrimSpace(*out.Technical)
	if len(tech) == 0 || tech[0] != '{' {
		return ingestMeta{}, errInvalidIngestOutput
	}
	if checkAssets(l.ProductionID, []AssetInput{*out.WorkingWAV}) != nil {
		return ingestMeta{}, errInvalidIngestOutput
	}
	return ingestMeta{DurationMS: ms, MediaKind: out.MediaKind, Technical: json.RawMessage(tech)}, nil
}

// Fail records a structured worker error. A retryable error with attempts
// left requeues the job after Backoff(attempts); otherwise the job fails and,
// for pipeline kinds, so does the production (with last_error).
func (s *Service) Fail(ctx context.Context, id string, in FailInput) (Job, error) {
	if !validJobID(id) {
		return Job{}, ErrLeaseLost
	}
	if !codeRe.MatchString(in.Code) {
		return Job{}, invalid("validation_failed", "code must be snake_case of at most 64 characters")
	}
	if err := checkText("message", in.Message, maxMessageLen); err != nil {
		return Job{}, err
	}
	return s.repo.fail(ctx, strings.ToLower(id), in, Backoff)
}

// RequeueExpired requeues or fails jobs whose lease expired.
func (s *Service) RequeueExpired(ctx context.Context) (int, error) {
	return s.repo.requeueExpired(ctx)
}

// RunReaper calls RequeueExpired every interval until ctx is done. It
// returns only after ctx is done, so callers can wait for it on shutdown.
func (s *Service) RunReaper(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = ReaperInterval
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		if _, err := s.RequeueExpired(ctx); err != nil && ctx.Err() == nil {
			log.Printf("jobs: requeue expired leases: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Sign returns an internal-endpoint presigned URL for one object of the
// leased job's production:
//   - GET: the job input's immutable source key, or any key under the
//     production's working prefix;
//   - PUT: keys under the production's working prefix only, with content type
//     and size signed.
//
// Everything else (other productions, upload keys, traversal) is refused
// before the signer is called.
func (s *Service) Sign(ctx context.Context, in SignInput) (storage.PresignedRequest, error) {
	op := in.Operation
	if op != "GET" && op != "PUT" {
		return storage.PresignedRequest{}, invalid("invalid_operation", "operation must be GET or PUT")
	}
	if op == "PUT" {
		if in.Size <= 0 {
			return storage.PresignedRequest{}, invalid("invalid_size", "size must be a positive number of bytes")
		}
		if len(in.ContentType) > maxMIMELen || !strings.Contains(in.ContentType, "/") {
			return storage.PresignedRequest{}, invalid("invalid_content_type", "content_type must be a media type")
		}
		if _, _, err := mime.ParseMediaType(in.ContentType); err != nil {
			return storage.PresignedRequest{}, invalid("invalid_content_type", "content_type must be a media type")
		}
	}
	if storage.ValidateKey(in.Key) != nil {
		return storage.PresignedRequest{}, invalid("invalid_key", "key is not a valid object key")
	}
	if !validJobID(in.JobID) {
		return storage.PresignedRequest{}, ErrLeaseLost
	}
	l, err := s.repo.leaseView(ctx, strings.ToLower(in.JobID), in.LeaseToken)
	if err != nil {
		return storage.PresignedRequest{}, err
	}
	putOK, getOK := allowedKeys(l, in.Key)
	if op == "PUT" {
		if !putOK {
			return storage.PresignedRequest{}, errKeyNotAllowed
		}
		return s.signer.PresignPut(ctx, storage.Internal, in.Key, in.ContentType, in.Size, s.opts.SignTTL)
	}
	if !getOK {
		return storage.PresignedRequest{}, errKeyNotAllowed
	}
	return s.signer.PresignGet(ctx, storage.Internal, in.Key, s.opts.SignTTL)
}

// allowedKeys decides which operations the leased job l may sign for key:
//   - pipeline kinds: PUT and GET under the production's working prefix, GET
//     of the job input's immutable source key;
//   - render_preview: PUT only under its own preview prefix
//     (working/render_preview/{input_hash}/). Synth previews retain GET under
//     the working prefix and of the input's immutable SoundFont key. Separated
//     previews instead GET only their own preview and exact three stem keys.
//   - render_package: PUT only under its own staging prefix
//     working/render_package/{job id}/ (and only when the input names this
//     job as the package), GET of that prefix and of the input's source and
//     cover keys. Synth packages also GET the immutable SoundFont; separated
//     packages instead GET the exact three stem keys. The final packages/
//     prefix is never signed.
func allowedKeys(l leased, key string) (putOK, getOK bool) {
	var input struct {
		SourceKey         string `json:"source_key"`
		PackageID         string `json:"package_id"`
		AccompanimentMode string `json:"accompaniment_mode"`
		SoundFont         *struct {
			StorageKey string `json:"storage_key"`
		} `json:"soundfont"`
		Cover *struct {
			StorageKey string `json:"storage_key"`
		} `json:"cover"`
	}
	_ = json.Unmarshal(l.Input, &input)
	working := underPrefix(key, WorkingPrefix(l.ProductionID))
	isSource := input.SourceKey != "" && key == input.SourceKey && sourceKeyRe.MatchString(key) &&
		strings.HasPrefix(key, storage.SourcePrefix(l.ProductionID))
	isSoundFont := input.SoundFont != nil && key == input.SoundFont.StorageKey && SoundFontKeyRe.MatchString(key)
	isCover := input.Cover != nil && key == input.Cover.StorageKey && underPrefix(key, "productions/"+l.ProductionID+"/")
	separated := input.AccompanimentMode == "demucs_no_vocals"
	switch l.Kind {
	case "render_preview":
		own := underPrefix(key, PreviewPrefix(l.ProductionID, l.InputHash))
		if separated {
			return own, own || separatedStemAllowed(l, key)
		}
		return own, working || isSoundFont
	case "render_package":
		own := input.PackageID == l.ID && underPrefix(key, StagingPrefix(l.ProductionID, l.ID))
		if separated {
			return own, own || isSource || isCover || separatedStemAllowed(l, key)
		}
		return own, own || isSource || isSoundFont || isCover
	default:
		return working, working || isSource
	}
}

// separatedStemAllowed permits only the distinct, non-empty immutable stem
// descriptors: drums, bass and other, plus piano and guitar when both are
// present (exactly one of them denies everything). The whole descriptor set
// must be well formed so missing, extra, or duplicated descriptors cannot
// accidentally widen access. Keep the stem-set rule in step with
// separatedStemNames in internal/packages/verify.go (jobs cannot import it).
func separatedStemAllowed(l leased, key string) bool {
	prefix := WorkingPrefix(l.ProductionID) + "separate/"
	if !underPrefix(key, prefix) {
		return false
	}
	var input struct {
		Stems map[string]struct {
			StorageKey string `json:"storage_key"`
		} `json:"stems"`
	}
	if json.Unmarshal(l.Input, &input) != nil {
		return false
	}
	names := []string{"drums", "bass", "other"}
	_, piano := input.Stems["piano"]
	_, guitar := input.Stems["guitar"]
	switch {
	case piano && guitar:
		names = append(names, "piano", "guitar")
	case piano || guitar:
		return false
	}
	if len(input.Stems) != len(names) {
		return false
	}
	seen := make(map[string]bool, len(names))
	matched := false
	for _, name := range names {
		stem, ok := input.Stems[name]
		if !ok || stem.StorageKey == "" || seen[stem.StorageKey] || !underPrefix(stem.StorageKey, prefix) {
			return false
		}
		seen[stem.StorageKey] = true
		matched = matched || stem.StorageKey == key
	}
	return matched
}

var errKeyNotAllowed = &Error{Kind: KindForbidden, Code: "key_not_allowed", Message: "This job may not access that object"}

// ---- staff ----

func isStaff(u auth.User) bool { return u.Role == auth.RoleAdmin || u.Role == auth.RoleEditor }

func canAccess(actor auth.User, owner string) bool {
	return actor.Role == auth.RoleAdmin || owner == actor.ID
}

// List returns a production's jobs, oldest first. Editors see only their own
// productions; unknown, malformed and foreign IDs are all ErrNotFound.
func (s *Service) List(ctx context.Context, actor auth.User, productionID string) ([]Job, error) {
	if !isStaff(actor) {
		return nil, ErrForbidden
	}
	if productionID == "" {
		return nil, invalid("validation_failed", "production_id is required")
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
	return s.repo.list(ctx, productionID)
}

func (s *Service) authorizeJob(ctx context.Context, actor auth.User, id string) (string, error) {
	if !isStaff(actor) {
		return "", ErrForbidden
	}
	if !uuidRe.MatchString(id) {
		return "", ErrNotFound
	}
	productionID, owner, err := s.repo.jobOwner(ctx, strings.ToLower(id))
	if errors.Is(err, errNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", err
	}
	if !canAccess(actor, owner) {
		return "", ErrNotFound
	}
	return productionID, nil
}

// Cancel cancels a queued or leased job and clears its lease. Cancelling a
// pipeline job cancels the production; cancelling a render job does not.
func (s *Service) Cancel(ctx context.Context, actor auth.User, id string) (Job, error) {
	productionID, err := s.authorizeJob(ctx, actor, id)
	if err != nil {
		return Job{}, err
	}
	j, err := s.repo.cancel(ctx, strings.ToLower(id), productionID)
	if errors.Is(err, errNoRows) {
		return Job{}, ErrNotFound
	}
	return j, err
}

// Retry requeues the same failed row with attempts reset to 0 (terminal
// history is the row's own error until it is retried). Pipeline retries set
// the production back to processing.
func (s *Service) Retry(ctx context.Context, actor auth.User, id string) (Job, error) {
	productionID, err := s.authorizeJob(ctx, actor, id)
	if err != nil {
		return Job{}, err
	}
	j, err := s.repo.retry(ctx, strings.ToLower(id), productionID)
	if errors.Is(err, errNoRows) {
		return Job{}, ErrNotFound
	}
	return j, err
}
