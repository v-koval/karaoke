package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"karaoke/internal/packages"
)

func strptr(s string) *string { return &s }

type catalogFixture struct {
	t           *testing.T
	pool        *pgxpool.Pool
	userID      string
	soundFontID string
	revisions   map[string]string
	versions    map[string]int64
}

func newCatalogFixture(t *testing.T) *catalogFixture {
	t.Helper()
	pool := testPool(t)
	f := &catalogFixture{
		t: t, pool: pool, userID: testUUID(), soundFontID: testUUID(),
		revisions: map[string]string{}, versions: map[string]int64{},
	}
	// Package rows are deliberately immutable. Each independent fixture resets
	// only this package's scratch DB; this also makes go test -count=N reliable.
	if _, err := pool.Exec(context.Background(), `BEGIN;
		TRUNCATE users, productions, soundfonts RESTART IDENTITY CASCADE;
		INSERT INTO users(id,email,password_hash,role) VALUES($1::uuid,$2,'fixture','editor');
		INSERT INTO soundfonts(id,name,version,license_text,storage_key,sha256,size_bytes,created_by)
		VALUES($3::uuid,'Fixture','1','Test license',$4,$5,1024,$1::uuid);
		COMMIT`, f.userID, "catalog-editor-"+randHex(6)+"@example.com", f.soundFontID,
		"soundfonts/catalog/"+randHex(16)+".sf2", randHex(32)); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *catalogFixture) soundFontIDFor(mode string) *string {
	if mode == packages.AccompanimentSynth {
		return &f.soundFontID
	}
	return nil
}

func (f *catalogFixture) setArtists(ids, artists []string) {
	f.t.Helper()
	if len(ids) != len(artists) {
		f.t.Fatalf("artist fixture length mismatch")
	}
	var query strings.Builder
	args := []any{}
	for i, id := range ids {
		fmt.Fprintf(&query, "UPDATE productions SET artist=$%d WHERE id=$%d::uuid;", len(args)+1, len(args)+2)
		args = append(args, artists[i], id)
	}
	if _, err := f.pool.Exec(context.Background(), query.String(), args...); err != nil {
		f.t.Fatal(err)
	}
}

func (f *catalogFixture) production(key, title, language string, initialMode *string) string {
	f.t.Helper()
	status := "uploaded"
	if initialMode != nil {
		status = "published"
		if key == "editing" {
			status = "needs_editing"
		}
	}
	productionID, revisionID := testUUID(), testUUID()
	query := `BEGIN;
		INSERT INTO productions(id,title,artist,language,status,created_by,duration_ms)
		VALUES($1::uuid,$2,$3,$4,$5::production_status,$6::uuid,999999);
		INSERT INTO revisions(id,production_id,number,version,score,lyrics,visualizer,created_by)
		VALUES($7::uuid,$1::uuid,1,1,'{}','{}','{}',$6::uuid);
		UPDATE productions SET current_revision_id=$7::uuid WHERE id=$1::uuid;`
	args := []any{productionID, title, key + " Artist", language, status, f.userID, revisionID}
	if initialMode != nil {
		manifest := json.RawMessage(`{"files":[],"fixture_version":1}`)
		query += `UPDATE productions SET published_revision_id=$7::uuid WHERE id=$1::uuid;
			INSERT INTO assets(id,production_id,revision_id,kind,storage_key,mime,size_bytes,sha256,created_at)
			VALUES($8::uuid,$1::uuid,$7::uuid,'manifest',$9,'application/json',$10,$11,$12);
			INSERT INTO packages(id,production_id,revision_id,version,render_config_hash,manifest_asset_id,created_by,created_at,
				soundfont_id,duration_ms,manifest,accompaniment_mode)
			VALUES($13::uuid,$1::uuid,$7::uuid,1,$14,$8::uuid,$6::uuid,$12,$15::uuid,61000,$16::jsonb,$17);`
		args = append(args, testUUID(), fmt.Sprintf("packages/%s/manifest.json", randHex(16)), len(manifest), randHex(32), time.Unix(100, 0),
			testUUID(), randHex(32), f.soundFontIDFor(*initialMode), string(manifest), *initialMode)
	}
	query += `COMMIT`
	if _, err := f.pool.Exec(context.Background(), query, args...); err != nil {
		f.t.Fatal(err)
	}
	f.revisions[productionID] = revisionID
	if initialMode != nil {
		f.versions[productionID] = 1
	}
	return productionID
}

