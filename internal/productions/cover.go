package productions

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"image"
	_ "image/jpeg" // registers the JPEG decoder
	_ "image/png"  // registers the PNG decoder
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"karaoke/internal/auth"
	"karaoke/internal/storage"
)

// Production covers. The editor's visualizer document may reference a cover
// (visualizer.cover_asset) by the UUID of an assets row of kind 'cover'; the
// package renderer only accepts JPEG/PNG assets of the same production under
// productions/{production}/. Uploads follow the source integrity pattern:
//
//	POST /v1/productions/{id}/cover-upload   {content_type, size} -> ticket
//	PUT  <ticket.url> (browser -> S3, signed type and length)
//	POST /v1/productions/{id}/cover-complete {key} -> {cover, created}
//	GET  /v1/productions/{id}/covers         -> {items: [cover + signed url]}

const (
	// MaxCoverBytes is the cover size cap (10 MiB).
	MaxCoverBytes = 10 << 20
	// MaxCoverDimension bounds each side; MaxCoverPixels bounds decoding work.
	MaxCoverDimension = 8000
	MaxCoverPixels    = 40_000_000
	CoverURLTTL       = 10 * time.Minute
)

var coverExts = map[string]string{"image/jpeg": ".jpg", "image/png": ".png"}

// coverFormats maps a ticket MIME type to the image package format name.
var coverFormats = map[string]string{"image/jpeg": "jpeg", "image/png": "png"}

// CoverUploadPrefix holds mutable browser upload targets for a production's covers.
func CoverUploadPrefix(productionID string) string { return "cover-uploads/" + productionID + "/" }

// CoverFinalKey is the immutable, content-addressed key of a verified cover.
// Only a server-side conditional copy writes it.
func CoverFinalKey(productionID, sha256Hex, mime string) string {
	return "productions/" + productionID + "/covers/" + sha256Hex + coverExts[mime]
}

type CoverUploadRequest struct {
	ContentType string `json:"content_type"`
	Size        int64  `json:"size"`
}

type Cover struct {
	ID           string    `json:"id"`
	ProductionID string    `json:"production_id"`
	MIME         string    `json:"mime"`
	SizeBytes    int64     `json:"size_bytes"`
	SHA256       string    `json:"sha256"`
	Width        int       `json:"width"`
	Height       int       `json:"height"`
	CreatedAt    time.Time `json:"created_at"`
}

// ListedCover adds a short-lived signed GET for previews in the editor and,
// for covers found by background search, where they came from.
type ListedCover struct {
	Cover
	URL       string       `json:"url"`
	ExpiresAt time.Time    `json:"expires_at"`
	Source    *CoverSource `json:"source,omitempty"`
}

// FoundCover is a picture downloaded by background search (imagesearch).
type FoundCover struct {
	Bytes                                   []byte
	Source, Title, Credit, License, Landing string
}

// CoverSource describes where a found cover came from.
type CoverSource struct {
	Source     string `json:"source"`
	Title      string `json:"title"`
	Credit     string `json:"credit"`
	License    string `json:"license"`
	LandingURL string `json:"landing_url"`
}

// coverSourceNames are the background search sources (cover_sources.source).
var coverSourceNames = map[string]bool{"coverartarchive": true, "deezer": true, "openverse": true}

type CoverResult struct {
	Cover   Cover `json:"cover"`
	Created bool  `json:"created"`
	// Source is the stored origin of a found cover (AttachFoundCover only;
	// nil for uploads). A repeat pick may return an earlier attribution.
	Source *CoverSource `json:"source,omitempty"`
}

var (
	errInvalidImage   = invalid("invalid_image", "The file is not a decodable JPEG or PNG image of the declared type")
	errImageTooLarge  = invalid("image_too_large", "Cover images may be at most 8000×8000 pixels and 40 megapixels")
	errCoverConsumed  = conflict("upload_consumed", "This cover upload was already used and its asset no longer exists; upload it again")
	errCoverTooLarge  = &Error{Kind: KindTooLarge, Code: "too_large", Message: "Cover images may be at most 10 MiB"}
	errCoverMediaType = invalid("invalid_content_type", "Content type must be image/jpeg or image/png")
)

