package packages

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"karaoke/internal/contracts"
	"karaoke/internal/jobs"
	"karaoke/internal/storage"
)

// PackageFiles are the nine required non-manifest package files, in manifest
// order, with their MIME types. The manifest lists all of these plus any of
// OptionalPackageFiles.
var PackageFiles = []struct{ Path, MIME string }{
	{"cover.jpg", "image/jpeg"},
	{"audio/accompaniment.flac", "audio/flac"},
	{"audio/accompaniment.m4a", "audio/mp4"},
	{"video/final.mp4", "video/mp4"},
	{"score/score.mid", "audio/midi"},
	{"score/score.musicxml", "application/vnd.recordare.musicxml+xml"},
	{"lyrics/cues.vtt", "text/vtt"},
	{"lyrics/words.json", "application/json"},
	{"visualizer.json", "application/json"},
}

// Paths of the optional package files.
const (
	OriginalAudioPath = "audio/original.m4a"
	WavesPath         = "visualizer/waves.json"
)

// OptionalPackageFiles may additionally be listed (packages rendered since
// 2026-12-19): the original track and the browser-drawn wave data.
var OptionalPackageFiles = []struct{ Path, MIME string }{
	{OriginalAudioPath, "audio/mp4"},
	{WavesPath, "application/json"},
}

// ManifestName is the package manifest's path; it is not listed in itself.
const ManifestName = "manifest.json"

// MaxManifestBytes caps the manifest read during verification.
const MaxManifestBytes = 1 << 20

var hex64 = regexp.MustCompile(`^[0-9a-f]{64}$`)

func packageMIME(path string) (string, bool) {
	for _, list := range [][]struct{ Path, MIME string }{PackageFiles, OptionalPackageFiles} {
		for _, f := range list {
			if f.Path == path {
				return f.MIME, true
			}
		}
	}
	return "", false
}

