// 用途：session 快取的單元測試：容量淘汰最久沒用的項目、TTL 與 session 到期、依 session 刪除與清空，
// 以及查詢期間發生撤銷時，查詢結果不會被寫回快取，而只是移除過時項目不影響其他寫入。

package identity

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

var cacheNow = time.Date(2026, 12, 7, 6, 0, 0, 0, time.UTC)

func cacheEntry(token string) cachedSession {
	return cachedSession{
		tokenHash:  token,
		principal:  principal.Principal{Kind: principal.KindGuest, SessionID: uuid.New()},
		lastSeenAt: cacheNow,
		expiresAt:  cacheNow.Add(time.Hour),
		loadedAt:   cacheNow,
	}
}

func TestSessionCache_EvictsLeastRecentlyUsed(t *testing.T) {
	c := newSessionCache(2, time.Minute)
	a, b, d := cacheEntry("a"), cacheEntry("b"), cacheEntry("d")
	c.put(a, c.generation())
	c.put(b, c.generation())
	_, ok := c.get("a", cacheNow)
	require.True(t, ok)

	c.put(d, c.generation())

	_, ok = c.get("b", cacheNow)
	require.False(t, ok, "b 最久沒用，被淘汰")
	_, ok = c.get("a", cacheNow)
	require.True(t, ok)
	_, ok = c.get("d", cacheNow)
	require.True(t, ok)
	_, ok = c.lastSeen(b.principal.SessionID)
	require.False(t, ok, "淘汰時兩個索引都要移除")
}

func TestSessionCache_ExpiresAfterTTLOrSessionExpiry(t *testing.T) {
	c := newSessionCache(10, 30*time.Second)
	short := cacheEntry("short")
	short.expiresAt = cacheNow.Add(10 * time.Second)
	c.put(cacheEntry("long"), c.generation())
	c.put(short, c.generation())

	_, ok := c.get("short", cacheNow.Add(10*time.Second))
	require.False(t, ok, "session 到期後讀不到")
	_, ok = c.get("long", cacheNow.Add(29*time.Second))
	require.True(t, ok)
	_, ok = c.get("long", cacheNow.Add(30*time.Second))
	require.False(t, ok, "TTL 到了讀不到")
}

func TestSessionCache_ForgetExtendAndClear(t *testing.T) {
	c := newSessionCache(10, time.Minute)
	a, b := cacheEntry("a"), cacheEntry("b")
	c.put(a, c.generation())
	c.put(b, c.generation())

	c.extended(a.principal.SessionID, cacheNow.Add(time.Minute), cacheNow.Add(2*time.Hour))
	seen, ok := c.lastSeen(a.principal.SessionID)
	require.True(t, ok)
	require.Equal(t, cacheNow.Add(time.Minute), seen)
	_, ok = c.get("a", cacheNow.Add(59*time.Second))
	require.True(t, ok)

	c.forget(a.principal.SessionID)
	_, ok = c.get("a", cacheNow)
	require.False(t, ok)
	_, ok = c.get("b", cacheNow)
	require.True(t, ok)

	c.clear()
	_, ok = c.get("b", cacheNow)
	require.False(t, ok)
	c.forget(b.principal.SessionID)
}

func TestSessionCache_ReplacesSameToken(t *testing.T) {
	c := newSessionCache(10, time.Minute)
	first := cacheEntry("a")
	c.put(first, c.generation())
	second := cacheEntry("a")

	c.put(second, c.generation())

	got, ok := c.get("a", cacheNow)
	require.True(t, ok)
	require.Equal(t, second.principal.SessionID, got.principal.SessionID)
	_, ok = c.lastSeen(first.principal.SessionID)
	require.False(t, ok)
}

func TestSessionCache_DropsPutAfterConcurrentForgetOrClear(t *testing.T) {
	for name, invalidate := range map[string]func(c *sessionCache, e cachedSession){
		"forget same session":    func(c *sessionCache, e cachedSession) { c.forget(e.principal.SessionID) },
		"forget another session": func(c *sessionCache, _ cachedSession) { c.forget(uuid.New()) },
		"clear":                  func(c *sessionCache, _ cachedSession) { c.clear() },
	} {
		t.Run(name, func(t *testing.T) {
			c := newSessionCache(10, time.Minute)
			e := cacheEntry("a")
			gen := c.generation() // 查資料庫之前取得
			invalidate(c, e)      // 查詢期間發生撤銷

			c.put(e, gen)

			_, ok := c.get("a", cacheNow)
			require.False(t, ok, "查詢期間發生過刪除，查到的結果可能已過期，不能寫入")
			c.put(e, c.generation())
			_, ok = c.get("a", cacheNow)
			require.True(t, ok, "下一次查詢可以正常寫入")
		})
	}
}

func TestSessionCache_DropDoesNotInvalidatePendingPut(t *testing.T) {
	c := newSessionCache(10, time.Minute)
	stale, e := cacheEntry("stale"), cacheEntry("a")
	c.put(stale, c.generation())
	gen := c.generation()

	c.drop(stale.principal.SessionID)
	c.put(e, gen)

	_, ok := c.get("stale", cacheNow)
	require.False(t, ok)
	_, ok = c.get("a", cacheNow)
	require.True(t, ok, "移除過時項目不是撤銷，進行中的寫入照常生效")
}