func (f *catalogFixture) republish(productionID, mode string, publishedAt time.Time) packages.Package {
	f.t.Helper()
	return f.publish(productionID, mode, publishedAt)
}

func (f *catalogFixture) publish(productionID, mode string, publishedAt time.Time) packages.Package {
	f.t.Helper()
	version := f.versions[productionID] + 1
	manifest := json.RawMessage(fmt.Sprintf(`{"files":[],"fixture_version":%d}`, version))
	durationMS := int64(60000 + version*1000)
	renderHash := randHex(32)
	pkg := packages.Package{
		ID: testUUID(), ProductionID: productionID, RevisionID: f.revisions[productionID], Version: version,
		RenderConfigHash: renderHash, AccompanimentMode: mode, SoundFontID: f.soundFontIDFor(mode),
		DurationMS: durationMS, CreatedBy: f.userID, CreatedAt: publishedAt.Truncate(time.Microsecond), Manifest: manifest,
	}
	assetID := testUUID()
	if _, err := f.pool.Exec(context.Background(), `BEGIN;
		INSERT INTO assets(id,production_id,revision_id,kind,storage_key,mime,size_bytes,sha256,created_at)
		VALUES($1::uuid,$2::uuid,$3::uuid,'manifest',$4,'application/json',$5,$6,$7);
		INSERT INTO packages(id,production_id,revision_id,version,render_config_hash,manifest_asset_id,created_by,created_at,
			soundfont_id,duration_ms,manifest,accompaniment_mode)
		VALUES($8::uuid,$2::uuid,$3::uuid,$9,$10,$1::uuid,$11::uuid,$7,$12::uuid,$13,$14::jsonb,$15);
		COMMIT`,
		assetID, productionID, f.revisions[productionID], fmt.Sprintf("packages/%s/%s/manifest.json", productionID, randHex(16)),
		len(manifest), randHex(32), publishedAt, pkg.ID, version, renderHash, f.userID, pkg.SoundFontID, durationMS, string(manifest), mode); err != nil {
		f.t.Fatal(err)
	}
	f.versions[productionID] = version
	return pkg
}

