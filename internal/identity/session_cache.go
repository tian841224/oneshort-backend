// 用途：每個 api 實例自己的 session 快取（LRU + TTL），讓多數請求不必查資料庫就能解析登入者。
// 只快取有效的 session；撤銷時由 rt:control 廣播刪除，漏掉廣播時最多在 TTL 後重新讀取資料庫。

package identity

import (
	"container/list"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

// cachedSession 是一筆快取的 session。
type cachedSession struct {
	tokenHash  string
	principal  principal.Principal
	lastSeenAt time.Time
	expiresAt  time.Time
	loadedAt   time.Time
}

// sessionCache 是有容量上限的 LRU；項目在 loadedAt + ttl 或 session 的 expiresAt 之後失效。
// 可同時被多個 goroutine 使用。
//
// 快取版本：每次撤銷（forget 或 clear）都讓版本加一。呼叫端在查資料庫之前先取得版本，put 時版本已變就不寫入：
// 否則查詢期間剛被撤銷的 session 會在 forget 之後才被寫進快取，在 TTL 內繼續被接受。
// 只是內容過時（不是撤銷）的項目用 drop 移除，不改版本，避免作廢其他進行中的寫入。
type sessionCache struct {
	mu        sync.Mutex
	capacity  int
	ttl       time.Duration
	gen       uint64
	order     *list.List // 前端是最近使用的項目，元素值是 *cachedSession
	byToken   map[string]*list.Element
	bySession map[uuid.UUID]*list.Element
	byAccount map[uuid.UUID]map[uuid.UUID]*list.Element
}

func newSessionCache(capacity int, ttl time.Duration) *sessionCache {
	return &sessionCache{
		capacity:  capacity,
		ttl:       ttl,
		order:     list.New(),
		byToken:   make(map[string]*list.Element),
		bySession: make(map[uuid.UUID]*list.Element),
		byAccount: make(map[uuid.UUID]map[uuid.UUID]*list.Element),
	}
}

// get 回傳 tokenHash 在 now 時仍有效的快取項目；失效的項目會被移除。
func (c *sessionCache) get(tokenHash string, now time.Time) (cachedSession, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.byToken[tokenHash]
	if !ok {
		return cachedSession{}, false
	}
	e := el.Value.(*cachedSession)
	if !now.Before(e.loadedAt.Add(c.ttl)) || !now.Before(e.expiresAt) {
		c.remove(el)
		return cachedSession{}, false
	}
	c.order.MoveToFront(el)
	return *e, true
}

// generation 回傳目前的快取版本，在查資料庫之前取得，之後傳給 put。
func (c *sessionCache) generation() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.gen
}

// put 放入或取代一筆項目；超過容量時淘汰最久沒用的項目。
// gen 與目前版本不同（取得 gen 之後發生過 forget 或 clear）時不寫入。
func (c *sessionCache) put(e cachedSession, gen uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if gen != c.gen {
		return
	}
	if el, ok := c.byToken[e.tokenHash]; ok {
		c.remove(el)
	}
	if el, ok := c.bySession[e.principal.SessionID]; ok {
		c.remove(el)
	}
	el := c.order.PushFront(&e)
	c.byToken[e.tokenHash] = el
	c.bySession[e.principal.SessionID] = el
	acctMap := c.byAccount[e.principal.AccountID]
	if acctMap == nil {
		acctMap = make(map[uuid.UUID]*list.Element)
		c.byAccount[e.principal.AccountID] = acctMap
	}
	acctMap[e.principal.SessionID] = el
	for c.order.Len() > c.capacity {
		c.remove(c.order.Back())
	}
}

// lastSeen 回傳快取中 sessionID 的帳號種類與上次寫入資料庫的活動時間；不在快取時 ok 為 false。
func (c *sessionCache) lastSeen(sessionID uuid.UUID) (kind principal.Kind, seenAt time.Time, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.bySession[sessionID]
	if !ok {
		return "", time.Time{}, false
	}
	e := el.Value.(*cachedSession)
	return e.principal.Kind, e.lastSeenAt, true
}

// extended 在資料庫延展成功後更新快取中的活動時間與到期時間。
func (c *sessionCache) extended(sessionID uuid.UUID, seenAt, expiresAt time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.bySession[sessionID]; ok {
		e := el.Value.(*cachedSession)
		e.lastSeenAt, e.expiresAt = seenAt, expiresAt
	}
}

// drop 移除 sessionID 的項目，不影響進行中的 put；用於內容過時、需要重新讀取的項目。
func (c *sessionCache) drop(sessionID uuid.UUID) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.bySession[sessionID]; ok {
		c.remove(el)
	}
}

// forget 在 session 被撤銷時呼叫：移除項目，並讓進行中的 put 作廢（項目不在快取時也一樣）。
func (c *sessionCache) forget(sessionID uuid.UUID) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gen++
	if el, ok := c.bySession[sessionID]; ok {
		c.remove(el)
	}
}

// forgetAccount 在帳號資料或目前角色變更時呼叫：移除該帳號所有快取項目，並讓進行中的 put 作廢。
func (c *sessionCache) forgetAccount(accountID uuid.UUID) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gen++
	entries := c.byAccount[accountID]
	delete(c.byAccount, accountID)
	for _, el := range entries {
		c.remove(el)
	}
}

// clear 移除所有項目，並讓進行中的 put 作廢。
func (c *sessionCache) clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gen++
	c.order.Init()
	clear(c.byToken)
	clear(c.bySession)
	clear(c.byAccount)
}

// remove 移除一個元素；呼叫端必須持有鎖。
func (c *sessionCache) remove(el *list.Element) {
	e := c.order.Remove(el).(*cachedSession)
	delete(c.byToken, e.tokenHash)
	delete(c.bySession, e.principal.SessionID)
	if acctMap := c.byAccount[e.principal.AccountID]; acctMap != nil {
		delete(acctMap, e.principal.SessionID)
		if len(acctMap) == 0 {
			delete(c.byAccount, e.principal.AccountID)
		}
	}
}
