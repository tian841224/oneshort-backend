// 用途：綁定公會成員、入會申請及會長轉讓的 HTTP 請求，將成功結果轉成 JSON 或空回應。

package guild

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/guild/domain"
	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
	"github.com/tian841224/oneshort-backend/internal/platform/page"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

type membershipQuery struct {
	Limit  *int    `form:"limit" contract:"minimum=1,maximum=100" doc:"每頁筆數，省略時為 20。"`
	Cursor *string `form:"cursor" contract:"maxLength=512" doc:"上一頁回傳的游標。"`
}

type memberURI struct {
	GuildID   string `uri:"guildId" binding:"required,uuid"`
	AccountID string `uri:"accountId" binding:"required,uuid"`
}

type joinRequestURI struct {
	GuildID   string `uri:"guildId" binding:"required,uuid"`
	RequestID string `uri:"requestId" binding:"required,uuid"`
}

type joinGuildRequest struct {
	Password string `json:"password" binding:"omitempty,max=20" doc:"另有 72 位元組上限；只有公會是密碼加入時才用來驗證。"`
}

type joinGuildResponse struct {
	Status domain.JoinStatus `json:"status"`
}

type reviewJoinRequest struct {
	Action domain.ReviewAction `json:"action" binding:"required"`
	Reason *string             `json:"reason" binding:"omitempty,max=500" doc:"只在 action 為 reject 時可填，不能有零字元。"`
}

type changeGuildRoleRequest struct {
	Role domain.Role `json:"role" binding:"required"`
}

type transferLeadershipRequest struct {
	AccountID string `json:"account_id" binding:"required,uuid"`
}

func bindMembershipPage(c *gin.Context) (page.Request[ListCursor], error) {
	var query membershipQuery
	if err := httpx.BindQuery(c, &query); err != nil {
		return page.Request[ListCursor]{}, err
	}
	return page.NewRequest[ListCursor](query.Limit, query.Cursor)
}

func (m *Module) handleListMyGuilds(c *gin.Context) error {
	req, err := bindMembershipPage(c)
	if err != nil {
		return err
	}
	ctx := c.Request.Context()
	out, err := m.listMyGuilds(ctx, principal.From(ctx), req)
	if err != nil {
		return err
	}
	c.JSON(http.StatusOK, out)
	return nil
}

func (m *Module) handleListGuildMembers(c *gin.Context) error {
	var uri guildURI
	if err := httpx.BindURI(c, &uri); err != nil {
		return err
	}
	req, err := bindMembershipPage(c)
	if err != nil {
		return err
	}
	ctx := c.Request.Context()
	out, err := m.listGuildMembers(ctx, principal.From(ctx), uuid.MustParse(uri.GuildID), req)
	if err != nil {
		return err
	}
	c.JSON(http.StatusOK, out)
	return nil
}

func (m *Module) handleListJoinRequests(c *gin.Context) error {
	var uri guildURI
	if err := httpx.BindURI(c, &uri); err != nil {
		return err
	}
	req, err := bindMembershipPage(c)
	if err != nil {
		return err
	}
	ctx := c.Request.Context()
	out, err := m.listJoinRequests(ctx, principal.From(ctx), uuid.MustParse(uri.GuildID), req)
	if err != nil {
		return err
	}
	c.JSON(http.StatusOK, out)
	return nil
}

func (m *Module) handleJoinGuild(c *gin.Context) error {
	var uri guildURI
	if err := httpx.BindURI(c, &uri); err != nil {
		return err
	}
	var req joinGuildRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		return err
	}
	ctx := c.Request.Context()
	clientIP := httpx.ClientKey(httpx.ClientIP(c.Request, m.proxyHops))
	status, err := m.JoinGuild(ctx, principal.From(ctx), uuid.MustParse(uri.GuildID), req.Password, clientIP)
	if err != nil {
		return err
	}
	c.JSON(http.StatusCreated, joinGuildResponse{Status: status})
	return nil
}

func (m *Module) handleReviewJoinRequest(c *gin.Context) error {
	var uri joinRequestURI
	if err := httpx.BindURI(c, &uri); err != nil {
		return err
	}
	var req reviewJoinRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		return err
	}
	action, err := domain.ParseReviewAction(string(req.Action))
	if err != nil {
		return err
	}
	ctx := c.Request.Context()
	if err := m.ReviewJoinRequest(ctx, principal.From(ctx), uuid.MustParse(uri.GuildID), uuid.MustParse(uri.RequestID), action, req.Reason); err != nil {
		return err
	}
	c.Status(http.StatusNoContent)
	return nil
}

func (m *Module) handleChangeGuildRole(c *gin.Context) error {
	var uri memberURI
	if err := httpx.BindURI(c, &uri); err != nil {
		return err
	}
	var req changeGuildRoleRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		return err
	}
	role, err := domain.ParseAssignableRole(string(req.Role))
	if err != nil {
		return err
	}
	ctx := c.Request.Context()
	if err := m.ChangeGuildRole(ctx, principal.From(ctx), uuid.MustParse(uri.GuildID), uuid.MustParse(uri.AccountID), role); err != nil {
		return err
	}
	c.Status(http.StatusNoContent)
	return nil
}

func (m *Module) handleKickGuildMember(c *gin.Context) error {
	var uri memberURI
	if err := httpx.BindURI(c, &uri); err != nil {
		return err
	}
	ctx := c.Request.Context()
	if err := m.KickGuildMember(ctx, principal.From(ctx), uuid.MustParse(uri.GuildID), uuid.MustParse(uri.AccountID)); err != nil {
		return err
	}
	c.Status(http.StatusNoContent)
	return nil
}

func (m *Module) handleLeaveGuild(c *gin.Context) error {
	var uri guildURI
	if err := httpx.BindURI(c, &uri); err != nil {
		return err
	}
	ctx := c.Request.Context()
	if err := m.LeaveGuild(ctx, principal.From(ctx), uuid.MustParse(uri.GuildID)); err != nil {
		return err
	}
	c.Status(http.StatusNoContent)
	return nil
}

func (m *Module) handleTransferLeadership(c *gin.Context) error {
	var uri guildURI
	if err := httpx.BindURI(c, &uri); err != nil {
		return err
	}
	var req transferLeadershipRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		return err
	}
	ctx := c.Request.Context()
	if err := m.TransferLeadership(ctx, principal.From(ctx), uuid.MustParse(uri.GuildID), uuid.MustParse(req.AccountID)); err != nil {
		return err
	}
	c.Status(http.StatusNoContent)
	return nil
}
