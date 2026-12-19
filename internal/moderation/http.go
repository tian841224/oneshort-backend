// 用途：綁定系統公告與跑馬燈的公開查詢、管理請求及回應。

package moderation

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/kernel/opt"
	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
	"github.com/tian841224/oneshort-backend/internal/platform/page"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

// Routes 回傳公告、跑馬燈及 Telegram webhook 路由。
func (m *Module) Routes() []httpx.Route {
	return []httpx.Route{
		{
			Method: http.MethodPost, Path: "/webhooks/telegram", Access: httpx.AccessPublic, VerifyWebhook: m.verifyTelegram, Handler: m.handleTelegram,
			Request: telegramUpdate{}, Response: httpx.NoContent{}, Status: http.StatusOK,
		},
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
		{
			Method: http.MethodGet, Path: "/admin/announcements", Access: httpx.AccessAdmin, Handler: m.handleListAdminAnnouncements,
			Query: listQuery{}, Response: page.Page[adminAnnouncement]{},
		},
		{
			Method: http.MethodPost, Path: "/admin/announcements", Access: httpx.AccessAdmin, Handler: m.handleCreateAnnouncement, AuthorizeReplay: m.handleAuthorizeReplay,
			Request: createAnnouncementRequest{}, Response: adminAnnouncement{}, Status: http.StatusCreated,
		},
		{
			Method: http.MethodGet, Path: "/admin/announcements/primary", Access: httpx.AccessAdmin, Handler: m.handleGetPrimaryAnnouncement,
			Response: adminAnnouncement{},
		},
		{
			Method: http.MethodPut, Path: "/admin/announcements/primary", Access: httpx.AccessAdmin, Handler: m.handlePutPrimary, AuthorizeReplay: m.handleAuthorizeReplay,
			Request: putAnnouncementRequest{}, Response: adminAnnouncement{}, Statuses: []int{http.StatusOK, http.StatusCreated},
		},
		{
			Method: http.MethodPatch, Path: "/admin/announcements/:announcementId", Access: httpx.AccessAdmin, Handler: m.handleUpdateAnnouncement, AuthorizeReplay: m.handleAuthorizeReplay,
			URI: announcementURI{}, Request: updateAnnouncementRequest{}, Response: adminAnnouncement{},
		},
		{
			Method: http.MethodDelete, Path: "/admin/announcements/:announcementId", Access: httpx.AccessAdmin, Handler: m.handleDeleteAnnouncement, AuthorizeReplay: m.handleAuthorizeReplay,
			URI: announcementURI{}, Response: httpx.NoContent{},
		},
		{
			Method: http.MethodDelete, Path: "/admin/announcements", Access: httpx.AccessAdmin, Handler: m.handleClearAnnouncements, AuthorizeReplay: m.handleAuthorizeReplay,
			Response: httpx.NoContent{},
		},
		{
			Method: http.MethodGet, Path: "/admin/notice", Access: httpx.AccessAdmin, Handler: m.handleGetAdminNotice,
			Response: adminNotice{},
		},
		{
			Method: http.MethodPut, Path: "/admin/notice", Access: httpx.AccessAdmin, Handler: m.handleReplaceNotice, AuthorizeReplay: m.handleAuthorizeReplay,
			Request: putNoticeRequest{}, Response: adminNotice{},
		},
		{
			Method: http.MethodDelete, Path: "/admin/notice", Access: httpx.AccessAdmin, Handler: m.handleClearNotice, AuthorizeReplay: m.handleAuthorizeReplay,
			Response: httpx.NoContent{},
		},
	}
}

type listQuery struct {
	Limit  *int    `form:"limit" contract:"minimum=1,maximum=100" doc:"每頁筆數，省略時為 20。"`
	Cursor *string `form:"cursor" contract:"maxLength=512" doc:"上一頁回傳的游標。"`
}

type announcementURI struct {
	AnnouncementID string `uri:"announcementId" binding:"required,uuid"`
}

type createAnnouncementRequest struct {
	Content string             `json:"content" binding:"required" contract:"minLength=1,maxLength=4000" doc:"內容長度以原始輸入的字元數計算，上限 4000 字；不能只有空白，也不能含 NUL 字元。"`
	Pinned  opt.Optional[bool] `json:"pinned" contract:"nonnull"`
	Active  opt.Optional[bool] `json:"active" contract:"nonnull"`
}

type updateAnnouncementRequest struct {
	Content opt.Optional[string] `json:"content" contract:"nonnull,minLength=1,maxLength=4000" doc:"有傳時才檢查：長度以原始輸入的字元數計算，上限 4000 字；不能只有空白，也不能含 NUL 字元。"`
	Pinned  opt.Optional[bool]   `json:"pinned" contract:"nonnull"`
	Active  opt.Optional[bool]   `json:"active" contract:"nonnull"`
}

