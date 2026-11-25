package revisions

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math/big"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"karaoke/internal/auth"
	"karaoke/internal/contracts"
)

// Validator checks and canonicalizes revision documents;
// *contracts.Validator implements it.
type Validator interface {
	ValidateRevision(score, lyrics, visualizer json.RawMessage) (contracts.Documents, error)
}

type Options struct {
	// Validator defaults to contracts.Default().
	Validator Validator
}

type Service struct {
	repo *Repository
	v    Validator
}

var _ API = (*Service)(nil)

func NewService(repo *Repository, opts Options) *Service {
	if opts.Validator == nil {
		opts.Validator = contracts.Default()
	}
	return &Service{repo: repo, v: opts.Validator}
}

var uuidRe = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

func isStaff(u auth.User) bool { return u.Role == auth.RoleAdmin || u.Role == auth.RoleEditor }

func canAccess(actor auth.User, owner string) bool {
	return actor.Role == auth.RoleAdmin || owner == actor.ID
}

// authorize resolves a revision the actor may see. Unknown, malformed and
// foreign IDs are all ErrNotFound.
func (s *Service) authorize(ctx context.Context, actor auth.User, id string) (productionID string, err error) {
	if !isStaff(actor) {
		return "", ErrForbidden
	}
	if !uuidRe.MatchString(id) {
		return "", ErrNotFound
	}
	productionID, owner, err := s.repo.owner(ctx, strings.ToLower(id))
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

// Authorize is the read-only preflight of POST /v1/revisions/{id}/children:
// it resolves the revision and its production's ownership exactly like every
// other route (non-staff ErrForbidden; foreign, unknown and malformed IDs
// ErrNotFound) so the handler can answer 404 before reading the body.
// CreateChild authorizes again and re-checks ownership in its transaction.
func (s *Service) Authorize(ctx context.Context, actor auth.User, id string) error {
	_, err := s.authorize(ctx, actor, id)
	return err
}

// List returns a production's revisions (metadata only), oldest first.
func (s *Service) List(ctx context.Context, actor auth.User, productionID string) ([]Revision, error) {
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
	return s.repo.list(ctx, productionID)
}

// Get returns one revision with its documents.
func (s *Service) Get(ctx context.Context, actor auth.User, id string) (Revision, error) {
	if _, err := s.authorize(ctx, actor, id); err != nil {
		return Revision{}, err
	}
	rev, _, err := s.repo.get(ctx, strings.ToLower(id))
	if errors.Is(err, errNoRows) {
		return Revision{}, ErrNotFound
	}
	return rev, err
}

func requestField(path, msg string) contracts.FieldError {
	return contracts.FieldError{Document: "request", Path: path, Message: msg}
}

// checkSummary allows at most MaxChangeSummary characters of UTF-8 text
// without control characters other than newline and tab (NUL included).
func checkSummary(v string) string {
	if !utf8.ValidString(v) || utf8.RuneCountInString(v) > MaxChangeSummary {
		return "change_summary must be at most 1000 characters"
	}
	for _, r := range v {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return "change_summary must not contain control characters"
		}
	}
	return ""
}

// CreateChild saves an edit as a new immutable child of parentID, which must
// be the production's current revision at version in.BaseVersion. The author
// is the acting user. All documents are fully validated (JSON Schema,
// semantics, no NUL text) before the transaction; see Repository.createChild
// for the locking and status rules.
func (s *Service) CreateChild(ctx context.Context, actor auth.User, parentID string, in ChildInput) (Revision, error) {
	if _, err := s.authorize(ctx, actor, parentID); err != nil {
		return Revision{}, err
	}
	var fields []contracts.FieldError
	if in.BaseVersion == nil {
		fields = append(fields, requestField("$.base_version", "base_version is required"))
	}
	if msg := checkSummary(in.ChangeSummary); msg != "" {
		fields = append(fields, requestField("$.change_summary", msg))
	}
	docs, err := s.v.ValidateRevision(nonNil(in.Score), nonNil(in.Lyrics), nonNil(in.Visualizer))
	var ve *contracts.ValidationError
	switch {
	case errors.As(err, &ve):
		fields = append(fields, ve.Fields...)
	case err != nil:
		return Revision{}, err
	}
	if len(fields) > 0 {
		return Revision{}, &Error{Kind: KindInvalid, Code: "validation_failed", Message: "The revision is invalid", Fields: fields}
	}
	rev, err := s.repo.createChild(ctx, strings.ToLower(parentID), *in.BaseVersion, docs, in.ChangeSummary, actor)
	if errors.Is(err, errNoRows) {
		return Revision{}, ErrNotFound
	}
	return rev, err
}

