// 用途：解析指定角色、全部角色離隊及依成員 ID 踢人的請求。

package party

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

type leavePartyQuery struct {
	CharacterID *string `form:"character_id" binding:"omitempty,uuid"`
	All         *bool   `form:"all"`
}

type kickMemberURI struct {
	PartyID  string `uri:"partyId" binding:"required,uuid"`
	MemberID string `uri:"memberId" binding:"required,uuid"`
}

func (m *Module) handleLeaveParty(c *gin.Context) error {
	var uri partyURI
	if err := httpx.BindURI(c, &uri); err != nil {
		return err
	}
	var q leavePartyQuery
	if err := httpx.BindQuery(c, &q); err != nil {
		return err
	}
	if len(c.QueryArray("character_id")) > 1 || len(c.QueryArray("all")) > 1 || (q.All != nil && !*q.All) {
		return apperr.ErrValidation
	}
	in := LeavePartyInput{PartyID: uuid.MustParse(uri.PartyID), All: q.All != nil}
	if q.CharacterID != nil {
		in.CharacterID = ptr(uuid.MustParse(*q.CharacterID))
	}
	ctx := c.Request.Context()
	if err := m.LeaveParty(ctx, principal.From(ctx), in); err != nil {
		return err
	}
	c.Status(http.StatusNoContent)
	return nil
}

func (m *Module) handleKickMember(c *gin.Context) error {
	var uri kickMemberURI
	if err := httpx.BindURI(c, &uri); err != nil {
		return err
	}
	ctx := c.Request.Context()
	if err := m.KickMember(ctx, principal.From(ctx), uuid.MustParse(uri.PartyID), uuid.MustParse(uri.MemberID)); err != nil {
		return err
	}
	c.Status(http.StatusNoContent)
	return nil
}
