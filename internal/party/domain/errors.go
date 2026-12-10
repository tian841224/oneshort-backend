// 用途：隊伍領域層的錯誤宣告（錯誤碼格式 <範圍>_<原因>，由 scripts/archcheck 檢查）。

package domain

import "github.com/tian841224/oneshort-backend/internal/platform/apperr"

// ErrInvalid 是隊伍輸入不符合業務規則；欄位明細放在 apperr.Error.Fields。
var ErrInvalid = apperr.Invalid("PARTY_INVALID", "隊伍資料不合法")
