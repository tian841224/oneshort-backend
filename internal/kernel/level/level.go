// Package level 定義遊戲角色等級的合法範圍，供 identity、party、guild 共用。
package level

// 角色等級的範圍（含兩端），與資料庫的 characters_level_ck 約束一致。
const (
	Min = 1
	Max = 200
)

// Valid 回傳 n 是否為合法的角色等級。
func Valid(n int) bool { return n >= Min && n <= Max }
