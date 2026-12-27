// 用途：組出 HTTP 伺服器。設定所有 middleware（request ID、存取紀錄、錯誤復原、
// 安全性標頭、body 大小限制、CORS），掛上各模組的 API 路由並依宣告套用驗證與限流，
// 以及健康檢查（/livez、/readyz）與監控指標（/metrics）。

package app

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
)

// APIPrefix 是所有 HTTP API 的路徑前綴。
const APIPrefix = "/api/v3"

// MaxBodyBytes 是請求 body 的預設大小上限。
const MaxBodyBytes = 1 << 20

// APIRoutes 回傳要掛載到 APIPrefix 下的所有 HTTP 路由。
func (c *Container) APIRoutes() []httpx.Route {
	routes := c.mountedRoutes()
	if c.Config.AppEnv.IsLocal() {
		routes = append(routes, c.Identity.DevRoutes()...)
	}
	return routes
}

// mountedRoutes 是各環境都掛載的業務路由。
func (c *Container) mountedRoutes() []httpx.Route {
	return slices.Concat(
		c.Catalog.Routes(), c.Identity.Routes(), c.Messaging.Routes(), c.Party.Routes(),
		c.Guild.Routes(), c.Moderation.Routes(), c.Stats.Routes(),
		c.Stats.OnlineCharacterRoutes(),
	)
}

// HTTPHandler 組出 Gin engine：middleware、API 路由與基礎設施路由。
// 沒有 session 解析器時 httpx.Mount 回傳錯誤（啟動失敗），不靜默把所有請求當成匿名。
func (c *Container) HTTPHandler() (http.Handler, *httpx.Health, error) {
	return c.httpHandler(c.APIRoutes())
}

func (c *Container) httpHandler(routes []httpx.Route) (http.Handler, *httpx.Health, error) {
	ew := httpx.ErrorWriter{Logger: c.Logger}
	engine := httpx.NewEngine(ew)
	engine.Use(
		httpx.RequestID(),
		httpx.Trace(c.Tracer),
		httpx.Observe(quietInfra(httpx.AccessLog(c.Logger)), c.Metrics.ObserveHTTP, c.observeBusinessActivity),
		httpx.Recover(ew),
		httpx.SecurityHeaders(c.Config.AppEnv.UsesHTTPS()),
		httpx.BodyLimit(MaxBodyBytes, ew),
		httpx.CORS(c.Config.Environment.HTTP.AllowedOrigins, ew),
	)

	mount := httpx.MountOptions{
		Errors:           ew,
		Resolver:         c.Resolver,
		SessionParser:    c.sessionParser,
		Limiter:          c.Limiter,
		Idempotency:      c.Idempotency,
		Clock:            c.Clock,
		TrustedProxyHops: c.Config.Environment.HTTP.TrustedProxyHops,
		Contract:         c.Contract,
	}
	if err := httpx.Mount(engine.Group(APIPrefix), mount, routes); err != nil {
		return nil, nil, err
	}

	if c.Gateway != nil {
		engine.GET("/ws", gin.WrapH(c.Gateway))
	}

	health := httpx.NewHealth(
		httpx.Check{Name: "database", Run: func(ctx context.Context) error { return c.Pool.Ping(ctx) }},
		httpx.Check{Name: "migrations", Run: c.Migrator.CheckUpToDate},
	)
	engine.GET("/livez", health.Livez)
	engine.GET("/readyz", health.Readyz)
	engine.GET("/metrics", gin.WrapH(c.Metrics.Handler(c.Config.MetricsBearerToken)))
	return engine, health, nil
}

// 只看已匹配的業務路由樣板，避免未掛載的路徑、預檢與機器人請求留下活動記號。
func (c *Container) observeBusinessActivity(r *http.Request, route string, _ int, _ time.Duration) {
	_, path, _ := strings.Cut(route, " ")
	relative, api := strings.CutPrefix(path, APIPrefix+"/")
	if !api || r.Method == http.MethodOptions || strings.HasPrefix(relative, "dev/") {
		return
	}
	c.Stats.ObserveActivity(r.Context())
}

// quietInfra 讓健康檢查與 metrics 抓取不寫存取紀錄，避免 log 被洗版。
func quietInfra(next httpx.Observer) httpx.Observer {
	return func(r *http.Request, route string, status int, elapsed time.Duration) {
		if r.URL.Path == "/livez" || r.URL.Path == "/readyz" || strings.HasPrefix(r.URL.Path, "/metrics") {
			return
		}
		next(r, route, status, elapsed)
	}
}
