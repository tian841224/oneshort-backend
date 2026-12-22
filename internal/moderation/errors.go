// 用途：宣告公告、跑馬燈與問題回報的業務錯誤。

package moderation

import "github.com/tian841224/oneshort-backend/internal/platform/apperr"

var (
	ErrAnnouncementNotFound = apperr.NotFound("MODERATION_ANNOUNCEMENT_NOT_FOUND", "找不到系統公告")
	ErrNoticeNotFound       = apperr.NotFound("MODERATION_NOTICE_NOT_FOUND", "目前沒有跑馬燈")
	ErrBugReportInvalid     = apperr.Invalid("MODERATION_BUG_REPORT_INVALID", "問題回報欄位不正確")
)
