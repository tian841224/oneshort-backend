// 用途：解析隊長開啟編輯時的名單與儲存時的最終席位。

package party

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/kernel/opt"
	"github.com/tian841224/oneshort-backend/internal/party/domain"
	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

type slotBaseRequest struct {
	ID       uuid.UUID               `json:"id" binding:"required"`
	MemberID opt.Optional[uuid.UUID] `json:"member_id"`
}

type slotReplacementRequest struct {
	ID       *uuid.UUID              `json:"id"`
	MemberID opt.Optional[uuid.UUID] `json:"member_id"`
	slotEditRequest
}

type replacePartyRequest struct {
	Revision         int64                     `json:"revision" binding:"required,gt=0"`
	BaseSlots        []slotBaseRequest         `json:"base_slots" binding:"required,min=1,max=6,dive"`
	Slots            []*slotReplacementRequest `json:"slots" binding:"required,min=1,max=6,dive,required"`
	RemovedMemberIDs []uuid.UUID               `json:"removed_member_ids" binding:"max=6"`
}

func (r replacePartyRequest) toInput() domain.Replacement {
	in := domain.Replacement{Revision: r.Revision, RemovedMemberIDs: r.RemovedMemberIDs}
	for _, base := range r.BaseSlots {
		in.BaseSlots = append(in.BaseSlots, domain.SlotBase(base))
	}
	for _, slot := range r.Slots {
		in.Slots = append(in.Slots, domain.SlotReplacement{
			ID: slot.ID, MemberID: slot.MemberID, Edit: domain.SlotEdit(slot.slotEditRequest),
		})
	}
	return in
}

func (m *Module) handleReplaceParty(c *gin.Context) error {
	var uri partyURI
	if err := httpx.BindURI(c, &uri); err != nil {
		return err
	}
	var req replacePartyRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		return err
	}
	ctx := c.Request.Context()
	d, err := m.ReplaceParty(ctx, principal.From(ctx), uuid.MustParse(uri.PartyID), req.toInput())
	if err != nil {
		return err
	}
	d.Password = nil
	c.JSON(http.StatusOK, toDetailResponse(d))
	return nil
}