// nonNil keeps a missing document distinct from "skip": the validator then
// reports it as not being a JSON object at "$".
func nonNil(raw json.RawMessage) json.RawMessage {
	if raw == nil {
		return json.RawMessage{}
	}
	return raw
}

// Diff compares revision id with against (both of the same production).
func (s *Service) Diff(ctx context.Context, actor auth.User, id, against string) (Diff, error) {
	productionID, err := s.authorize(ctx, actor, id)
	if err != nil {
		return Diff{}, err
	}
	if against == "" {
		return Diff{}, &Error{Kind: KindInvalid, Code: "validation_failed", Message: "against is required",
			Fields: []contracts.FieldError{requestField("$.against", "against is required")}}
	}
	otherProduction, err := s.authorize(ctx, actor, against)
	if err != nil {
		return Diff{}, err
	}
	if otherProduction != productionID {
		return Diff{}, ErrNotFound
	}
	newer, _, err := s.repo.get(ctx, strings.ToLower(id))
	if err != nil {
		return Diff{}, err
	}
	older, _, err := s.repo.get(ctx, strings.ToLower(against))
	if err != nil {
		return Diff{}, err
	}
	d, err := compare(older, newer)
	if err != nil {
		return Diff{}, err
	}
	d.RevisionID, d.AgainstID = newer.ID, older.ID
	return d, nil
}

// ---- comparison ----

func decode(raw json.RawMessage) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		return nil, err
	}
	return m, nil
}

