// 用途：所有 HTTP 請求都會經過的 middleware（中介層）：產生 request ID、記錄存取 log 與指標、
// 攔截 panic、加上安全性標頭、限制 body 大小、CORS 與來源檢查、從 cookie 解析登入者。

package httpx

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

// requestInfo 由 RequestID 建立，供 log、監控指標與 ErrorWriter 讀取。
type requestInfo struct {
	id    string
	route string // 例如 "GET /api/v3/parties/:partyId"（路由樣板，不是實際路徑）
}

// infoKey 是 requestInfo 在 context 裡的 key。
type infoKey struct{}

// info 從 context 取出 requestInfo；不在 HTTP 請求中時回傳 nil。
func info(ctx context.Context) *requestInfo {
	ri, _ := ctx.Value(infoKey{}).(*requestInfo)
	return ri
}

// RequestIDFrom 回傳 request ID（不在 HTTP 請求中時回傳空字串）。
func RequestIDFrom(ctx context.Context) string {
	if ri := info(ctx); ri != nil {
		return ri.id
	}
	return ""
}

// RouteFrom 回傳比對到的路由樣板；沒有比對到時回傳 "unmatched"。
func RouteFrom(ctx context.Context) string {
	if ri := info(ctx); ri != nil && ri.route != "" {
		return ri.route
	}
	return "unmatched"
}

// validRequestID 是可接受的前端自帶 X-Request-ID 格式。
var validRequestID = regexp.MustCompile(`^[A-Za-z0-9._-]{8,64}$`)

// RequestID 沿用前端帶來的合法 X-Request-ID，否則自動產生一個，並放回回應標頭；
// 同時記下比對到的路由樣板（"GET /api/v3/parties/:partyId"）給 log 與監控指標使用。
func RequestID() gin.HandlerFunc {
	return func(c *gin.Context) {
		id := c.GetHeader("X-Request-ID")
		if !validRequestID.MatchString(id) {
			id = uuid.Must(uuid.NewV7()).String()
		}
		c.Header("X-Request-ID", id)
		ri := &requestInfo{id: id}
		if p := c.FullPath(); p != "" {
			ri.route = c.Request.Method + " " + p
		}
		c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), infoKey{}, ri))
		c.Next()
	}
}

// Observer 在每個請求結束時被呼叫一次（用於寫 log、記錄指標）。
type Observer func(r *http.Request, route string, status int, elapsed time.Duration)

// Observe 在請求結束後呼叫每個 observer。
func Observe(observers ...Observer) gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		c.Next()
		for _, o := range observers {
			o(c.Request, RouteFrom(c.Request.Context()), c.Writer.Status(), time.Since(start))
		}
	}
}

// AccessLog 是每個請求寫一行存取 log 的 Observer。
func AccessLog(logger *slog.Logger) Observer {
	return func(r *http.Request, route string, status int, elapsed time.Duration) {
		attrs := []any{
			slog.String("request_id", RequestIDFrom(r.Context())),
			slog.String("method", r.Method),
			slog.String("route", route),
			slog.Int("status", status),
			slog.Int64("duration_ms", elapsed.Milliseconds()),
		}
		if p := principal.From(r.Context()); p.HasSession() {
			attrs = append(attrs, slog.String("account_id", p.AccountID.String()))
		}
		logger.InfoContext(r.Context(), "HTTP 請求", attrs...)
	}
}

// Recover 攔截 panic，回 500 錯誤並把呼叫堆疊寫進 log，避免整個程式當掉。
func Recover(ew ErrorWriter) gin.HandlerFunc {
	return func(c *gin.Context) {
		defer func() {
			if v := recover(); v != nil {
				if err, ok := v.(error); ok && errors.Is(err, http.ErrAbortHandler) {
					panic(v)
				}
				ew.logger().ErrorContext(c.Request.Context(), "處理請求時發生 panic",
					slog.String("request_id", RequestIDFrom(c.Request.Context())),
					slog.Any("panic", v),
					slog.String("stack", string(debug.Stack())),
				)
				ew.Abort(c, apperr.ErrInternal)
			}
		}()
		c.Next()
	}
}

