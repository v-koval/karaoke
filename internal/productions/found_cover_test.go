package productions

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/gif"
	"sync/atomic"
	"testing"

	"karaoke/internal/auth"
	"karaoke/internal/storage"
)

// putCountingStore counts Put calls on the real S3 store.
type putCountingStore struct {
	*storage.S3
	puts atomic.Int64
}

func (c *putCountingStore) Put(ctx context.Context, key, contentType string, body []byte) error {
	c.puts.Add(1)
	return c.S3.Put(ctx, key, contentType, body)
}

func foundCover(b []byte) FoundCover {
	return FoundCover{Bytes: b, Source: "openverse", Title: "Picture", Credit: "Author / CC BY 4.0",
		License: "by", Landing: "https://example.invalid/picture/1"}
}

func TestAttachFoundCoverStoresAssetAndSource(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	u := e.user(t, "editor")
	p := e.production(t, u)
	st := &putCountingStore{S3: e.store}
	svc := NewService(e.repo, st, Options{MaxSourceBytes: 10 << 20})
	body := pngBytes(t, 4, 3)

	res, err := svc.AttachFoundCover(ctx, u, p.ID, foundCover(body))
	if err != nil {
		t.Fatal(err)
	}
	e.trackCover(res.Cover)
	c := res.Cover
	if !res.Created || !uuidRE(c.ID) || c.ProductionID != p.ID || c.MIME != "image/png" || c.SizeBytes != int64(len(body)) ||
		c.SHA256 != hexSum(body) || c.Width != 4 || c.Height != 3 {
		t.Fatalf("cover %+v created=%v", c, res.Created)
	}
	finalKey := CoverFinalKey(p.ID, hexSum(body), "image/png")
	if st.puts.Load() != 1 {
		t.Fatalf("puts %d", st.puts.Load())
	}
	info, err := e.store.Head(ctx, finalKey)
	if err != nil || info.Size != int64(len(body)) || info.ContentType != "image/png" {
		t.Fatalf("final object %+v %v", info, err)
	}
	var kind, key string
	if err := e.pool.QueryRow(ctx, `SELECT kind, storage_key FROM assets WHERE id = $1::uuid`, c.ID).Scan(&kind, &key); err != nil {
		t.Fatal(err)
	}
	if kind != "cover" || key != finalKey {
		t.Fatalf("asset %s %s", kind, key)
	}
	var src CoverSource
	if err := e.pool.QueryRow(ctx, `SELECT source, title, credit, license, landing_url FROM cover_sources WHERE asset_id = $1::uuid`, c.ID).
		Scan(&src.Source, &src.Title, &src.Credit, &src.License, &src.LandingURL); err != nil {
		t.Fatal(err)
	}
	want := CoverSource{Source: "openverse", Title: "Picture", Credit: "Author / CC BY 4.0", License: "by", LandingURL: "https://example.invalid/picture/1"}
	if src != want {
		t.Fatalf("source %+v", src)
	}
	if res.Source == nil || *res.Source != want {
		t.Fatalf("returned source %+v", res.Source)
	}

	// The same bytes again reuse the asset (no second Put); a non-Openverse
	// pick never replaces an Openverse attribution (the bytes stay under it).
	again := foundCover(body)
	again.Source, again.Title, again.Credit, again.License, again.Landing = "deezer", "Album", "", "", "https://example.invalid/album/2"
	res2, err := svc.AttachFoundCover(ctx, u, p.ID, again)
	if err != nil || res2.Created || res2.Cover.ID != c.ID || res2.Cover.Width != 4 || res2.Cover.Height != 3 {
		t.Fatalf("repeat %+v %v", res2, err)
	}
	if st.puts.Load() != 1 {
		t.Fatalf("second put: %d", st.puts.Load())
	}
	if res2.Source == nil || *res2.Source != want {
		t.Fatalf("repeat returned source %+v, want the stored openverse one", res2.Source)
	}
	if n := e.count(t, `SELECT count(*) FROM assets WHERE production_id = $1::uuid AND kind = 'cover'`, p.ID); n != 1 {
		t.Fatalf("assets %d", n)
	}
	if n := e.count(t, `SELECT count(*) FROM cover_sources WHERE asset_id = $1::uuid`, c.ID); n != 1 {
		t.Fatalf("cover_sources %d", n)
	}
	if n := e.count(t, `SELECT count(*) FROM cover_uploads WHERE asset_id = $1::uuid AND consumed_at IS NOT NULL`, c.ID); n != 1 {
		t.Fatalf("consumed cover_uploads %d", n)
	}

	// An uploaded cover lists without a source; the found one lists once with it.
	up := pngBytes(t, 10, 6)
	tk := e.coverUpload(t, u, p, "image/png", up)
	upRes, err := e.svc.CompleteCoverUpload(ctx, u, p.ID, tk.Key)
	if err != nil {
		t.Fatal(err)
	}
	e.trackCover(upRes.Cover)
	list, err := svc.ListCovers(ctx, u, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].ID != c.ID || list[0].Width != 4 || list[0].Height != 3 || list[1].ID != upRes.Cover.ID {
		t.Fatalf("list %+v", list)
	}
	if list[0].Source == nil || *list[0].Source != want {
		t.Fatalf("found source %+v", list[0].Source)
	}
	if list[1].Source != nil {
		t.Fatalf("uploaded cover has a source %+v", list[1].Source)
	}

	// Uploading bytes that a found cover already holds reuses its asset.
	tk2 := e.coverUpload(t, u, p, "image/png", body)
	dup, err := e.svc.CompleteCoverUpload(ctx, u, p.ID, tk2.Key)
	if err != nil || dup.Created || dup.Cover.ID != c.ID {
		t.Fatalf("upload of found bytes %+v %v", dup, err)
	}
	if upRes.Source != nil || dup.Source != nil {
		t.Fatalf("upload results carry a source: %+v %+v", upRes.Source, dup.Source)
	}
}

