// 用途：平台層共用的錯誤碼與錯誤值（登入、權限、請求格式、限流、系統錯誤等）。

package apperr

import "time"

// 平台層錯誤碼（範圍 ACCESS、REQUEST、IDEMPOTENCY、SYSTEM）。
// 各模組自己的錯誤碼放在該模組的 domain/errors.go（格式由 scripts/archcheck 檢查）。
const (
	CodeAccessSessionRequired = "ACCESS_SESSION_REQUIRED"
	CodeAccessMemberRequired  = "ACCESS_MEMBER_REQUIRED"
	CodeAccessAdminRequired   = "ACCESS_ADMIN_REQUIRED"
	CodeAccessForbidden       = "ACCESS_FORBIDDEN"
	CodeAccessOriginRejected  = "ACCESS_ORIGIN_REJECTED"

	CodeRequestValidationFailed = "REQUEST_VALIDATION_FAILED"
	CodeRequestNotFound         = "REQUEST_NOT_FOUND"
	CodeRequestMethodNotAllowed = "REQUEST_METHOD_NOT_ALLOWED"
	CodeRequestBodyTooLarge     = "REQUEST_BODY_TOO_LARGE"
	CodeRequestRateLimited      = "REQUEST_RATE_LIMITED"
	CodeRequestInProgress       = "REQUEST_IN_PROGRESS"

	CodeIdempotencyKeyInvalid  = "IDEMPOTENCY_KEY_INVALID"
	CodeIdempotencyKeyMismatch = "IDEMPOTENCY_KEY_MISMATCH"

	CodeSystemInternalError    = "SYSTEM_INTERNAL_ERROR"
	CodeSystemSessionVerifying = "SYSTEM_SESSION_VERIFYING"
)

// 平台層共用的錯誤值；訊息是給使用者看的台灣繁體中文。
var (
	ErrSessionRequired = Unauthenticated(CodeAccessSessionRequired, "請先登入或建立訪客身分")
	ErrMemberRequired  = Forbidden(CodeAccessMemberRequired, "此功能僅限會員使用")
	ErrAdminRequired   = Forbidden(CodeAccessAdminRequired, "此功能僅限管理員使用")
	ErrForbidden       = Forbidden(CodeAccessForbidden, "沒有權限存取此資源")
	ErrOriginRejected  = Forbidden(CodeAccessOriginRejected, "請求來源不被允許")

	ErrValidation        = Invalid(CodeRequestValidationFailed, "請求內容不正確")
	ErrRouteNotFound     = NotFound(CodeRequestNotFound, "找不到這個 API")
	ErrMethodNotAllowed  = newErr(KindMethodNotAllowed, CodeRequestMethodNotAllowed, "不支援這個 HTTP 方法")
	ErrBodyTooLarge      = TooLarge(CodeRequestBodyTooLarge, "請求內容過大")
	ErrRateLimited       = newErr(KindRateLimited, CodeRequestRateLimited, "請求太頻繁，請稍後再試")
	ErrRequestInProgress = Conflict(CodeRequestInProgress, "相同的請求正在處理中，請稍後再試")

	ErrIdempotencyKeyInvalid  = Invalid(CodeIdempotencyKeyInvalid, "Idempotency-Key 必須是 UUID")
	ErrIdempotencyKeyMismatch = Conflict(CodeIdempotencyKeyMismatch, "這個 Idempotency-Key 已用於不同的請求")

	ErrInternal = newErr(KindInternal, CodeSystemInternalError, "系統發生錯誤，請稍後再試")
	// ErrSessionVerifying 表示 session 尚在重驗、結果未知，客戶端稍後重試即可，不代表已登出。
	ErrSessionVerifying = Unavailable(CodeSystemSessionVerifying, "身分驗證尚未完成，請稍後再試").WithRetryAfter(time.Second)
)
