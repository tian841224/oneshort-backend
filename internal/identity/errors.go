// 用途：identity 模組的錯誤宣告處（錯誤碼格式 <範圍>_<原因>，由 scripts/archcheck 檢查）。

package identity

import "github.com/tian841224/oneshort-backend/internal/platform/apperr"

// identity 的錯誤。
var (
	ErrAlreadyAuthenticated      = apperr.Conflict("IDENTITY_ALREADY_AUTHENTICATED", "已經登入，不能再建立訪客")
	ErrProfileInvalid            = apperr.Invalid("IDENTITY_PROFILE_INVALID", "角色資料不合法")
	ErrCodeInvalid               = apperr.Invalid("IDENTITY_CODE_INVALID", "角色代碼不合法")
	ErrPINInvalid                = apperr.Invalid("IDENTITY_PIN_INVALID", "PIN 格式不正確")
	ErrCodeTaken                 = apperr.Conflict("IDENTITY_CODE_TAKEN", "角色代碼已被使用")
	ErrDiscordOnly               = apperr.Conflict("IDENTITY_DISCORD_ONLY", "這個帳號只能使用 Discord 登入")
	ErrInvalidCredentials        = apperr.Unauthenticated("IDENTITY_INVALID_CREDENTIALS", "角色代碼或 PIN 不正確")
	ErrTooManyAttempts           = apperr.RateLimited("IDENTITY_TOO_MANY_ATTEMPTS", "嘗試次數過多，請稍後再試")
	ErrAccountBanned             = apperr.Forbidden("IDENTITY_ACCOUNT_BANNED", "帳號已被封禁")
	ErrCharacterUnavailable      = apperr.Conflict("IDENTITY_CHARACTER_UNAVAILABLE", "這個角色已停用，無法使用")
	ErrCharacterNotFound         = apperr.NotFound("IDENTITY_CHARACTER_NOT_FOUND", "找不到指定的角色")
	ErrPrimaryCharacterProtected = apperr.Conflict("IDENTITY_PRIMARY_CHARACTER_PROTECTED", "請先切換主要角色，再停用這個角色")
)
