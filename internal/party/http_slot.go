// 用途：席位管理的 HTTP 輸入與輸出。新增與部分更新共用同一組欄位。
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

type slotURI struct {
	PartyID string `uri:"partyId" binding:"required,uuid"`
	SlotID  string `uri:"slotId" binding:"required,uuid"`
}

type slotEditRequest struct {
	JobClassIDs      opt.Optional[[]int16]   `json:"job_class_ids" contract:"maxItems=64" doc:"職業條件，去除重複後計算數量；只有一般隊伍會檢查，快速隊伍會忽略並清除。"`
	MinLevel         opt.Optional[int16]     `json:"min_level" contract:"minimum=1,maximum=200" doc:"最低等級；只有一般隊伍會檢查，有給值時才檢查，且不能高於最高等級。"`
	MaxLevel         opt.Optional[int16]     `json:"max_level" contract:"minimum=1,maximum=200" doc:"最高等級；只有一般隊伍會檢查，有給值時才檢查，且不能低於最低等級。"`
	IsRequired       opt.Optional[bool]      `json:"is_required"`
	IsOpen           opt.Optional[bool]      `json:"is_open" contract:"nonnull"`
	Note             opt.Optional[string]    `json:"note" contract:"maxLength=500" doc:"席位備註，所有隊伍種類都檢查字數。"`
	PlaceholderLabel opt.Optional[string]    `json:"placeholder_label" contract:"minLength=1,maxLength=20" doc:"手動佔位名稱，不去掉空白；不能與 character_id 同時給。"`
	CharacterID      opt.Optional[uuid.UUID] `json:"character_id" contract:"nonnull"`
}

func (m *Module) handleAddSlot(c *gin.Context) error {
	var uri partyURI
	if err := httpx.BindURI(c, &uri); err != nil {
		return err
	}
	var req slotEditRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		return err
	}
	ctx := c.Request.Context()
	slot, err := m.AddSlot(ctx, principal.From(ctx), uuid.MustParse(uri.PartyID), domain.SlotEdit(req))
	if err != nil {
		return err
	}
	c.JSON(http.StatusCreated, toSlotResponse(slot))
	return nil
}

func (m *Module) handleUpdateSlot(c *gin.Context) error {
	var uri slotURI
	if err := httpx.BindURI(c, &uri); err != nil {
		return err
	}
	var req slotEditRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		return err
	}
	ctx := c.Request.Context()
	slot, err := m.UpdateSlot(ctx, principal.From(ctx), uuid.MustParse(uri.PartyID), uuid.MustParse(uri.SlotID), domain.SlotEdit(req))
	if err != nil {
		return err
	}
	c.JSON(http.StatusOK, toSlotResponse(slot))
	return nil
}

func (m *Module) handleDeleteSlot(c *gin.Context) error {
	var uri slotURI
	if err := httpx.BindURI(c, &uri); err != nil {
		return err
	}
	ctx := c.Request.Context()
	if err := m.DeleteSlot(ctx, principal.From(ctx), uuid.MustParse(uri.PartyID), uuid.MustParse(uri.SlotID)); err != nil {
		return err
	}
	c.Status(http.StatusNoContent)
	return nil
}
