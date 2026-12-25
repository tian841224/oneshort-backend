// Package replay 定義跨模組共用的冪等重放版本識別字串。
package replay

// PlayerCodeV1 標示以 player_code 顯示角色的回應契約版本。
// 寫入路由使用此版本時，不會重放缺少該欄位的舊版回應。
const PlayerCodeV1 = "player-code-v1"
