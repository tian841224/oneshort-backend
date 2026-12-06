// Package gamecalendar 定義遊戲伺服器使用的固定時區，供排程工作與日期計算共用。
package gamecalendar

import (
	"fmt"
	"time"
	_ "time/tzdata" // 內嵌時區資料，確保精簡容器與 Windows 環境皆可載入 Asia/Taipei。
)

// Timezone 是遊戲固定的時區識別名稱。
const Timezone = "Asia/Taipei"

// Location 是遊戲時區物件（UTC+8），於程式啟動時載入。
var Location = mustLoadLocation(Timezone)

func mustLoadLocation(name string) *time.Location {
	loc, err := time.LoadLocation(name)
	if err != nil {
		panic(fmt.Sprintf("gamecalendar: 載入時區 %q 失敗: %v", name, err))
	}
	return loc
}
