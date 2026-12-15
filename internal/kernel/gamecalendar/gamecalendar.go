// Package gamecalendar 定義遊戲伺服器使用的固定時區、每週配對週期與 336 時段換算規則，供排程工作與公會配對共用。
package gamecalendar

import (
	"fmt"
	"time"
	_ "time/tzdata" // 內嵌時區資料，確保精簡容器與 Windows 環境皆可載入 Asia/Taipei。
)

// Timezone 是遊戲固定的時區識別名稱。
const Timezone = "Asia/Taipei"

// 週期與時段常數（以台灣時間週一 00:00 為起始，每 30 分鐘一格）。
const (
	SlotsPerDay  = 48
	DaysPerWeek  = 7
	SlotsPerWeek = SlotsPerDay * DaysPerWeek
	slotDuration = 30 * time.Minute
)

// Location 是遊戲時區物件（UTC+8），於程式啟動時載入。
var Location = mustLoadLocation(Timezone)

func mustLoadLocation(name string) *time.Location {
	loc, err := time.LoadLocation(name)
	if err != nil {
		panic(fmt.Sprintf("gamecalendar: 載入時區 %q 失敗: %v", name, err))
	}
	return loc
}

// Cycle 表示一個以 UTC 儲存的每週配對週期（半開區間 [Start, End)）。
type Cycle struct {
	Start time.Time
	End   time.Time
}

// DisplayEnd 回傳供畫面顯示的週日 23:59:59（以 UTC 表示）。
func (c Cycle) DisplayEnd() time.Time {
	return c.End.Add(-time.Second).UTC()
}

// SlotTime 回傳已驗證的半小時時段起點。
func (c Cycle) SlotTime(slot int) time.Time {
	return c.Start.Add(time.Duration(slot) * slotDuration).UTC()
}

// FirstFutureSlot 排除已開始的場次，週內沒有剩餘時段時回傳 SlotsPerWeek。
func (c Cycle) FirstFutureSlot(now time.Time) int {
	if now.Before(c.Start) {
		return 0
	}
	return min(SlotsPerWeek, int(now.Sub(c.Start)/slotDuration)+1)
}

// DayStart 回傳遊戲時區今天零時對應的 UTC 時間。
func DayStart(now time.Time) time.Time {
	return DayStartOffset(now, 0)
}

// DayStartOffset 依遊戲時區移動指定的曆日數，回傳該日零時對應的 UTC 時間。
func DayStartOffset(now time.Time, days int) time.Time {
	t := now.In(Location)
	return time.Date(t.Year(), t.Month(), t.Day()+days, 0, 0, 0, 0, Location).UTC()
}

// CurrentCycle 供手動補配本週尚未開打的場次。
func CurrentCycle(now time.Time) Cycle {
	end := NextCycle(now).Start
	return Cycle{Start: end.In(Location).AddDate(0, 0, -DaysPerWeek).UTC(), End: end}
}

// NextCycle 依遊戲時區計算嚴格「下一個」週一 00:00:00 起算的一週週期（回傳 UTC）。
func NextCycle(now time.Time) Cycle {
	local := now.In(Location)
	days := (8 - int(local.Weekday())) % DaysPerWeek
	if days == 0 {
		days = DaysPerWeek
	}
	startLocal := time.Date(local.Year(), local.Month(), local.Day()+days, 0, 0, 0, 0, Location)
	return Cycle{
		Start: startLocal.UTC(),
		End:   startLocal.AddDate(0, 0, DaysPerWeek).UTC(),
	}
}

// ValidSlot 回報時段編號是否在合法範圍 0～335 內。
func ValidSlot(slot int) bool {
	return slot >= 0 && slot < SlotsPerWeek
}

// EncodeBitString 將時段編號清單編碼成 336 字元的 '0'/'1' 位元字串（自動去重並容許任意輸入順序）。
func EncodeBitString(slots []int) (string, bool) {
	buf := make([]byte, SlotsPerWeek)
	for i := range buf {
		buf[i] = '0'
	}
	for _, s := range slots {
		if !ValidSlot(s) {
			return "", false
		}
		buf[s] = '1'
	}
	return string(buf), true
}

// DecodeBitString 將 336 字元的 '0'/'1' 位元字串解碼為升序、無重複的時段編號清單。
func DecodeBitString(bits string) ([]int, bool) {
	if len(bits) != SlotsPerWeek {
		return nil, false
	}
	out := make([]int, 0)
	for i := 0; i < len(bits); i++ {
		switch bits[i] {
		case '0':
		case '1':
			out = append(out, i)
		default:
			return nil, false
		}
	}
	return out, true
}