// RequestCoverUpload issues a presigned PUT for the fresh server key
// cover-uploads/{production}/{ticket}; content type and length are signed.
func (s *Service) RequestCoverUpload(ctx context.Context, actor auth.User, id string, in CoverUploadRequest) (UploadTicket, error) {
	p, err := s.load(ctx, actor, id)
	if err != nil {
		return UploadTicket{}, err
	}
	if _, ok := coverExts[in.ContentType]; !ok {
		return UploadTicket{}, errCoverMediaType
	}
	if in.Size <= 0 {
		return UploadTicket{}, invalid("invalid_size", "size must be a positive number of bytes")
	}
	if in.Size > MaxCoverBytes {
		return UploadTicket{}, errCoverTooLarge
	}
	ticket, err := newUUID()
	if err != nil {
		return UploadTicket{}, err
	}
	key := CoverUploadPrefix(p.ID) + ticket
	req, err := s.store.PresignPut(ctx, storage.Public, key, in.ContentType, in.Size, UploadURLTTL)
	if err != nil {
		return UploadTicket{}, err
	}
	if err := s.repo.createCoverUpload(ctx, coverUpload{ID: ticket, ProductionID: p.ID, Key: key, MIME: in.ContentType,
		DeclaredSize: in.Size, RequestedBy: actor.ID, ExpiresAt: req.ExpiresAt}); err != nil {
		return UploadTicket{}, err
	}
	return UploadTicket{ProductionID: p.ID, Key: key, Method: req.Method, URL: req.URL, Headers: req.Headers, ExpiresAt: req.ExpiresAt}, nil
}

// checkImage verifies that b is a complete image of the ticket's format and
// returns its bounds. Dimensions are checked from the header before decoding.
func checkImage(b []byte, mime string) (int, int, error) {
	cfg, format, err := image.DecodeConfig(bytes.NewReader(b))
	if err != nil || format != coverFormats[mime] {
		return 0, 0, errInvalidImage
	}
	if cfg.Width <= 0 || cfg.Height <= 0 {
		return 0, 0, errInvalidImage
	}
	if cfg.Width > MaxCoverDimension || cfg.Height > MaxCoverDimension || cfg.Width*cfg.Height > MaxCoverPixels {
		return 0, 0, errImageTooLarge
	}
	img, format, err := image.Decode(bytes.NewReader(b))
	if err != nil || format != coverFormats[mime] || img.Bounds().Dx() != cfg.Width || img.Bounds().Dy() != cfg.Height {
		return 0, 0, errInvalidImage
	}
	return cfg.Width, cfg.Height, nil
}

