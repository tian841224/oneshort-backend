package apperr

// Platform-level error codes (scopes ACCESS, REQUEST, IDEMPOTENCY, SYSTEM).
// Module codes live in each module's domain/errors.go.
// Every code here must also appear in api/openapi.yaml ErrorCode (checked by scripts/archcheck).
const (
	CodeAccessSessionRequired = "ACCESS_SESSION_REQUIRED"
	CodeAccessMemberRequired  = "ACCESS_MEMBER_REQUIRED"
	CodeAccessAdminRequired   = "ACCESS_ADMIN_REQUIRED"
	CodeAccessOriginRejected  = "ACCESS_ORIGIN_REJECTED"

	CodeRequestValidationFailed = "REQUEST_VALIDATION_FAILED"
	CodeRequestNotFound         = "REQUEST_NOT_FOUND"
	CodeRequestMethodNotAllowed = "REQUEST_METHOD_NOT_ALLOWED"
	CodeRequestBodyTooLarge     = "REQUEST_BODY_TOO_LARGE"
	CodeRequestRateLimited      = "REQUEST_RATE_LIMITED"
	CodeRequestInProgress       = "REQUEST_IN_PROGRESS"

	CodeIdempotencyKeyMismatch = "IDEMPOTENCY_KEY_MISMATCH"

	CodeSystemInternalError = "SYSTEM_INTERNAL_ERROR"
	CodeSystemUnavailable   = "SYSTEM_UNAVAILABLE"
)

// Shared platform errors.
var (
	ErrSessionRequired = Unauthenticated(CodeAccessSessionRequired, "請先登入或建立訪客身分")
	ErrMemberRequired  = Forbidden(CodeAccessMemberRequired, "此功能僅限會員使用")
	ErrAdminRequired   = Forbidden(CodeAccessAdminRequired, "此功能僅限管理員使用")
	ErrOriginRejected  = Forbidden(CodeAccessOriginRejected, "請求來源不被允許")

	ErrValidation       = Invalid(CodeRequestValidationFailed, "請求內容不正確")
	ErrRouteNotFound    = NotFound(CodeRequestNotFound, "找不到這個 API")
	ErrMethodNotAllowed = newErr(KindMethodNotAllowed, CodeRequestMethodNotAllowed, "不支援這個 HTTP 方法")
	ErrBodyTooLarge     = TooLarge(CodeRequestBodyTooLarge, "請求內容過大")
	ErrRateLimited      = RateLimited(CodeRequestRateLimited, "操作太頻繁，請稍後再試")

	ErrInternal    = newErr(KindInternal, CodeSystemInternalError, "系統發生錯誤，請稍後再試")
	ErrUnavailable = Unavailable(CodeSystemUnavailable, "服務暫時無法使用，請稍後再試")
)
