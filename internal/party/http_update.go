// 用途：解析隊伍設定的部分更新，保留未提供、清空與修改三種語意。

package party

import (
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/kernel/opt"
	"github.com/tian841224/oneshort-backend/internal/party/domain"
	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

type updatePartyRequest struct {
	Type             opt.Optional[domain.Type] `json:"type" contract:"nonnull"`
	TargetRaidID     opt.Optional[uuid.UUID]   `json:"target_raid_id"`
	TargetMapID      opt.Optional[int32]       `json:"target_map_id"`
	TargetCustomName opt.Optional[string]      `json:"target_custom_name" contract:"minLength=1,maxLength=64" doc:"自訂目標名稱，以原始輸入計算字數，去掉前後空白後不能是空的；只在類型為 BOSS 或 GROUP 時使用，並與 target_raid_id 二擇一，TRAINING 必須為 null。"`
	Title            opt.Optional[string]      `json:"title" contract:"nonnull,minLength=1,maxLength=64" doc:"標題，以原始輸入計算字數，去掉前後空白後不能是空的。"`
	Note             opt.Optional[string]      `json:"note" contract:"maxLength=500"`
	Channel          opt.Optional[string]      `json:"channel" contract:"pattern=^[0-9]{1,4}$"`
	ScheduledAt      opt.Optional[time.Time]   `json:"scheduled_at"`
	ActiveUntil      opt.Optional[time.Time]   `json:"active_until" contract:"nonnull"`
	RequiresPassword opt.Optional[bool]        `json:"requires_password" contract:"nonnull"`
	Password         opt.Optional[string]      `json:"password" contract:"maxLength=20" doc:"requires_password 為 true 時必須為 1 至 20 字，否則必須是空字串。"`
	RequiresApproval opt.Optional[bool]        `json:"requires_approval" contract:"nonnull"`
	AllowUnlinked    opt.Optional[bool]        `json:"allow_unlinked" contract:"nonnull"`
	Hidden           opt.Optional[bool]        `json:"hidden" contract:"nonnull"`
}

func (m *Module) handleUpdateParty(c *gin.Context) error {
	var uri partyURI
	if err := httpx.BindURI(c, &uri); err != nil {
		return err
	}
	var req updatePartyRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		return err
	}
	if typ, ok := req.Type.Value(); ok {
		if _, err := domain.ParseType(string(typ)); err != nil {
			return err
		}
	}
	ctx := c.Request.Context()
	d, err := m.UpdateParty(ctx, principal.From(ctx), uuid.MustParse(uri.PartyID), domain.SettingsPatch(req))
	if err != nil {
		return err
	}
	// 寫入回應可能被冪等機制保存，密碼只能透過詳情查詢讀取。
	d.Password = nil
	c.JSON(http.StatusOK, toDetailResponse(d))
	return nil
}

func (m *Module) handleConfirmLiveness(c *gin.Context) error {
	var uri partyURI
	if err := httpx.BindURI(c, &uri); err != nil {
		return err
	}
	ctx := c.Request.Context()
	if err := m.ConfirmLiveness(ctx, principal.From(ctx), uuid.MustParse(uri.PartyID)); err != nil {
		return err
	}
	c.Status(http.StatusNoContent)
	return nil
}