// CompleteCoverUpload verifies the uploaded object against its ticket (size,
// content type), reads it conditionally on the HEAD ETag and decodes it,
// streams its SHA-256 conditionally on the same ETag, and records it: a new
// hash is conditionally copied to the immutable key
// productions/{production}/covers/{sha256}.{ext} and becomes an assets row of
// kind 'cover'; identical bytes reuse the existing asset. The ticket is
// consumed (a repeated completion is answered from it without rehashing) and
// the mutable upload object deleted after commit.
func (s *Service) CompleteCoverUpload(ctx context.Context, actor auth.User, id, key string) (CoverResult, error) {
	p, err := s.load(ctx, actor, id)
	if err != nil {
		return CoverResult{}, err
	}
	prefix := CoverUploadPrefix(p.ID)
	if storage.ValidateKey(key) != nil || !strings.HasPrefix(key, prefix) || !uuidRe.MatchString(strings.TrimPrefix(key, prefix)) {
		return CoverResult{}, invalid("invalid_key", "Key is not a cover upload key of this production")
	}
	up, err := s.repo.coverUpload(ctx, p.ID, key)
	if errors.Is(err, errNoRows) {
		return CoverResult{}, errUnknownKey
	}
	if err != nil {
		return CoverResult{}, err
	}
	if up.ConsumedAt != nil {
		return s.repo.consumedCover(ctx, s.repo.pool, up)
	}
	info, err := s.store.Head(ctx, key)
	if errors.Is(err, storage.ErrNotFound) {
		return CoverResult{}, errObjectMissing
	}
	if err != nil {
		return CoverResult{}, err
	}
	if info.Size != up.DeclaredSize {
		return CoverResult{}, errSizeMismatch
	}
	if info.ContentType != up.MIME {
		return CoverResult{}, invalid("content_type_mismatch", "Uploaded object content type does not match the ticket")
	}
	body, err := s.store.Open(ctx, key, info.ETag)
	if err != nil {
		return CoverResult{}, mapObjectErr(err)
	}
	b, err := io.ReadAll(io.LimitReader(body, up.DeclaredSize+1))
	body.Close()
	if err != nil {
		return CoverResult{}, err
	}
	if int64(len(b)) != up.DeclaredSize {
		return CoverResult{}, errSizeMismatch
	}
	width, height, err := checkImage(b, up.MIME)
	if err != nil {
		return CoverResult{}, err
	}
	d, err := s.store.StreamSHA256(ctx, key, info.ETag)
	if err != nil {
		return CoverResult{}, mapObjectErr(err)
	}
	sum := sha256.Sum256(b)
	if d.Size != up.DeclaredSize || d.SHA256 != hex.EncodeToString(sum[:]) {
		// Both reads were conditional on one ETag, so this means the store
		// served different bytes; never record them.
		return CoverResult{}, errObjectChanged
	}
	finalKey := CoverFinalKey(p.ID, d.SHA256, up.MIME)
	res, task, err := s.repo.completeCover(ctx, coverAttachment{
		Upload: up, FinalKey: finalKey, SHA256: d.SHA256, Size: d.Size, Width: width, Height: height, RequestedBy: actor.ID,
		Copy: func(ctx context.Context) error { return s.store.Copy(ctx, key, finalKey, info.ETag) },
	})
	if err != nil {
		return CoverResult{}, mapObjectErr(err)
	}
	if task != nil {
		if _, err := s.repo.ProcessDeletion(ctx, task.ID, s.store.Delete); err != nil {
			log.Printf("productions: cover upload cleanup bookkeeping failed (task %s): %v", task.ID, err)
		}
	}
	return res, nil
}

// AttachFoundCover verifies a downloaded picture and attaches it like an
// uploaded cover: an assets row of kind 'cover' at the content-addressed key
// (written with Put only when no asset holds it yet), a consumed cover_uploads
// row so the cover list keeps working, and its cover_sources row (upserted, so
// picking the same picture again refreshes where it came from). Authorization
// is that of CompleteCoverUpload. The MIME type is sniffed from the bytes.
func (s *Service) AttachFoundCover(ctx context.Context, actor auth.User, id string, in FoundCover) (CoverResult, error) {
	p, err := s.load(ctx, actor, id)
	if err != nil {
		return CoverResult{}, err
	}
	if !coverSourceNames[in.Source] {
		return CoverResult{}, invalid("invalid_source", "Unknown cover source")
	}
	if len(in.Bytes) > MaxCoverBytes {
		return CoverResult{}, errCoverTooLarge
	}
	mime := http.DetectContentType(in.Bytes)
	if _, ok := coverExts[mime]; !ok {
		return CoverResult{}, errInvalidImage
	}
	width, height, err := checkImage(in.Bytes, mime)
	if err != nil {
		return CoverResult{}, err
	}
	sum := sha256.Sum256(in.Bytes)
	sha := hex.EncodeToString(sum[:])
	finalKey := CoverFinalKey(p.ID, sha, mime)
	return s.repo.attachFoundCover(ctx, foundAttachment{
		ProductionID: p.ID, FinalKey: finalKey, MIME: mime, SHA256: sha, Size: int64(len(in.Bytes)),
		Width: width, Height: height, RequestedBy: actor.ID,
		Source: CoverSource{Source: in.Source, Title: in.Title, Credit: in.Credit, License: in.License, LandingURL: in.Landing},
		Put:    func(ctx context.Context) error { return s.store.Put(ctx, finalKey, mime, in.Bytes) },
	})
}

