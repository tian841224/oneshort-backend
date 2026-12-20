// 用途：綁定公會公告的路徑與內容，回傳公告列表、單筆公告或刪除結果。

package guild

import (
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/guild/domain"
	"github.com/tian841224/oneshort-backend/internal/kernel/opt"
	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

type announcementURI struct {
	GuildID        string `uri:"guildId" binding:"required,uuid"`
	AnnouncementID string `uri:"announcementId" binding:"required,uuid"`
}

type createAnnouncementRequest struct {
	Title    string             `json:"title" binding:"required,max=128" contract:"minLength=1" doc:"去掉前後空白後不能是空的，也不能有零字元。"`
	BodyHTML string             `json:"body_html" binding:"required,max=20000" doc:"原文最多 20000 字；清理後的 HTML 另外計算，可見文字 1–10000 字、HTML 最多 20000 字。"`
	Pinned   opt.Optional[bool] `json:"pinned" contract:"nonnull"`
}

type updateAnnouncementRequest struct {
	Title    opt.Optional[string] `json:"title" contract:"nonnull,minLength=1,maxLength=128" doc:"去掉前後空白後不能是空的，也不能有零字元。"`
	BodyHTML opt.Optional[string] `json:"body_html" contract:"nonnull,maxLength=20000" doc:"原文最多 20000 字；清理後的 HTML 另外計算，可見文字 1–10000 字、HTML 最多 20000 字。"`
	Pinned   opt.Optional[bool]   `json:"pinned" contract:"nonnull"`
}

type announcementResponse struct {
	ID              uuid.UUID  `json:"id"`
	GuildID         uuid.UUID  `json:"guild_id"`
	Title           string     `json:"title"`
	BodyHTML        string     `json:"body_html"`
	Pinned          bool       `json:"pinned"`
	AuthorAccountID *uuid.UUID `json:"author_account_id"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
}

func (m *Module) handleListAnnouncements(c *gin.Context) error {
	var uri guildURI
	if err := httpx.BindURI(c, &uri); err != nil {
		return err
	}
	ctx := c.Request.Context()
	out, err := m.listAnnouncements(ctx, principal.From(ctx), uuid.MustParse(uri.GuildID))
	if err != nil {
		return err
	}
	c.JSON(http.StatusOK, out)
	return nil
}

// 公告寫入的回應含只有會員能讀的內容，重放前確認呼叫者仍是該公會會員。
func (m *Module) handleAuthorizeMemberReplay(c *gin.Context) error {
	var uri guildURI
	if err := httpx.BindURI(c, &uri); err != nil {
		return err
	}
	ctx := c.Request.Context()
	return m.authorizeMemberReplay(ctx, principal.From(ctx), uuid.MustParse(uri.GuildID))
}

func (m *Module) handleCreateAnnouncement(c *gin.Context) error {
	var uri guildURI
	if err := httpx.BindURI(c, &uri); err != nil {
		return err
	}
	var req createAnnouncementRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		return err
	}
	ctx := c.Request.Context()
	out, err := m.createAnnouncement(ctx, principal.From(ctx), uuid.MustParse(uri.GuildID), req)
	if err != nil {
		return err
	}
	c.JSON(http.StatusCreated, out)
	return nil
}

func (m *Module) handleUpdateAnnouncement(c *gin.Context) error {
	var uri announcementURI
	if err := httpx.BindURI(c, &uri); err != nil {
		return err
	}
	var req updateAnnouncementRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		return err
	}
	if err := requireRawHTMLLen("body_html", req.BodyHTML, domain.MaxAnnouncementHTMLLen); err != nil {
		return err
	}
	ctx := c.Request.Context()
	out, err := m.updateAnnouncement(ctx, principal.From(ctx), uuid.MustParse(uri.GuildID), uuid.MustParse(uri.AnnouncementID), req)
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
	if err := m.deleteAnnouncement(ctx, principal.From(ctx), uuid.MustParse(uri.GuildID), uuid.MustParse(uri.AnnouncementID)); err != nil {
		return err
	}
	c.Status(http.StatusNoContent)
	return nil
}