// A later Openverse pick of bytes first found elsewhere takes over the
// attribution; a later non-Openverse pick of Openverse bytes does not.
func TestAttachFoundCoverOpenverseAttributionWins(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	u := e.user(t, "editor")
	p := e.production(t, u)
	readSource := func(assetID string) CoverSource {
		t.Helper()
		var s CoverSource
		if err := e.pool.QueryRow(ctx, `SELECT source, title, credit, license, landing_url FROM cover_sources WHERE asset_id = $1::uuid`, assetID).
			Scan(&s.Source, &s.Title, &s.Credit, &s.License, &s.LandingURL); err != nil {
			t.Fatal(err)
		}
		return s
	}
	deezer := func(b []byte) FoundCover {
		return FoundCover{Bytes: b, Source: "deezer", Title: "Album", Landing: "https://example.invalid/album/2"}
	}
	openverse := CoverSource{Source: "openverse", Title: "Picture", Credit: "Author / CC BY 4.0", License: "by", LandingURL: "https://example.invalid/picture/1"}

	// Openverse then Deezer: the Openverse row stays.
	b1 := pngBytes(t, 7, 5)
	r1, err := e.svc.AttachFoundCover(ctx, u, p.ID, foundCover(b1))
	if err != nil {
		t.Fatal(err)
	}
	e.trackCover(r1.Cover)
	r1b, err := e.svc.AttachFoundCover(ctx, u, p.ID, deezer(b1))
	if err != nil {
		t.Fatal(err)
	}
	if got := readSource(r1.Cover.ID); got != openverse {
		t.Fatalf("openverse then deezer: %+v", got)
	}
	if r1b.Source == nil || *r1b.Source != openverse {
		t.Fatalf("openverse then deezer returned %+v", r1b.Source)
	}

	// Deezer then Openverse: becomes Openverse.
	b2 := pngBytes(t, 9, 5)
	r2, err := e.svc.AttachFoundCover(ctx, u, p.ID, deezer(b2))
	if err != nil {
		t.Fatal(err)
	}
	e.trackCover(r2.Cover)
	if got := readSource(r2.Cover.ID); got.Source != "deezer" {
		t.Fatalf("deezer first: %+v", got)
	}
	if r2.Source == nil || r2.Source.Source != "deezer" {
		t.Fatalf("deezer first returned %+v", r2.Source)
	}
	r2b, err := e.svc.AttachFoundCover(ctx, u, p.ID, foundCover(b2))
	if err != nil {
		t.Fatal(err)
	}
	if r2b.Source == nil || *r2b.Source != openverse {
		t.Fatalf("deezer then openverse returned %+v", r2b.Source)
	}
	if got := readSource(r2.Cover.ID); got != openverse {
		t.Fatalf("deezer then openverse: %+v", got)
	}
}

