// 用途：綁定系統公告與跑馬燈的公開查詢及回應。

package moderation

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
	"github.com/tian841224/oneshort-backend/internal/platform/page"
)

// Routes 回傳公告與跑馬燈的公開路由。
func (m *Module) Routes() []httpx.Route {
	return []httpx.Route{
		{
			Method: http.MethodGet, Path: "/announcements", Access: httpx.AccessPublic, Handler: m.handleListAnnouncements,
			Query: listQuery{}, Response: page.Page[announcement]{},
		},
		{
			Method: http.MethodGet, Path: "/announcements/latest", Access: httpx.AccessPublic, Handler: m.handleGetLatestAnnouncement,
			Response: announcement{},
		},
		{
			Method: http.MethodGet, Path: "/notice", Access: httpx.AccessPublic, Handler: m.handleGetNotice,
			Response: notice{},
		},
	}
}

type listQuery struct {
	Limit  *int    `form:"limit" contract:"minimum=1,maximum=100" doc:"每頁筆數，省略時為 20。"`
	Cursor *string `form:"cursor" contract:"maxLength=512" doc:"上一頁回傳的游標。"`
}

func (m *Module) handleListAnnouncements(c *gin.Context) error {
	var query listQuery
	if err := httpx.BindQuery(c, &query); err != nil {
		return err
	}
	req, err := page.NewRequest[listCursor](query.Limit, query.Cursor)
	if err != nil {
		return err
	}
	out, err := m.listAnnouncements(c.Request.Context(), req)
	if err != nil {
		return err
	}
	c.JSON(http.StatusOK, out)
	return nil
}

func (m *Module) handleGetLatestAnnouncement(c *gin.Context) error {
	out, err := m.getLatestAnnouncement(c.Request.Context())
	if err != nil {
		return err
	}
	c.JSON(http.StatusOK, out)
	return nil
}

func (m *Module) handleGetNotice(c *gin.Context) error {
	out, err := m.getNotice(c.Request.Context())
	if err != nil {
		return err
	}
	c.JSON(http.StatusOK, out)
	return nil
}
