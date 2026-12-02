// Package opt is the three-state value used by PATCH inputs: absent (leave unchanged),
// null (clear) or a value (set). app inputs and domain methods use Optional[T];
// httpapi converts generated nullable fields with httpx.OptionalFrom.
package opt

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