// failingPutStore refuses every Put.
type failingPutStore struct{ *storage.S3 }

func (failingPutStore) Put(context.Context, string, string, []byte) error {
	return errors.New("s3 down (injected)")
}

func TestAttachFoundCoverPutFailureStoresNothing(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	u := e.user(t, "editor")
	p := e.production(t, u)
	svc := NewService(e.repo, failingPutStore{e.store}, Options{MaxSourceBytes: 10 << 20})
	if _, err := svc.AttachFoundCover(ctx, u, p.ID, foundCover(pngBytes(t, 4, 4))); err == nil {
		t.Fatal("a failed Put must fail the attachment")
	}
	for _, q := range []string{
		`SELECT count(*) FROM assets WHERE production_id = $1::uuid`,
		`SELECT count(*) FROM cover_uploads WHERE production_id = $1::uuid`,
		`SELECT count(*) FROM cover_sources cs JOIN assets a ON a.id = cs.asset_id WHERE a.production_id = $1::uuid`,
	} {
		if n := e.count(t, q, p.ID); n != 0 {
			t.Fatalf("%s: %d", q, n)
		}
	}
}

func TestAttachFoundCoverValidation(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	u := e.user(t, "editor")
	p := e.production(t, u)

	// JPEG is sniffed from the bytes; no MIME comes from the caller.
	jp := jpegBytes(t, 20, 10)
	res, err := e.svc.AttachFoundCover(ctx, u, p.ID, foundCover(jp))
	if err != nil {
		t.Fatal(err)
	}
	e.trackCover(res.Cover)
	if res.Cover.MIME != "image/jpeg" || res.Cover.Width != 20 || res.Cover.Height != 10 {
		t.Fatalf("jpeg %+v", res.Cover)
	}

	var gb bytes.Buffer
	pal := image.NewPaletted(image.Rect(0, 0, 4, 4), []color.Color{color.Black, color.White})
	if err := gif.Encode(&gb, pal, nil); err != nil {
		t.Fatal(err)
	}
	truncated := pngBytes(t, 32, 32)
	truncated = truncated[:len(truncated)-20]
	big := append(pngBytes(t, 4, 4), make([]byte, MaxCoverBytes)...)
	badSource := foundCover(pngBytes(t, 5, 5))
	badSource.Source = "flickr"
	for _, tc := range []struct {
		name string
		in   FoundCover
		code string
	}{
		{"gif", foundCover(gb.Bytes()), "invalid_image"},
		{"html", foundCover([]byte("<!doctype html><html><body>hi</body></html>")), "invalid_image"},
		{"empty", foundCover(nil), "invalid_image"},
		{"truncated png", foundCover(truncated), "invalid_image"},
		{"too wide", foundCover(pngBytes(t, 8001, 1)), "image_too_large"},
		{"over 10 MiB", foundCover(big), "too_large"},
		{"unknown source", badSource, "invalid_source"},
	} {
		if _, err := e.svc.AttachFoundCover(ctx, u, p.ID, tc.in); codeOf(err) != tc.code {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
	if n := e.count(t, `SELECT count(*) FROM assets WHERE production_id = $1::uuid`, p.ID); n != 1 {
		t.Fatalf("assets %d", n)
	}
}

func TestAttachFoundCoverOwnership(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a := e.user(t, "editor")
	b := e.user(t, "editor")
	admin := e.user(t, "admin")
	pa := e.production(t, a)
	body := pngBytes(t, 6, 6)
	if _, err := e.svc.AttachFoundCover(ctx, b, pa.ID, foundCover(body)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("foreign: %v", err)
	}
	if _, err := e.svc.AttachFoundCover(ctx, auth.User{ID: a.ID, Role: "viewer"}, pa.ID, foundCover(body)); !errors.Is(err, ErrForbidden) {
		t.Fatalf("non-staff: %v", err)
	}
	if _, err := e.svc.AttachFoundCover(ctx, a, "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee", foundCover(body)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown production: %v", err)
	}
	if n := e.count(t, `SELECT count(*) FROM assets WHERE production_id = $1::uuid`, pa.ID); n != 0 {
		t.Fatalf("assets %d", n)
	}
	res, err := e.svc.AttachFoundCover(ctx, admin, pa.ID, foundCover(body))
	if err != nil || !res.Created {
		t.Fatalf("admin %+v %v", res, err)
	}
	e.trackCover(res.Cover)
}
