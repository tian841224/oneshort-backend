package httpx

import (
	"github.com/oapi-codegen/nullable"

	"github.com/tian841224/oneshort-backend/internal/kernel/opt"
)

// OptionalFrom converts a generated nullable request field into opt.Optional
// (absent / null / value) for app inputs.
func OptionalFrom[T any](n nullable.Nullable[T]) opt.Optional[T] {
	switch {
	case !n.IsSpecified():
		return opt.Absent[T]()
	case n.IsNull():
		return opt.Null[T]()
	default:
		v, _ := n.Get()
		return opt.Of(v)
	}
}

// NullableFrom converts a pointer into a generated nullable response field
// (nil becomes an explicit JSON null).
func NullableFrom[T any](p *T) nullable.Nullable[T] {
	if p == nil {
		return nullable.NewNullNullable[T]()
	}
	return nullable.NewNullableWithValue(*p)
}
