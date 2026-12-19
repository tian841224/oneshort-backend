// 用途：HTTP 限流中介層。依路由宣告的限流類別判斷要不要放行，
// 超過時回 429 REQUEST_RATE_LIMITED 並附 Retry-After 標頭。

package httpx

import (
	"context"
	"net/http"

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
		d, err := opts.Limiter.Allow(c.Request.Context(), class, RateLimitSubject(c.Request, class, opts.TrustedProxyHops))
		if err != nil {
			opts.Errors.Abort(c, err)
			return
		}
		if !d.Allowed {
			opts.Errors.Abort(c, apperr.ErrRateLimited.WithRetryAfter(d.RetryAfter))
			return
		}
		c.Next()
	}
}

// RateLimitSubject 決定限流要算在誰身上（模組另外扣同一類別的額度時也用它，與路由層共用計數）：帳號用 "a:<account_id>"，來源 IP 用 "ip:<key>"。
func RateLimitSubject(r *http.Request, class ratelimit.Class, trustedProxyHops int) string {
	if p := principal.From(r.Context()); p.HasSession() && !class.ByIP() {
		return "a:" + p.AccountID.String()
	}
	return "ip:" + ClientKey(ClientIP(r, trustedProxyHops))
}
