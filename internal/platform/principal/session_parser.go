// 用途：為 HTTP 與 WebSocket 共用 session 解析和有界的無效 cookie 防洪，
// 並記住最近確認無效的 token，讓同一個過期 cookie 重複出現時不再查詢也不再計數。

package principal

import (
	"container/list"
	"context"
	"crypto/sha256"
	"sync"
	"time"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/clock"
)

const (
	// invalidSessionWindow 與上限限制單一來源 IP 每分鐘可觸發的無效 cookie 解析次數，
	// 避免攻擊者以隨機合法格式 cookie 繞過路由限流直打 Redis。
	invalidSessionWindow     = time.Minute
	invalidSessionMaxPerIP   = 20
	invalidSessionMaxEntries = 10_000

	// knownInvalidTTL 與上限決定確認無效的 token 被記住多久、最多記幾個。
	// 瀏覽器帶著過期 cookie 一次載入大量圖片時，同一個 token 只查詢與計數一次。
	knownInvalidTTL        = 10 * time.Minute
	knownInvalidMaxEntries = 10_000
)

type knownInvalidEntry struct {
	key       [sha256.Size]byte
	expiresAt time.Time
}

// knownInvalidTokens 以 token 的 SHA-256 記住最近確認無效的 token，不保存 token 原文。
type knownInvalidTokens struct {
	clock clock.Clock

	order   *list.List
	entries map[[sha256.Size]byte]*list.Element
}

func newKnownInvalidTokens(clk clock.Clock) *knownInvalidTokens {
	return &knownInvalidTokens{
		clock:   clk,
		order:   list.New(),
		entries: make(map[[sha256.Size]byte]*list.Element),
	}
}

// contains 回報 token 是否在有效期限內被確認過無效；過期的項目順便移除。
func (k *knownInvalidTokens) contains(key [sha256.Size]byte) bool {
	now := k.clock.Now()

	elem, ok := k.entries[key]
	if !ok {
		return false
	}
	if !now.Before(elem.Value.(*knownInvalidEntry).expiresAt) {
		k.order.Remove(elem)
		delete(k.entries, key)
		return false
	}
	k.order.MoveToFront(elem)
	return true
}

// add 記住 token 無效，超過容量上限時淘汰最久未用的項目。
func (k *knownInvalidTokens) add(key [sha256.Size]byte) {
	expiresAt := k.clock.Now().Add(knownInvalidTTL)
	for len(k.entries) >= knownInvalidMaxEntries {
		oldest := k.order.Back()
		if oldest == nil {
			break
		}
		k.order.Remove(oldest)
		delete(k.entries, oldest.Value.(*knownInvalidEntry).key)
	}
	k.entries[key] = k.order.PushFront(&knownInvalidEntry{key: key, expiresAt: expiresAt})
}

type invalidSessionEntry struct {
	key         string
	count       int
	windowReset time.Time
}

type invalidSessionGuard struct {
	clock clock.Clock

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

// SessionParser 限制同來源在一分鐘內觸發的無效 session 解析次數，並記住最近確認無效的 token。
type SessionParser struct {
	resolver Resolver

	// 同一把鎖保護額度、無效記錄與進行中的查詢。等候或查詢時不持鎖。
	mu           sync.Mutex
	guard        *invalidSessionGuard
	knownInvalid *knownInvalidTokens
	pending      map[[sha256.Size]byte]*sessionLookup
}

type sessionLookup struct {
	done   chan struct{}
	result Principal
	err    error
	retry  bool
}

// NewSessionParser 建立可供多個請求共用的 session 解析器，resolver 與 clk 必須非 nil。
func NewSessionParser(resolver Resolver, clk clock.Clock) *SessionParser {
	return &SessionParser{
		resolver:     resolver,
		guard:        newInvalidSessionGuard(clk),
		knownInvalid: newKnownInvalidTokens(clk),
		pending:      make(map[[sha256.Size]byte]*sessionLookup),
	}
}

// Resolve 解析 token；ipKey 應為可信來源 IP 的正規化 key，超過無效 cookie 額度時不呼叫 Resolver。
// 最近確認無效的 token 直接回傳匿名，不檢查額度、不呼叫 Resolver，也不再計數。
func (p *SessionParser) Resolve(ctx context.Context, token, ipKey string) (Principal, error) {
	if token == "" {
		return Principal{}, nil
	}
	key := sha256.Sum256([]byte(token))
	// 等過一次查詢後，再遇到的查詢都在這個請求抵達之後才開始，讀到的有效身分可以共用。
	waited := false
	for {
		if err := ctx.Err(); err != nil {
			return Principal{}, err
		}
		p.mu.Lock()
		if p.knownInvalid.contains(key) {
			p.mu.Unlock()
			return Principal{}, nil
		}
		if allowed, retryAfter := p.guard.check(ipKey); !allowed {
			p.mu.Unlock()
			return Principal{}, apperr.ErrRateLimited.WithRetryAfter(retryAfter)
		}
		call := p.pending[key]
		if call == nil {
			call = &sessionLookup{done: make(chan struct{}), retry: true}
			// 表滿時仍依原本的 IP 額度解析新 token，已登記的查詢繼續合併。
			if len(p.pending) < knownInvalidMaxEntries {
				p.pending[key] = call
			}
			p.mu.Unlock()
			return p.lookup(ctx, token, ipKey, key, call)
		}
		p.mu.Unlock()
		select {
		case <-ctx.Done():
			return Principal{}, ctx.Err()
		case <-call.done:
			if !call.retry {
				return Principal{}, call.err
			}
			if waited && call.result.HasSession() {
				return call.result, nil
			}
			waited = true
		}
	}
}

func (p *SessionParser) lookup(ctx context.Context, token, ipKey string, key [sha256.Size]byte, call *sessionLookup) (Principal, error) {
	defer func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.pending[key] == call {
			delete(p.pending, key)
		}
		if !call.retry && call.err == nil && !p.knownInvalid.contains(key) {
			p.guard.record(ipKey)
			p.knownInvalid.add(key)
		}
		close(call.done)
	}()
	result, err := p.resolver.Resolve(ctx, token)
	if err != nil {
		call.err = err
		call.retry = ctx.Err() != nil
		return Principal{}, err
	}
	// 匿名結果可直接共用。有效身分可能在查詢途中遭撤銷或切角，查詢開始後才抵達的請求須重新查詢。
	call.result, call.retry = result, result.HasSession()
	return result, nil
}
