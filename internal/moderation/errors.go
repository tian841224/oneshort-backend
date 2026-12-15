// 用途：宣告系統公告與跑馬燈共用的業務錯誤。

package moderation

import "github.com/tian841224/oneshort-backend/internal/platform/apperr"

var (
	ErrInvalid              = apperr.Invalid("MODERATION_INVALID", "公告或跑馬燈設定不正確")
	ErrAnnouncementNotFound = apperr.NotFound("MODERATION_ANNOUNCEMENT_NOT_FOUND", "找不到系統公告")
	ErrNoticeNotFound       = apperr.NotFound("MODERATION_NOTICE_NOT_FOUND", "目前沒有跑馬燈")
)
