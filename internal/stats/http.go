// 用途：提供目前在線連線數與公開會員總數查詢。

package stats

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
)

// Routes 回傳在線連線數路由。
func (m *Module) Routes() []httpx.Route {
	return []httpx.Route{
		{Method: http.MethodGet, Path: "/stats/online", Access: httpx.AccessPublic, Handler: m.handleGetOnline},
	}
}

type onlineCountResponse struct {
	OnlineCount int64 `json:"online_count"`
}

// SummaryRoutes 由組裝端另行掛載公開摘要。
func (m *Module) SummaryRoutes() []httpx.Route {
	return []httpx.Route{
		{Method: http.MethodGet, Path: "/stats/summary", Access: httpx.AccessPublic, Handler: m.handleSummary},
	}
}

type summaryResponse struct {
	TotalUsers int64 `json:"total_users"`
}

func (m *Module) handleSummary(c *gin.Context) error {
	users, err := m.totalUsers(c.Request.Context())
	if err != nil {
		return err
	}
	c.JSON(http.StatusOK, summaryResponse{TotalUsers: users})
	return nil
}

func (m *Module) handleGetOnline(c *gin.Context) error {
	count := m.GetOnlineCount(c.Request.Context())
	c.JSON(http.StatusOK, onlineCountResponse{OnlineCount: count})
	return nil
}
