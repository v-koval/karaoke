package imagesearch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Endpoints are the API base URLs; production uses DefaultEndpoints.
type Endpoints struct{ MusicBrainz, CoverArt, Deezer, Openverse string }

var DefaultEndpoints = Endpoints{
	MusicBrainz: "https://musicbrainz.org",
	CoverArt:    "https://coverartarchive.org",
	Deezer:      "https://api.deezer.com",
	Openverse:   "https://api.openverse.org",
}

// found is a source result before its thumbnail is fetched and it is signed.
type found struct {
	source, thumbURL, fullURL, title, credit, license, landing string
	width, height                                              int
	dedupeKey                                                  string
}

const (
	minMBScore      = 80
	unknownCreator  = "неизвестный автор"
	openverseLicSet = "cc0,pdm,by,by-sa,by-nc,by-nc-sa"
)

var (
	errBadJSON      = errors.New("invalid response")
	mbidRe          = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	allowedFiletype = map[string]bool{"jpg": true, "jpeg": true, "png": true}
	allowedLic      = map[string]bool{"cc0": true, "pdm": true, "by": true, "by-sa": true, "by-nc": true, "by-nc-sa": true}
	luceneRepl      = func() *strings.Replacer {
		var pairs []string
		for _, c := range `\+-!(){}[]^"~*?:/&|` {
			pairs = append(pairs, string(c), `\`+string(c))
		}
		return strings.NewReplacer(pairs...)
	}()
)

// luceneQuote makes s one quoted Lucene phrase with special characters escaped.
func luceneQuote(s string) string { return `"` + luceneRepl.Replace(s) + `"` }

// deezerQuote quotes a Deezer advanced-search value; it has no escape syntax,
// so inner double quotes are dropped.
func deezerQuote(s string) string { return `"` + strings.ReplaceAll(s, `"`, "") + `"` }

// clean drops control and format characters, collapses whitespace, trims and
// truncates to max runes.
func clean(s string, max int) string {
	var b strings.Builder
	space := false
	for _, r := range s {
		switch {
		case unicode.IsSpace(r):
			space = b.Len() > 0
			continue
		case unicode.IsControl(r), unicode.Is(unicode.Cf, r), r == utf8.RuneError:
			continue
		}
		if space {
			b.WriteByte(' ')
			space = false
		}
		b.WriteRune(r)
	}
	out := b.String()
	if utf8.RuneCountInString(out) > max {
		out = strings.TrimSpace(string([]rune(out)[:max]))
	}
	return out
}

// httpsOnly returns raw when the fetcher would accept it (https, port 443, no
// userinfo), else "".
func httpsOnly(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || checkURL(u) != nil {
		return ""
	}
	return raw
}

func licenseLabel(license, version string) string {
	switch license {
	case "cc0":
		return "CC0"
	case "pdm":
		return "Public Domain"
	}
	return strings.TrimSpace("CC " + strings.ToUpper(license) + " " + version)
}

// getJSON fetches u and decodes it into v; errors never carry the URL or body.
func (s *Searcher) getJSON(ctx context.Context, u string, v any) error {
	body, _, err := s.fetch.Get(ctx, u, MaxJSONBytes)
	if err != nil {
		return err
	}
	if json.Unmarshal(body, v) != nil {
		return errBadJSON
	}
	return nil
}

// musicBrainz returns Cover Art Archive release groups of matching recordings.
func (s *Searcher) musicBrainz(ctx context.Context, title, artist string) ([]found, error) {
	q := "recording:" + luceneQuote(title)
	if artist != "" {
		q += " AND artist:" + luceneQuote(artist)
	}
	u := s.ep.MusicBrainz + "/ws/2/recording/?query=" + url.QueryEscape(q) + "&limit=10&fmt=json"
	var resp struct {
		Recordings []struct {
			Score    int `json:"score"`
			Releases []struct {
				Group struct {
					ID    string `json:"id"`
					Title string `json:"title"`
				} `json:"release-group"`
			} `json:"releases"`
		} `json:"recordings"`
	}
	for attempt := 1; ; attempt++ {
		if err := s.mbGate.wait(ctx); err != nil {
			return nil, err
		}
		err := s.getJSON(ctx, u, &resp)
		if err == nil {
			break
		}
		// A 503 means MusicBrainz is busy (often globally, Retry-After: 1);
		// the gate already spaces the next try by MBInterval.
		var se *StatusError
		if !errors.As(err, &se) || se.Code != http.StatusServiceUnavailable || attempt >= MBAttempts {
			return nil, err
		}
	}
	var out []found
	seen := map[string]bool{}
	for _, rec := range resp.Recordings {
		if rec.Score < minMBScore {
			continue
		}
		for _, rel := range rec.Releases {
			id := rel.Group.ID
			if !mbidRe.MatchString(id) || seen[id] {
				continue
			}
			seen[id] = true
			base := s.ep.CoverArt + "/release-group/" + id
			out = append(out, found{source: SourceCoverArtArchive, thumbURL: base + "/front-250",
				fullURL: base + "/front-1200", title: rel.Group.Title, width: 1200, height: 1200,
				landing: "https://musicbrainz.org/release-group/" + id, dedupeKey: "mb:" + id})
		}
	}
	return out, nil
}

// deezer returns albums of matching tracks, deduplicated by cover image.
func (s *Searcher) deezer(ctx context.Context, title, artist string) ([]found, error) {
	q := "track:" + deezerQuote(title)
	if artist != "" {
		q = "artist:" + deezerQuote(artist) + " " + q
	}
	var resp struct {
		// Deezer reports quota and other errors as HTTP 200 with an error object.
		Error json.RawMessage `json:"error"`
		Data  []struct {
			Album struct {
				ID          int64  `json:"id"`
				Title       string `json:"title"`
				CoverMedium string `json:"cover_medium"`
				CoverXL     string `json:"cover_xl"`
				MD5         string `json:"md5_image"`
			} `json:"album"`
		} `json:"data"`
	}
	if err := s.getJSON(ctx, s.ep.Deezer+"/search?q="+url.QueryEscape(q)+"&limit=10", &resp); err != nil {
		return nil, err
	}
	if e := bytes.TrimSpace(resp.Error); len(e) > 0 && string(e) != "null" {
		return nil, errBadJSON
	}
	var out []found
	seen := map[string]bool{}
	for _, d := range resp.Data {
		a := d.Album
		key := a.MD5
		if key == "" {
			key = a.CoverXL
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		landing := ""
		if a.ID > 0 {
			landing = "https://www.deezer.com/album/" + strconv.FormatInt(a.ID, 10)
		}
		out = append(out, found{source: SourceDeezer, thumbURL: a.CoverMedium, fullURL: a.CoverXL,
			title: a.Title, width: 1000, height: 1000, landing: landing, dedupeKey: "dz:" + key})
	}
	return out, nil
}

// openverse returns CC pictures found by title.
func (s *Searcher) openverse(ctx context.Context, title string) ([]found, error) {
	u := s.ep.Openverse + "/v1/images/?q=" + url.QueryEscape(title) + "&license=" + openverseLicSet +
		"&size=medium,large&mature=false&page_size=10"
	var resp struct {
		Results []struct {
			Title          string `json:"title"`
			URL            string `json:"url"`
			Thumbnail      string `json:"thumbnail"`
			Width          int    `json:"width"`
			Height         int    `json:"height"`
			Creator        string `json:"creator"`
			License        string `json:"license"`
			LicenseVersion string `json:"license_version"`
			Landing        string `json:"foreign_landing_url"`
			Filetype       string `json:"filetype"`
		} `json:"results"`
	}
	if err := s.getJSON(ctx, u, &resp); err != nil {
		return nil, err
	}
	var out []found
	for _, r := range resp.Results {
		ft := strings.ToLower(r.Filetype)
		if !allowedLic[r.License] || httpsOnly(r.URL) == "" || (ft != "" && !allowedFiletype[ft]) {
			continue
		}
		thumb, err := url.Parse(r.Thumbnail)
		if err != nil {
			continue
		}
		q := thumb.Query()
		q.Set("compressed", "true") // JPEG; without it the proxy often serves WebP
		thumb.RawQuery = q.Encode()
		label := " · " + licenseLabel(r.License, clean(r.LicenseVersion, 16))
		creator := clean(r.Creator, MaxTitleRunes-utf8.RuneCountInString(label))
		if creator == "" {
			creator = unknownCreator
		}
		out = append(out, found{source: SourceOpenverse, thumbURL: thumb.String(), fullURL: r.URL,
			title: r.Title, credit: creator + label,
			license: r.License, landing: r.Landing, width: max(r.Width, 0), height: max(r.Height, 0),
			dedupeKey: "ov:" + r.URL})
	}
	return out, nil
}
