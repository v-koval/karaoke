package productions

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"net/http"
	"strings"
	"sync"
	"testing"

	"karaoke/internal/auth"
	"karaoke/internal/storage"
)

// Cover images are generated in memory: no image files are committed.
func pngBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for x := 0; x < w; x++ {
		img.Set(x, x%h, color.RGBA{R: uint8(x), G: 100, B: 200, A: 255})
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func jpegBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// coverUpload requests a ticket and PUTs body to it as the browser would.
func (e *env) coverUpload(t *testing.T, u auth.User, p Production, mime string, body []byte) UploadTicket {
	t.Helper()
	tk, err := e.svc.RequestCoverUpload(context.Background(), u, p.ID, CoverUploadRequest{ContentType: mime, Size: int64(len(body))})
	if err != nil {
		t.Fatal(err)
	}
	e.keys = append(e.keys, tk.Key)
	if code := doPut(t, tk, body); code != http.StatusOK {
		t.Fatalf("presigned PUT status %d", code)
	}
	return tk
}

func (e *env) trackCover(c Cover) {
	e.keys = append(e.keys, CoverFinalKey(c.ProductionID, c.SHA256, c.MIME))
}

func TestCoverUploadCompleteAndList(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	u := e.user(t, "editor")
	p := e.production(t, u)
	body := pngBytes(t, 64, 48)

	tk := e.coverUpload(t, u, p, "image/png", body)
	if !strings.HasPrefix(tk.Key, "cover-uploads/"+p.ID+"/") || tk.Headers["Content-Type"] != "image/png" {
		t.Fatalf("ticket %+v", tk)
	}
	res, err := e.svc.CompleteCoverUpload(ctx, u, p.ID, tk.Key)
	if err != nil {
		t.Fatal(err)
	}
	e.trackCover(res.Cover)
	c := res.Cover
	if !res.Created || !uuidRE(c.ID) || c.ProductionID != p.ID || c.MIME != "image/png" || c.SizeBytes != int64(len(body)) ||
		c.SHA256 != hexSum(body) || c.Width != 64 || c.Height != 48 {
		t.Fatalf("cover %+v created=%v", c, res.Created)
	}
	finalKey := "productions/" + p.ID + "/covers/" + hexSum(body) + ".png"
	var kind, key string
	if err := e.pool.QueryRow(ctx, `SELECT kind, storage_key FROM assets WHERE id = $1::uuid`, c.ID).Scan(&kind, &key); err != nil {
		t.Fatal(err)
	}
	if kind != "cover" || key != finalKey {
		t.Fatalf("asset %s %s", kind, key)
	}
	// The package renderer's cover lookup (internal/packages) accepts it.
	if n := e.count(t, `SELECT count(*) FROM assets WHERE id = $1::uuid AND production_id = $2::uuid
AND mime IN ('image/jpeg', 'image/png') AND starts_with(storage_key, 'productions/' || $2 || '/')`, c.ID, p.ID); n != 1 {
		t.Fatalf("render lookup %d", n)
	}
	d, err := e.store.StreamSHA256(ctx, finalKey, "")
	if err != nil || d.SHA256 != hexSum(body) {
		t.Fatalf("final object %+v %v", d, err)
	}
	if _, err := e.store.Head(ctx, tk.Key); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("upload object should be deleted: %v", err)
	}

	again, err := e.svc.CompleteCoverUpload(ctx, u, p.ID, tk.Key)
	if err != nil || again.Created || again.Cover.ID != c.ID || again.Cover.Width != 64 {
		t.Fatalf("repeat %+v %v", again, err)
	}

	// Identical bytes through a new ticket reuse the same asset.
	tk2 := e.coverUpload(t, u, p, "image/png", body)
	dup, err := e.svc.CompleteCoverUpload(ctx, u, p.ID, tk2.Key)
	if err != nil || dup.Cover.ID != c.ID || dup.Created {
		t.Fatalf("duplicate %+v %v", dup, err)
	}

	jp := jpegBytes(t, 20, 10)
	tk3 := e.coverUpload(t, u, p, "image/jpeg", jp)
	res3, err := e.svc.CompleteCoverUpload(ctx, u, p.ID, tk3.Key)
	if err != nil {
		t.Fatal(err)
	}
	e.trackCover(res3.Cover)
	if !strings.HasSuffix(CoverFinalKey(p.ID, res3.Cover.SHA256, res3.Cover.MIME), ".jpg") || res3.Cover.Width != 20 || res3.Cover.Height != 10 {
		t.Fatalf("jpeg %+v", res3.Cover)
	}

	list, err := e.svc.ListCovers(ctx, u, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].ID != c.ID || list[1].ID != res3.Cover.ID || list[0].Width != 64 || !strings.Contains(list[0].URL, "X-Amz-Signature") {
		t.Fatalf("list %+v", list)
	}
}

