// 用途：stats 模組的 HTTP 路由與 handler，提供公開查詢目前在線連線數的 GET /stats/online 端點。

package stats

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
)

// Routes 回傳 stats 模組的全部 HTTP 路由。
func (m *Module) Routes() []httpx.Route {
	return []httpx.Route{
		{Method: http.MethodGet, Path: "/stats/online", Access: httpx.AccessPublic, Handler: m.handleGetOnline},
	}
}

type onlineCountResponse struct {
	OnlineCount int64 `json:"online_count"`
}

func (m *Module) handleGetOnline(c *gin.Context) error {
	count := m.GetOnlineCount(c.Request.Context())
	c.JSON(http.StatusOK, onlineCountResponse{OnlineCount: count})
	return nil
}