// safePath reports whether p is a relative path of non-empty segments without
// ".", "..", backslashes or control characters.
func safePath(p string) bool {
	if p == "" || len(p) > 255 || strings.ContainsAny(p, `\`) {
		return false
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
		for _, r := range seg {
			if r < 0x20 || r == 0x7f {
				return false
			}
		}
	}
	return true
}

// VerifierStore is the storage the verifier reads through (internal client).
type VerifierStore interface {
	ReadSmall(ctx context.Context, key string, max int64) ([]byte, error)
	Head(ctx context.Context, key string) (storage.ObjectInfo, error)
	StreamSHA256(ctx context.Context, key, ifMatch string) (storage.Digest, error)
	Copy(ctx context.Context, src, dst, ifMatch string) error
}

// Verifier implements jobs.PackageVerifier: it trusts nothing the worker
// reports and re-reads every staged object from storage; its Finalize step
// copies the verified bytes to the immutable final keys.
type Verifier struct {
	store VerifierStore
	v     *contracts.Validator
	// beforeCopy is a test hook called before each final copy.
	beforeCopy func(path string)
}

func NewVerifier(store VerifierStore, v *contracts.Validator) *Verifier {
	if v == nil {
		v = contracts.Default()
	}
	return &Verifier{store: store, v: v}
}

func badOutput(format string, args ...any) error {
	return &jobs.Error{Kind: jobs.KindInvalid, Code: "invalid_output", Message: fmt.Sprintf(format, args...)}
}

type packageOutput struct {
	PackageID        string            `json:"package_id"`
	RevisionID       string            `json:"revision_id"`
	RenderConfigHash string            `json:"render_config_hash"`
	Manifest         *jobs.AssetInput  `json:"manifest"`
	RendererVersions map[string]string `json:"renderer_versions"`
}

type renderInput struct {
	PackageID         string                    `json:"package_id"`
	RevisionID        string                    `json:"revision_id"`
	RenderConfigHash  string                    `json:"render_config_hash"`
	RequestedBy       string                    `json:"requested_by"`
	AccompanimentMode string                    `json:"accompaniment_mode"`
	DemucsModel       string                    `json:"demucs_model"`
	MixVersion        string                    `json:"mix_version"`
	Stems             map[string]stemDescriptor `json:"stems"`
	SoundFont         struct {
		ID      string `json:"id"`
		Version string `json:"version"`
		SHA256  string `json:"sha256"`
	} `json:"soundfont"`
	Production struct {
		Title      string `json:"title"`
		Artist     string `json:"artist"`
		Language   string `json:"language"`
		DurationMS int64  `json:"duration_ms"`
	} `json:"production"`
}

type manifestDoc struct {
	PackageID  string `json:"package_id"`
	RevisionID string `json:"revision_id"`
	Title      string `json:"title"`
	Artist     string `json:"artist"`
	Language   string `json:"language"`
	DurationMS int64  `json:"duration_ms"`
	SoundFont  struct {
		ID      string `json:"id"`
		Version string `json:"version"`
		SHA256  string `json:"sha256"`
	} `json:"soundfont"`
	Accompaniment struct {
		Mode        string `json:"mode"`
		DemucsModel string `json:"demucs_model"`
		MixVersion  string `json:"mix_version"`
		Stems       map[string]struct {
			SHA256    string `json:"sha256"`
			SizeBytes int64  `json:"size_bytes"`
		} `json:"stems"`
	} `json:"accompaniment"`
	RendererVersions map[string]string `json:"renderer_versions"`
	Files            []struct {
		Path      string `json:"path"`
		MIME      string `json:"mime"`
		SizeBytes int64  `json:"size_bytes"`
		SHA256    string `json:"sha256"`
	} `json:"files"`
}

// Verify checks a render_package output of job against storage and the job
// input, in this order: output identity (package = job, revision, config hash,
// manifest key = the job's staging prefix + manifest.json); the staged
// manifest (size and SHA-256 as reported, the manifest contract, identity,
// metadata and SoundFont equal to the job input, the nine package files plus
// any known optional files, each once, with their MIME types and safe
// relative paths); then every staged
// file (HEAD size and content type, streamed SHA-256 conditional on the HEAD
// ETag). Only then is a publication returned. Its Finalize copies each staged
// object with CopySourceIfMatch on the verified ETag to
// packages/{production}/{package_id}/{path} (manifest last) and re-verifies
// the final size, type and SHA-256; final keys are never presigned.
func (v *Verifier) Verify(ctx context.Context, job jobs.PackageJob, output json.RawMessage) (*jobs.PackagePublication, error) {
	var out packageOutput
	if err := json.Unmarshal(output, &out); err != nil || out.Manifest == nil {
		return nil, badOutput("render_package output needs package_id, revision_id, render_config_hash and manifest")
	}
	var in renderInput
	if err := json.Unmarshal(job.Input, &in); err != nil {
		return nil, badOutput("render_package input is malformed")
	}
	prefix := jobs.StagingPrefix(job.ProductionID, job.ID)
	final := jobs.PackagePrefix(job.ProductionID, job.ID)
	if out.PackageID != job.ID || in.PackageID != job.ID || out.RevisionID != job.RevisionID || in.RevisionID != job.RevisionID ||
		out.RenderConfigHash != job.InputHash || in.RenderConfigHash != job.InputHash {
		return nil, badOutput("render_package output does not match the job's package, revision and render configuration")
	}
	m := *out.Manifest
	if m.StorageKey != prefix+ManifestName || m.SizeBytes <= 0 || m.SizeBytes > MaxManifestBytes || !hex64.MatchString(m.SHA256) {
		return nil, badOutput("the manifest artifact must be %s%s", prefix, ManifestName)
	}
	manifestInfo, err := v.store.Head(ctx, m.StorageKey)
	if errors.Is(err, storage.ErrNotFound) {
		return nil, badOutput("the manifest object does not exist")
	}
	if err != nil {
		return nil, fmt.Errorf("packages: head manifest: %w", err)
	}
	raw, err := v.store.ReadSmall(ctx, m.StorageKey, MaxManifestBytes)
	switch {
	case errors.Is(err, storage.ErrNotFound):
		return nil, badOutput("the manifest object does not exist")
	case errors.Is(err, storage.ErrTooLarge):
		return nil, badOutput("the manifest is too large")
	case err != nil:
		return nil, fmt.Errorf("packages: read manifest: %w", err)
	}
	sum := sha256.Sum256(raw)
	if int64(len(raw)) != m.SizeBytes || hex.EncodeToString(sum[:]) != m.SHA256 {
		return nil, badOutput("the manifest does not match its recorded size and SHA-256")
	}
	var header struct {
		FormatVersion json.RawMessage `json:"format_version"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(raw), &header); err != nil {
		return nil, badOutput("the manifest is malformed")
	}
	decoder := json.NewDecoder(bytes.NewReader(header.FormatVersion))
	decoder.UseNumber()
	var rawVersion any
	if err := decoder.Decode(&rawVersion); err != nil {
		return nil, badOutput("unknown package manifest format_version")
	}
	version, isNumber := rawVersion.(json.Number)
	formatVersion := 0
	switch {
	case isNumber && contracts.NumberEqualInt(version, 1):
		formatVersion = 1
		if in.AccompanimentMode != "" && in.AccompanimentMode != AccompanimentSynth {
			return nil, badOutput("a v1 manifest does not match the render accompaniment mode")
		}
	case isNumber && contracts.NumberEqualInt(version, 2):
		formatVersion = 2
		if in.AccompanimentMode != AccompanimentDemucsNoVocals {
			return nil, badOutput("a v2 manifest requires separated accompaniment input")
		}
	default:
		return nil, badOutput("unknown package manifest format_version")
	}
	contract := "manifest"
	if formatVersion == 2 {
		contract = "manifest_v2"
	}
	canonical, err := v.v.Validate(contract, raw)
	if err != nil {
		var ve *contracts.ValidationError
		if errors.As(err, &ve) {
			return nil, &jobs.Error{Kind: jobs.KindInvalid, Code: "invalid_output", Message: "The package manifest violates its contract", Fields: ve.Fields}
		}
		return nil, err
	}
	var doc manifestDoc
	if err := json.Unmarshal(bytes.TrimSpace(raw), &doc); err != nil {
		return nil, badOutput("the manifest is malformed")
	}
	if doc.PackageID != job.ID || doc.RevisionID != job.RevisionID {
		return nil, badOutput("the manifest names another package or revision")
	}
	if doc.Title != in.Production.Title || doc.Artist != in.Production.Artist || doc.Language != in.Production.Language ||
		doc.DurationMS != in.Production.DurationMS || in.Production.DurationMS <= 0 {
		return nil, badOutput("the manifest metadata does not match the render request")
	}
	if formatVersion == 1 {
		if doc.SoundFont.ID != in.SoundFont.ID || doc.SoundFont.Version != in.SoundFont.Version || doc.SoundFont.SHA256 != in.SoundFont.SHA256 {
			return nil, badOutput("the manifest SoundFont does not match the render request")
		}
	} else {
		acc := doc.Accompaniment
		names, stemsOK := separatedStemNames(func(name string) bool { _, ok := in.Stems[name]; return ok })
		if !stemsOK || acc.Mode != in.AccompanimentMode || acc.DemucsModel != in.DemucsModel || acc.MixVersion != in.MixVersion ||
			len(in.Stems) != len(names) || len(acc.Stems) != len(names) {
			return nil, badOutput("the manifest accompaniment does not match the render request")
		}
		for _, name := range names {
			got, ok := acc.Stems[name]
			want, inputOK := in.Stems[name]
			if !ok || !inputOK || got.SHA256 != want.SHA256 || got.SizeBytes != want.SizeBytes {
				return nil, badOutput("the manifest separated stems do not match the render request")
			}
		}
		if doc.RendererVersions["worker_format"] != "2" || doc.RendererVersions["mix"] != acc.MixVersion {
			return nil, badOutput("the manifest renderer provenance does not match the separated mix")
		}
	}
	if len(doc.Files) < len(PackageFiles) || len(doc.Files) > len(PackageFiles)+len(OptionalPackageFiles) {
		return nil, badOutput("the manifest must list the nine package files and only known optional files")
	}
	seen := map[string]bool{}
	files := make([]jobs.PackageFile, 0, len(doc.Files))
	for _, f := range doc.Files {
		mime, ok := packageMIME(f.Path)
		if !ok || seen[f.Path] || !safePath(f.Path) || f.MIME != mime {
			return nil, badOutput("the manifest must list the nine package files and only known optional files, with their MIME types")
		}
		seen[f.Path] = true
		files = append(files, jobs.PackageFile{Path: f.Path, MIME: f.MIME, StorageKey: final + f.Path, SourceKey: prefix + f.Path,
			SizeBytes: f.SizeBytes, SHA256: f.SHA256})
	}
	for _, f := range PackageFiles {
		if !seen[f.Path] {
			return nil, badOutput("the manifest must list the nine package files and only known optional files")
		}
	}
	for i := range files {
		etag, err := v.verifyObject(ctx, files[i].SourceKey, files[i])
		if err != nil {
			return nil, err
		}
		files[i].SourceETag = etag
	}
	manifestFile := jobs.PackageFile{Path: ManifestName, MIME: "application/json", StorageKey: final + ManifestName, SourceKey: m.StorageKey,
		SourceETag: manifestInfo.ETag, SizeBytes: m.SizeBytes, SHA256: m.SHA256}
	mode := AccompanimentSynth
	soundFontID := in.SoundFont.ID
	if formatVersion == 2 {
		mode = AccompanimentDemucsNoVocals
		soundFontID = ""
	}
	pub := &jobs.PackagePublication{
		PackageID: job.ID, RevisionID: job.RevisionID, ConfigHash: job.InputHash, AccompanimentMode: mode, SoundFontID: soundFontID,
		DurationMS: doc.DurationMS, RequestedBy: in.RequestedBy, Manifest: canonical, ManifestKey: manifestFile, Files: files,
	}
	pub.Finalize = func(ctx context.Context) error {
		for _, f := range append(append([]jobs.PackageFile{}, files...), manifestFile) {
			if err := v.copyVerified(ctx, f); err != nil {
				return err
			}
		}
		return nil
	}
	return pub, nil
}

