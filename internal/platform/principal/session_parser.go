// 用途：為 HTTP 與 WebSocket 共用 session 解析和有界的無效 cookie 防洪。

package principal

import (
	"container/list"
	"context"
	"sync"
	"time"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/clock"
)

const (
	// invalidSessionWindow 與上限限制單一來源 IP 每分鐘可觸發的無效 cookie 解析次數，
	// 避免攻擊者以隨機合法格式 cookie 繞過路由限流直打資料庫。
	invalidSessionWindow     = time.Minute
	invalidSessionMaxPerIP   = 20
	invalidSessionMaxEntries = 10_000
)

type invalidSessionEntry struct {
	key         string
	count       int
	windowReset time.Time
}

type invalidSessionGuard struct {
	clock clock.Clock

	mu      sync.Mutex
	order   *list.List
	entries map[string]*list.Element
}

func newInvalidSessionGuard(clk clock.Clock) *invalidSessionGuard {
	return &invalidSessionGuard{
		clock:   clk,
		order:   list.New(),
		entries: make(map[string]*list.Element),
	}
}

// check 回報該來源 IP 是否已達無效 cookie 上限；若已被擋下，同時回傳剩餘等待時間。
func (g *invalidSessionGuard) check(ipKey string) (allowed bool, retryAfter time.Duration) {
	now := g.clock.Now()
	g.mu.Lock()
	defer g.mu.Unlock()

	elem, ok := g.entries[ipKey]
	if !ok {
		return true, 0
	}
	entry := elem.Value.(*invalidSessionEntry)
	if !now.Before(entry.windowReset) {
		g.order.Remove(elem)
		delete(g.entries, ipKey)
		return true, 0
	}
	if entry.count >= invalidSessionMaxPerIP {
		g.order.MoveToFront(elem)
		return false, entry.windowReset.Sub(now)
	}
	return true, 0
}

// record 記錄來源 IP 發生一次無效 cookie 解析，並在超過容量上限時淘汰最久未用的項目。
func (g *invalidSessionGuard) record(ipKey string) {
	now := g.clock.Now()
	g.mu.Lock()
	defer g.mu.Unlock()

	if elem, ok := g.entries[ipKey]; ok {
		entry := elem.Value.(*invalidSessionEntry)
		if !now.Before(entry.windowReset) {
			entry.count = 1
			entry.windowReset = now.Add(invalidSessionWindow)
		} else {
			entry.count++
		}
		g.order.MoveToFront(elem)
		return
	}
	for len(g.entries) >= invalidSessionMaxEntries {
		oldest := g.order.Back()
		if oldest == nil {
			break
		}
		g.order.Remove(oldest)
		delete(g.entries, oldest.Value.(*invalidSessionEntry).key)
	}
	elem := g.order.PushFront(&invalidSessionEntry{
		key:         ipKey,
		count:       1,
		windowReset: now.Add(invalidSessionWindow),
	})
	g.entries[ipKey] = elem
}

// SessionParser 限制同來源在一分鐘內觸發的無效 session 解析次數。
type SessionParser struct {
	resolver Resolver
	guard    *invalidSessionGuard
}

// NewSessionParser 建立可供多個請求共用的 session 解析器，resolver 與 clk 必須非 nil。
func NewSessionParser(resolver Resolver, clk clock.Clock) *SessionParser {
	return &SessionParser{resolver: resolver, guard: newInvalidSessionGuard(clk)}
}

// Resolve 解析 token；ipKey 應為可信來源 IP 的正規化 key，超過無效 cookie 額度時不呼叫 Resolver。
func (p *SessionParser) Resolve(ctx context.Context, token, ipKey string) (Principal, error) {
	if token == "" {
		return Principal{}, nil
	}
	if allowed, retryAfter := p.guard.check(ipKey); !allowed {
		return Principal{}, apperr.ErrRateLimited.WithRetryAfter(retryAfter)
	}
	resolved, err := p.resolver.Resolve(ctx, token)
	if err != nil {
		return Principal{}, err
	}
	if !resolved.HasSession() {
		p.guard.record(ipKey)
	}
	return resolved, nil
}
