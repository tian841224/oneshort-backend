// 用途：解析公會配對試算、草案、確認建隊、配對歷史與個人行事曆請求。

package guild

import (
	"bytes"
	"encoding/json"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/guild/domain"
	"github.com/tian841224/oneshort-backend/internal/kernel/opt"
	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
	"github.com/tian841224/oneshort-backend/internal/platform/page"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

type generateRunURI struct {
	GuildID string `uri:"guildId" binding:"required,uuid"`
	RunID   string `uri:"runId" binding:"required,uuid"`
}

type getCurrentDraftQuery struct {
	Cycle string `form:"cycle"`
}

type listMatchRunsQuery struct {
	Status *domain.MatchStatus `form:"status"`
	Limit  *int                `form:"limit" contract:"minimum=1,maximum=100" doc:"每頁筆數，省略時為 20。"`
	Cursor *string             `form:"cursor" contract:"maxLength=512" doc:"上一頁回傳的游標。"`
}

type runMatchRequest struct {
	DryRun    *bool                          `json:"dry_run" binding:"required"`
	Cycle     string                         `json:"cycle"`
	BossIDs   matchList[string]              `json:"boss_ids"`
	Overrides matchList[bossOverrideRequest] `json:"overrides"`
}

type bossOverrideRequest struct {
	BossID     string                `json:"boss_id" binding:"required,uuid"`
	MinMembers opt.Optional[int16]   `json:"min_members" contract:"nonnull,minimum=1,maximum=6" doc:"不能超過該 BOSS 的 max_members。"`
	MinLevel   opt.Optional[int16]   `json:"min_level" contract:"nonnull,minimum=1,maximum=200"`
	JobSlots   []jobSlotInputRequest `json:"job_slots" binding:"max=6,dive"`
}

type generateRunRequest struct {
	Revision  int32                           `json:"revision" binding:"required,gt=0"`
	Overrides matchList[partyOverrideRequest] `json:"overrides"`
}

type partyOverrideRequest struct {
	PartyIndex        *int      `json:"party_index" binding:"required,min=0" doc:"必須小於草稿的隊伍數，且不能重複。"`
	LeaderCharacterID string    `json:"leader_character_id" binding:"required,uuid,ne=00000000-0000-0000-0000-000000000000" doc:"必須是該隊伍的成員。"`
	CharacterIDs      []*string `json:"character_ids" binding:"required,min=1,max=6,dive,omitnil,uuid,ne=00000000-0000-0000-0000-000000000000" doc:"數量必須等於該草稿隊伍的席位數；手動指派不受角色偏好限制。"`
}

// 拒絕拼錯的覆寫欄位與不允許修改的草案條件，避免請求只套用部分內容。
func decodeMatchRequest(data []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	return dec.Decode(dst)
}

func (r *runMatchRequest) UnmarshalJSON(data []byte) error {
	type fields runMatchRequest
	return decodeMatchRequest(data, (*fields)(r))
}

func (r *generateRunRequest) UnmarshalJSON(data []byte) error {
	type fields generateRunRequest
	return decodeMatchRequest(data, (*fields)(r))
}

func (r runMatchRequest) toOptions() domain.MatchOptions {
	options := domain.MatchOptions{
		BossIDs:   make([]uuid.UUID, len(r.BossIDs)),
		Overrides: make([]domain.BossOverride, len(r.Overrides)),
	}
	for i, raw := range r.BossIDs {
		options.BossIDs[i] = uuid.MustParse(raw)
	}
	for i, item := range r.Overrides {
		change := domain.BossOverride{
			BossID:     uuid.MustParse(item.BossID),
			MinMembers: item.MinMembers,
			MinLevel:   item.MinLevel,
		}
		if item.JobSlots != nil {
			slots := jobSlotInputs(item.JobSlots)
			change.JobSlots = &slots
		}
		options.Overrides[i] = change
	}
	return options
}

func (r generateRunRequest) toOverrides() []domain.PartyOverride {
	changes := make([]domain.PartyOverride, len(r.Overrides))
	for i, item := range r.Overrides {
		ids := make([]uuid.UUID, len(item.CharacterIDs))
		for j, raw := range item.CharacterIDs {
			if raw != nil {
				ids[j] = uuid.MustParse(*raw)
			}
		}
		changes[i] = domain.PartyOverride{
			PartyIndex:        *item.PartyIndex,
			LeaderCharacterID: uuid.MustParse(item.LeaderCharacterID),
			CharacterIDs:      ids,
		}
	}
	return changes
}

func (m *Module) handleAuthorizeMatchReplay(c *gin.Context) error {
	var uri guildURI
	if err := httpx.BindURI(c, &uri); err != nil {
		return err
	}
	ctx := c.Request.Context()
	return m.authorizeMatchReplay(ctx, principal.From(ctx), uuid.MustParse(uri.GuildID))
}

func (m *Module) handleRunMatch(c *gin.Context) error {
	var uri guildURI
	if err := httpx.BindURI(c, &uri); err != nil {
		return err
	}
	var req runMatchRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		return err
	}
	week, err := domain.ParseMatchWeek(req.Cycle)
	if err != nil {
		return err
	}
	ctx := c.Request.Context()
	res, err := m.RunMatch(ctx, principal.From(ctx), uuid.MustParse(uri.GuildID), week, *req.DryRun, req.toOptions())
	if err != nil {
		return err
	}
	c.JSON(http.StatusOK, res)
	return nil
}

