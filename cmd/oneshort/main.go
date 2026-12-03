// Command oneshort 是 OneShort Server 唯一的執行檔（程式進入點）。
//
// 用途：啟動後端。用子指令決定這次要扮演的角色（docs/framework/02 §2），例如
// `oneshort api`（提供 HTTP API）、`oneshort worker`（跑排程工作）、`oneshort all`（兩者都跑）、
// `oneshort migrate up`（更新資料庫結構）。
// 這個檔案只呼叫一個函式，所有邏輯都在 internal/app。
package main

import (
	"os"

	"github.com/tian841224/oneshort-backend/internal/app"
)

func main() {
	os.Exit(app.Main(os.Args[1:], os.Stdout, os.Stderr))
}
