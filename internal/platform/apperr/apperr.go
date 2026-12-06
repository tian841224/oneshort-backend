// Package apperr 定義整個系統統一的錯誤型別，各層之間只用它來傳遞「業務錯誤」。
//
// 用途：本檔案定義 Error 型別與錯誤分類（Kind），Kind 決定回給前端的 HTTP 狀態碼。
//
// 規則：
//   - 業務錯誤是 *Error，在各模組的 errors.go 宣告一次後重複使用。
//   - 不是 *Error 的錯誤一律當成系統內部錯誤：前端只會看到 SYSTEM_INTERNAL_ERROR，
//     真正原因只寫進 log。
//   - 錯誤碼格式是「<範圍>_<原因>」（由 scripts/archcheck 檢查）。
package apperr

import (
	"errors"
	"net/http"
	"time"
)

// Kind 是錯誤的分類，決定 HTTP 狀態碼。
// 零值是 KindInternal，這樣忘了設定 Kind 時會回 500，而不會誤回 4xx。
type Kind int

// 錯誤分類，對應的 HTTP 狀態碼見 HTTPStatus。
const (
	KindInternal Kind = iota
	KindInvalid
	KindUnauthenticated
	KindForbidden
	KindNotFound
	KindConflict
	KindMethodNotAllowed
	KindTooLarge
	KindRateLimited
	KindUnavailable
)

// HTTPStatus 回傳 Kind 對應的 HTTP 狀態碼。
func (k Kind) HTTPStatus() int {
	switch k {
	case KindInvalid:
		return http.StatusBadRequest
	case KindUnauthenticated:
		return http.StatusUnauthorized
	case KindForbidden:
		return http.StatusForbidden
	case KindNotFound:
		return http.StatusNotFound
	case KindConflict:
		return http.StatusConflict
	case KindMethodNotAllowed:
		return http.StatusMethodNotAllowed
	case KindTooLarge:
		return http.StatusRequestEntityTooLarge
	case KindRateLimited:
		return http.StatusTooManyRequests
	case KindUnavailable:
		return http.StatusServiceUnavailable
	default:
		return http.StatusInternalServerError
	}
}

// FieldError 指出某一個不合法的輸入欄位。
type FieldError struct {
	Field   string
	Code    string
	Message string
}

// Error 是應用程式錯誤。值建立後不要修改：With* 方法都會回傳新的副本。
type Error struct {
	Kind       Kind
	Code       string
	Message    string // 給使用者看的訊息，台灣繁體中文；不能包含內部細節
	Fields     []FieldError
	RetryAfter time.Duration // 429 或 503 時寫進 Retry-After 標頭的等待時間
	Cause      error         // 內部原因；只寫進 log，絕不回傳給前端
}

// Error 實作 error 介面，回傳「錯誤碼: 訊息[: 原因]」。
func (e *Error) Error() string {
	if e.Cause != nil {
		return e.Code + ": " + e.Message + ": " + e.Cause.Error()
	}
	return e.Code + ": " + e.Message
}

// Unwrap 回傳內部原因，讓 errors.Is／errors.As 能往下找。
func (e *Error) Unwrap() error { return e.Cause }

// Is 用錯誤碼比對，所以 WithCause／WithFields 產生的副本也能用 errors.Is 判斷。
func (e *Error) Is(target error) bool {
	var t *Error
	if !errors.As(target, &t) {
		return false
	}
	return t.Code == e.Code
}

// WithCause 回傳帶有內部原因的副本。
func (e *Error) WithCause(cause error) *Error {
	c := *e
	c.Cause = cause
	return &c
}

// WithFields 回傳帶有欄位錯誤細節的副本。
func (e *Error) WithFields(fields ...FieldError) *Error {
	c := *e
	c.Fields = append(append([]FieldError(nil), e.Fields...), fields...)
	return &c
}

// WithRetryAfter 回傳帶有 Retry-After 等待時間的副本。
func (e *Error) WithRetryAfter(d time.Duration) *Error {
	c := *e
	c.RetryAfter = d
	return &c
}

// newErr 建立指定分類、錯誤碼與訊息的 *Error。
func newErr(kind Kind, code, msg string) *Error { return &Error{Kind: kind, Code: code, Message: msg} }

// 建構函式，依分類建立錯誤。只能在業務模組的 errors.go、domain/errors.go 與 platform 套件中使用。

func Invalid(code, msg string) *Error         { return newErr(KindInvalid, code, msg) }
func Unauthenticated(code, msg string) *Error { return newErr(KindUnauthenticated, code, msg) }
func Forbidden(code, msg string) *Error       { return newErr(KindForbidden, code, msg) }
func NotFound(code, msg string) *Error        { return newErr(KindNotFound, code, msg) }
func Conflict(code, msg string) *Error        { return newErr(KindConflict, code, msg) }
func TooLarge(code, msg string) *Error        { return newErr(KindTooLarge, code, msg) }
func RateLimited(code, msg string) *Error     { return newErr(KindRateLimited, code, msg) }
func Unavailable(code, msg string) *Error     { return newErr(KindUnavailable, code, msg) }

// As 從錯誤鏈中取出 *Error。
func As(err error) (*Error, bool) {
	var e *Error
	if errors.As(err, &e) {
		return e, true
	}
	return nil, false
}

// CodeOf 回傳應用程式錯誤的錯誤碼；其他錯誤回傳空字串。
func CodeOf(err error) string {
	if e, ok := As(err); ok {
		return e.Code
	}
	return ""
}
