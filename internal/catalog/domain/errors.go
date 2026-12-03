// 用途：catalog 模組所有錯誤的唯一宣告處（錯誤碼格式 <範圍>_<原因>，由 scripts/archcheck 檢查）。

package domain

import "github.com/tian841224/oneshort-backend/internal/platform/apperr"

// catalog 的錯誤。
var (
	ErrSeedInvalid           = apperr.Invalid("CATALOG_SEED_INVALID", "參照資料格式錯誤")
	ErrRaidTargetKindInvalid = apperr.Invalid("CATALOG_RAID_TARGET_KIND_INVALID", "目標類型必須是 BOSS 或 GROUP")
)