// SecurityHeaders 在每個回應加上 docs/framework/07 §5.1 規定的安全性標頭。
// hsts 為 true 時加上 Strict-Transport-Security（demo 與 production 走 HTTPS）。
// API 文件有宣告時，handler 可以覆寫 Cache-Control。
func SecurityHeaders(hsts bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		h := c.Writer.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cross-Origin-Resource-Policy", "same-site")
		h.Set("Cache-Control", "no-store")
		if hsts {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		c.Next()
	}
}

// BodyLimit 限制請求 body 大小。超過時讀取會失敗，BindJSON 會回 REQUEST_BODY_TOO_LARGE。
func BodyLimit(maxBytes int64, ew ErrorWriter) gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.Request.ContentLength > maxBytes {
			ew.Abort(c, apperr.ErrBodyTooLarge)
			return
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxBytes)
		c.Next()
	}
}

// IsBodyTooLarge 回報讀取是否因超過 BodyLimit 而失敗。
func IsBodyTooLarge(err error) bool {
	var mbe *http.MaxBytesError
	return errors.As(err, &mbe)
}

// CORS 回應允許來源的預檢請求（preflight），並拒絕帶有不允許 Origin 的寫入請求
// （防 CSRF；docs/framework/07 §5）。沒有 Origin 標頭的請求（伺服器對伺服器，例如 webhook）直接放行。
func CORS(allowed []string, ew ErrorWriter) gin.HandlerFunc {
	return func(c *gin.Context) {
		origin := c.GetHeader("Origin")
		ok := origin != "" && slices.Contains(allowed, strings.TrimRight(origin, "/"))
		h := c.Writer.Header()
		if ok {
			h.Set("Access-Control-Allow-Origin", origin)
			h.Set("Access-Control-Allow-Credentials", "true")
			h.Set("Access-Control-Expose-Headers", "X-Request-ID, X-Oneshort-Session, Retry-After")
			h.Add("Vary", "Origin")
		}
		if c.Request.Method == http.MethodOptions && c.GetHeader("Access-Control-Request-Method") != "" {
			if !ok {
				ew.Abort(c, apperr.ErrOriginRejected)
				return
			}
			h.Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE")
			h.Set("Access-Control-Allow-Headers", "Content-Type, Idempotency-Key, X-Request-ID")
			h.Set("Access-Control-Max-Age", "7200")
			c.AbortWithStatus(http.StatusNoContent)
			return
		}
		if origin != "" && !ok && !isSafeMethod(c.Request.Method) {
			ew.Abort(c, apperr.ErrOriginRejected)
			return
		}
		c.Next()
	}
}

// isSafeMethod 回報是否為不會修改資料的 HTTP 方法。
func isSafeMethod(m string) bool {
	return m == http.MethodGet || m == http.MethodHead || m == http.MethodOptions
}

// SessionCookieName 是唯一用來識別使用者身分的 cookie（docs/design/02 §3）。
const SessionCookieName = "oneshort_session"

// Session 把 session cookie 解析成登入者（Principal）。resolver 為 nil（Phase 1 之前）時
// 所有請求都是匿名。resolver 回傳錯誤時當成系統內部錯誤。
func Session(resolver principal.Resolver, ew ErrorWriter) gin.HandlerFunc {
	return func(c *gin.Context) {
		if resolver == nil {
			c.Next()
			return
		}
		token, err := c.Cookie(SessionCookieName)
		if err != nil || token == "" {
			c.Next()
			return
		}
		p, err := resolver.Resolve(c.Request.Context(), token)
		if err != nil {
			ew.Abort(c, err)
			return
		}
		c.Request = c.Request.WithContext(principal.With(c.Request.Context(), p))
		c.Next()
	}
}
