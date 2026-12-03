// Package page 實作列表 API 的分頁（keyset 分頁，docs/framework/05 §4）。
//
// 用途：列表 API 要分頁時使用。不用 OFFSET，而是記住「上一頁最後一筆的排序鍵」，
// 資料再多也一樣快，資料增減時也不會跳過或重複。
//
// 流程：httpapi 用 NewRequest 解析 limit／cursor → app 傳給 store → store 依排序鍵多抓
// limit+1 筆並呼叫 Build → httpapi 回傳 {"items": [...], "next_cursor": ...}。
// cursor 對前端來說是不透明字串，前端只要原封不動帶回來即可。
package page

import (
	"encoding/base64"
	"encoding/json"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
)

// 所有列表 API 共用的筆數上限：預設 20、最多 100。
const (
	DefaultLimit = 20
	MaxLimit     = 100
)

// Request 是驗證過的分頁請求。第一頁時 After 是 nil。
type Request[K any] struct {
	Limit int
	After *K
}

// NewRequest 驗證 limit（nil 表示用預設值），並把 cursor 解碼成排序鍵 K。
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

// invalidCursor 回傳 cursor 格式錯誤的驗證錯誤。
func invalidCursor(err error) error {
	return apperr.ErrValidation.WithCause(err).WithFields(apperr.FieldError{Field: "cursor", Code: apperr.CodeRequestValidationFailed})
}

// Page 是一頁的結果。
type Page[T any] struct {
	Items      []T
	NextCursor *string
}

// Build 處理用 LIMIT req.Limit+1 抓回來的資料：多出來的那一筆代表還有下一頁，
// 把它去掉，並用這頁最後一筆的排序鍵產生下一頁的 cursor。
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
