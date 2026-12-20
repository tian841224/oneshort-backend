// 用途：依公會提供的配對名單建立預約隊伍，查詢已佔席角色與成員行事曆。

package party

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/kernel/gamecalendar"
	"github.com/tian841224/oneshort-backend/internal/party/domain"
	"github.com/tian841224/oneshort-backend/internal/party/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/outbox"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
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
// 所有隊伍的隊伍、席位、成員與列表事件各以一次寫入完成，資料庫來回次數不隨隊伍數成長。
func (m *Module) CreateGuildParties(ctx context.Context, tx db.Tx, guildID uuid.UUID, generatedAt time.Time, plans []GuildPartyPlan) ([]uuid.UUID, error) {
	if tx == nil || guildID == uuid.Nil {
		return nil, domain.ErrInvalid
	}
	now := generatedAt.UTC()
	ids := make([]uuid.UUID, len(plans))
	snaps := make([]domain.Snapshot, len(plans))
	policies := make([]domain.Policy, len(plans))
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
		snaps[i], policies[i] = agg.Snapshot(), agg.Policy()
		ids[i] = snaps[i].ID
	}
	if len(snaps) == 0 {
		return ids, nil
	}
	if err := insertMatchedParties(ctx, tx, m.outbox, guildID, snaps, policies); err != nil {
		return nil, err
	}
	return ids, nil
}

// insertMatchedParties 一次寫入多支配對隊伍、席位、初始名單，並以一次 outbox 登記所有列表失效事件。
// 新隊伍在交易提交前沒有其他人看得到，也還沒有聊天，初始成員不必鎖聊天發言者。
func insertMatchedParties(ctx context.Context, tx db.Tx, writer *outbox.Writer, guildID uuid.UUID, snaps []domain.Snapshot, policies []domain.Policy) error {
	q := sqlcgen.New(tx)
	n := len(snaps)
	parties := sqlcgen.InsertGuildMatchPartiesParams{
		GuildID: guildID, Ids: make([]uuid.UUID, n), Kinds: make([]string, n), Scopes: make([]string, n), Timings: make([]string, n),
		ScheduledAts: make([]time.Time, n), Types: make([]string, n), TargetRaidIds: make([]uuid.UUID, n), Titles: make([]string, n),
		Notes: make([]string, n), RequiresApprovals: make([]bool, n), AllowUnlinkeds: make([]bool, n), Statuses: make([]string, n),
		LastActivityAts: make([]time.Time, n), ActiveUntils: make([]time.Time, n), Revisions: make([]int64, n),
		CreatedAts: make([]time.Time, n), MatchRunIds: make([]uuid.UUID, n),
	}
	var slots sqlcgen.InsertSlotsParams
	var members sqlcgen.InsertNewPartyMembersParams
	addMember := func(id, partyID, slotID, characterID uuid.UUID, role string, exclusive bool, joinedAt time.Time) {
		members.Ids = append(members.Ids, id)
		members.PartyIds = append(members.PartyIds, partyID)
		members.SlotIds = append(members.SlotIds, slotID)
		members.CharacterIds = append(members.CharacterIds, characterID)
		members.Roles = append(members.Roles, role)
		members.Exclusives = append(members.Exclusives, exclusive)
		members.JoinedAts = append(members.JoinedAts, joinedAt)
	}
	evs := make([]realtime.Event, n)
	for i, s := range snaps {
		// 批次寫入固定不寫密碼、地圖、自訂目標與頻道，只接受這個公會由配對產生的預約首領隊；
		// 帶了這些欄位的資料直接拒絕，避免欄位值被默默丟掉。
		if s.ScheduledAt == nil || s.TargetRaidID == nil || s.GeneratedByMatchRunID == nil || s.RequiresPassword ||
			s.TargetMapID != nil || s.TargetCustomName != nil || s.Channel != nil || s.GuildID == nil || *s.GuildID != guildID {
			return domain.ErrInvalid
		}
		parties.Ids[i], parties.Kinds[i], parties.Scopes[i], parties.Timings[i] = s.ID, string(s.Kind), string(s.Scope), string(s.Timing)
		parties.ScheduledAts[i], parties.Types[i], parties.TargetRaidIds[i] = *s.ScheduledAt, string(s.Type), *s.TargetRaidID
		parties.Titles[i], parties.Notes[i] = s.Title, s.Note
		parties.RequiresApprovals[i], parties.AllowUnlinkeds[i], parties.Statuses[i] = s.RequiresApproval, s.AllowUnlinked, string(s.Status)
		parties.LastActivityAts[i], parties.ActiveUntils[i], parties.Revisions[i] = s.LastActivityAt, s.ActiveUntil, s.Revision
		parties.CreatedAts[i], parties.MatchRunIds[i] = s.CreatedAt, *s.GeneratedByMatchRunID
		for _, sl := range s.Slots {
			slots.Ids = append(slots.Ids, sl.ID)
			slots.PartyIds = append(slots.PartyIds, s.ID)
			slots.SlotOrders = append(slots.SlotOrders, sl.SlotOrder)
			slots.JobClassIds = append(slots.JobClassIds, jobClassArrayLiteral(sl.JobClassIDs))
			slots.MinLevels = append(slots.MinLevels, levelOrZero(sl.MinLevel))
			slots.MaxLevels = append(slots.MaxLevels, levelOrZero(sl.MaxLevel))
			slots.IsRequireds = append(slots.IsRequireds, sl.IsRequired)
			slots.IsOpens = append(slots.IsOpens, sl.IsOpen)
			slots.Notes = append(slots.Notes, sl.Note)
		}
		addMember(s.Leader.MemberID, s.ID, s.Leader.SlotID, s.Leader.CharacterID, "LEADER", s.Leader.Exclusive, s.Leader.JoinedAt)
		for _, member := range s.AssignedMembers {
			id, err := uuid.NewV7()
			if err != nil {
				return fmt.Errorf("party: 產生成員 ID 失敗: %w", err)
			}
			addMember(id, s.ID, member.SlotID, member.CharacterID, "MEMBER", policies[i].Exclusive(), s.CreatedAt)
		}
		ev, err := listChangedEvent(policies[i], s.ID, s.Revision, s.GuildID)
		if err != nil {
			return err
		}
		evs[i] = ev
	}
	if err := q.InsertGuildMatchParties(ctx, parties); err != nil {
		return mapTargetViolation(err, "party.CreateGuildParties: 寫入隊伍失敗")
	}
	if err := q.InsertSlots(ctx, slots); err != nil {
		return fmt.Errorf("party.CreateGuildParties: 寫入席位失敗: %w", err)
	}
	if err := q.InsertNewPartyMembers(ctx, members); err != nil {
		return fmt.Errorf("party.CreateGuildParties: 寫入成員失敗: %w", err)
	}
	return writer.Enqueue(ctx, tx, evs...)
}

// jobClassArrayLiteral 把職業條件寫成 PostgreSQL 陣列字面值，例如 {1,2}；空條件是 {}。
func jobClassArrayLiteral(ids []int16) string {
	var b strings.Builder
	b.WriteByte('{')
	for i, id := range ids {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.Itoa(int(id)))
	}
	b.WriteByte('}')
	return b.String()
}

// levelOrZero 把沒有限制的等級寫成 0；資料表只接受 1–200，0 不會是有效等級。
func levelOrZero(level *int16) int16 {
	if level == nil {
		return 0
	}
	return *level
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
