// Package migrations 把本目錄的資料庫 migration SQL 檔嵌入執行檔。
//
// 用途：讓 `oneshort migrate up` 不需要另外帶 SQL 檔，執行檔本身就包含所有 migration。
//
// 檔名規則：<UTC 時間 YYYYMMDDHHMMSS>_<snake_case 說明>.sql（用時間當版本號，多個分支
// 同時新增也不會撞號）。每個檔案都要有 +goose Up 與 +goose Down 兩段；已合併的檔案
// 不能再修改，要改就新增一個 migration（docs/framework/04 §3）。
package migrations

import "embed"

// FS 包含本目錄所有的 *.sql migration。
//
//go:embed *.sql
var FS embed.FS
