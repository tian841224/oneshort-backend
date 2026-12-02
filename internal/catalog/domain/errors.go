package domain

import "github.com/tian841224/oneshort-server/internal/platform/apperr"

// Every catalog error is declared here, once. Codes must be listed in
// api/openapi.yaml ErrorCode (scripts/archcheck checks both directions).
var (
	ErrSeedInvalid           = apperr.Invalid("CATALOG_SEED_INVALID", "參照資料格式錯誤")
	ErrRaidTargetKindInvalid = apperr.Invalid("CATALOG_RAID_TARGET_KIND_INVALID", "目標類型必須是 BOSS 或 GROUP")
)
