package packages

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"karaoke/internal/auth"
)

// planCover runs plan on a fixed render context whose visualizer is vis and
// whose coverOf returns cover for any id; it returns the config hash and the
// job input's cover member.
func planCover(t *testing.T, vis string, cover *coverAsset) (string, any) {
	t.Helper()
	rev, key, sha, kind, dur := "11111111-2222-4333-8444-555555555555", "sources/x/y", strings.Repeat("ab", 32), "audio", int64(5000)
	rc := renderContext{Status: "needs_editing", Title: "T", Artist: "A", Language: "ru", CurrentRevision: &rev, DurationMS: &dur,
		SourceKey: &key, SourceSHA: &sha, MediaKind: &kind, RevisionSHA: strings.Repeat("cd", 32),
		Score: json.RawMessage(scoreDoc(1)), Visualizer: json.RawMessage(vis)}
	s := &Service{opts: Options{RendererVersion: "test-renderer-1"}}
	sf := SoundFont{ID: "sf", Version: "1", SHA256: strings.Repeat("ef", 32)}
	coverOf := func(string) (*coverAsset, error) {
		if cover == nil {
			return nil, nil
		}
		c := *cover
		return &c, nil
	}
	_, hash, input, err := s.plan(auth.User{ID: "u"}, rev, AccompanimentSynth, sf, false, rc, coverOf, nil)
	if err != nil {
		t.Fatal(err)
	}
	var job map[string]any
	if err := json.Unmarshal(input, &job); err != nil {
		t.Fatal(err)
	}
	return hash, job["cover"]
}

const visCover = `{"schema_version":1,"theme":"dark","background":"#000000","foreground":"#FFFFFF","show_wave":true,` +
	`"cover_asset":"d0f43cf6-fb6c-4f17-b5fd-366084c2a502"`

func TestPlanCoverStyleAndCredit(t *testing.T) {
	asset := &coverAsset{StorageKey: "productions/p/covers/c.jpg", MIME: "image/jpeg", SizeBytes: 10, SHA256: strings.Repeat("01", 32),
		Credit: "A · CC BY 2.0"}
	imageHash, imageCover := planCover(t, visCover+`}`, asset)
	explicitHash, explicitCover := planCover(t, visCover+`,"cover_style":"image"}`, asset)
	overlayHash, overlayCover := planCover(t, visCover+`,"cover_style":"overlay"}`, asset)
	want := func(style string) map[string]any {
		return map[string]any{"storage_key": asset.StorageKey, "mime": "image/jpeg", "size_bytes": float64(10), "sha256": asset.SHA256,
			"style": style, "credit": "A · CC BY 2.0"}
	}
	if !reflect.DeepEqual(imageCover, want("image")) || !reflect.DeepEqual(explicitCover, want("image")) {
		t.Fatalf("image cover %v / %v", imageCover, explicitCover)
	}
	if !reflect.DeepEqual(overlayCover, want("overlay")) {
		t.Fatalf("overlay cover %v", overlayCover)
	}
	if imageHash != explicitHash {
		t.Fatal("absent cover_style and image must render alike")
	}
	if imageHash == overlayHash {
		t.Fatal("config hash must differ between image and overlay")
	}
	credited := *asset
	credited.Credit = ""
	if h, _ := planCover(t, visCover+`,"cover_style":"overlay"}`, &credited); h == overlayHash {
		t.Fatal("config hash must include the cover credit")
	}
	vis := `{"schema_version":1,"theme":"dark","background":"#000000","foreground":"#FFFFFF","show_wave":true,"cover_style":"overlay"}`
	if _, c := planCover(t, vis, asset); c != nil {
		t.Fatalf("overlay without cover_asset: cover %v, want null", c)
	}
}

// insertCover adds a cover image asset to the production and, when source is
// not empty, its cover_sources row; it returns the asset id.
func (e *env) insertCover(t *testing.T, p prod, source, credit string) (string, map[string]any) {
	t.Helper()
	sha := randHex(32)
	key := "productions/" + p.ID + "/covers/" + sha + ".jpg"
	id := e.scalar(t, `INSERT INTO assets (production_id, kind, storage_key, mime, size_bytes, sha256)
VALUES ($1::uuid, 'cover', $2, 'image/jpeg', 1234, $3) RETURNING id::text`, p.ID, key, sha)
	if source != "" {
		e.exec(t, `INSERT INTO cover_sources (asset_id, source, title, credit, license, landing_url)
VALUES ($1::uuid, $2, 'Picture', $3, 'CC BY 2.0', 'https://example.org/x')`, id, source, credit)
	}
	return id, map[string]any{"storage_key": key, "mime": "image/jpeg", "size_bytes": float64(1234), "sha256": sha}
}

