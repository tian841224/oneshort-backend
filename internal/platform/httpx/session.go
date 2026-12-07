// 用途：從 session cookie 解析登入者（Principal），在有活動時延展 session 並重設 cookie 期限
// （由 Mount 放進每個路由的處理鏈）；以及寫入、清除 session cookie 的共用函式，cookie 屬性只在這裡定義。

package httpx

import (
	"container/list"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/clock"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

// SessionCookieName 是唯一用來識別使用者身分的 cookie。
const SessionCookieName = "oneshort_session"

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

// session 把 session cookie 解析成登入者（Principal），並記錄這次請求是 session 的活動。
// resolver 必須非 nil（由 Mount 檢查）；Resolve 失敗時當成系統內部錯誤。
// 延展失敗不影響這次請求，只記 log：期限晚一點延展不會讓 session 立即失效。
// 延展成功時以同一個 token 重設 cookie 期限；token 沒換，所以不加 X-Oneshort-Session。
func session(resolver principal.Resolver, ew ErrorWriter, guard *invalidSessionGuard, trustedProxyHops int) gin.HandlerFunc {
	return func(c *gin.Context) {
		token, err := c.Cookie(SessionCookieName)
		if err != nil || token == "" {
			c.Next()
			return
		}
		ipKey := ClientKey(ClientIP(c.Request, trustedProxyHops))
		if allowed, retryAfter := guard.check(ipKey); !allowed {
			ew.Abort(c, apperr.ErrRateLimited.WithRetryAfter(retryAfter))
			return
		}
		ctx := c.Request.Context()
		p, err := resolver.Resolve(ctx, token)
		if err != nil {
			ew.Abort(c, err)
			return
		}
		if !p.HasSession() {
			guard.record(ipKey)
		} else {
			ext, err := resolver.Touch(ctx, p.SessionID)
			switch {
			case err != nil:
				ew.logger().WarnContext(ctx, "延展 session 失敗",
					slog.String("request_id", RequestIDFrom(ctx)),
					slog.String("account_id", p.AccountID.String()),
					slog.Any("error", err),
				)
			case ext.Extended:
				SetSessionCookie(c, token, ext.CookieMaxAge)
			}
		}
		c.Request = c.Request.WithContext(principal.With(ctx, p))
		c.Next()
	}
}

// SetSessionCookie 寫入 session cookie：HttpOnly、Secure、Path=/、SameSite=Lax（各環境前後端同站）。
// 若同一回應先前已寫入 session cookie（例如中介層延展時重設的），會先移除再寫入，避免出現兩個 Set-Cookie。
func SetSessionCookie(c *gin.Context, token string, maxAge time.Duration) {
	stripSessionCookie(c)
	http.SetCookie(c.Writer, &http.Cookie{
		Name:     SessionCookieName,
		Value:    token,
		Path:     "/",
		MaxAge:   int(maxAge / time.Second),
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
	})
}

// ClearSessionCookie 要求瀏覽器立即刪除 session cookie（Max-Age=0），屬性與寫入時相同。
// 同一個回應裡先前寫入的 session cookie 會先移除，回應只留下刪除指令。
func ClearSessionCookie(c *gin.Context) {
	stripSessionCookie(c)
	http.SetCookie(c.Writer, &http.Cookie{
		Name:     SessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
	})
}

// stripSessionCookie 移除回應標頭中既有的 session cookie，保留其他 cookie。
func stripSessionCookie(c *gin.Context) {
	h := c.Writer.Header()
	kept := slices.DeleteFunc(slices.Clone(h.Values("Set-Cookie")), func(v string) bool {
		return strings.HasPrefix(v, SessionCookieName+"=")
	})
	h.Del("Set-Cookie")
	for _, v := range kept {
		h.Add("Set-Cookie", v)
	}
}
