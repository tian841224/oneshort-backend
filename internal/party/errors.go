// 用途：宣告 party 模組的業務錯誤碼（格式 <範圍>_<原因>，由 scripts/archcheck 檢查）。
// 輸入不符合規則的 PARTY_INVALID 宣告在 domain/errors.go。

package party

import "github.com/tian841224/oneshort-backend/internal/platform/apperr"

var (
	// ErrNotFound 表示隊伍不存在，或存在但檢視者無權得知（隱藏、已關閉且不是成員）。
	ErrNotFound = apperr.NotFound("PARTY_NOT_FOUND", "找不到這支隊伍")
	// ErrGuestNotAllowed 表示訪客不能建立或參與這種隊伍（只開放公開且即時的隊伍）。
	ErrGuestNotAllowed = apperr.Forbidden("PARTY_GUEST_NOT_ALLOWED", "訪客只能參與公開的即時隊伍，請先登入")
	// ErrActivityConflict 表示隊長角色已在另一個即時隊伍中。
	ErrActivityConflict = apperr.Conflict("PARTY_ACTIVITY_CONFLICT", "這個角色已經在另一個進行中的隊伍裡")
	// ErrPasswordRequired 表示這支隊伍有密碼，檢視者需要先驗證密碼。
	ErrPasswordRequired = apperr.Forbidden("PARTY_PASSWORD_REQUIRED", "這支隊伍需要密碼，請先輸入密碼")
	// ErrPasswordIncorrect 表示輸入的隊伍密碼不正確。
	ErrPasswordIncorrect = apperr.Forbidden("PARTY_PASSWORD_INCORRECT", "隊伍密碼不正確")
	// ErrPasswordNotRequired 表示這支隊伍沒有設定密碼，不需要驗證。
	ErrPasswordNotRequired = apperr.Conflict("PARTY_PASSWORD_NOT_REQUIRED", "這支隊伍沒有設定密碼")
)
