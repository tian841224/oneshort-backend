// Package page implements keyset pagination (docs/framework/05 §4).
//
// Flow: httpapi parses limit/cursor with Request → app passes them to store → store
// fetches limit+1 rows ordered by the keyset and calls Build → httpapi writes
// {"items": [...], "next_cursor": ...}. The cursor is opaque to clients.
package page

import (
	"encoding/base64"
	"encoding/json"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
)

// Limits shared by every list endpoint.
const (
	DefaultLimit = 20
	MaxLimit     = 100
)

// Request is a validated page request. After is nil for the first page.
type Request[K any] struct {
	Limit int
	After *K
}

// NewRequest validates limit (nil = default) and decodes the cursor into the keyset K.
func NewRequest[K any](limit *int, cursor *string) (Request[K], error) {
	r := Request[K]{Limit: DefaultLimit}
	if limit != nil {
		if *limit < 1 || *limit > MaxLimit {
			return r, apperr.ErrValidation.WithFields(apperr.FieldError{Field: "limit", Code: apperr.CodeRequestValidationFailed})
		}
		r.Limit = *limit
	}
	if cursor != nil && *cursor != "" {
		raw, err := base64.RawURLEncoding.DecodeString(*cursor)
		if err != nil {
			return r, invalidCursor(err)
		}
		var k K
		if err := json.Unmarshal(raw, &k); err != nil {
			return r, invalidCursor(err)
		}
		r.After = &k
	}
	return r, nil
}

func invalidCursor(err error) error {
	return apperr.ErrValidation.WithCause(err).WithFields(apperr.FieldError{Field: "cursor", Code: apperr.CodeRequestValidationFailed})
}

// Page is one page of results.
type Page[T any] struct {
	Items      []T
	NextCursor *string
}

// Build trims rows fetched with LIMIT req.Limit+1 and encodes the next cursor from the
// last returned item's keyset.
func Build[T, K any](rows []T, limit int, keyOf func(T) K) (Page[T], error) {
	if len(rows) <= limit {
		if rows == nil {
			rows = []T{}
		}
		return Page[T]{Items: rows}, nil
	}
	items := rows[:limit]
	raw, err := json.Marshal(keyOf(items[len(items)-1]))
	if err != nil {
		return Page[T]{}, err
	}
	c := base64.RawURLEncoding.EncodeToString(raw)
	return Page[T]{Items: items, NextCursor: &c}, nil
}
