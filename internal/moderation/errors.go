// 用途：宣告公告、跑馬燈、問題回報及 Telegram webhook 的業務錯誤。

package moderation

import "github.com/tian841224/oneshort-backend/internal/platform/apperr"

var (
	ErrInvalid              = apperr.Invalid("MODERATION_INVALID", "公告或跑馬燈設定不正確")
	ErrAnnouncementNotFound = apperr.NotFound("MODERATION_ANNOUNCEMENT_NOT_FOUND", "找不到系統公告")
	ErrNoticeNotFound       = apperr.NotFound("MODERATION_NOTICE_NOT_FOUND", "目前沒有跑馬燈")
	ErrBugReportInvalid     = apperr.Invalid("MODERATION_BUG_REPORT_INVALID", "問題回報欄位不正確")
	ErrBugReportNotFound    = apperr.NotFound("MODERATION_BUG_REPORT_NOT_FOUND", "找不到問題回報")
	ErrTelegramDisabled     = apperr.NotFound("MODERATION_TELEGRAM_DISABLED", "找不到指定的服務")
	ErrTelegramUnauthorized = apperr.Unauthenticated("MODERATION_TELEGRAM_UNAUTHORIZED", "Telegram 驗證失敗")
)
