// 用途：定義 API 路由（Route）、權限等級（public／session／member／admin）與限流類別，
// 把各模組的路由掛到 Gin 上，並在執行 handler 前依序檢查權限、套用限流。

package httpx

import (
	"fmt"

	"github.com/gin-gonic/gin"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/platform/ratelimit"
)

// Access 是路由的粗略權限等級。每個路由都必須宣告，未填或非法值會在啟動時失敗。
type Access string

// 權限等級：public 任何人、session 要有身分（訪客或會員）、member 要是會員、admin 要是管理員。
const (
	AccessPublic  Access = "public"
	AccessSession Access = "session"
	AccessMember  Access = "member"
	AccessAdmin   Access = "admin"
)

// HandlerFunc 是回傳 error 而不自己寫錯誤回應的 Gin handler，
// 這樣所有失敗都由 ErrorWriter 統一輸出成 problem+json。
type HandlerFunc func(c *gin.Context) error

// Route 是一個 API。Path 用 Gin 的寫法、相對於 API 前綴，例如 "/parties/:partyId"。
// RateLimit 是限流類別；不填時 GET、HEAD 用 query，其他用 write。
type Route struct {
	Method    string
	Path      string
	Access    Access
	RateLimit ratelimit.Class
	Handler   HandlerFunc
}

// MountOptions 是 Mount 需要的共用元件。Resolver 與 Limiter 必填。
type MountOptions struct {
	Errors           ErrorWriter
	Resolver         principal.Resolver // 把 session cookie 解析成登入者
	Limiter          RateLimiter
	TrustedProxyHops int // 用來取得來源 IP（環境設定 HTTP.TrustedProxyHops）
}

// NewEngine 回傳設定好的 Gin engine：404／405 也回 problem+json，不輸出除錯訊息。
// middleware 必須在註冊路由之前用 Use 加入。
func NewEngine(ew ErrorWriter) *gin.Engine {
	gin.SetMode(gin.ReleaseMode)
	e := gin.New()
	e.HandleMethodNotAllowed = true
	e.RedirectTrailingSlash = false
	e.RedirectFixedPath = false
	// 使用者 IP 一律由 ClientIP 取得，不用 Gin 內建的。
	_ = e.SetTrustedProxies(nil)
	e.NoRoute(func(c *gin.Context) { ew.Abort(c, apperr.ErrRouteNotFound) })
	e.NoMethod(func(c *gin.Context) { ew.Abort(c, apperr.ErrMethodNotAllowed) })
	return e
}

// Mount 把路由註冊到 group。每個路由依序解析 session、檢查權限等級、套用限流，再執行 handler，
// 並輸出 handler 回傳的錯誤。session 只在比對到路由後才解析，不存在的路徑與方法不查登入者。
// 缺少解析器或限流器、權限等級或限流類別不合法時回傳錯誤（啟動失敗）。
func Mount(group gin.IRoutes, opts MountOptions, routes []Route) error {
	if opts.Resolver == nil {
		return fmt.Errorf("httpx: Mount requires a session resolver")
	}
	if opts.Limiter == nil {
		return fmt.Errorf("httpx: Mount requires a rate limiter")
	}
	ew := opts.Errors
	for _, rt := range routes {
		if err := validAccess(rt.Access); err != nil {
			return fmt.Errorf("httpx: %s %s: %w", rt.Method, rt.Path, err)
		}
		if rt.Handler == nil {
			return fmt.Errorf("httpx: %s %s: nil handler", rt.Method, rt.Path)
		}
		class := rateLimitClass(rt)
		if !class.Valid() {
			return fmt.Errorf("httpx: %s %s: unknown rate limit class %q", rt.Method, rt.Path, class)
		}
		group.Handle(rt.Method, rt.Path,
			session(opts.Resolver, ew),
			requireAccess(rt.Access, ew),
			rateLimit(class, opts),
			handle(rt.Handler, ew),
		)
	}
	return nil
}

// validAccess 檢查權限等級是否為合法值。
func validAccess(a Access) error {
	switch a {
	case AccessPublic, AccessSession, AccessMember, AccessAdmin:
		return nil
	default:
		return fmt.Errorf("invalid access %q", a)
	}
}

// requireAccess 回傳檢查權限等級的 middleware。
func requireAccess(a Access, ew ErrorWriter) gin.HandlerFunc {
	return func(c *gin.Context) {
		if err := CheckAccess(a, principal.From(c.Request.Context())); err != nil {
			ew.Abort(c, err)
			return
		}
		c.Next()
	}
}

// handle 把 HandlerFunc 包成 Gin handler，有錯誤時交給 ErrorWriter 輸出。
func handle(h HandlerFunc, ew ErrorWriter) gin.HandlerFunc {
	return func(c *gin.Context) {
		if err := h(c); err != nil {
			ew.Abort(c, err)
		}
	}
}

// CheckAccess 檢查粗略權限等級。「能不能操作某一筆資料」這種細部授權
// 由各模組的 domain policy 判斷。
func CheckAccess(a Access, p principal.Principal) error {
	switch a {
	case AccessPublic:
		return nil
	case AccessSession:
		if !p.HasSession() {
			return apperr.ErrSessionRequired
		}
	case AccessMember:
		if !p.HasSession() {
			return apperr.ErrSessionRequired
		}
		if !p.IsMember() {
			return apperr.ErrMemberRequired
		}
	case AccessAdmin:
		if !p.HasSession() {
			return apperr.ErrSessionRequired
		}
		if !p.IsAdmin {
			return apperr.ErrAdminRequired
		}
	default:
		return apperr.ErrInternal.WithCause(fmt.Errorf("unknown access %q", a))
	}
	return nil
}
