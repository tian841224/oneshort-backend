// 用途：identity 模組的錯誤宣告處（錯誤碼格式 <範圍>_<原因>，由 scripts/archcheck 檢查）。

package identity

import "github.com/tian841224/oneshort-backend/internal/platform/apperr"

// identity 的錯誤。
var (
	ErrAlreadyAuthenticated = apperr.Conflict("IDENTITY_ALREADY_AUTHENTICATED", "已經登入，不能再建立訪客")
	ErrProfileInvalid       = apperr.Invalid("IDENTITY_PROFILE_INVALID", "角色資料不合法")
)
