package catalog

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// KeysetCursor is an opaque pagination position, not an authorization token.
// Kind is serialized as sort for compatibility with the catalog API.
type KeysetCursor struct {
	Kind         string   `json:"sort"`
	Values       []string `json:"values"`
	ProductionID string   `json:"production_id"`
	Fingerprint  string   `json:"fingerprint"`
	TraversalID  string   `json:"traversal_id"`
}

func EncodeKeyset(c KeysetCursor) (string, error) {
	payload, err := json.Marshal(c)
	if err != nil {
		return "", fmt.Errorf("encode catalog cursor: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(payload), nil
}

func DecodeKeyset(raw, kind, fingerprint string, valueCount int) (KeysetCursor, error) {
	invalid := func(cause error) (KeysetCursor, error) {
		return KeysetCursor{}, fmt.Errorf("%w: %v", ErrInvalidCursor, cause)
	}
	payload, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return invalid(err)
	}
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.DisallowUnknownFields()
	var cursor KeysetCursor
	if err := dec.Decode(&cursor); err != nil {
		return invalid(err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		if err == nil {
			return invalid(fmt.Errorf("trailing JSON value"))
		}
		return invalid(err)
	}
	if cursor.Kind != kind {
		return invalid(fmt.Errorf("sort mismatch"))
	}
	if cursor.Fingerprint != fingerprint {
		return invalid(fmt.Errorf("filter fingerprint mismatch"))
	}
	if len(cursor.Values) != valueCount {
		return invalid(fmt.Errorf("wrong sort value count"))
	}
	for _, value := range cursor.Values {
		if strings.ContainsRune(value, '\x00') {
			return invalid(fmt.Errorf("sort values must not contain NUL"))
		}
	}
	if !canonicalUUID(cursor.ProductionID) {
		return invalid(fmt.Errorf("invalid production ID"))
	}
	switch kind {
	case "newest", "title", "artist":
		if !canonicalUUID(cursor.TraversalID) {
			return invalid(fmt.Errorf("invalid traversal ID"))
		}
	default:
		// Actor-scoped library keysets do not use catalog MVCC traversals.
		if cursor.TraversalID != "" && !canonicalUUID(cursor.TraversalID) {
			return invalid(fmt.Errorf("invalid traversal ID"))
		}
	}
	switch kind {
	case "newest", "favorites", "history":
		if len(cursor.Values) != 1 {
			return invalid(fmt.Errorf("%s cursor requires one timestamp", kind))
		}
		parsed, err := time.Parse(time.RFC3339Nano, cursor.Values[0])
		if err != nil {
			return invalid(fmt.Errorf("invalid timestamp: %v", err))
		}
		// PostgreSQL timestamptz has no year zero and ends at year 9999.
		// Check both the written and UTC-normalized years around offsets.
		if parsed.Year() < 1 || parsed.Year() > 9999 || parsed.UTC().Year() < 1 || parsed.UTC().Year() > 9999 {
			return invalid(fmt.Errorf("timestamp year must be between 1 and 9999"))
		}
	}
	return cursor, nil
}

var uuidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

func canonicalUUID(value string) bool { return uuidPattern.MatchString(value) }

func filterFingerprint(filter ListFilter) string {
	hash := sha256.New()
	for _, value := range []string{filter.Query, filter.Language, filter.AccompanimentMode, filter.Sort} {
		_, _ = hash.Write([]byte(strconv.Itoa(len(value))))
		_, _ = hash.Write([]byte{':'})
		_, _ = hash.Write([]byte(value))
		_, _ = hash.Write([]byte{0})
	}
	return hex.EncodeToString(hash.Sum(nil))
}
