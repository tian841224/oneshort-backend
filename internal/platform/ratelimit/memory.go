// 用途：單機記憶體限流，只在 Redis 不可用時使用（docs/framework/07 §6）。
// 每個程序各自計算，所以多個實例時實際額度會變成好幾倍；這是刻意接受的退化。

package ratelimit

import (
	"sync"
	"time"
)

// memorySweepInterval 是清掉已過期紀錄的間隔，避免記憶體無限成長。
const memorySweepInterval = time.Minute

// memory 是以 map 存 tat 的 GCRA。
type memory struct {
	mu        sync.Mutex
	tats      map[string]int64 // key → tat（Unix 毫秒）
	lastSweep int64
}

// newMemory 建立空的記憶體限流器。
func newMemory() *memory { return &memory{tats: make(map[string]int64)} }

// allow 對 keys（每條規則一個）做和 Redis 腳本相同的判斷：全部通過才寫入。
func (m *memory) allow(now int64, keys []string, rules []Rule) time.Duration {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sweep(now)

	next := make([]int64, len(keys))
	var retry time.Duration
	for i, k := range keys {
		tat, wait := step(now, m.tats[k], rules[i])
		next[i] = tat
		retry = max(retry, wait)
	}
	if retry > 0 {
		return retry
	}
	for i, k := range keys {
		m.tats[k] = next[i]
	}
	return 0
}

// sweep 每隔 memorySweepInterval 刪掉 tat 已經過去的紀錄（它們和沒有紀錄的效果相同）。
func (m *memory) sweep(now int64) {
	if now-m.lastSweep < memorySweepInterval.Milliseconds() {
		return
	}
	m.lastSweep = now
	for k, tat := range m.tats {
		if tat <= now {
			delete(m.tats, k)
		}
	}
}
