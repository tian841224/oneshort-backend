// Package catalogdata 把參照資料 JSON 嵌入執行檔，給 `oneshort seed-catalog` 寫入資料庫。
//
// 用途：嵌入 job_classes.json、maps.json、raid_targets.json 參照資料。
// seed 只新增或更新、從不刪除，已上線的項目不要從檔案刪掉。
package catalogdata

import "embed"

// FS 包含本目錄的 JSON 檔。
//
//go:embed *.json
var FS embed.FS
