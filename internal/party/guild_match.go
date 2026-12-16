// 用途：依公會提供的配對名單建立預約隊伍，查詢已佔席角色與成員行事曆。

package party

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/kernel/gamecalendar"
	"github.com/tian841224/oneshort-backend/internal/party/domain"
	"github.com/tian841224/oneshort-backend/internal/party/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
)

// GuildPartyPlan 包含公會在交易中驗證完成的首領場次、加入條件及席位。
type GuildPartyPlan struct {
	RunID             uuid.UUID
	BossID            uuid.UUID
	LeaderCharacterID uuid.UUID
	Title             string
	ScheduledAt       time.Time
	AllowUnlinked     bool
	MinLevel          int16
	Slots             []GuildPartySlot
}

// GuildPartySlot 的 CharacterID 為空 UUID 時保留空席。
type GuildPartySlot struct {
	CharacterID uuid.UUID
	JobClassIDs []int16
	Required    bool
}

// CreateGuildParties 沿用公會交易建隊，依名單順序回傳隊伍 ID。
// 呼叫端須依序鎖定帳號、角色、公會與會員，驗證席位資格及已指派狀態。
// generatedAt 是公會篩選尚未開打場次的時點，所有隊伍共用這個時間。
func (m *Module) CreateGuildParties(ctx context.Context, tx db.Tx, guildID uuid.UUID, generatedAt time.Time, plans []GuildPartyPlan) ([]uuid.UUID, error) {
	if tx == nil || guildID == uuid.Nil {
		return nil, domain.ErrInvalid
	}
	now := generatedAt.UTC()
	ids := make([]uuid.UUID, len(plans))
	for i, plan := range plans {
		if err := domain.CheckSlotCount(len(plan.Slots)); err != nil {
			return nil, err
		}
		in := CreateInput{
			LeaderCharacterID: plan.LeaderCharacterID, Kind: domain.KindStandard, Scope: domain.ScopeGuild,
			GuildID: &guildID, Type: domain.TypeBoss, TargetRaidID: &plan.BossID, Title: plan.Title,
			ScheduledAt: &plan.ScheduledAt, AllowUnlinked: plan.AllowUnlinked, Slots: make([]domain.SlotInput, len(plan.Slots)),
		}
		match := domain.GuildMatch{RunID: plan.RunID, CharacterIDs: make([]uuid.UUID, len(plan.Slots))}
		for j, slot := range plan.Slots {
			in.Slots[j] = domain.SlotInput{JobClassIDs: slot.JobClassIDs, MinLevel: &plan.MinLevel, IsRequired: slot.Required}
			match.CharacterIDs[j] = slot.CharacterID
		}
		agg, err := prepareParty(in, now, &match)
		if err != nil {
			return nil, err
		}
		s := agg.Snapshot()
		if err := insertNewParty(ctx, tx, m.outbox, s, agg.Policy(), nil); err != nil {
			return nil, err
		}
		ids[i] = s.ID
	}
	return ids, nil
}

// ListGuildBossAssignments 回傳指定公會與週期內，招募中或滿員預約首領隊的佔席角色，每角只列一次。
func (m *Module) ListGuildBossAssignments(ctx context.Context, q db.Querier, guildID uuid.UUID, cycle gamecalendar.Cycle) ([]uuid.UUID, error) {
	ids, err := sqlcgen.New(q).ListGuildBossAssignments(ctx, sqlcgen.ListGuildBossAssignmentsParams{
		GuildID: guildID, StartAt: cycle.Start, EndAt: cycle.End,
	})
	if err != nil {
		return nil, fmt.Errorf("party: 查詢公會預約首領隊已佔席角色失敗: %w", err)
	}
	return ids, nil
}

// GuildScheduleItem 是本人一個角色的預約場次。手動建隊的自訂目標沒有 BossID。
type GuildScheduleItem struct {
	PartyID       uuid.UUID  `json:"party_id"`
	CharacterID   uuid.UUID  `json:"character_id"`
	BossID        *uuid.UUID `json:"boss_id"`
	ScheduledAt   time.Time  `json:"scheduled_at"`
	TargetName    string     `json:"target_name"`
	CharacterName string     `json:"character_name"`
	CharacterCode *string    `json:"character_code"`
}

// ListAccountGuildSchedule 依開打時間列出指定公會內本人啟用角色的預約首領場次，含起點不含終點。
func (m *Module) ListAccountGuildSchedule(ctx context.Context, q db.Querier, accountID, guildID uuid.UUID, from, to time.Time) ([]GuildScheduleItem, error) {
	rows, err := sqlcgen.New(q).ListAccountGuildSchedule(ctx, sqlcgen.ListAccountGuildScheduleParams{
		AccountID: accountID, GuildID: guildID, StartAt: from, EndAt: to,
	})
	if err != nil {
		return nil, fmt.Errorf("party: 查詢成員公會行事曆失敗: %w", err)
	}
	items := make([]GuildScheduleItem, len(rows))
	for i, row := range rows {
		items[i] = GuildScheduleItem(row)
		items[i].ScheduledAt = row.ScheduledAt.UTC()
	}
	return items, nil
}
