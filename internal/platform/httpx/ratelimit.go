// 用途：HTTP 限流中介層。依路由宣告的限流類別（docs/framework/07 §6）判斷要不要放行，
// 超過時回 429 REQUEST_RATE_LIMITED 並附 Retry-After 標頭。

package httpx

import (
	"context"
	"math"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/platform/ratelimit"
)

// RateLimiter 是限流判斷，由 *ratelimit.Limiter 實作。
type RateLimiter interface {
	Allow(ctx context.Context, class ratelimit.Class, subject string) (ratelimit.Decision, error)
}

// rateLimitClass 回傳路由的限流類別；沒宣告時 GET、HEAD 用 query，其他用 write。
func rateLimitClass(rt Route) ratelimit.Class {
	if rt.RateLimit != "" {
		return rt.RateLimit
	}
	if rt.Method == http.MethodGet || rt.Method == http.MethodHead {
		return ratelimit.Query
	}
	return ratelimit.Write
}

// rateLimit 回傳套用 class 的中介層。有 session 時以帳號計算，沒有時以來源 IP 計算；
// 標示「依 IP」的類別（login 等）一律以來源 IP 計算。
func rateLimit(class ratelimit.Class, opts MountOptions) gin.HandlerFunc {
	return func(c *gin.Context) {
		d, err := opts.Limiter.Allow(c.Request.Context(), class, rateLimitSubject(c.Request, class, opts.TrustedProxyHops))
		if err != nil {
			opts.Errors.Abort(c, err)
			return
		}
		if !d.Allowed {
			c.Header("Retry-After", strconv.Itoa(retryAfterSeconds(d)))
			opts.Errors.Abort(c, apperr.ErrRateLimited)
			return
		}
		c.Next()
	}
}

// rateLimitSubject 決定限流要算在誰身上：帳號用 "a:<account_id>"，來源 IP 用 "ip:<key>"。
func rateLimitSubject(r *http.Request, class ratelimit.Class, trustedProxyHops int) string {
	if p := principal.From(r.Context()); p.HasSession() && !class.ByIP() {
		return "a:" + p.AccountID.String()
	}
	return "ip:" + ClientKey(ClientIP(r, trustedProxyHops))
}

// retryAfterSeconds 把等待時間無條件進位成整數秒，至少 1 秒。
func retryAfterSeconds(d ratelimit.Decision) int {
	return max(1, int(math.Ceil(d.RetryAfter.Seconds())))
}
