// 用途：從 session cookie 解析登入者（Principal），在有活動時延展 session 並重設 cookie 期限
// （由 Mount 放進每個路由的處理鏈），並集中定義寫入、清除 session cookie 的共用函式與 cookie 屬性。

package httpx

import (
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

// SessionCookieName 是唯一用來識別使用者身分的 cookie。
const SessionCookieName = "oneshort_session"

// SessionChangedHeader 的值為 changed，告訴前端 session token 已換發或清除，要重建 WebSocket。
const SessionChangedHeader = "X-Oneshort-Session"

// session 把 session cookie 解析成登入者（Principal），並記錄這次請求是 session 的活動。
// resolver 必須非 nil（由 Mount 檢查）；Resolve 失敗時中止請求。anonymousOnOutage 為 true 時，
// 暫時無法驗證 session 改以匿名身分繼續，不動 cookie，恢復後仍是登入狀態。
// 延展失敗不影響這次請求，只記 log：期限晚一點延展不會讓 session 立即失效。
// 延展成功時以同一個 token 重設 cookie 期限，不加 X-Oneshort-Session。
// 登入流程自行決定是否換發憑證，避免已在其他分頁完成登入後又收到舊 cookie。
func session(resolver principal.Resolver, parser *principal.SessionParser, ew ErrorWriter, trustedProxyHops int, explicitSessionCookie, anonymousOnOutage bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		token, err := c.Cookie(SessionCookieName)
		if err != nil || token == "" {
			c.Next()
			return
		}
		ipKey := ClientKey(ClientIP(c.Request, trustedProxyHops))
		ctx := c.Request.Context()
		p, err := parser.Resolve(ctx, token, ipKey)
		if anonymousOnOutage && errors.Is(err, apperr.ErrSessionVerifying) {
			ew.logger().WarnContext(ctx, "暫時無法驗證 session，以匿名身分處理公開讀取",
				slog.String("request_id", RequestIDFrom(ctx)),
				slog.Any("error", err),
			)
			c.Next()
			return
		}
		if err != nil {
			ew.Abort(c, err)
			return
		}
		if p.HasSession() {
			ext, err := resolver.Touch(ctx, p.SessionID)
			switch {
			case err != nil:
				ew.logger().WarnContext(ctx, "延展 session 失敗",
					slog.String("request_id", RequestIDFrom(ctx)),
					slog.String("account_id", p.AccountID.String()),
					slog.Any("error", err),
				)
			case ext.Extended && !explicitSessionCookie:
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
		MaxAge:   cookieMaxAgeSeconds(maxAge),
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
	})
}

// cookieMaxAgeSeconds 把剩餘時間無條件進位到整秒且至少 1 秒；
// Max-Age 為 0 時 net/http 不輸出這個屬性，瀏覽器會把 cookie 當成關閉即失效的 session cookie。
func cookieMaxAgeSeconds(maxAge time.Duration) int {
	secs := int((maxAge + time.Second - 1) / time.Second)
	return max(secs, 1)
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
