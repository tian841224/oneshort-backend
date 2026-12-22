// 用途：定義 API 路由（Route）、權限等級（public／session／member／admin）與限流類別，
// 把各模組的路由掛到 Gin 上，並在執行 handler 前檢查權限、套用限流與處理冪等鍵。

package httpx

import (
	"fmt"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/clock"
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
	// ExplicitSessionCookie 由處理函式決定是否換發或清除憑證。
	// 中介層照常記錄活動，但限流或拒絕請求時也不回寫舊 session cookie。
	ExplicitSessionCookie bool
	// IdempotentWithSession 讓依 IP 限流的公開寫入路由在有 session 時處理冪等鍵。
	// 設在其他路由時，Mount 會回傳錯誤。
	IdempotentWithSession bool
	// AuthorizeReplay 在重放已完成的相同請求前檢查當前權限。只回傳錯誤，不執行寫入或輸出回應。
	AuthorizeReplay HandlerFunc
	// ReplayVersion 區分無法相互重放的回應契約。空值保留原有的請求識別方式。
	ReplayVersion string
	// VerifyWebhook 驗證伺服器送來的公開 POST，只回傳錯誤，不執行業務操作或寫入回應。
	// 宣告後可省略 Origin，不解析 session 或冪等鍵。驗證通過後才依 IP 限流。
	VerifyWebhook HandlerFunc

	// 以下欄位宣告請求與回應的型別，值一律填型別的零值（例如 createRequest{}），
	// 供契約匯出器產生 OpenAPI，不影響執行期行為。
	// Request 是 JSON body；POST、PUT、PATCH 必填，不讀 body 時填 NoBody{}。
	Request any
	// Query 是查詢參數 struct（form tag）；URI 是路徑參數 struct（uri tag）。
	Query any
	URI   any
	// Response 是成功回應的 body；回應無內容時填 NoContent{}。
	Response any
	// Status 是成功狀態碼，省略時 NoContent 為 204、其餘為 200。
	// 同一型別會依情況回不同成功狀態碼時改填 Statuses。
	Status   int
	Statuses []int
	// Errors 宣告在 problem+json 之外多帶欄位的錯誤回應，鍵是 HTTP 狀態碼。
	Errors map[int]any
	// SessionChanged 宣告成功回應會帶 SessionChangedHeader（handler 換發或清除 session 時自行加上）。
	SessionChanged bool
	// SessionChangedStatus 限定會換發或清除 session 的成功狀態碼，省略時適用所有成功回應。
	SessionChangedStatus int
	// SessionClearedOnForbidden 表示 403 也可能清除原 session，實際清除時才帶 SessionChangedHeader。
	SessionClearedOnForbidden bool
}

// AcceptsIdempotencyKey 回報 Mount 是否替這條路由處理 Idempotency-Key：webhook 與讀取不處理，
// 依 IP 限流的公開寫入要啟用 IdempotentWithSession 才處理。請求還要帶有 session，鍵才生效。
// 會換發或清除 session 的路由也不處理，因為重放無法還原原本的 Set-Cookie。
func (rt Route) AcceptsIdempotencyKey() bool {
	if rt.VerifyWebhook != nil || rt.SessionChanged || !isWriteMethod(rt.Method) {
		return false
	}
	publicByIP := rt.Access == AccessPublic && rateLimitClass(rt).ByIP()
	return !publicByIP || rt.IdempotentWithSession
}

// NoBody 宣告寫入路由不讀取請求 body。
type NoBody struct{}

// NoContent 宣告路由成功時不回傳 body。
type NoContent struct{}

// Image 宣告路由成功時回傳圖片原始內容（PNG、JPEG、GIF 或 WebP），不是 JSON。
type Image struct{}

