// 用途：解析問題回報的公開請求及管理端查詢、更新請求。

package moderation

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/kernel/opt"
	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
	"github.com/tian841224/oneshort-backend/internal/platform/page"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/platform/ratelimit"
)

// BugReportRoutes 將公開與管理端回報路由分組，須由組裝端明確掛載。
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
		{
			Method: http.MethodGet, Path: "/admin/bug-reports", Access: httpx.AccessAdmin, Handler: m.handleListAdminBugReports,
			Query: listAdminBugReportsQuery{}, Response: page.Page[adminBugReport]{},
		},
		{
			Method: http.MethodGet, Path: "/admin/bug-reports/:reportId", Access: httpx.AccessAdmin, Handler: m.handleGetAdminBugReport,
			URI: bugReportURI{}, Response: adminBugReport{},
		},
		{
			Method: http.MethodPatch, Path: "/admin/bug-reports/:reportId", Access: httpx.AccessAdmin, Handler: m.handleUpdateBugReport, AuthorizeReplay: m.handleAuthorizeReplay,
			URI: bugReportURI{}, Request: updateBugReportRequest{}, Response: bugReport{},
		},
	}
}

type submitBugReportRequest struct {
	Title       string  `json:"title" binding:"required" contract:"minLength=1,maxLength=128" doc:"標題長度以原始輸入的字元數計算，上限 128 字；不能只有空白，也不能含 NUL 字元。"`
	Description string  `json:"description" binding:"required" contract:"minLength=1,maxLength=2000" doc:"描述長度以原始輸入的字元數計算，上限 2000 字；不能只有空白，也不能含 NUL 字元。"`
	Contact     *string `json:"contact" contract:"maxLength=128" doc:"聯絡方式長度以原始輸入的字元數計算，上限 128 字；只有空白時視為未填。"`
}

type listAdminBugReportsQuery struct {
	Limit  *int             `form:"limit" contract:"minimum=1,maximum=100" doc:"每頁筆數，省略時為 20。"`
	Cursor *string          `form:"cursor" contract:"maxLength=512" doc:"上一頁回傳的游標。"`
	Status *bugReportStatus `form:"status"`
}

type bugReportURI struct {
	ReportID string `uri:"reportId" binding:"required,uuid"`
}

type updateBugReportRequest struct {
	Visibility     opt.Optional[reportVisibility] `json:"visibility" contract:"nonnull" doc:"PUBLIC 恢復公開，HIDDEN 隱藏。省略時保留原公開範圍。"`
	HiddenReason   opt.Optional[string]           `json:"hidden_reason" contract:"minLength=1,maxLength=500" doc:"限隱藏時傳入，不能全空白。傳 null 清除原因。"`
	Status         opt.Optional[bugReportStatus]  `json:"status" contract:"nonnull"`
	DeveloperReply opt.Optional[string]           `json:"developer_reply" contract:"minLength=1,maxLength=2000" doc:"回覆長度以原始輸入的字元數計算，上限 2000 字；不能只有空白，也不能含 NUL 字元；傳 null 代表清除回覆。"`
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

func (m *Module) handleListAdminBugReports(c *gin.Context) error {
	var query listAdminBugReportsQuery
	if err := httpx.BindQuery(c, &query); err != nil {
		return err
	}
	req, err := page.NewRequest[bugReportCursor](query.Limit, query.Cursor)
	if err != nil {
		return err
	}
	var status *bugReportStatus
	if query.Status != nil {
		value, err := parseBugReportStatus(string(*query.Status))
		if err != nil {
			return err
		}
		status = &value
	}
	ctx := c.Request.Context()
	out, err := m.listAdminBugReports(ctx, principal.From(ctx), req, status)
	if err != nil {
		return err
	}
	c.JSON(http.StatusOK, out)
	return nil
}

func (m *Module) handleGetAdminBugReport(c *gin.Context) error {
	var uri bugReportURI
	if err := httpx.BindURI(c, &uri); err != nil {
		return err
	}
	ctx := c.Request.Context()
	out, err := m.getAdminBugReport(ctx, principal.From(ctx), uuid.MustParse(uri.ReportID))
	if err != nil {
		return err
	}
	c.JSON(http.StatusOK, out)
	return nil
}

func (m *Module) handleUpdateBugReport(c *gin.Context) error {
	var uri bugReportURI
	if err := httpx.BindURI(c, &uri); err != nil {
		return err
	}
	var req updateBugReportRequest
	if err := httpx.BindStrictJSON(c, &req); err != nil {
		return err
	}
	edit := bugReportEdit{DeveloperReply: req.DeveloperReply, HiddenReason: req.HiddenReason}
	if req.Status.IsNull() || req.Visibility.IsNull() {
		return ErrBugReportInvalid
	}
	if raw, ok := req.Visibility.Value(); ok {
		visibility, err := parseReportVisibility(string(raw))
		if err != nil {
			return err
		}
		edit.Visibility = opt.Of(visibility)
	}
	if raw, ok := req.Status.Value(); ok {
		status, err := parseBugReportStatus(string(raw))
		if err != nil {
			return err
		}
		edit.Status = opt.Of(status)
	}
	ctx := c.Request.Context()
	out, err := m.updateBugReport(ctx, principal.From(ctx), uuid.MustParse(uri.ReportID), edit)
	if err != nil {
		return err
	}
	c.JSON(http.StatusOK, out)
	return nil
}