func TestCatalogLatestSearchFiltersAndCursor(t *testing.T) {
	t.Parallel()
	f := newCatalogFixture(t)
	repo := NewRepository(f.pool)
	ctx := context.Background()
	f.production("unpublished", "Nothing", "en", nil)
	first := f.production("editing", "Nебо", "ru", strptr("demucs_no_vocals"))
	second := f.production("other", "Northern Wind", "en", strptr("synth"))
	f.production("special", `100%_\ Special`, "en", strptr("synth"))
	latestFirst := f.republish(first, "synth", time.Unix(200, 0))
	f.republish(second, "demucs_no_vocals", time.Unix(300, 0))

	page, err := repo.List(ctx, f.userID, ListFilter{Sort: "newest", Limit: 1})
	if err != nil || len(page.Items) != 1 || page.Items[0].ProductionID != second || page.NextCursor == nil {
		t.Fatalf("first page=%+v err=%v", page, err)
	}
	page2, err := repo.List(ctx, f.userID, ListFilter{Sort: "newest", Limit: 1, Cursor: *page.NextCursor})
	if err != nil || len(page2.Items) != 1 || page2.Items[0].ProductionID != first {
		t.Fatalf("second page=%+v err=%v", page2, err)
	}
	if page2.Items[0].AccompanimentMode != "synth" {
		t.Fatal("latest mode was not selected")
	}
	if page2.Items[0].DurationMS != latestFirst.DurationMS || page2.Items[0].DurationMS == 999999 {
		t.Fatalf("duration must come from latest package: item=%+v package=%d", page2.Items[0], latestFirst.DurationMS)
	}
	if page.TraversalID == "" || page2.TraversalID != page.TraversalID || page2.NextCursor == nil {
		t.Fatalf("traversal was not preserved: first=%q second=%q", page.TraversalID, page2.TraversalID)
	}
	fingerprint := filterFingerprint(ListFilter{Sort: "newest"})
	firstCursor, err := DecodeKeyset(*page.NextCursor, "newest", fingerprint, 1)
	if err != nil {
		t.Fatal(err)
	}
	secondCursor, err := DecodeKeyset(*page2.NextCursor, "newest", fingerprint, 1)
	if err != nil || firstCursor.TraversalID == "" || secondCursor.TraversalID != firstCursor.TraversalID {
		t.Fatalf("cursor traversals=%q %q err=%v", firstCursor.TraversalID, secondCursor.TraversalID, err)
	}

	escaped, err := repo.List(ctx, f.userID, ListFilter{Query: `100%_\`, Sort: "title", Limit: 24})
	if err != nil {
		t.Fatal(err)
	}
	if len(escaped.Items) != 1 || escaped.Items[0].Title != `100%_\ Special` {
		t.Fatalf("escaped search=%+v", escaped.Items)
	}

	for _, bad := range []string{"title", "artist"} {
		cursor := *page.NextCursor
		if _, err := repo.List(ctx, f.userID, ListFilter{Sort: bad, Cursor: cursor, Limit: 1}); !errors.Is(err, ErrInvalidCursor) {
			t.Fatalf("cursor crossed sort %s: %v", bad, err)
		}
	}
}

func TestCatalogFiltersCaseInsensitiveSearchAndFavorites(t *testing.T) {
	t.Parallel()
	f := newCatalogFixture(t)
	repo := NewRepository(f.pool)
	ctx := context.Background()
	ru := f.production("editing", "Небо", "ru", strptr("demucs_no_vocals"))
	en := f.production("other", "Northern Wind", "en", strptr("synth"))
	third := f.production("third", "Another Song", "en", strptr("synth"))
	for productionID, artist := range map[string]string{ru: "Артист Заря", en: "Northern Lights"} {
		if _, err := f.pool.Exec(ctx, `UPDATE productions SET artist=$2 WHERE id=$1::uuid`, productionID, artist); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct {
		name   string
		filter ListFilter
		want   []string
	}{
		{name: "Russian language", filter: ListFilter{Language: "ru"}, want: []string{ru}},
		{name: "English language", filter: ListFilter{Language: "en"}, want: []string{en, third}},
		{name: "separated mode", filter: ListFilter{AccompanimentMode: "demucs_no_vocals"}, want: []string{ru}},
		{name: "synth mode", filter: ListFilter{AccompanimentMode: "synth", Query: "wind"}, want: []string{en}},
		{name: "Russian title", filter: ListFilter{Query: "нЕБо"}, want: []string{ru}},
		{name: "English title", filter: ListFilter{Query: "nOrThErN wInD"}, want: []string{en}},
		{name: "Russian artist", filter: ListFilter{Query: "ЗАРЯ"}, want: []string{ru}},
		{name: "English artist", filter: ListFilter{Query: "lIgHtS"}, want: []string{en}},
		{name: "trim and normalize", filter: ListFilter{Query: "  НЕБО  ", Language: " RU "}, want: []string{ru}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := repo.List(ctx, f.userID, tc.filter)
			if err != nil {
				t.Fatal(err)
			}
			gotIDs := productionIDs(got.Items)
			wantIDs := append([]string(nil), tc.want...)
			sort.Strings(gotIDs)
			sort.Strings(wantIDs)
			if !reflect.DeepEqual(gotIDs, wantIDs) {
				t.Fatalf("production IDs=%v want=%v", gotIDs, wantIDs)
			}
		})
	}
	if _, err := f.pool.Exec(ctx, `INSERT INTO favorites(user_id,production_id) VALUES($1::uuid,$2::uuid)`, f.userID, ru); err != nil {
		t.Fatal(err)
	}
	got, err := repo.List(ctx, f.userID, ListFilter{Language: "ru"})
	if err != nil || len(got.Items) != 1 || !got.Items[0].IsFavorite {
		t.Fatalf("favorite projection=%+v err=%v", got.Items, err)
	}
	var otherUser string
	if err := f.pool.QueryRow(ctx, `INSERT INTO users(email,password_hash,role)
		VALUES($1,'fixture','participant') RETURNING id::text`, "catalog-participant-"+randHex(6)+"@example.com").Scan(&otherUser); err != nil {
		t.Fatal(err)
	}
	got, err = repo.List(ctx, otherUser, ListFilter{Language: "ru"})
	if err != nil || len(got.Items) != 1 || got.Items[0].IsFavorite {
		t.Fatalf("favorite leaked across users=%+v err=%v", got.Items, err)
	}
}

func TestCatalogTitleAndArtistCursorTieBreakers(t *testing.T) {
	t.Parallel()
	f := newCatalogFixture(t)
	repo := NewRepository(f.pool)
	artists := []string{"Same", "Alpha", "Same", "Same"}
	titles := []string{"beta", "Alpha", "alpha", "Alpha"}
	ids := make([]string, len(titles))
	for i := range titles {
		ids[i] = f.production(fmt.Sprintf("sort-%d", i), titles[i], "en", strptr("synth"))
	}
	f.setArtists(ids, artists)
	for _, sortName := range []string{"title", "artist"} {
		want := append([]string(nil), ids...)
		sort.Slice(want, func(i, j int) bool {
			var left, right string
			if sortName == "title" {
				left, right = strings.ToLower(titles[indexOf(ids, want[i])]), strings.ToLower(titles[indexOf(ids, want[j])])
			} else {
				li, ri := indexOf(ids, want[i]), indexOf(ids, want[j])
				left = strings.ToLower(artists[li]) + "\x00" + strings.ToLower(titles[li])
				right = strings.ToLower(artists[ri]) + "\x00" + strings.ToLower(titles[ri])
			}
			if left == right {
				return want[i] < want[j]
			}
			return left < right
		})
		got := collectCatalog(t, repo, f.userID, ListFilter{Sort: sortName, Limit: 1})
		if gotIDs := productionIDs(got); !reflect.DeepEqual(gotIDs, want) {
			t.Fatalf("%s order=%v want=%v", sortName, gotIDs, want)
		}
	}
}

func TestCatalogNewestCursorProductionIDTieBreaker(t *testing.T) {
	t.Parallel()
	f := newCatalogFixture(t)
	repo := NewRepository(f.pool)
	first := f.production("first", "First", "en", strptr("synth"))
	second := f.production("second", "Second", "en", strptr("synth"))
	third := f.production("third", "Third", "en", strptr("synth"))
	want := []string{first, second, third}
	sort.Slice(want, func(i, j int) bool { return want[i] > want[j] })
	got := collectCatalog(t, repo, f.userID, ListFilter{Sort: "newest", Limit: 1})
	if gotIDs := productionIDs(got); !reflect.DeepEqual(gotIDs, want) {
		t.Fatalf("newest tie order=%v want=%v", gotIDs, want)
	}
}

func TestCatalogLatestPackageIDBreaksPublicationTie(t *testing.T) {
	t.Parallel()
	f := newCatalogFixture(t)
	repo := NewRepository(f.pool)
	productionID := f.production("editing", "Tied", "en", strptr("synth"))
	first := f.republish(productionID, "synth", time.Unix(400, 123456789))
	second := f.republish(productionID, "demucs_no_vocals", time.Unix(400, 123456789))
	want := first
	if second.ID > first.ID {
		want = second
	}
	got, err := repo.List(context.Background(), f.userID, ListFilter{})
	if err != nil || len(got.Items) != 1 {
		t.Fatalf("items=%+v err=%v", got.Items, err)
	}
	item := got.Items[0]
	if item.AccompanimentMode != want.AccompanimentMode || item.DurationMS != want.DurationMS || !item.PublishedAt.Equal(want.CreatedAt) {
		t.Fatalf("latest item=%+v want package=%+v", item, want)
	}
}

func TestCatalogCursorRejectsMalformedAndFingerprintChanges(t *testing.T) {
	t.Parallel()
	f := newCatalogFixture(t)
	repo := NewRepository(f.pool)
	f.production("first", "First", "en", strptr("synth"))
	f.production("second", "Second", "en", strptr("synth"))
	first, err := repo.List(context.Background(), f.userID, ListFilter{Sort: "newest", Limit: 1})
	if err != nil || first.NextCursor == nil {
		t.Fatalf("first=%+v err=%v", first, err)
	}
	cursor := *first.NextCursor
	cases := []ListFilter{
		{Sort: "newest", Limit: 1, Cursor: "not-base64!"},
		{Sort: "newest", Limit: 1, Cursor: cursor, Query: "changed"},
		{Sort: "newest", Limit: 1, Cursor: cursor, Language: "ru"},
		{Sort: "newest", Limit: 1, Cursor: cursor, AccompanimentMode: "demucs_no_vocals"},
		{Sort: "title", Limit: 1, Cursor: cursor},
		{Sort: "artist", Limit: 1, Cursor: cursor},
	}
	for _, filter := range cases {
		if _, err := repo.List(context.Background(), f.userID, filter); !errors.Is(err, ErrInvalidCursor) {
			t.Fatalf("filter=%+v err=%v", filter, err)
		}
	}
}

func TestCatalogRepublishBetweenCursorPagesDoesNotDuplicateOrSkipOldItems(t *testing.T) {
	t.Parallel()
	f := newCatalogFixture(t)
	repo := NewRepository(f.pool)
	ctx := context.Background()
	first := f.production("first", "First", "en", strptr("synth"))
	second := f.production("second", "Second", "en", strptr("synth"))
	f.republish(first, "synth", time.Unix(300, 0))
	latestSecond := f.republish(second, "synth", time.Unix(200, 0))

	page, err := repo.List(ctx, f.userID, ListFilter{Sort: "newest", Limit: 1})
	if err != nil || len(page.Items) != 1 || page.Items[0].ProductionID != first || page.NextCursor == nil {
		t.Fatalf("first page=%+v err=%v", page, err)
	}
	got := []string{first}
	postSnapshot := time.Now().Add(time.Hour)
	// Republish both sides of the cursor and create a new production after the
	// first statement's snapshot. The old second version must remain visible.
	f.republish(first, "demucs_no_vocals", postSnapshot)
	f.republish(second, "demucs_no_vocals", postSnapshot)
	third := f.production("third", "Third", "en", nil)
	f.republish(third, "synth", postSnapshot)
	cursor := *page.NextCursor
	var secondItem Item
	for {
		page, err = repo.List(ctx, f.userID, ListFilter{Sort: "newest", Limit: 1, Cursor: cursor})
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range page.Items {
			got = append(got, item.ProductionID)
			if item.ProductionID == second {
				secondItem = item
			}
		}
		if page.NextCursor == nil {
			break
		}
		cursor = *page.NextCursor
	}
	want := []string{first, second}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("republish pagination got=%v want=%v", got, want)
	}
	if secondItem.AccompanimentMode != latestSecond.AccompanimentMode ||
		secondItem.DurationMS != latestSecond.DurationMS || !secondItem.PublishedAt.Equal(latestSecond.CreatedAt) {
		t.Fatalf("below-cursor item did not use snapshot package: item=%+v want=%+v", secondItem, latestSecond)
	}
}

func TestCatalogSnapshotKeepsTitleAndArtistContent(t *testing.T) {
	t.Parallel()
	f := newCatalogFixture(t)
	repo := NewRepository(f.pool)
	ctx := context.Background()
	titles := []string{"Alpha", "Beta", "Charlie"}
	artists := []string{"Artist A", "Artist B", "Artist C"}
	ids := make([]string, len(titles))
	for i := range titles {
		ids[i] = f.production(fmt.Sprintf("snapshot-%d", i), titles[i], "en", strptr("synth"))
	}
	f.setArtists(ids, artists)
	for _, sortName := range []string{"title", "artist"} {
		before, err := repo.ListByProductions(ctx, f.userID, []string{ids[2]})
		if err != nil || len(before) != 1 {
			t.Fatalf("before %s=%+v err=%v", sortName, before, err)
		}
		wantLatest := before[ids[2]]
		page, err := repo.List(ctx, f.userID, ListFilter{Sort: sortName, Limit: 1})
		if err != nil || len(page.Items) != 1 || page.Items[0].ProductionID != ids[0] || page.NextCursor == nil {
			t.Fatalf("first %s page=%+v err=%v", sortName, page, err)
		}
		// The last item is below either keyset cursor. Its post-traversal
		// publication must not change content observed by this traversal.
		mode := "demucs_no_vocals"
		if wantLatest.AccompanimentMode == mode {
			mode = "synth"
		}
		f.republish(ids[2], mode, time.Now().Add(time.Hour))
		got := append([]Item(nil), page.Items...)
		cursor := *page.NextCursor
		for {
			page, err = repo.List(ctx, f.userID, ListFilter{Sort: sortName, Limit: 1, Cursor: cursor})
			if err != nil {
				t.Fatal(err)
			}
			got = append(got, page.Items...)
			if page.NextCursor == nil {
				break
			}
			cursor = *page.NextCursor
		}
		if gotIDs := productionIDs(got); !reflect.DeepEqual(gotIDs, ids) {
			t.Fatalf("%s IDs=%v want=%v", sortName, gotIDs, ids)
		}
		last := got[len(got)-1]
		if last.AccompanimentMode != wantLatest.AccompanimentMode || last.DurationMS != wantLatest.DurationMS ||
			!last.PublishedAt.Equal(wantLatest.PublishedAt) {
			t.Fatalf("%s returned post-traversal content: item=%+v want=%+v", sortName, last, wantLatest)
		}
	}
}

func TestCatalogLateCommitKeepsTraversalItems(t *testing.T) {
	t.Parallel()
	f := newCatalogFixture(t)
	repo := NewRepository(f.pool)
	ctx := context.Background()
	first := f.production("first", "First", "en", strptr("synth"))
	second := f.production("second", "Second", "en", strptr("synth"))
	f.republish(first, "synth", time.Unix(300, 0))
	latestSecond := f.republish(second, "synth", time.Unix(200, 0))

	// This separate transaction commits only after page 1. Its package sorts
	// above the cursor, reproducing the late-commit MVCC visibility race.
	tx, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	manifest := `{"files":[],"fixture_version":3}`
	assetID, packageID := testUUID(), testUUID()
	if _, err := tx.Exec(ctx, `INSERT INTO assets(id,production_id,revision_id,kind,storage_key,mime,size_bytes,sha256,created_at)
		VALUES($1::uuid,$2::uuid,$3::uuid,'manifest',$4,'application/json',$5,$6,$7);
		INSERT INTO packages(id,production_id,revision_id,version,render_config_hash,manifest_asset_id,created_by,created_at,
			soundfont_id,duration_ms,manifest,accompaniment_mode)
		VALUES($8::uuid,$2::uuid,$3::uuid,3,$9,$1::uuid,$10::uuid,$7,NULL,63000,$11::jsonb,'demucs_no_vocals')`,
		assetID, second, f.revisions[second], fmt.Sprintf("packages/%s/%s/manifest.json", second, randHex(16)),
		len(manifest), randHex(32), time.Unix(400, 0), packageID, randHex(32), f.userID, manifest); err != nil {
		t.Fatal(err)
	}
	page, err := repo.List(ctx, f.userID, ListFilter{Sort: "newest", Limit: 1})
	if err != nil || len(page.Items) != 1 || page.Items[0].ProductionID != first || page.NextCursor == nil {
		t.Fatalf("first page=%+v err=%v", page, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	page2, err := repo.List(ctx, f.userID, ListFilter{Sort: "newest", Limit: 1, Cursor: *page.NextCursor})
	if err != nil || len(page2.Items) != 1 || page2.Items[0].ProductionID != second {
		t.Fatalf("late commit changed traversal membership: page=%+v err=%v", page2, err)
	}
	if page2.Items[0].AccompanimentMode != latestSecond.AccompanimentMode ||
		page2.Items[0].DurationMS != latestSecond.DurationMS || !page2.Items[0].PublishedAt.Equal(latestSecond.CreatedAt) {
		t.Fatalf("late commit changed persisted item: item=%+v want=%+v", page2.Items[0], latestSecond)
	}
}

func TestCatalogTraversalExpiryAndCleanup(t *testing.T) {
	t.Parallel()
	f := newCatalogFixture(t)
	repo := NewRepository(f.pool)
	ctx := context.Background()
	first := f.production("first", "First", "en", strptr("synth"))
	f.production("second", "Second", "en", strptr("synth"))
	page, err := repo.List(ctx, f.userID, ListFilter{Sort: "newest", Limit: 1})
	if err != nil || page.TraversalID == "" || page.NextCursor == nil {
		t.Fatalf("first page=%+v err=%v", page, err)
	}
	if _, err := repo.List(ctx, testUUID(), ListFilter{Sort: "newest", Limit: 1, Cursor: *page.NextCursor}); !errors.Is(err, ErrInvalidCursor) {
		t.Fatalf("actor mismatch err=%v", err)
	}
	cursor, err := DecodeKeyset(*page.NextCursor, "newest", filterFingerprint(ListFilter{Sort: "newest"}), 1)
	if err != nil {
		t.Fatal(err)
	}
	missing := cursor
	missing.TraversalID = testUUID()
	missingRaw, err := EncodeKeyset(missing)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.List(ctx, f.userID, ListFilter{Sort: "newest", Limit: 1, Cursor: missingRaw}); !errors.Is(err, ErrInvalidCursor) {
		t.Fatalf("missing traversal err=%v", err)
	}
	if _, err := f.pool.Exec(ctx, `INSERT INTO favorites(user_id,production_id) VALUES($1::uuid,$2::uuid);
		INSERT INTO history(user_id,production_id,last_opened_at) VALUES($1::uuid,$2::uuid,now())`, f.userID, first); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `UPDATE catalog_traversals SET expires_at=now()-interval '1 minute' WHERE id=$1::uuid`, page.TraversalID); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.List(ctx, f.userID, ListFilter{Sort: "newest", Limit: 1, Cursor: *page.NextCursor}); !errors.Is(err, ErrInvalidCursor) {
		t.Fatalf("expired traversal err=%v", err)
	}
	deleted, err := repo.SweepTraversals(ctx, time.Now())
	if err != nil || deleted != 1 {
		t.Fatalf("sweep deleted=%d err=%v", deleted, err)
	}
	for table, want := range map[string]int{"catalog_traversals": 0, "favorites": 1, "history": 1} {
		var got int
		if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM `+table).Scan(&got); err != nil || got != want {
			t.Fatalf("%s count=%d want=%d err=%v", table, got, want, err)
		}
	}
}

