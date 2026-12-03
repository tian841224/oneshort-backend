// 用途：GCRA（Generic Cell Rate Algorithm）的計算本體。記憶體退回方案直接用它，
// Redis 的 Lua 腳本（redis.go）是同一套算法，兩邊的行為由測試確保一致。
//
// 每個 key 只存一個數字 tat（theoretical arrival time）：如果之後的請求都剛好照平均間隔來，
// 下一個請求「理論上」該在什麼時候到。請求進來時 tat 往後推一個間隔；推完之後
// 如果 tat 超出現在太多（超過 burst 個間隔），就代表太頻繁。

package ratelimit

import "time"

// step 計算一條規則。tat 是目前存的值（沒有紀錄時傳 0），時間都是 Unix 毫秒。
// 回傳放行時要存的新 tat，以及被擋時要等多久（放行時為 0）。
func step(now, tat int64, r Rule) (newTAT int64, retryAfter time.Duration) {
	interval := r.interval().Milliseconds()
	if tat < now {
		tat = now
	}
	newTAT = tat + interval
	allowAt := newTAT - int64(r.Burst)*interval
	if now < allowAt {
		return tat, time.Duration(allowAt-now) * time.Millisecond
	}
	return newTAT, 0
}
