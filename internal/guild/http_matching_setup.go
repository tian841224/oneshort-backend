// 用途：綁定公會 BOSS 設定、個人角色偏好、每週參與確認與配對候選總覽的 HTTP 請求與回應。

package guild

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/guild/domain"
	"github.com/tian841224/oneshort-backend/internal/kernel/opt"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

type jobSlotInputRequest struct {
	JobClassIDs *[]int16            `json:"job_class_ids" binding:"required,max=64" contract:"minItems=1" doc:"不能重複，每個職業必須存在。"`
	Count       *int16              `json:"count" binding:"required" contract:"minimum=1,maximum=6" doc:"最少人數，不能超過該 BOSS 的 max_members；同一 BOSS 所有 job_slots 的 count 總和不能超過 max_members。"`
	MaxCount    opt.Optional[int16] `json:"max_count" contract:"minimum=1,maximum=6" doc:"最多人數，不能小於 count、不能超過該 BOSS 的 max_members；省略時等於 count。"`
}

func jobSlotInputs(items []jobSlotInputRequest) []domain.JobSlotInput {
	slots := make([]domain.JobSlotInput, len(items))
	for i, item := range items {
		slots[i] = domain.JobSlotInput{
			JobClassIDs: *item.JobClassIDs,
			Count:       *item.Count,
			MaxCount:    item.MaxCount,
		}
	}
	return slots
}

type bossConfigItemRequest struct {
	RaidTargetID string                `json:"raid_target_id" binding:"required,uuid"`
	MaxMembers   *int16                `json:"max_members" binding:"required" contract:"minimum=1,maximum=6"`
	MinLevel     *int16                `json:"min_level" binding:"required" contract:"minimum=1,maximum=200"`
	JobSlots     []jobSlotInputRequest `json:"job_slots" binding:"max=6,dive"`
	Enabled      *bool                 `json:"enabled" binding:"required"`
}

type replaceBossConfigsRequest struct {
	Items          *matchList[bossConfigItemRequest] `json:"items" binding:"required"`
	RequireDiscord opt.Optional[bool]                `json:"require_discord" contract:"nonnull"`
}

type preferenceItemRequest struct {
	CharacterID       string             `json:"character_id" binding:"required,uuid"`
	BossIDs           *[]string          `json:"boss_ids" binding:"required,max=64,dive,uuid" contract:"minItems=1" doc:"必須是公會已啟用的 BOSS；重複的值會合併。"`
	TimeSlots         *[]int             `json:"time_slots" binding:"required,max=336" contract:"minItems=1" doc:"每個值必須介於 0 到 335；重複的值會合併。"`
	AutoSchedule      opt.Optional[bool] `json:"auto_schedule" contract:"nonnull"`
	ConfirmedThisWeek opt.Optional[bool] `json:"confirmed_this_week" contract:"nonnull"`
}

type replacePreferencesRequest struct {
	Items *[]preferenceItemRequest `json:"items" binding:"required,max=100,dive" doc:"同一角色出現多次時合併為一筆。"`
}

type listMatchCandidatesQuery struct {
	BossID *string `form:"boss_id" binding:"omitempty,uuid"`
}

func (m *Module) handleListBossConfigs(c *gin.Context) error {
	var uri guildURI
	if err := httpx.BindURI(c, &uri); err != nil {
		return err
	}
	ctx := c.Request.Context()
	items, err := m.ListBossConfigs(ctx, principal.From(ctx), uuid.MustParse(uri.GuildID))
	if err != nil {
		return err
	}
	c.JSON(http.StatusOK, items)
	return nil
}

func (m *Module) handleReplaceBossConfigs(c *gin.Context) error {
	var uri guildURI
	if err := httpx.BindURI(c, &uri); err != nil {
		return err
	}
	var req replaceBossConfigsRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		return err
	}
	inputs := make([]domain.BossConfigInput, len(*req.Items))
	for i, item := range *req.Items {
		inputs[i] = domain.BossConfigInput{
			RaidTargetID: uuid.MustParse(item.RaidTargetID),
			MaxMembers:   *item.MaxMembers,
			MinLevel:     *item.MinLevel,
			JobSlots:     jobSlotInputs(item.JobSlots),
			Enabled:      *item.Enabled,
		}
	}
	ctx := c.Request.Context()
	items, err := m.ReplaceBossConfigs(ctx, principal.From(ctx), uuid.MustParse(uri.GuildID), inputs, req.RequireDiscord)
	if err != nil {
		return err
	}
	c.JSON(http.StatusOK, items)
	return nil
}

func (m *Module) handleGetMyPreferences(c *gin.Context) error {
	var uri guildURI
	if err := httpx.BindURI(c, &uri); err != nil {
		return err
	}
	ctx := c.Request.Context()
	out, err := m.GetMyPreferences(ctx, principal.From(ctx), uuid.MustParse(uri.GuildID))
	if err != nil {
		return err
	}
	c.JSON(http.StatusOK, out)
	return nil
}

func (m *Module) handleReplaceMyPreferences(c *gin.Context) error {
	var uri guildURI
	if err := httpx.BindURI(c, &uri); err != nil {
		return err
	}
	var req replacePreferencesRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		return err
	}
	inputs := make([]domain.PreferenceInput, len(*req.Items))
	for i, item := range *req.Items {
		bossIDs := make([]uuid.UUID, len(*item.BossIDs))
		for j, rawID := range *item.BossIDs {
			bossIDs[j] = uuid.MustParse(rawID)
		}
		inputs[i] = domain.PreferenceInput{
			CharacterID:       uuid.MustParse(item.CharacterID),
			BossIDs:           bossIDs,
			TimeSlots:         *item.TimeSlots,
			AutoSchedule:      item.AutoSchedule,
			ConfirmedThisWeek: item.ConfirmedThisWeek,
		}
	}
	ctx := c.Request.Context()
	out, err := m.ReplaceMyPreferences(ctx, principal.From(ctx), uuid.MustParse(uri.GuildID), inputs)
	if err != nil {
		return err
	}
	c.JSON(http.StatusOK, out)
	return nil
}

func (m *Module) handleListMatchCandidates(c *gin.Context) error {
	var uri guildURI
	if err := httpx.BindURI(c, &uri); err != nil {
		return err
	}
	var query listMatchCandidatesQuery
	if err := httpx.BindQuery(c, &query); err != nil {
		return err
	}
	var bossID *uuid.UUID
	if query.BossID != nil && *query.BossID != "" {
		parsed, err := uuid.Parse(*query.BossID)
		if err != nil {
			return apperr.ErrValidation.WithFields(apperr.FieldError{
				Field: "boss_id", Code: apperr.CodeRequestValidationFailed, Message: "boss_id 格式必須為 UUID",
			})
		}
		bossID = &parsed
	}
	ctx := c.Request.Context()
	out, err := m.ListMatchCandidates(ctx, principal.From(ctx), uuid.MustParse(uri.GuildID), bossID)
	if err != nil {
		return err
	}
	c.JSON(http.StatusOK, out)
	return nil
}
