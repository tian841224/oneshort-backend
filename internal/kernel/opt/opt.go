// Package opt is the three-state value used by PATCH inputs: absent (leave unchanged),
// null (clear) or a value (set). httpapi request structs, app inputs and domain methods
// all use Optional[T]; it decodes itself from JSON.
package opt

import (
	"bytes"
	"encoding/json"
)

// Optional is absent by default.
type Optional[T any] struct {
	set  bool
	null bool
	v    T
}

// Absent leaves the field unchanged.
func Absent[T any]() Optional[T] { return Optional[T]{} }

// Null clears the field.
func Null[T any]() Optional[T] { return Optional[T]{set: true, null: true} }

// Of sets the field to v.
func Of[T any](v T) Optional[T] { return Optional[T]{set: true, v: v} }

// IsSet reports whether the client sent the field (null or value).
func (o Optional[T]) IsSet() bool { return o.set }

// IsNull reports an explicit null.
func (o Optional[T]) IsNull() bool { return o.set && o.null }

// Value returns the value when one was sent.
func (o Optional[T]) Value() (T, bool) {
	if o.set && !o.null {
		return o.v, true
	}
	var zero T
	return zero, false
}

// Apply returns the new value for a nullable field given its current value.
func (o Optional[T]) Apply(current *T) *T {
	switch {
	case !o.set:
		return current
	case o.null:
		return nil
	default:
		v := o.v
		return &v
	}
}

// UnmarshalJSON is only called when the field is present: null clears, anything else
// sets. A missing field keeps the zero value (absent).
func (o *Optional[T]) UnmarshalJSON(data []byte) error {
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		*o = Null[T]()
		return nil
	}
	var v T
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	*o = Of(v)
	return nil
}
