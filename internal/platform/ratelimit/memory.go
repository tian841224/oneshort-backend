// 用途：單機記憶體限流，只在 Redis 不可用時使用。
// 每個程序各自計算，所以多個實例時實際額度會變成好幾倍；這是刻意接受的退化。

package ratelimit

import (
	"sync"
	"time"
)

// memorySweepInterval 是清掉已過期紀錄的間隔，memoryMaxEntries 限制單機退回模式下的項目上限，避免記憶體無界成長。
const (
	memorySweepInterval = time.Minute
	memoryMaxEntries    = 100_000
)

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
	m.sweep(now, false)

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
	if len(m.tats)+len(keys) > memoryMaxEntries {
		m.sweep(now, true)
		m.evictExcess(len(m.tats) + len(keys) - memoryMaxEntries)
	}
	for i, k := range keys {
		m.tats[k] = next[i]
	}
	return 0
}

// refund 把每個 key 的 tat 往回推一個間隔；推回後已經不晚於現在就直接刪除紀錄（等於額度全滿）。
func (m *memory) refund(now int64, keys []string, rules []Rule) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, k := range keys {
		tat, ok := m.tats[k]
		if !ok {
			continue
		}
		if back := tat - rules[i].interval().Milliseconds(); back > now {
			m.tats[k] = back
		} else {
			delete(m.tats, k)
		}
	}
}

// sweep 每隔 memorySweepInterval 刪掉 tat 已經過去的紀錄；force 為 true 時立即掃描。
func (m *memory) sweep(now int64, force bool) {
	if !force && now-m.lastSweep < memorySweepInterval.Milliseconds() {
		return
	}
	m.lastSweep = now
	for k, tat := range m.tats {
		if tat <= now {
			delete(m.tats, k)
		}
	}
}

// evictExcess 在過期清理後仍超出上限時刪除多餘項目，確保記憶體有界。
func (m *memory) evictExcess(excess int) {
	if excess <= 0 {
		return
	}
	for k := range m.tats {
		delete(m.tats, k)
		excess--
		if excess <= 0 {
			return
		}
	}
}
