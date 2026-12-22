// 用途：以相同的唯讀快照核對成員資格，區分幹部可見的配對明細、全公會歷史與個人行事曆。

package guild

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/guild/domain"
	"github.com/tian841224/oneshort-backend/internal/guild/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/kernel/gamecalendar"
	"github.com/tian841224/oneshort-backend/internal/party"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/page"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

// MatchResult 是幹部的試算、草案與確認結果。試算與未建立草案的空結果沒有紀錄 ID。
type MatchResult struct {
	ID         *uuid.UUID         `json:"id"`
	Revision   int32              `json:"revision,omitempty"`
	Mode       domain.MatchMode   `json:"mode"`
	Status     domain.MatchStatus `json:"status,omitempty"`
	CycleStart time.Time          `json:"cycle_start"`
	CycleEnd   time.Time          `json:"cycle_end"`
	Parties    []matchParty       `json:"parties"`
	Skipped    []matchExclusion   `json:"skipped"`
	Unmatched  []matchExclusion   `json:"unmatched"`
}

type matchParty struct {
	PartyID           *uuid.UUID  `json:"party_id"`
	BossID            uuid.UUID   `json:"boss_id"`
	TimeSlot          int         `json:"time_slot"`
	ScheduledAt       time.Time   `json:"scheduled_at"`
	MinMembers        int16       `json:"min_members"`
	MinLevel          int16       `json:"min_level"`
	LeaderCharacterID uuid.UUID   `json:"leader_character_id"`
	Slots             []matchSlot `json:"slots"`
}

type matchSlot struct {
	CharacterID *uuid.UUID `json:"character_id"`
	JobClassIDs []int16    `json:"job_class_ids"`
	Required    bool       `json:"required"`
}

type matchExclusion struct {
	CharacterID uuid.UUID          `json:"character_id"`
	Reason      domain.MatchReason `json:"reason"`
}

func exclusions(list []domain.MatchExclusion) []matchExclusion {
	out := make([]matchExclusion, len(list))
	for i, item := range list {
		out[i] = matchExclusion(item)
	}
	return out
}

func matchResult(cycle gamecalendar.Cycle, run sqlcgen.GuildGuildMatchRun, plan domain.Plan, ids []uuid.UUID) MatchResult {
	out := MatchResult{
		Mode: domain.MatchManual, CycleStart: cycle.Start, CycleEnd: cycle.DisplayEnd(),
		Parties: make([]matchParty, len(plan.Parties)), Skipped: exclusions(plan.Skipped), Unmatched: exclusions(plan.Unmatched),
	}
	if run.ID != uuid.Nil {
		out.ID = &run.ID
		out.Mode, out.Status, out.Revision = domain.MatchMode(run.Mode), domain.MatchStatus(run.Status), run.Revision
	}
	for i, p := range plan.Parties {
		item := matchParty{
			BossID: p.BossID, TimeSlot: p.TimeSlot, ScheduledAt: cycle.SlotTime(p.TimeSlot), MinMembers: p.MinMembers, MinLevel: p.MinLevel,
			LeaderCharacterID: p.LeaderCharacterID, Slots: make([]matchSlot, len(p.Slots)),
		}
		if len(ids) > 0 {
			item.PartyID = &ids[i]
		}
		for j, s := range p.Slots {
			item.Slots[j] = matchSlot{JobClassIDs: append([]int16{}, s.JobClassIDs...), Required: s.Required}
			if s.CharacterID != uuid.Nil {
				item.Slots[j].CharacterID = &s.CharacterID
			}
		}
		out.Parties[i] = item
	}
	return out
}

func matchCycle(now time.Time, week domain.MatchWeek) gamecalendar.Cycle {
	if week == domain.WeekCurrent {
		return gamecalendar.CurrentCycle(now)
	}
	return gamecalendar.NextCycle(now)
}

func decodeMatchPlan(data []byte) (domain.Plan, error) {
	var plan domain.Plan
	if err := json.Unmarshal(data, &plan); err != nil {
		return domain.Plan{}, fmt.Errorf("guild: 解析配對計畫失敗: %w", err)
	}
	return plan, nil
}

// GetCurrentDraft 只讀取指定週期，經過開打時間的場次在確認時才排除。
func (m *Module) GetCurrentDraft(ctx context.Context, p principal.Principal, guildID uuid.UUID, week domain.MatchWeek) (MatchResult, error) {
	if !week.Valid() {
		return MatchResult{}, domain.ErrInvalid
	}
	var result MatchResult
	err := m.tx.RunReadOnly(ctx, func(ctx context.Context, tx db.Tx) error {
		q := sqlcgen.New(tx)
		role, err := activeRole(ctx, q, guildID, p.AccountID)
		if err != nil {
			return err
		}
		if err := domain.RequireGuildOfficer(actorOf(p), role); err != nil {
			return err
		}
		cycle := matchCycle(m.clock.Now(), week)
		row, err := q.FindCurrentMatchDraft(ctx, sqlcgen.FindCurrentMatchDraftParams{GuildID: guildID, CycleStart: cycle.Start})
		if db.IsNoRows(err) {
			return ErrMatchRunNotFound
		}
		if err != nil {
			return fmt.Errorf("guild: 讀取目前草案失敗: %w", err)
		}
		plan, err := decodeMatchPlan(row.Plan)
		if err != nil {
			return err
		}
		result = matchResult(cycle, row, plan, nil)
		return nil
	})
	if err != nil {
		return MatchResult{}, err
	}
	return result, nil
}