// MountOptions 是 Mount 需要的共用元件。Resolver 與 Limiter 必填。
type MountOptions struct {
	Errors           ErrorWriter
	Resolver         principal.Resolver       // 把 session cookie 解析成登入者
	SessionParser    *principal.SessionParser // 與 WebSocket 握手共用，獨立掛載時可省略
	Limiter          RateLimiter
	Idempotency      IdempotencyStore // 可選；未提供時忽略 Idempotency-Key
	Clock            clock.Clock      // 可選；未提供時使用系統時鐘
	TrustedProxyHops int              // 用來取得來源 IP（環境設定 HTTP.TrustedProxyHops）
	Contract         ContractChecker  // 只在測試設定，核對綁定與回應是否符合路由宣告與契約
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

type routeKey struct {
	method string
	path   string
}

// MountWithCORS 在掛載任何路由前設定全域 CORS。只允許已掛載且有驗證的 webhook 省略 Origin。
func MountWithCORS(engine *gin.Engine, prefix string, opts MountOptions, routes []Route, allowed []string) error {
	webhooks := make(map[routeKey]bool)
	engine.Use(cors(allowed, opts.Errors, webhooks))
	group := engine.Group(prefix)
	if err := Mount(group, opts, routes); err != nil {
		return err
	}
	for _, rt := range routes {
		if rt.VerifyWebhook != nil {
			// 由 Gin 套用註冊路由時的前綴與尾斜線規則，對應請求的 FullPath。
			webhooks[routeKey{rt.Method, group.Group(rt.Path).BasePath()}] = true
		}
	}
	return nil
}

// Mount 把路由註冊到 group。Webhook 使用自己的驗證，不採用 session。
// 一般路由中，依 IP 限流的公開路由先限流再解析 session，
// 其餘路由在解析 session 並檢查權限後才限流。重放與執行 handler 都須先通過限流與權限檢查。
// 缺少解析器或限流器、路由設定不合法時回傳錯誤（啟動失敗）。
func Mount(group gin.IRoutes, opts MountOptions, routes []Route) error {
	if opts.Resolver == nil {
		return fmt.Errorf("httpx: Mount 必須提供 session 解析器")
	}
	if opts.Limiter == nil {
		return fmt.Errorf("httpx: Mount 必須提供限流器")
	}
	ew := opts.Errors
	parser := opts.SessionParser
	if parser == nil {
		clk := opts.Clock
		if clk == nil {
			clk = clock.System{}
		}
		parser = principal.NewSessionParser(opts.Resolver, clk)
	}
	for _, rt := range routes {
		if err := validAccess(rt.Access); err != nil {
			return fmt.Errorf("httpx: %s %s: %w", rt.Method, rt.Path, err)
		}
		if rt.Handler == nil {
			return fmt.Errorf("httpx: %s %s: handler 不能為 nil", rt.Method, rt.Path)
		}
		class := rateLimitClass(rt)
		if !class.Valid() {
			return fmt.Errorf("httpx: %s %s: 未知的限流類別 %q", rt.Method, rt.Path, class)
		}
		limitMW := rateLimit(class, opts)
		if rt.VerifyWebhook != nil {
			if rt.Method != http.MethodPost || rt.Access != AccessPublic || class != ratelimit.Write {
				return fmt.Errorf("httpx: %s %s: webhook 只允許使用一般寫入限流的公開 POST", rt.Method, rt.Path)
			}
			if rt.IdempotentWithSession || rt.AuthorizeReplay != nil {
				return fmt.Errorf("httpx: %s %s: webhook 不支援 session 冪等鍵或重放授權", rt.Method, rt.Path)
			}
			group.Handle(rt.Method, rt.Path, handle(rt.VerifyWebhook, ew), limitMW, handle(rt.Handler, ew))
			continue
		}
		publicByIP := rt.Access == AccessPublic && class.ByIP()
		write := isWriteMethod(rt.Method)
		if rt.IdempotentWithSession && (!publicByIP || !write) {
			return fmt.Errorf("httpx: %s %s: IdempotentWithSession 只能用於依 IP 限流的公開寫入路由", rt.Method, rt.Path)
		}
		handler := rt.Handler
		if opts.Contract != nil {
			handler = markHandlerRan(handler)
		}
		sessMW := session(opts.Resolver, parser, ew, opts.TrustedProxyHops, rt.ExplicitSessionCookie)
		accessMW := requireAccess(rt.Access, ew)
		var chain []gin.HandlerFunc
		if publicByIP {
			chain = []gin.HandlerFunc{limitMW, sessMW, accessMW}
		} else {
			chain = []gin.HandlerFunc{sessMW, accessMW, limitMW}
		}
		if opts.Idempotency != nil && rt.AcceptsIdempotencyKey() {
			chain = append(chain, idempotent(opts.Idempotency, ew, rt))
		}
		if opts.Contract != nil {
			chain = append([]gin.HandlerFunc{contractCheck(rt, opts.Contract)}, chain...)
		}
		group.Handle(rt.Method, rt.Path, append(chain, handle(handler, ew))...)
	}
	return nil
}

// validAccess 檢查權限等級是否為合法值。
func validAccess(a Access) error {
	switch a {
	case AccessPublic, AccessSession, AccessMember, AccessAdmin:
		return nil
	default:
		return fmt.Errorf("無效的存取等級 %q", a)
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
		return apperr.ErrInternal.WithCause(fmt.Errorf("未知的存取等級 %q", a))
	}
	return nil
}