// copyVerified makes the final object f.StorageKey hold exactly the verified
// staged bytes. An unpublished final object that already has the expected
// size, type and SHA-256 (a partial copy of an earlier attempt) is kept;
// anything else is replaced by a server-side copy conditional on the staged
// ETag recorded during verification, so a staged object changed after
// verification is never copied. The final object is then re-verified. Every
// failure is a plain (500, retryable) error.
func (v *Verifier) copyVerified(ctx context.Context, f jobs.PackageFile) error {
	if _, err := v.verifyObject(ctx, f.StorageKey, f); err == nil {
		return nil
	}
	if v.beforeCopy != nil {
		v.beforeCopy(f.Path)
	}
	if err := v.store.Copy(ctx, f.SourceKey, f.StorageKey, f.SourceETag); err != nil {
		if errors.Is(err, storage.ErrPreconditionFailed) || errors.Is(err, storage.ErrNotFound) {
			return fmt.Errorf("packages: staged %s changed after verification; render again", f.Path)
		}
		return fmt.Errorf("packages: copy %s: %w", f.Path, err)
	}
	if _, err := v.verifyObject(ctx, f.StorageKey, f); err != nil {
		return fmt.Errorf("packages: final %s does not match the verified bytes: %v", f.Path, err)
	}
	return nil
}

