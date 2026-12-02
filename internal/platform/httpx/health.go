package httpx

import (
	"context"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"
)

// Check is one readiness dependency check.
type Check struct {
	Name string
	Run  func(ctx context.Context) error
}

// Health serves /livez and /readyz (docs/framework/09 §4).
type Health struct {
	checks   []Check
	draining atomic.Bool
}

// NewHealth creates the health endpoints with the readiness checks.
func NewHealth(checks ...Check) *Health { return &Health{checks: checks} }

// StartDraining makes /readyz fail so the load balancer stops sending traffic.
func (h *Health) StartDraining() { h.draining.Store(true) }

// Livez reports that the process is alive. It checks no dependency.
func (h *Health) Livez(c *gin.Context) {
	writeJSON(c, http.StatusOK, map[string]string{"status": "ok"})
}

// Readyz runs every check with a short timeout.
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

func writeJSON(c *gin.Context, status int, v any) {
	c.Header("Cache-Control", "no-store")
	c.JSON(status, v)
}