// ListCovers returns the production's cover assets, oldest first, each with a
// ten-minute public GET URL for editor previews.
func (s *Service) ListCovers(ctx context.Context, actor auth.User, id string) ([]ListedCover, error) {
	p, err := s.load(ctx, actor, id)
	if err != nil {
		return nil, err
	}
	covers, err := s.repo.listCovers(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	out := make([]ListedCover, 0, len(covers))
	for _, c := range covers {
		req, err := s.store.PresignGet(ctx, storage.Public, CoverFinalKey(c.ProductionID, c.SHA256, c.MIME), CoverURLTTL)
		if err != nil {
			return nil, err
		}
		out = append(out, ListedCover{Cover: c.Cover, URL: req.URL, ExpiresAt: req.ExpiresAt, Source: c.Source})
	}
	return out, nil
}

// ---- persistence ----

type coverUpload struct {
	ID           string
	ProductionID string
	Key          string
	MIME         string
	DeclaredSize int64
	RequestedBy  string
	ExpiresAt    time.Time
	ConsumedAt   *time.Time
	AssetID      *string
	Width        *int
	Height       *int
}

func (r *Repository) createCoverUpload(ctx context.Context, u coverUpload) error {
	_, err := r.pool.Exec(ctx, `
INSERT INTO cover_uploads (id, production_id, storage_key, mime, declared_size, requested_by, expires_at)
VALUES ($1::uuid, $2::uuid, $3, $4, $5, $6::uuid, $7)`, u.ID, u.ProductionID, u.Key, u.MIME, u.DeclaredSize, u.RequestedBy, u.ExpiresAt)
	return err
}

func (r *Repository) coverUpload(ctx context.Context, productionID, key string) (coverUpload, error) {
	return loadCoverUpload(ctx, r.pool, productionID, key, false)
}

func loadCoverUpload(ctx context.Context, q querier, productionID, key string, lock bool) (coverUpload, error) {
	sql := `
SELECT id::text, production_id::text, storage_key, mime, declared_size, requested_by::text, expires_at, consumed_at,
       asset_id::text, width, height
FROM cover_uploads WHERE production_id = $1::uuid AND storage_key = $2`
	if lock {
		sql += ` FOR UPDATE`
	}
	var u coverUpload
	err := q.QueryRow(ctx, sql, productionID, key).Scan(&u.ID, &u.ProductionID, &u.Key, &u.MIME, &u.DeclaredSize, &u.RequestedBy,
		&u.ExpiresAt, &u.ConsumedAt, &u.AssetID, &u.Width, &u.Height)
	if errors.Is(err, pgx.ErrNoRows) {
		return coverUpload{}, errNoRows
	}
	return u, err
}

const coverCols = `a.id::text, a.production_id::text, a.mime, a.size_bytes, a.sha256, a.created_at`

func scanCover(r rowScanner, c *Cover) error {
	err := r.Scan(&c.ID, &c.ProductionID, &c.MIME, &c.SizeBytes, &c.SHA256, &c.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return errNoRows
	}
	return err
}

// consumedCover answers a completion of an already-consumed ticket from the
// database: the asset it recorded, with the bounds decoded at that time.
func (r *Repository) consumedCover(ctx context.Context, q querier, u coverUpload) (CoverResult, error) {
	if u.AssetID == nil || u.Width == nil || u.Height == nil {
		return CoverResult{}, errCoverConsumed
	}
	var c Cover
	err := scanCover(q.QueryRow(ctx, `SELECT `+coverCols+` FROM assets a WHERE a.id = $1::uuid AND a.kind = 'cover'`, *u.AssetID), &c)
	if errors.Is(err, errNoRows) {
		return CoverResult{}, errCoverConsumed
	}
	if err != nil {
		return CoverResult{}, err
	}
	c.Width, c.Height = *u.Width, *u.Height
	return CoverResult{Cover: c}, nil
}

type coverAttachment struct {
	Upload           coverUpload
	FinalKey, SHA256 string
	Size             int64
	Width, Height    int
	RequestedBy      string
	// Copy writes the verified bytes to FinalKey, conditional on the verified
	// ETag. It runs inside the transaction, only when no asset holds FinalKey.
	Copy func(context.Context) error
}

// completeCover records a verified cover in one transaction: lock and consume
// the ticket (a concurrent completion that consumed it first is answered from
// it), reuse the asset already stored under FinalKey or copy the bytes and
// insert a new 'cover' asset, and record durable cleanup of the upload object.
// The returned task is that cleanup, to run after commit.
func (r *Repository) completeCover(ctx context.Context, a coverAttachment) (CoverResult, *deletionTask, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return CoverResult{}, nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	u, err := loadCoverUpload(ctx, tx, a.Upload.ProductionID, a.Upload.Key, true)
	if err != nil {
		return CoverResult{}, nil, err
	}
	if u.ConsumedAt != nil {
		res, err := r.consumedCover(ctx, tx, u)
		if err != nil {
			return CoverResult{}, nil, err
		}
		return res, nil, tx.Commit(ctx)
	}
	// Completions of different tickets with identical bytes target the same
	// final key: serialize them per key, so the later one finds and reuses the
	// asset the earlier one committed (no second copy, no unique violation).
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, a.FinalKey); err != nil {
		return CoverResult{}, nil, err
	}
	var c Cover
	created := false
	err = scanCover(tx.QueryRow(ctx, `SELECT `+coverCols+` FROM assets a
WHERE a.storage_key = $1 AND a.production_id = $2::uuid AND a.kind = 'cover' FOR UPDATE`, a.FinalKey, u.ProductionID), &c)
	if errors.Is(err, errNoRows) {
		if err := a.Copy(ctx); err != nil {
			return CoverResult{}, nil, err
		}
		err = scanCover(tx.QueryRow(ctx, `
INSERT INTO assets AS a (production_id, kind, storage_key, mime, size_bytes, sha256)
VALUES ($1::uuid, 'cover', $2, $3, $4, $5)
RETURNING `+coverCols, u.ProductionID, a.FinalKey, u.MIME, a.Size, a.SHA256), &c)
		created = true
	}
	if err != nil {
		return CoverResult{}, nil, err
	}
	if _, err := tx.Exec(ctx, `
UPDATE cover_uploads SET consumed_at = now(), sha256 = $2, asset_id = $3::uuid, width = $4, height = $5
WHERE id = $1::uuid AND consumed_at IS NULL`, u.ID, a.SHA256, c.ID, a.Width, a.Height); err != nil {
		return CoverResult{}, nil, err
	}
	var task deletionTask
	err = tx.QueryRow(ctx, `
INSERT INTO deletion_tasks (storage_key, requested_by) VALUES ($1, $2::uuid)
ON CONFLICT (storage_key) DO UPDATE SET storage_key = EXCLUDED.storage_key
RETURNING id::text, storage_key`, u.Key, a.RequestedBy).Scan(&task.ID, &task.Key)
	if err != nil {
		return CoverResult{}, nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return CoverResult{}, nil, err
	}
	c.Width, c.Height = a.Width, a.Height
	return CoverResult{Cover: c, Created: created}, &task, nil
}

