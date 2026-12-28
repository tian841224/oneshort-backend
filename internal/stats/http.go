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

// OnlineCharacterRoutes 回傳公開的線上角色名單路由。
func (m *Module) OnlineCharacterRoutes() []httpx.Route {
	return []httpx.Route{
		{
			Method: http.MethodGet, Path: "/stats/online-characters", Access: httpx.AccessPublic, Handler: m.handleOnlineCharacters,
			Query: onlineCharactersQuery{}, Response: page.Page[identity.OnlineCharacter]{},
		},
	}
}

type onlineCharactersQuery struct {
	Q          *string `form:"q" binding:"omitempty,max=20" doc:"搜尋角色名稱或角色代碼（player_code）。名稱包含此字串，或代碼包含去掉開頭 # 後的字串，即符合。英文不分大小寫，按字面比對，沒有萬用字元。"`
	JobClassID *int16  `form:"job_class_id" contract:"minimum=0" doc:"職業 ID，不得為負數。"`
	MinLevel   *int16  `form:"min_level" contract:"minimum=1,maximum=200" doc:"不能高於 max_level。"`
	MaxLevel   *int16  `form:"max_level" contract:"minimum=1,maximum=200" doc:"不能低於 min_level。"`
	Limit      *int    `form:"limit" contract:"minimum=1,maximum=100" doc:"每頁筆數，省略時為 20。"`
	Cursor     *string `form:"cursor" contract:"maxLength=512" doc:"上一頁回傳的游標。"`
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
		Q: q.Q, JobClassID: q.JobClassID, MinLevel: q.MinLevel, MaxLevel: q.MaxLevel,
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