func TestCatalogDefaultAndMaximumLimits(t *testing.T) {
	t.Parallel()
	f := newCatalogFixture(t)
	repo := NewRepository(f.pool)
	for i := 0; i < 25; i++ {
		f.production(fmt.Sprintf("limit-%d", i), fmt.Sprintf("Song %02d", i), "en", strptr("synth"))
	}
	got, err := repo.List(context.Background(), f.userID, ListFilter{})
	if err != nil || len(got.Items) != 24 || got.NextCursor == nil {
		t.Fatalf("default limit items=%d cursor=%v err=%v", len(got.Items), got.NextCursor, err)
	}
	got, err = repo.List(context.Background(), f.userID, ListFilter{Limit: 100})
	if err != nil || len(got.Items) != 25 || got.NextCursor != nil {
		t.Fatalf("maximum limit items=%d cursor=%v err=%v", len(got.Items), got.NextCursor, err)
	}
	for _, limit := range []int{-1, 101} {
		if _, err := repo.List(context.Background(), f.userID, ListFilter{Limit: limit}); !errors.Is(err, ErrInvalidFilter) {
			t.Fatalf("limit=%d err=%v", limit, err)
		}
	}
}

func TestCatalogListByProductionsUsesLatestProjection(t *testing.T) {
	t.Parallel()
	f := newCatalogFixture(t)
	repo := NewRepository(f.pool)
	ctx := context.Background()
	first := f.production("first", "First", "en", strptr("synth"))
	second := f.production("second", "Second", "ru", strptr("demucs_no_vocals"))
	withoutPackage := f.production("empty", "Empty", "en", nil)
	latest := f.republish(first, "demucs_no_vocals", time.Unix(200, 0))
	if _, err := f.pool.Exec(ctx, `INSERT INTO favorites(user_id,production_id) VALUES($1::uuid,$2::uuid)`, f.userID, first); err != nil {
		t.Fatal(err)
	}
	got, err := repo.ListByProductions(ctx, f.userID, []string{first, second, withoutPackage})
	if err != nil || len(got) != 2 {
		t.Fatalf("items=%+v err=%v", got, err)
	}
	if got[first].DurationMS != latest.DurationMS || got[first].AccompanimentMode != latest.AccompanimentMode || !got[first].IsFavorite {
		t.Fatalf("latest/favorite item=%+v", got[first])
	}
	if got[second].Language != "ru" || got[second].IsFavorite {
		t.Fatalf("second item=%+v", got[second])
	}
	empty, err := repo.ListByProductions(ctx, f.userID, nil)
	if err != nil || len(empty) != 0 {
		t.Fatalf("empty items=%+v err=%v", empty, err)
	}
}