// MatchHistoryItem 只列出生成當時的隊伍摘要，排除個人名單與未入選原因。
type MatchHistoryItem struct {
	ID          uuid.UUID           `json:"id"`
	Mode        domain.MatchMode    `json:"mode"`
	Status      domain.MatchStatus  `json:"status"`
	CycleStart  time.Time           `json:"cycle_start"`
	CycleEnd    time.Time           `json:"cycle_end"`
	GeneratedAt time.Time           `json:"generated_at"`
	Parties     []matchPartySummary `json:"parties"`
}

type matchPartySummary struct {
	PartyID     uuid.UUID `json:"party_id"`
	BossID      uuid.UUID `json:"boss_id"`
	ScheduledAt time.Time `json:"scheduled_at"`
}

// ListMatchRuns 以生成時間與紀錄 ID 降冪列出公會歷史。
func (m *Module) ListMatchRuns(ctx context.Context, p principal.Principal, guildID uuid.UUID, req page.Request[ListCursor]) (page.Page[MatchHistoryItem], error) {
	var out page.Page[MatchHistoryItem]
	at, id, limit, err := membershipPageKeys(req)
	if err != nil {
		return out, err
	}
	err = m.tx.RunReadOnly(ctx, func(ctx context.Context, tx db.Tx) error {
		q := sqlcgen.New(tx)
		role, err := activeRole(ctx, q, guildID, p.AccountID)
		if err != nil {
			return err
		}
		if err := domain.RequireGuildMember(actorOf(p), role); err != nil {
			return err
		}
		rows, err := q.ListGeneratedMatchRuns(ctx, sqlcgen.ListGeneratedMatchRunsParams{GuildID: guildID, AfterAt: at, AfterID: id, PageLimit: limit})
		if err != nil {
			return fmt.Errorf("guild: 查詢配對歷史失敗: %w", err)
		}
		items := make([]MatchHistoryItem, len(rows))
		for i, row := range rows {
			plan, err := decodeMatchPlan(row.Plan)
			if err != nil {
				return err
			}
			// 部分舊紀錄的隊伍已在過去的清理中刪除，這裡只會有仍存在的隊伍；位置必須落在計畫範圍內。
			if len(row.PartyIds) != len(row.PartyIndexes) || len(row.PartyIds) > len(plan.Parties) {
				return fmt.Errorf("guild: 配對紀錄與生成隊伍不符")
			}
			cycle := gamecalendar.CurrentCycle(row.CycleStart)
			item := MatchHistoryItem{
				ID: row.ID, Mode: domain.MatchMode(row.Mode), Status: domain.MatchGenerated, CycleStart: cycle.Start, CycleEnd: cycle.DisplayEnd(),
				GeneratedAt: row.GeneratedAt.UTC(), Parties: make([]matchPartySummary, len(row.PartyIds)),
			}
			for j, index := range row.PartyIndexes {
				if int(index) >= len(plan.Parties) {
					return fmt.Errorf("guild: 配對紀錄與生成隊伍不符")
				}
				team := plan.Parties[index]
				item.Parties[j] = matchPartySummary{PartyID: row.PartyIds[j], BossID: team.BossID, ScheduledAt: cycle.SlotTime(team.TimeSlot)}
			}
			items[i] = item
		}
		out, err = page.Build(items, req.Limit, func(item MatchHistoryItem) ListCursor { return ListCursor{CreatedAt: item.GeneratedAt, ID: item.ID} })
		return err
	})
	if err != nil {
		return page.Page[MatchHistoryItem]{}, err
	}
	return out, nil
}

// GetCalendar 從遊戲時區今日零時查到下個配對週期結束，涵蓋至少七天。
func (m *Module) GetCalendar(ctx context.Context, p principal.Principal, guildID uuid.UUID) (page.Page[party.GuildScheduleItem], error) {
	var result page.Page[party.GuildScheduleItem]
	err := m.tx.RunReadOnly(ctx, func(ctx context.Context, tx db.Tx) error {
		role, err := activeRole(ctx, sqlcgen.New(tx), guildID, p.AccountID)
		if err != nil {
			return err
		}
		if err := domain.RequireGuildMember(actorOf(p), role); err != nil {
			return err
		}
		now := m.clock.Now()
		result.Items, err = m.parties.ListAccountGuildSchedule(ctx, tx, p.AccountID, guildID, gamecalendar.DayStart(now), gamecalendar.NextCycle(now).End)
		return err
	})
	if err != nil {
		return page.Page[party.GuildScheduleItem]{}, err
	}
	return result, nil
}