type foundAttachment struct {
	ProductionID   string
	FinalKey, MIME string
	SHA256         string
	Size           int64
	Width, Height  int
	RequestedBy    string
	Source         CoverSource
	// Put writes the verified bytes to FinalKey. It runs inside the
	// transaction, only when no asset holds FinalKey.
	Put func(context.Context) error
}

// attachFoundCover records a verified found cover in one transaction: per-key
// lock (shared with completeCover, so identical uploaded bytes serialize with
// it), reuse the asset stored under FinalKey or Put the bytes and insert a new
// 'cover' asset, record a consumed cover_uploads row for it unless one with
// bounds exists (listCovers takes width/height from there), and upsert its
// cover_sources row.
func (r *Repository) attachFoundCover(ctx context.Context, a foundAttachment) (CoverResult, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return CoverResult{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, a.FinalKey); err != nil {
		return CoverResult{}, err
	}
	var c Cover
	created := false
	err = scanCover(tx.QueryRow(ctx, `SELECT `+coverCols+` FROM assets a
WHERE a.storage_key = $1 AND a.production_id = $2::uuid AND a.kind = 'cover' FOR UPDATE`, a.FinalKey, a.ProductionID), &c)
	if errors.Is(err, errNoRows) {
		if err := a.Put(ctx); err != nil {
			return CoverResult{}, err
		}
		err = scanCover(tx.QueryRow(ctx, `
INSERT INTO assets AS a (production_id, kind, storage_key, mime, size_bytes, sha256)
VALUES ($1::uuid, 'cover', $2, $3, $4, $5)
RETURNING `+coverCols, a.ProductionID, a.FinalKey, a.MIME, a.Size, a.SHA256), &c)
		created = true
	}
	if err != nil {
		return CoverResult{}, err
	}
	// The row's key is the final key itself (never a browser upload target).
	// The ON CONFLICT branch is defensive: the NOT EXISTS guard already skips
	// assets that have bounds, so it only re-points a leftover row under this
	// key whose asset_id became NULL (its asset was deleted).
	if _, err := tx.Exec(ctx, `
INSERT INTO cover_uploads (id, production_id, storage_key, mime, declared_size, requested_by, expires_at,
                           consumed_at, sha256, asset_id, width, height)
SELECT gen_random_uuid(), $1::uuid, $2, $3, $4, $5::uuid, now(), now(), $6, $7::uuid, $8, $9
WHERE NOT EXISTS (SELECT 1 FROM cover_uploads WHERE asset_id = $7::uuid AND width IS NOT NULL)
ON CONFLICT (storage_key) DO UPDATE SET consumed_at = now(), sha256 = EXCLUDED.sha256, asset_id = EXCLUDED.asset_id,
  width = EXCLUDED.width, height = EXCLUDED.height`,
		a.ProductionID, a.FinalKey, a.MIME, a.Size, a.RequestedBy, a.SHA256, c.ID, a.Width, a.Height); err != nil {
		return CoverResult{}, err
	}
	// Identical bytes found on Openverse stay under that CC licence: a later
	// pick from another source never replaces an Openverse attribution.
	s := a.Source
	if _, err := tx.Exec(ctx, `
INSERT INTO cover_sources (asset_id, source, title, credit, license, landing_url)
VALUES ($1::uuid, $2, $3, $4, $5, $6)
ON CONFLICT (asset_id) DO UPDATE SET source = EXCLUDED.source, title = EXCLUDED.title, credit = EXCLUDED.credit,
  license = EXCLUDED.license, landing_url = EXCLUDED.landing_url
WHERE cover_sources.source <> 'openverse' OR EXCLUDED.source = 'openverse'`,
		c.ID, s.Source, s.Title, s.Credit, s.License, s.LandingURL); err != nil {
		return CoverResult{}, err
	}
	// Answer what is stored, which may be an earlier Openverse attribution.
	var stored CoverSource
	if err := tx.QueryRow(ctx, `SELECT source, title, credit, license, landing_url FROM cover_sources WHERE asset_id = $1::uuid`, c.ID).
		Scan(&stored.Source, &stored.Title, &stored.Credit, &stored.License, &stored.LandingURL); err != nil {
		return CoverResult{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return CoverResult{}, err
	}
	c.Width, c.Height = a.Width, a.Height
	return CoverResult{Cover: c, Created: created, Source: &stored}, nil
}

// listedCover is a cover row with its background search origin, if any.
type listedCover struct {
	Cover
	Source *CoverSource
}

func (r *Repository) listCovers(ctx context.Context, productionID string) ([]listedCover, error) {
	rows, err := r.pool.Query(ctx, `
SELECT `+coverCols+`, d.width, d.height, cs.source, cs.title, cs.credit, cs.license, cs.landing_url
FROM assets a
JOIN LATERAL (SELECT width, height FROM cover_uploads u WHERE u.asset_id = a.id AND u.width IS NOT NULL
              ORDER BY u.consumed_at LIMIT 1) d ON true
LEFT JOIN cover_sources cs ON cs.asset_id = a.id
WHERE a.production_id = $1::uuid AND a.kind = 'cover'
ORDER BY a.created_at, a.id`, productionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []listedCover{}
	for rows.Next() {
		var c listedCover
		var source, title, credit, license, landing *string
		if err := rows.Scan(&c.ID, &c.ProductionID, &c.MIME, &c.SizeBytes, &c.SHA256, &c.CreatedAt, &c.Width, &c.Height,
			&source, &title, &credit, &license, &landing); err != nil {
			return nil, err
		}
		if source != nil {
			c.Source = &CoverSource{Source: *source, Title: *title, Credit: *credit, License: *license, LandingURL: *landing}
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
