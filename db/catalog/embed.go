// Package catalogdata 把參照資料 JSON 嵌入執行檔，給 `oneshort seed-catalog` 寫入資料庫。
//
// 用途：job_classes.json、maps.json、raid_targets.json 依 docs/catalog/ 的清單與編號規則產生，
// 兩邊不一致時以 docs/catalog/ 為準。seed 只新增或更新、從不刪除：要下架某筆資料時
// 改 is_hidden／is_enabled，不要從檔案刪掉（docs/catalog/README §6）。
package catalogdata

import "embed"

// FS 包含本目錄的 JSON 檔。
//
//go:embed *.json
var FS embed.FS
