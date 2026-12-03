// Package opt 提供 PATCH（部分更新）請求用的「三態值」Optional[T]。
//
// 用途：PATCH 時要分辨三種情況：沒傳這個欄位（不變）、傳 null（清空）、傳了值（設定新值）。
// 一般 Go 型別分不出「沒傳」和「傳 null」，所以用 Optional[T]。
// httpapi 的 request struct、app 的輸入與 domain 方法都用它；它能自己從 JSON 解析。
package opt

import (
	"bytes"
	"encoding/json"
)

// Optional 的零值就是「沒傳」。
type Optional[T any] struct {
	set  bool
	null bool
	v    T
}

// Absent 表示沒傳，欄位保持不變。
func Absent[T any]() Optional[T] { return Optional[T]{} }

// Null 表示傳了 null，要清空欄位。
func Null[T any]() Optional[T] { return Optional[T]{set: true, null: true} }

// Of 表示要把欄位設成 v。
func Of[T any](v T) Optional[T] { return Optional[T]{set: true, v: v} }

// IsSet 回報前端有沒有傳這個欄位（null 或值都算有傳）。
func (o Optional[T]) IsSet() bool { return o.set }

// IsNull 回報是否明確傳了 null。
func (o Optional[T]) IsNull() bool { return o.set && o.null }

// Value 在有傳值時回傳該值與 true。
func (o Optional[T]) Value() (T, bool) {
	if o.set && !o.null {
		return o.v, true
	}
	var zero T
	return zero, false
}

// Apply 依目前值算出可為空欄位的新值：沒傳回傳原值、null 回傳 nil、有值回傳新值。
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

// UnmarshalJSON 只有在 JSON 裡有這個欄位時才會被呼叫：null 代表清空，其他值代表設定。
// JSON 沒有這個欄位時保持零值（沒傳）。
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