func TestRenderJobCarriesCoverStyleAndCredit(t *testing.T) {
	e := newEnv(t)
	admin, owner := e.user(t, "admin"), e.user(t, "editor")
	sf := e.soundfont(t, admin, sf2("cover-"+randHex(8)))
	base := `{"schema_version":1,"theme":"dark","background":"#000000","foreground":"#FFFFFF","show_wave":true`
	for _, tc := range []struct {
		name, source, credit, style string
		withCover                   bool
		wantStyle, wantCredit       string
	}{
		{"openverse overlay", "openverse", "A · CC BY 2.0", "overlay", true, "overlay", "A · CC BY 2.0"},
		{"openverse image", "openverse", "A · CC BY 2.0", "", true, "image", "A · CC BY 2.0"},
		{"deezer overlay has no credit", "deezer", "Deezer", "overlay", true, "overlay", ""},
		{"uploaded image", "", "", "image", true, "image", ""},
		{"overlay without cover", "", "", "overlay", false, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := e.production(t, owner, 3)
			vis := base
			var want map[string]any
			if tc.withCover {
				id, c := e.insertCover(t, p, tc.source, tc.credit)
				vis += `,"cover_asset":"` + id + `"`
				c["style"], c["credit"] = tc.wantStyle, tc.wantCredit
				want = c
			}
			if tc.style != "" {
				vis += `,"cover_style":"` + tc.style + `"`
			}
			e.exec(t, `UPDATE revisions SET visualizer = $2::jsonb WHERE id = $1::uuid`, p.Revision, vis+`}`)
			rec, res := e.requestRender(t, owner, p.Revision, renderBody(sf))
			if rec.Code != http.StatusAccepted {
				t.Fatalf("render %d %s", rec.Code, rec.Body)
			}
			got := e.jobInput(t, res.Job.ID)["cover"]
			if want == nil {
				if got != nil {
					t.Fatalf("cover %v, want null", got)
				}
				return
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("cover\n got %v\nwant %v", got, want)
			}
		})
	}
}

// TestRenderRejectsForeignOrNonImageCover guards the cover query (with its
// cover_sources join): only image assets of this production are covers.
func TestRenderRejectsForeignOrNonImageCover(t *testing.T) {
	e := newEnv(t)
	admin, owner := e.user(t, "admin"), e.user(t, "editor")
	sf := e.soundfont(t, admin, sf2("bad-cover-"+randHex(8)))
	other := e.production(t, owner, 3)
	foreign, _ := e.insertCover(t, other, "openverse", "A · CC BY 2.0")
	base := `{"schema_version":1,"theme":"dark","background":"#000000","foreground":"#FFFFFF","show_wave":true,"cover_style":"overlay"`
	for _, tc := range []struct {
		name  string
		asset func(p prod) string
	}{
		{"asset of another production with a cover source", func(prod) string { return foreign }},
		{"random uuid", func(prod) string {
			b := randHex(16)
			return b[:8] + "-" + b[8:12] + "-4" + b[13:16] + "-8" + b[17:20] + "-" + b[20:32]
		}},
		{"non-image asset of this production", func(p prod) string {
			return e.scalar(t, `INSERT INTO assets (production_id, kind, storage_key, mime, size_bytes, sha256)
VALUES ($1::uuid, 'cover', $2, 'audio/mpeg', 10, $3) RETURNING id::text`, p.ID, "productions/"+p.ID+"/covers/"+randHex(8)+".mp3", randHex(32))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := e.production(t, owner, 3)
			e.exec(t, `UPDATE revisions SET visualizer = $2::jsonb WHERE id = $1::uuid`, p.Revision, base+`,"cover_asset":"`+tc.asset(p)+`"}`)
			rec, _ := e.requestRender(t, owner, p.Revision, renderBody(sf))
			if rec.Code != http.StatusUnprocessableEntity || code(t, rec) != "invalid_cover" {
				t.Fatalf("render %d %s, want 422 invalid_cover", rec.Code, rec.Body)
			}
		})
	}
}
