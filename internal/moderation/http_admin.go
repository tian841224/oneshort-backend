// 用途：解析管理員對儀表板、封禁、隊伍及公會清單的查詢與異動請求。

package moderation

import (
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/guild"
	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/party"
	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
	"github.com/tian841224/oneshort-backend/internal/platform/page"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

// AdminRoutes 將管理端儀表板、封禁、隊伍與公會路由分組，由組裝端明確掛載。
func (m *Module) AdminRoutes() []httpx.Route {
	return []httpx.Route{
		{
			Method: http.MethodGet, Path: "/admin/stats", Access: httpx.AccessAdmin, Handler: m.handleGetAdminStats,
			Response: adminStatsResponse{},
		},
		{
			Method: http.MethodGet, Path: "/admin/bans", Access: httpx.AccessAdmin, Handler: m.handleListBans,
			Query: banQuery{}, Response: page.Page[identity.Ban]{},
		},
		{
			Method: http.MethodPost, Path: "/admin/bans", Access: httpx.AccessAdmin, Handler: m.handleBan, AuthorizeReplay: m.handleAuthorizeReplay,
			Request: banRequest{}, Response: identity.Ban{}, Status: http.StatusCreated,
		},
		{
			Method: http.MethodDelete, Path: "/admin/bans/:banId", Access: httpx.AccessAdmin, Handler: m.handleUnban, AuthorizeReplay: m.handleAuthorizeReplay,
			URI: banURI{}, Response: httpx.NoContent{},
		},
		{
			Method: http.MethodGet, Path: "/admin/parties", Access: httpx.AccessAdmin, Handler: m.handleListAdminParties,
			Query: adminPartyQuery{}, Response: page.Page[party.AdminSummary]{},
		},
		{
			Method: http.MethodDelete, Path: "/admin/parties/:partyId", Access: httpx.AccessAdmin, Handler: m.handleForceClose, AuthorizeReplay: m.handleAuthorizeReplay,
			URI: adminPartyURI{}, Response: httpx.NoContent{},
		},
		{
			Method: http.MethodGet, Path: "/admin/guilds", Access: httpx.AccessAdmin, Handler: m.handleListAdminGuilds,
			Query: adminGuildQuery{}, Response: page.Page[guild.AdminSummary]{},
		},
		{
			Method: http.MethodDelete, Path: "/admin/guilds/:guildId", Access: httpx.AccessAdmin, Handler: m.handleForceDisband, AuthorizeReplay: m.handleAuthorizeReplay,
			URI: adminGuildURI{}, Response: httpx.NoContent{},
		},
	}
}

type adminStatsResponse struct {
	TotalUsers    int64 `json:"total_users"`
	ActiveParties int64 `json:"active_parties"`
}

func (m *Module) handleGetAdminStats(c *gin.Context) error {
	ctx := c.Request.Context()
	out, err := m.getAdminStats(ctx, principal.From(ctx))
	if err != nil {
		return err
	}
	c.JSON(http.StatusOK, adminStatsResponse(out))
	return nil
}

type banRequest struct {
	DiscordID   string     `json:"discord_id" binding:"required"`
	Reason      *string    `json:"reason"`
	BannedUntil *time.Time `json:"banned_until"`
}

type banURI struct {
	BanID string `uri:"banId" binding:"required,uuid"`
}

type adminPartyURI struct {
	PartyID string `uri:"partyId" binding:"required,uuid"`
}

type adminGuildURI struct {
	GuildID string `uri:"guildId" binding:"required,uuid"`
}

type banQuery struct {
	Limit     *int                `form:"limit"`
	Cursor    *string             `form:"cursor"`
	DiscordID *string             `form:"discord_id"`
	Status    *identity.BanStatus `form:"status"`
}

type adminPartyQuery struct {
	Limit   *int          `form:"limit"`
	Cursor  *string       `form:"cursor"`
	GuildID *string       `form:"guild_id" binding:"omitempty,uuid"`
	Status  *party.Status `form:"status"`
}

type adminGuildQuery struct {
	Limit    *int    `form:"limit"`
	Cursor   *string `form:"cursor"`
	Query    *string `form:"q"`
	IsActive *bool   `form:"is_active"`
}

func (m *Module) handleBan(c *gin.Context) error {
	var req banRequest
	if err := httpx.BindStrictJSON(c, &req); err != nil {
		return err
	}
	ctx := c.Request.Context()
	out, err := m.ban(ctx, principal.From(ctx), identity.BanInput(req))
	if err != nil {
		return err
	}
	c.JSON(http.StatusCreated, out)
	return nil
}

func (m *Module) handleUnban(c *gin.Context) error {
	var uri banURI
	if err := httpx.BindURI(c, &uri); err != nil {
		return err
	}
	ctx := c.Request.Context()
	if err := m.unban(ctx, principal.From(ctx), uuid.MustParse(uri.BanID)); err != nil {
		return err
	}
	c.Status(http.StatusNoContent)
	return nil
}

func (m *Module) handleForceClose(c *gin.Context) error {
	var uri adminPartyURI
	if err := httpx.BindURI(c, &uri); err != nil {
		return err
	}
	ctx := c.Request.Context()
	if err := m.forceClose(ctx, principal.From(ctx), uuid.MustParse(uri.PartyID)); err != nil {
		return err
	}
	c.Status(http.StatusNoContent)
	return nil
}

func (m *Module) handleForceDisband(c *gin.Context) error {
	var uri adminGuildURI
	if err := httpx.BindURI(c, &uri); err != nil {
		return err
	}
	ctx := c.Request.Context()
	if err := m.forceDisband(ctx, principal.From(ctx), uuid.MustParse(uri.GuildID)); err != nil {
		return err
	}
	c.Status(http.StatusNoContent)
	return nil
}

func (m *Module) handleListBans(c *gin.Context) error {
	var q banQuery
	if err := httpx.BindQuery(c, &q); err != nil {
		return err
	}
	req, err := page.NewRequest[identity.BanCursor](q.Limit, q.Cursor)
	if err != nil {
		return err
	}
	filter := identity.BanFilter{DiscordID: q.DiscordID}
	if q.Status != nil {
		status, err := identity.ParseBanStatus(string(*q.Status))
		if err != nil {
			return err
		}
		filter.Status = &status
	}
	ctx := c.Request.Context()
	out, err := m.listBans(ctx, principal.From(ctx), filter, req)
	if err != nil {
		return err
	}
	c.JSON(http.StatusOK, out)
	return nil
}

func (m *Module) handleListAdminParties(c *gin.Context) error {
	var q adminPartyQuery
	if err := httpx.BindQuery(c, &q); err != nil {
		return err
	}
	req, err := page.NewRequest[party.ListCursor](q.Limit, q.Cursor)
	if err != nil {
		return err
	}
	var guildID *uuid.UUID
	if q.GuildID != nil {
		id := uuid.MustParse(*q.GuildID)
		guildID = &id
	}
	filter, err := party.ParseAdminFilter(q.Status, guildID)
	if err != nil {
		return err
	}
	ctx := c.Request.Context()
	out, err := m.listAdminParties(ctx, principal.From(ctx), filter, req)
	if err != nil {
		return err
	}
	c.JSON(http.StatusOK, out)
	return nil
}

func (m *Module) handleListAdminGuilds(c *gin.Context) error {
	var q adminGuildQuery
	if err := httpx.BindQuery(c, &q); err != nil {
		return err
	}
	req, err := page.NewRequest[guild.ListCursor](q.Limit, q.Cursor)
	if err != nil {
		return err
	}
	ctx := c.Request.Context()
	filter := guild.AdminFilter{Query: q.Query, IsActive: q.IsActive}
	out, err := m.listAdminGuilds(ctx, principal.From(ctx), filter, req)
	if err != nil {
		return err
	}
	c.JSON(http.StatusOK, out)
	return nil
}