func (m *Module) handleGenerateRun(c *gin.Context) error {
	var uri generateRunURI
	if err := httpx.BindURI(c, &uri); err != nil {
		return err
	}
	var req generateRunRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		return err
	}
	ctx := c.Request.Context()
	res, err := m.GenerateRun(ctx, principal.From(ctx), uuid.MustParse(uri.GuildID), uuid.MustParse(uri.RunID), req.Revision, req.toOverrides())
	if err != nil {
		return err
	}
	c.JSON(http.StatusOK, res)
	return nil
}

func (m *Module) handleGetCurrentDraft(c *gin.Context) error {
	var uri guildURI
	if err := httpx.BindURI(c, &uri); err != nil {
		return err
	}
	var query getCurrentDraftQuery
	if err := httpx.BindQuery(c, &query); err != nil {
		return err
	}
	week, err := domain.ParseMatchWeek(query.Cycle)
	if err != nil {
		return err
	}
	ctx := c.Request.Context()
	res, err := m.GetCurrentDraft(ctx, principal.From(ctx), uuid.MustParse(uri.GuildID), week)
	if err != nil {
		return err
	}
	c.JSON(http.StatusOK, res)
	return nil
}

func (m *Module) handleListMatchRuns(c *gin.Context) error {
	var uri guildURI
	if err := httpx.BindURI(c, &uri); err != nil {
		return err
	}
	var query listMatchRunsQuery
	if err := httpx.BindQuery(c, &query); err != nil {
		return err
	}
	if query.Status != nil {
		if err := domain.ValidateMatchHistoryStatus(string(*query.Status)); err != nil {
			return err
		}
	}
	req, err := page.NewRequest[ListCursor](query.Limit, query.Cursor)
	if err != nil {
		return err
	}
	ctx := c.Request.Context()
	res, err := m.ListMatchRuns(ctx, principal.From(ctx), uuid.MustParse(uri.GuildID), req)
	if err != nil {
		return err
	}
	c.JSON(http.StatusOK, res)
	return nil
}

func (m *Module) handleGetCalendar(c *gin.Context) error {
	var uri guildURI
	if err := httpx.BindURI(c, &uri); err != nil {
		return err
	}
	ctx := c.Request.Context()
	res, err := m.GetCalendar(ctx, principal.From(ctx), uuid.MustParse(uri.GuildID))
	if err != nil {
		return err
	}
	c.JSON(http.StatusOK, res)
	return nil
}