type putAnnouncementRequest struct {
	Content string `json:"content" binding:"required" contract:"minLength=1,maxLength=4000" doc:"內容長度以原始輸入的字元數計算，上限 4000 字；不能只有空白，也不能含 NUL 字元。"`
}

type putNoticeRequest struct {
	Content string `json:"content" binding:"required" contract:"minLength=1,maxLength=240" doc:"內容長度以原始輸入的字元數計算，上限 240 字；不能只有空白，也不能含 NUL 字元。"`
}

func (m *Module) handleAuthorizeReplay(c *gin.Context) error {
	ctx := c.Request.Context()
	return m.authorizeReplay(ctx, principal.From(ctx))
}

func bindAnnouncementPage(c *gin.Context) (page.Request[listCursor], error) {
	var query listQuery
	if err := httpx.BindQuery(c, &query); err != nil {
		return page.Request[listCursor]{}, err
	}
	return page.NewRequest[listCursor](query.Limit, query.Cursor)
}

func (m *Module) handleListAnnouncements(c *gin.Context) error {
	req, err := bindAnnouncementPage(c)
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

func (m *Module) handleListAdminAnnouncements(c *gin.Context) error {
	req, err := bindAnnouncementPage(c)
	if err != nil {
		return err
	}
	ctx := c.Request.Context()
	out, err := m.listAdminAnnouncements(ctx, principal.From(ctx), req)
	if err != nil {
		return err
	}
	c.JSON(http.StatusOK, out)
	return nil
}

func (m *Module) handleCreateAnnouncement(c *gin.Context) error {
	var req createAnnouncementRequest
	if err := httpx.BindStrictJSON(c, &req); err != nil {
		return err
	}
	ctx := c.Request.Context()
	out, err := m.createAnnouncement(ctx, principal.From(ctx), createInput(req))
	if err != nil {
		return err
	}
	c.JSON(http.StatusCreated, out)
	return nil
}

func (m *Module) handleGetPrimaryAnnouncement(c *gin.Context) error {
	ctx := c.Request.Context()
	out, err := m.getPrimaryAnnouncement(ctx, principal.From(ctx))
	if err != nil {
		return err
	}
	c.JSON(http.StatusOK, out)
	return nil
}

func (m *Module) handlePutPrimary(c *gin.Context) error {
	var req putAnnouncementRequest
	if err := httpx.BindStrictJSON(c, &req); err != nil {
		return err
	}
	ctx := c.Request.Context()
	out, created, err := m.putPrimary(ctx, principal.From(ctx), req.Content)
	if err != nil {
		return err
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	c.JSON(status, out)
	return nil
}

func (m *Module) handleUpdateAnnouncement(c *gin.Context) error {
	var uri announcementURI
	if err := httpx.BindURI(c, &uri); err != nil {
		return err
	}
	var req updateAnnouncementRequest
	if err := httpx.BindStrictJSON(c, &req); err != nil {
		return err
	}
	ctx := c.Request.Context()
	out, err := m.updateAnnouncement(ctx, principal.From(ctx), uuid.MustParse(uri.AnnouncementID), updateInput(req))
	if err != nil {
		return err
	}
	c.JSON(http.StatusOK, out)
	return nil
}

func (m *Module) handleDeleteAnnouncement(c *gin.Context) error {
	var uri announcementURI
	if err := httpx.BindURI(c, &uri); err != nil {
		return err
	}
	ctx := c.Request.Context()
	if err := m.deleteAnnouncement(ctx, principal.From(ctx), uuid.MustParse(uri.AnnouncementID)); err != nil {
		return err
	}
	c.Status(http.StatusNoContent)
	return nil
}

func (m *Module) handleClearAnnouncements(c *gin.Context) error {
	ctx := c.Request.Context()
	if err := m.clearAnnouncements(ctx, principal.From(ctx)); err != nil {
		return err
	}
	c.Status(http.StatusNoContent)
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

func (m *Module) handleGetAdminNotice(c *gin.Context) error {
	ctx := c.Request.Context()
	out, err := m.getAdminNotice(ctx, principal.From(ctx))
	if err != nil {
		return err
	}
	c.JSON(http.StatusOK, out)
	return nil
}

func (m *Module) handleReplaceNotice(c *gin.Context) error {
	var req putNoticeRequest
	if err := httpx.BindStrictJSON(c, &req); err != nil {
		return err
	}
	ctx := c.Request.Context()
	out, err := m.replaceNotice(ctx, principal.From(ctx), req.Content)
	if err != nil {
		return err
	}
	c.JSON(http.StatusOK, out)
	return nil
}

func (m *Module) handleClearNotice(c *gin.Context) error {
	ctx := c.Request.Context()
	if err := m.clearNotice(ctx, principal.From(ctx)); err != nil {
		return err
	}
	c.Status(http.StatusNoContent)
	return nil
}
