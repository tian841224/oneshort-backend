// 用途：解析問題回報的提交與公開查詢請求。

package moderation

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
	"github.com/tian841224/oneshort-backend/internal/platform/page"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/platform/ratelimit"
)

// BugReportRoutes 回傳問題回報路由，須由組裝端明確掛載。
func (m *Module) BugReportRoutes() []httpx.Route {
	return []httpx.Route{
		{
			Method: http.MethodGet, Path: "/bug-reports", Access: httpx.AccessPublic, Handler: m.handleListBugReports,
			Query: listQuery{}, Response: page.Page[bugReport]{},
		},
		{
			Method: http.MethodPost, Path: "/bug-reports", Access: httpx.AccessPublic, RateLimit: ratelimit.BugReport,
			Handler: m.handleSubmitBugReport, IdempotentWithSession: true, AuthorizeReplay: m.handleAuthorizeReportReplay,
			Request: submitBugReportRequest{}, Response: bugReport{}, Status: http.StatusCreated,
		},
	}
}

type submitBugReportRequest struct {
	Title       string  `json:"title" binding:"required" contract:"minLength=1,maxLength=128" doc:"標題長度以原始輸入的字元數計算，上限 128 字；不能只有空白，也不能含 NUL 字元。"`
	Description string  `json:"description" binding:"required" contract:"minLength=1,maxLength=2000" doc:"描述長度以原始輸入的字元數計算，上限 2000 字；不能只有空白，也不能含 NUL 字元。"`
	Contact     *string `json:"contact" contract:"maxLength=128" doc:"聯絡方式長度以原始輸入的字元數計算，上限 128 字；只有空白時視為未填。"`
}

func (m *Module) handleAuthorizeReportReplay(c *gin.Context) error {
	ctx := c.Request.Context()
	return m.authorizeReportReplay(ctx, principal.From(ctx))
}

func (m *Module) handleSubmitBugReport(c *gin.Context) error {
	var req submitBugReportRequest
	if err := httpx.BindStrictJSON(c, &req); err != nil {
		return err
	}
	ctx := c.Request.Context()
	out, err := m.submitBugReport(ctx, principal.From(ctx), bugReportInput(req))
	if err != nil {
		return err
	}
	c.JSON(http.StatusCreated, out)
	return nil
}

func (m *Module) handleListBugReports(c *gin.Context) error {
	var query listQuery
	if err := httpx.BindQuery(c, &query); err != nil {
		return err
	}
	req, err := page.NewRequest[bugReportCursor](query.Limit, query.Cursor)
	if err != nil {
		return err
	}
	out, err := m.listBugReports(c.Request.Context(), req)
	if err != nil {
		return err
	}
	c.JSON(http.StatusOK, out)
	return nil
}