// verifyObject checks that key holds f's size, MIME type and SHA-256 and
// returns the ETag the hash was computed under.
func (v *Verifier) verifyObject(ctx context.Context, key string, f jobs.PackageFile) (string, error) {
	info, err := v.store.Head(ctx, key)
	if errors.Is(err, storage.ErrNotFound) {
		return "", badOutput("package file %s does not exist", f.Path)
	}
	if err != nil {
		return "", fmt.Errorf("packages: head %s: %w", f.Path, err)
	}
	if info.Size != f.SizeBytes || info.ContentType != f.MIME {
		return "", badOutput("package file %s does not match its recorded size and MIME type", f.Path)
	}
	d, err := v.store.StreamSHA256(ctx, key, info.ETag)
	switch {
	case errors.Is(err, storage.ErrNotFound), errors.Is(err, storage.ErrPreconditionFailed):
		return "", badOutput("package file %s changed during verification", f.Path)
	case err != nil:
		return "", fmt.Errorf("packages: hash %s: %w", f.Path, err)
	}
	if d.Size != f.SizeBytes || d.SHA256 != f.SHA256 {
		return "", badOutput("package file %s does not match its recorded SHA-256", f.Path)
	}
	return info.ETag, nil
}

// separatedStemNames returns the stem names a separated accompaniment carries:
// drums, bass and other, plus piano and guitar when both are present. Exactly
// one of piano and guitar is invalid (ok false).
func separatedStemNames(has func(string) bool) (names []string, ok bool) {
	names = []string{"drums", "bass", "other"}
	switch piano, guitar := has("piano"), has("guitar"); {
	case piano && guitar:
		names = append(names, "piano", "guitar")
	case piano || guitar:
		return names, false
	}
	return names, true
}