// equal compares JSON values, numbers by exact value (1 == 1.0).
func equal(a, b any) bool {
	switch x := a.(type) {
	case json.Number:
		y, ok := b.(json.Number)
		if !ok {
			return false
		}
		rx, okx := new(big.Rat).SetString(x.String())
		ry, oky := new(big.Rat).SetString(y.String())
		return okx && oky && rx.Cmp(ry) == 0
	case map[string]any:
		y, ok := b.(map[string]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for k, v := range x {
			w, ok := y[k]
			if !ok || !equal(v, w) {
				return false
			}
		}
		return true
	case []any:
		y, ok := b.([]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for i := range x {
			if !equal(x[i], y[i]) {
				return false
			}
		}
		return true
	default:
		return a == b
	}
}

// changedFields lists the members in names (or, when names is nil, all
// members of either object, sorted) whose values differ.
func changedFields(a, b map[string]any, names []string) []string {
	if names == nil {
		seen := map[string]bool{}
		for k := range a {
			seen[k] = true
		}
		for k := range b {
			seen[k] = true
		}
		for k := range seen {
			names = append(names, k)
		}
		sort.Strings(names)
	}
	out := []string{}
	for _, k := range names {
		av, aok := a[k]
		bv, bok := b[k]
		if aok != bok || !equal(av, bv) {
			out = append(out, k)
		}
	}
	return out
}

func list(v any) []any { l, _ := v.([]any); return l }
func object(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}
func idOf(m map[string]any) string { s, _ := m["id"].(string); return s }

var (
	scoreFields  = []string{"schema_version", "duration_ms", "ppq", "tempos"}
	trackFields  = []string{"name", "kind", "channel", "program", "volume", "pan", "muted"}
	noteFields   = []string{"track_id", "pitch", "start_ms", "duration_ms", "velocity"}
	lyricsFields = []string{"schema_version", "duration_ms", "language"}
	lineFields   = []string{"text", "start_ms", "end_ms", "confidence"}
)

func emptyEntity() EntityDiff {
	return EntityDiff{Added: []Change{}, Removed: []Change{}, Changed: []Change{}}
}

type keyed struct {
	id    string
	track string
	value map[string]any
}

// diffEntities matches items by UUID; order within the arrays is ignored.
func diffEntities(older, newer []keyed, fields []string, extra func(o, n keyed, c *Change)) EntityDiff {
	d := emptyEntity()
	old := map[string]keyed{}
	for _, o := range older {
		old[o.id] = o
	}
	seen := map[string]bool{}
	for _, n := range newer {
		seen[n.id] = true
		o, ok := old[n.id]
		if !ok {
			d.Added = append(d.Added, Change{ID: n.id, TrackID: n.track})
			continue
		}
		c := Change{ID: n.id, TrackID: n.track, Fields: changedFields(o.value, n.value, fields)}
		if extra != nil {
			extra(o, n, &c)
		}
		if len(c.Fields) > 0 {
			d.Changed = append(d.Changed, c)
		}
	}
	for _, o := range older {
		if !seen[o.id] {
			d.Removed = append(d.Removed, Change{ID: o.id, TrackID: o.track})
		}
	}
	return d
}

func scoreEntities(score map[string]any) (tracks, notes []keyed) {
	for _, tv := range list(score["tracks"]) {
		t := object(tv)
		tid := idOf(t)
		tracks = append(tracks, keyed{id: tid, value: t})
		for _, nv := range list(t["notes"]) {
			n := object(nv)
			withTrack := map[string]any{"track_id": tid}
			for k, v := range n {
				withTrack[k] = v
			}
			notes = append(notes, keyed{id: idOf(n), track: tid, value: withTrack})
		}
	}
	return tracks, notes
}

func lineEntities(lyrics map[string]any) []keyed {
	var out []keyed
	for _, lv := range list(lyrics["lines"]) {
		l := object(lv)
		out = append(out, keyed{id: idOf(l), value: l})
	}
	return out
}

// compare computes newer relative to older. Tracks, notes and lyric lines are
// matched by UUID; words (which have no IDs) by position within a line.
func compare(older, newer Revision) (Diff, error) {
	var docs [6]map[string]any
	for i, raw := range []json.RawMessage{older.Score, newer.Score, older.Lyrics, newer.Lyrics, older.Visualizer, newer.Visualizer} {
		m, err := decode(raw)
		if err != nil {
			return Diff{}, err
		}
		docs[i] = m
	}
	os, ns, ol, nl, ov, nv := docs[0], docs[1], docs[2], docs[3], docs[4], docs[5]
	var d Diff
	d.Score.Fields = changedFields(os, ns, scoreFields)
	ot, on := scoreEntities(os)
	nt, nn := scoreEntities(ns)
	d.Score.Tracks = diffEntities(ot, nt, trackFields, nil)
	d.Score.Notes = diffEntities(on, nn, noteFields, nil)
	d.Lyrics.Fields = changedFields(ol, nl, lyricsFields)
	d.Lyrics.Lines = diffEntities(lineEntities(ol), lineEntities(nl), lineFields, func(o, n keyed, c *Change) {
		ow, nw := list(o.value["words"]), list(n.value["words"])
		for i := 0; i < len(ow) || i < len(nw); i++ {
			if i >= len(ow) || i >= len(nw) || !equal(ow[i], nw[i]) {
				c.Words = append(c.Words, i)
			}
		}
		if len(c.Words) > 0 {
			c.Fields = append(c.Fields, "words")
		}
	})
	d.Visualizer.Fields = changedFields(ov, nv, nil)
	return d, nil
}
