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
	JobClassIDs      opt.Optional[[]int16]   `json:"job_class_ids"`
	MinLevel         opt.Optional[int16]     `json:"min_level"`
	MaxLevel         opt.Optional[int16]     `json:"max_level"`
	IsRequired       opt.Optional[bool]      `json:"is_required"`
	IsOpen           opt.Optional[bool]      `json:"is_open" contract:"nonnull"`
	Note             opt.Optional[string]    `json:"note"`
	PlaceholderLabel opt.Optional[string]    `json:"placeholder_label"`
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
