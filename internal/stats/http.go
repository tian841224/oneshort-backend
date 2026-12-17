// 用途：提供目前在線連線數、線上角色與公開會員總數查詢。

package stats

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
	"github.com/tian841224/oneshort-backend/internal/platform/page"
)

// Routes 回傳在線連線數路由。
func (m *Module) Routes() []httpx.Route {
	return []httpx.Route{
		{
			Method: http.MethodGet, Path: "/stats/online", Access: httpx.AccessPublic, Handler: m.handleGetOnline,
			Response: onlineCountResponse{},
		},
	}
}

// OnlineCharacterRoutes 由組裝端另行掛載公開角色名單。
func (m *Module) OnlineCharacterRoutes() []httpx.Route {
	return []httpx.Route{
		{
			Method: http.MethodGet, Path: "/stats/online-characters", Access: httpx.AccessPublic, Handler: m.handleOnlineCharacters,
			Query: onlineCharactersQuery{}, Response: page.Page[identity.OnlineCharacter]{},
		},
	}
}

type onlineCharactersQuery struct {
	Name       *string `form:"name" binding:"omitempty,max=20"`
	JobClassID *int16  `form:"job_class_id"`
	MinLevel   *int16  `form:"min_level"`
	MaxLevel   *int16  `form:"max_level"`
	Limit      *int    `form:"limit"`
	Cursor     *string `form:"cursor"`
}

func (m *Module) handleOnlineCharacters(c *gin.Context) error {
	var q onlineCharactersQuery
	if err := httpx.BindQuery(c, &q); err != nil {
		return err
	}
	req, err := page.NewRequest[onlineCursor](q.Limit, q.Cursor)
	if err != nil {
		return err
	}
	out, err := m.listOnlineCharacters(c.Request.Context(), identity.OnlineCharacterFilter{
		Name: q.Name, JobClassID: q.JobClassID, MinLevel: q.MinLevel, MaxLevel: q.MaxLevel,
	}, req)
	if err != nil {
		return err
	}
	c.JSON(http.StatusOK, out)
	return nil
}

type onlineCountResponse struct {
	OnlineCount int64 `json:"online_count"`
}

// SummaryRoutes 由組裝端另行掛載公開摘要。
func (m *Module) SummaryRoutes() []httpx.Route {
	return []httpx.Route{
		{
			Method: http.MethodGet, Path: "/stats/summary", Access: httpx.AccessPublic, Handler: m.handleSummary,
			Response: summaryResponse{},
		},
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