func collectCatalog(t *testing.T, repo *Repository, actorID string, filter ListFilter) []Item {
	t.Helper()
	var out []Item
	for pages := 0; pages < 100; pages++ {
		page, err := repo.List(context.Background(), actorID, filter)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, page.Items...)
		if page.NextCursor == nil {
			return out
		}
		filter.Cursor = *page.NextCursor
	}
	t.Fatal("pagination did not terminate")
	return nil
}

func productionIDs(items []Item) []string {
	out := make([]string, len(items))
	for i := range items {
		out[i] = items[i].ProductionID
	}
	return out
}

func indexOf(values []string, value string) int {
	for i := range values {
		if values[i] == value {
			return i
		}
	}
	return -1
}

func TestCatalogHidesUnpublishedProductions(t *testing.T) {
	t.Parallel()
	f := newCatalogFixture(t)
	repo := NewRepository(f.pool)
	ctx := context.Background()
	a := f.production("a", "Alpha", "en", strptr("synth"))
	b := f.production("b", "Bravo", "en", strptr("synth"))
	c := f.production("c", "Charlie", "en", strptr("synth"))
	unpublish := func(id string) {
		t.Helper()
		if _, err := f.pool.Exec(ctx, `UPDATE productions SET unpublished_at = now() WHERE id = $1::uuid`, id); err != nil {
			t.Fatal(err)
		}
	}

	// A traversal started before the unpublish must not serve it on later pages.
	page, err := repo.List(ctx, f.userID, ListFilter{Sort: "title", Limit: 1})
	if err != nil || len(page.Items) != 1 || page.Items[0].ProductionID != a || page.NextCursor == nil {
		t.Fatalf("first page=%+v err=%v", page, err)
	}
	unpublish(b)
	page2, err := repo.List(ctx, f.userID, ListFilter{Sort: "title", Limit: 1, Cursor: *page.NextCursor})
	if err != nil || len(page2.Items) != 1 || page2.Items[0].ProductionID != c {
		t.Fatalf("second page=%+v err=%v", page2, err)
	}

	if got := productionIDs(collectCatalog(t, repo, f.userID, ListFilter{Sort: "title", Limit: 10})); indexOf(got, b) >= 0 || len(got) != 2 {
		t.Fatalf("catalog=%v", got)
	}
	if _, err := repo.Player(ctx, b); !errors.Is(err, ErrNotFound) {
		t.Fatalf("player of unpublished: %v", err)
	}
	got, err := repo.ListByProductions(ctx, f.userID, []string{a, b})
	if err != nil || len(got) != 1 || got[a].ProductionID != a {
		t.Fatalf("library projection=%+v err=%v", got, err)
	}

	// Back in the catalog with its latest package.
	if _, err := f.pool.Exec(ctx, `UPDATE productions SET unpublished_at = NULL WHERE id = $1::uuid`, b); err != nil {
		t.Fatal(err)
	}
	if snap, err := repo.Player(ctx, b); err != nil || snap.ProductionID != b {
		t.Fatalf("player after republish: %+v %v", snap, err)
	}
}
