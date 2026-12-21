// 用途：identity 模組的錯誤宣告處（錯誤碼格式 <範圍>_<原因>，由 scripts/archcheck 檢查）。

package identity

import "github.com/tian841224/oneshort-backend/internal/platform/apperr"

// identity 的錯誤。
var (
	ErrCurrentCharacterRequired  = apperr.Conflict("IDENTITY_CURRENT_CHARACTER_REQUIRED", "請先建立或選擇角色")
	ErrAlreadyAuthenticated      = apperr.Conflict("IDENTITY_ALREADY_AUTHENTICATED", "已經登入，不能再建立訪客")
	ErrProfileInvalid            = apperr.Invalid("IDENTITY_PROFILE_INVALID", "角色資料不合法")
	ErrCodeInvalid               = apperr.Invalid("IDENTITY_CODE_INVALID", "角色代碼不合法")
	ErrPlayerCodeInvalid         = apperr.Invalid("IDENTITY_PLAYER_CODE_INVALID", "玩家代碼必須為 6 到 8 碼半形英數字")
	ErrPlayerCodeTaken           = apperr.Conflict("IDENTITY_PLAYER_CODE_TAKEN", "玩家代碼已被使用")
	ErrPINInvalid                = apperr.Invalid("IDENTITY_PIN_INVALID", "PIN 格式不正確")
	ErrCodeTaken                 = apperr.Conflict("IDENTITY_CODE_TAKEN", "角色代碼已被使用")
	ErrDiscordOnly               = apperr.Conflict("IDENTITY_DISCORD_ONLY", "這個帳號只能使用 Discord 登入")
	ErrInvalidCredentials        = apperr.Unauthenticated("IDENTITY_INVALID_CREDENTIALS", "角色代碼或 PIN 不正確")
	ErrTooManyAttempts           = apperr.RateLimited("IDENTITY_TOO_MANY_ATTEMPTS", "嘗試次數過多，請稍後再試")
	ErrAccountBanned             = apperr.Forbidden("IDENTITY_ACCOUNT_BANNED", "帳號已被封禁")
	ErrBanInvalid                = apperr.Invalid("IDENTITY_BAN_INVALID", "封禁資料不合法")
	ErrBanConflict               = apperr.Conflict("IDENTITY_BAN_CONFLICT", "這個 Discord 帳號已有有效封禁")
	ErrBanAdminProtected         = apperr.Forbidden("IDENTITY_BAN_ADMIN_PROTECTED", "不能封禁管理員帳號")
	ErrBanNotFound               = apperr.NotFound("IDENTITY_BAN_NOT_FOUND", "找不到指定的封禁紀錄")
	ErrCharacterUnavailable      = apperr.Conflict("IDENTITY_CHARACTER_UNAVAILABLE", "這個角色已停用，無法使用")
	ErrCharacterNotFound         = apperr.NotFound("IDENTITY_CHARACTER_NOT_FOUND", "找不到指定的角色")
	ErrPrimaryCharacterProtected = apperr.Conflict("IDENTITY_PRIMARY_CHARACTER_PROTECTED", "請先切換主要角色，再停用這個角色")
	ErrOAuthIntentInvalid        = apperr.Invalid("IDENTITY_OAUTH_INTENT_INVALID", "不支援的 Discord 授權用途")
	ErrOAuthStateInvalid         = apperr.Invalid("IDENTITY_OAUTH_STATE_INVALID", "Discord 授權狀態無效或已過期，請重新操作")
	ErrOAuthFailed               = apperr.Invalid("IDENTITY_OAUTH_FAILED", "Discord 授權碼無效或已過期，請重新操作")
	ErrDiscordUnavailable        = apperr.Unavailable("IDENTITY_DISCORD_UNAVAILABLE", "Discord 服務暫時無法使用，請稍後再試")
	ErrDiscordAlreadyLinked      = apperr.Conflict("IDENTITY_DISCORD_ALREADY_LINKED", "這個帳號已經綁定其他 Discord 帳號")
	ErrDiscordTaken              = apperr.Conflict("IDENTITY_DISCORD_TAKEN", "這個 Discord 已綁定其他帳號，請先到原帳號解除綁定")
	ErrLastLoginMethod           = apperr.Conflict("IDENTITY_LAST_LOGIN_METHOD", "無法解除最後一個可用的登入方式")
)
