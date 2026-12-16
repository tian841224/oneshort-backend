// 用途：宣告 guild 領域層的業務錯誤（錯誤碼格式 <範圍>_<原因>，由 scripts/archcheck 檢查）。

package domain

import "github.com/tian841224/oneshort-backend/internal/platform/apperr"

var (
	// ErrNotFound 表示公會不存在、已解散，或非成員無法得知公會內部資源。
	ErrNotFound = apperr.NotFound("GUILD_NOT_FOUND", "找不到這個公會")
	// ErrForbidden 表示操作者在公會中的職務不足以執行此動作。
	ErrForbidden = apperr.Forbidden("GUILD_FORBIDDEN", "沒有權限執行這個公會操作")
	// ErrInvalid 表示公會欄位輸入不符合業務規則；明細放在 FieldError。
	ErrInvalid = apperr.Invalid("GUILD_INVALID", "公會資料不合法")
	// ErrJoinModeInvalid 表示加入方式不是 OPEN、PASSWORD 或 APPROVAL。
	ErrJoinModeInvalid = apperr.Invalid("GUILD_JOIN_MODE_INVALID", "不支援這個公會加入方式")
	// ErrPasswordRequired 表示密碼加入方式缺少密碼或設定了空密碼。
	ErrPasswordRequired = apperr.Invalid("GUILD_PASSWORD_REQUIRED", "密碼加入方式必須設定密碼")
	// ErrCapacityTooSmall 表示設定的人數上限小於目前公會人數。
	ErrCapacityTooSmall     = apperr.Conflict("GUILD_CAPACITY_TOO_SMALL", "人數上限不能低於目前公會人數")
	ErrAlreadyMember        = apperr.Conflict("GUILD_ALREADY_MEMBER", "已經是這個公會的成員")
	ErrFull                 = apperr.Conflict("GUILD_FULL", "公會人數已滿")
	ErrPasswordIncorrect    = apperr.Forbidden("GUILD_PASSWORD_INCORRECT", "公會密碼錯誤")
	ErrMemberNotFound       = apperr.NotFound("GUILD_MEMBER_NOT_FOUND", "找不到這位公會成員")
	ErrJoinRequestNotFound  = apperr.NotFound("GUILD_JOIN_REQUEST_NOT_FOUND", "找不到這筆待審的入會申請")
	ErrAnnouncementNotFound = apperr.NotFound("GUILD_ANNOUNCEMENT_NOT_FOUND", "找不到這則公會公告")
	ErrMatchIneligible      = apperr.Conflict("GUILD_MATCH_INELIGIBLE", "配對資格不符，請調整名單或重新配對")
)
