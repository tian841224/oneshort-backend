// Package httpapi 是 catalog 的 HTTP 轉接層：三個公開的參照資料 API。
//
// 用途：handler 只做「綁定請求、呼叫 app、轉換型別、寫回應」，不做業務判斷、不碰資料庫。
package httpapi

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/tian841224/oneshort-backend/internal/catalog/app"
	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
)

// cacheControl 只有 catalog 使用：參照資料可以公開快取 5 分鐘（docs/framework/05 §9）。
const cacheControl = "public, max-age=300"

// Handler 提供 catalog 的 API。
type Handler struct {
	svc *app.Service
}

// NewHandler 建立 Handler。
func NewHandler(svc *app.Service) *Handler { return &Handler{svc: svc} }

// Routes 是 catalog 的全部路由，組裝根掛在 /api/v3 下。
func (h *Handler) Routes() []httpx.Route {
	return []httpx.Route{
		{Method: http.MethodGet, Path: "/catalog/maps", Access: httpx.AccessPublic, Handler: h.ListMaps},
		{Method: http.MethodGet, Path: "/catalog/raid-targets", Access: httpx.AccessPublic, Handler: h.ListRaidTargets},
		{Method: http.MethodGet, Path: "/catalog/job-classes", Access: httpx.AccessPublic, Handler: h.ListJobClasses},
	}
}

// ListMaps 處理 GET /catalog/maps。
func (h *Handler) ListMaps(c *gin.Context) error {
	maps, err := h.svc.ListMaps(c.Request.Context())
	if err != nil {
		return err
	}
	c.Header("Cache-Control", cacheControl)
	c.JSON(http.StatusOK, toMapList(maps))
	return nil
}

// ListRaidTargets 處理 GET /catalog/raid-targets?kind=BOSS|GROUP。
func (h *Handler) ListRaidTargets(c *gin.Context) error {
	var q listRaidTargetsQuery
	if err := httpx.BindQuery(c, &q); err != nil {
		return err
	}
	targets, err := h.svc.ListRaidTargets(c.Request.Context(), listRaidTargetsInputFrom(q))
	if err != nil {
		return err
	}
	c.Header("Cache-Control", cacheControl)
	c.JSON(http.StatusOK, toRaidTargetList(targets))
	return nil
}

// ListJobClasses 處理 GET /catalog/job-classes。
func (h *Handler) ListJobClasses(c *gin.Context) error {
	jobs, err := h.svc.ListJobClasses(c.Request.Context())
	if err != nil {
		return err
	}
	c.Header("Cache-Control", cacheControl)
	c.JSON(http.StatusOK, toJobClassList(jobs))
	return nil
}
