// 用途：健康檢查端點。/livez 表示程序還活著；/readyz 表示可以接流量
// （會檢查資料庫連得上、migration 已是最新）。部署平台與負載平衡器靠它們判斷服務狀態。

package httpx

import (
	"context"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"
)

// Check 是 /readyz 要檢查的一個相依項目。
type Check struct {
	Name string
	Run  func(ctx context.Context) error
}

// Health 提供 /livez 與 /readyz（docs/framework/09 §4）。
type Health struct {
	checks   []Check
	draining atomic.Bool
}

// NewHealth 用指定的檢查項目建立健康檢查端點。
func NewHealth(checks ...Check) *Health { return &Health{checks: checks} }

// StartDraining 讓 /readyz 開始回報失敗，負載平衡器就會停止送流量過來（關機前使用）。
func (h *Health) StartDraining() { h.draining.Store(true) }

// Livez 回報程序還活著，不檢查任何相依服務。
func (h *Health) Livez(c *gin.Context) {
	writeJSON(c, http.StatusOK, map[string]string{"status": "ok"})
}

// Readyz 在短逾時內執行每個檢查項目，全部通過才回 200。
func (h *Health) Readyz(c *gin.Context) {
	if h.draining.Load() {
		writeJSON(c, http.StatusServiceUnavailable, map[string]string{"status": "draining"})
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Second)
	defer cancel()
	result := map[string]string{}
	status := http.StatusOK
	for _, c := range h.checks {
		if err := c.Run(ctx); err != nil {
			result[c.Name] = "fail"
			status = http.StatusServiceUnavailable
			continue
		}
		result[c.Name] = "ok"
	}
	writeJSON(c, status, map[string]any{"status": map[bool]string{true: "ok", false: "fail"}[status == http.StatusOK], "checks": result})
}

// writeJSON 回傳不可快取的 JSON 回應。
func writeJSON(c *gin.Context, status int, v any) {
	c.Header("Cache-Control", "no-store")
	c.JSON(status, v)
}
