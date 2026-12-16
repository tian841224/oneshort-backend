// Package page 提供共用的 keyset 分頁請求解析與結果組裝。
//
// 用途：HTTP handler 以 NewRequest 解析 query 參數 limit 與 cursor，
// 查詢層依 req.Limit + 1 筆資料查出後交由 Build 產生 items 與不透明 next_cursor。
package page

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
)

// 分頁上限常數。
const (
	DefaultLimit = 20
	MaxLimit     = 100
	maxCursorLen = 512
)

// Validator 讓游標鍵值結構能驗證解碼後的欄位是否完整合法。
type Validator interface {
	Valid() bool
}

// Request 是驗證後的 keyset 分頁查詢條件；After 為 nil 表示讀取第一頁。
type Request[K any] struct {
	Limit int
	After *K
}

// Page 是回傳給呼叫端的分頁結果；沒有下一頁時 NextCursor 為 nil。
type Page[T any] struct {
	Items      []T     `json:"items"`
	NextCursor *string `json:"next_cursor"`
}

// NewRequest 驗證 limit（nil 時採用 DefaultLimit）並解碼不透明 cursor 字串。
func NewRequest[K any](limit *int, cursor *string) (Request[K], error) {
	r := Request[K]{Limit: DefaultLimit}
	if limit != nil {
		if *limit < 1 || *limit > MaxLimit {
			return Request[K]{}, apperr.ErrValidation.WithFields(apperr.FieldError{
				Field:   "limit",
				Code:    apperr.CodeRequestValidationFailed,
				Message: "每頁筆數必須介於 1 到 100 之間",
			})
		}
		r.Limit = *limit
	}
	if cursor != nil && *cursor != "" {
		if len(*cursor) > maxCursorLen {
			return Request[K]{}, invalidCursor(errors.New("游標過長"))
		}
		raw, err := base64.RawURLEncoding.DecodeString(*cursor)
		if err != nil {
			return Request[K]{}, invalidCursor(err)
		}
		var k K
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&k); err != nil {
			return Request[K]{}, invalidCursor(err)
		}
		var extra any
		if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
			return Request[K]{}, invalidCursor(errors.New("游標格式包含多餘內容"))
		}
		if !validKey(k) {
			return Request[K]{}, invalidCursor(errors.New("游標欄位不完整"))
		}
		r.After = &k
	}
	return r, nil
}

// validKey 檢查解碼後的游標鍵值（值型別或指標型別）是否通過 Validator。
func validKey[K any](k K) bool {
	if v, ok := any(k).(Validator); ok {
		return v.Valid()
	}
	if v, ok := any(&k).(Validator); ok {
		return v.Valid()
	}
	return true
}

func invalidCursor(err error) error {
	return apperr.ErrValidation.WithCause(err).WithFields(apperr.FieldError{
		Field:   "cursor",
		Code:    apperr.CodeRequestValidationFailed,
		Message: "分頁游標無效",
	})
}

// Build 裁切以 limit + 1 筆查出的 rows，並以後續頁面第一筆之前的最後一筆鍵值編碼為 next_cursor。
func Build[T, K any](rows []T, limit int, keyOf func(T) K) (Page[T], error) {
	if limit < 1 {
		return Page[T]{}, errors.New("page: limit 必須大於 0")
	}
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