func TestCoverRequestValidation(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	u := e.user(t, "editor")
	p := e.production(t, u)
	for _, tc := range []struct {
		in   CoverUploadRequest
		code string
	}{
		{CoverUploadRequest{ContentType: "image/gif", Size: 10}, "invalid_content_type"},
		{CoverUploadRequest{ContentType: "image/svg+xml", Size: 10}, "invalid_content_type"},
		{CoverUploadRequest{ContentType: "image/png; charset=x", Size: 10}, "invalid_content_type"},
		{CoverUploadRequest{ContentType: "image/png", Size: 0}, "invalid_size"},
		{CoverUploadRequest{ContentType: "image/jpeg", Size: MaxCoverBytes + 1}, "too_large"},
	} {
		if _, err := e.svc.RequestCoverUpload(ctx, u, p.ID, tc.in); codeOf(err) != tc.code {
			t.Errorf("%+v: %v", tc.in, err)
		}
	}
	if _, err := e.svc.RequestCoverUpload(ctx, u, p.ID, CoverUploadRequest{ContentType: "image/jpeg", Size: MaxCoverBytes}); err != nil {
		t.Fatalf("10 MiB must be allowed: %v", err)
	}
}

func TestCoverCompleteRejectsInvalidImages(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	u := e.user(t, "editor")
	p := e.production(t, u)
	noise := make([]byte, 512)
	_, _ = rand.Read(noise)
	truncated := pngBytes(t, 32, 32)
	truncated = truncated[:len(truncated)-20]
	for _, tc := range []struct {
		name, mime string
		body       []byte
		code       string
	}{
		{"noise", "image/png", noise, "invalid_image"},
		{"png declared as jpeg", "image/jpeg", pngBytes(t, 8, 8), "invalid_image"},
		{"truncated png", "image/png", truncated, "invalid_image"},
		{"too wide", "image/png", pngBytes(t, 8001, 1), "image_too_large"},
	} {
		tk := e.coverUpload(t, u, p, tc.mime, tc.body)
		if _, err := e.svc.CompleteCoverUpload(ctx, u, p.ID, tk.Key); codeOf(err) != tc.code {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
	if n := e.count(t, `SELECT count(*) FROM assets WHERE production_id = $1::uuid`, p.ID); n != 0 {
		t.Fatalf("assets %d", n)
	}
	if n := e.count(t, `SELECT count(*) FROM cover_uploads WHERE production_id = $1::uuid AND consumed_at IS NOT NULL`, p.ID); n != 0 {
		t.Fatalf("consumed %d", n)
	}
	// A size differing from the ticket (re-PUT with another signed length).
	tk := e.coverUpload(t, u, p, "image/png", pngBytes(t, 4, 4))
	e.overwrite(t, tk.Key, "image/png", pngBytes(t, 40, 40))
	if _, err := e.svc.CompleteCoverUpload(ctx, u, p.ID, tk.Key); codeOf(err) != "size_mismatch" {
		t.Fatalf("size mismatch: %v", err)
	}
	// Keys that were not issued as cover tickets of this production.
	for _, key := range []string{"sources/" + p.ID + "/uploads/x", "cover-uploads/" + p.ID + "/../x", "cover-uploads/" + p.ID + "/aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"} {
		if _, err := e.svc.CompleteCoverUpload(ctx, u, p.ID, key); !errors.Is(err, ErrInvalid) {
			t.Errorf("key %q: %v", key, err)
		}
	}
}

func TestCoverOwnership(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a := e.user(t, "editor")
	b := e.user(t, "editor")
	admin := e.user(t, "admin")
	pa := e.production(t, a)
	pb := e.production(t, b)
	req := CoverUploadRequest{ContentType: "image/png", Size: 10}
	if _, err := e.svc.RequestCoverUpload(ctx, b, pa.ID, req); !errors.Is(err, ErrNotFound) {
		t.Fatalf("foreign request: %v", err)
	}
	if _, err := e.svc.ListCovers(ctx, b, pa.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("foreign list: %v", err)
	}
	if _, err := e.svc.RequestCoverUpload(ctx, auth.User{ID: a.ID, Role: "viewer"}, pa.ID, req); !errors.Is(err, ErrForbidden) {
		t.Fatalf("non-staff: %v", err)
	}
	tk := e.coverUpload(t, a, pa, "image/png", pngBytes(t, 8, 8))
	if _, err := e.svc.CompleteCoverUpload(ctx, b, pa.ID, tk.Key); !errors.Is(err, ErrNotFound) {
		t.Fatalf("foreign complete: %v", err)
	}
	// Another production's ticket cannot be completed through one's own production.
	if _, err := e.svc.CompleteCoverUpload(ctx, b, pb.ID, tk.Key); codeOf(err) != "invalid_key" {
		t.Fatalf("cross production: %v", err)
	}
	res, err := e.svc.CompleteCoverUpload(ctx, admin, pa.ID, tk.Key)
	if err != nil {
		t.Fatal(err)
	}
	e.trackCover(res.Cover)
	if list, err := e.svc.ListCovers(ctx, admin, pa.ID); err != nil || len(list) != 1 {
		t.Fatalf("admin list %+v %v", list, err)
	}
	if list, err := e.svc.ListCovers(ctx, b, pb.ID); err != nil || len(list) != 0 {
		t.Fatalf("own empty list %+v %v", list, err)
	}
}

func TestCoverFinalBytesAreImmutable(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	u := e.user(t, "editor")
	p := e.production(t, u)
	body := pngBytes(t, 16, 16)
	tk := e.coverUpload(t, u, p, "image/png", body)
	res, err := e.svc.CompleteCoverUpload(ctx, u, p.ID, tk.Key)
	if err != nil {
		t.Fatal(err)
	}
	e.trackCover(res.Cover)
	finalKey := CoverFinalKey(p.ID, res.Cover.SHA256, res.Cover.MIME)

	// A client re-using its still-valid upload URL cannot alter the cover.
	other := pngBytes(t, 16, 16)
	other[len(other)-5] ^= 0xff
	if code := doPut(t, tk, append([]byte(nil), body[:len(body)-1]...)); code == http.StatusOK {
		t.Fatal("the signed length must reject other sizes")
	}
	e.overwrite(t, tk.Key, "image/png", other[:len(body)])
	again, err := e.svc.CompleteCoverUpload(ctx, u, p.ID, tk.Key)
	if err != nil || again.Cover.ID != res.Cover.ID || again.Cover.SHA256 != hexSum(body) {
		t.Fatalf("repeat %+v %v", again, err)
	}
	d, err := e.store.StreamSHA256(ctx, finalKey, "")
	if err != nil || d.SHA256 != hexSum(body) {
		t.Fatalf("final bytes changed: %+v %v", d, err)
	}
	var key string
	if err := e.pool.QueryRow(ctx, `SELECT storage_key FROM assets WHERE id = $1::uuid`, res.Cover.ID).Scan(&key); err != nil || key != finalKey {
		t.Fatalf("asset key %q %v", key, err)
	}
}

func TestCoverMutationDuringVerificationFails(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	u := e.user(t, "editor")
	p := e.production(t, u)
	body := pngBytes(t, 12, 12)
	swapped := pngBytes(t, 12, 12)
	swapped[len(swapped)-9] ^= 0x01
	tk := e.coverUpload(t, u, p, "image/png", body)
	hs := &hookStore{S3: e.store, afterHead: func(key string) { e.overwrite(t, key, "image/png", swapped[:len(body)]) }}
	svc := NewService(e.repo, hs, Options{MaxSourceBytes: 10 << 20})
	if _, err := svc.CompleteCoverUpload(ctx, u, p.ID, tk.Key); codeOf(err) != "object_changed" {
		t.Fatalf("expected object_changed, got %v", err)
	}
	if n := e.count(t, `SELECT count(*) FROM assets WHERE production_id = $1::uuid`, p.ID); n != 0 {
		t.Fatalf("assets %d", n)
	}
}

// Two different tickets carrying identical bytes, completed at the same time,
// both get the one immutable cover asset (no unique-violation 500).
func TestConcurrentIdenticalCoverCompletionsShareOneAsset(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	u := e.user(t, "editor")
	p := e.production(t, u)
	body := pngBytes(t, 40, 30)
	for round := 0; round < 3; round++ {
		const n = 4
		tickets := make([]UploadTicket, n)
		for i := range tickets {
			tickets[i] = e.coverUpload(t, u, p, "image/png", append([]byte(nil), body...))
		}
		results := make([]CoverResult, n)
		errs := make([]error, n)
		var wg sync.WaitGroup
		for i := range tickets {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				results[i], errs[i] = e.svc.CompleteCoverUpload(ctx, u, p.ID, tickets[i].Key)
			}(i)
		}
		wg.Wait()
		created := 0
		for i := range results {
			if errs[i] != nil {
				t.Fatalf("round %d completion %d: %v", round, i, errs[i])
			}
			if results[i].Cover.ID != results[0].Cover.ID || results[i].Cover.SHA256 != hexSum(body) {
				t.Fatalf("round %d: different covers %+v %+v", round, results[0].Cover, results[i].Cover)
			}
			if results[i].Created {
				created++
			}
		}
		e.trackCover(results[0].Cover)
		if (round == 0 && created != 1) || (round > 0 && created != 0) {
			t.Fatalf("round %d created %d", round, created)
		}
		if n := e.count(t, `SELECT count(*) FROM assets WHERE production_id = $1::uuid AND kind = 'cover'`, p.ID); n != 1 {
			t.Fatalf("cover assets %d", n)
		}
	}
	d, err := e.store.StreamSHA256(ctx, CoverFinalKey(p.ID, hexSum(body), "image/png"), "")
	if err != nil || d.SHA256 != hexSum(body) {
		t.Fatalf("final object %+v %v", d, err)
	}
}
