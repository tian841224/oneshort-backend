// 用途：建立隊伍時驗證輸入與隊長身分。一般建隊與示範隊伍共用席位、成員及事件的寫入流程；公會配對改在 guild_match.go 批次寫入。

package party

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/events"
	"github.com/tian841224/oneshort-backend/internal/party/domain"
	"github.com/tian841224/oneshort-backend/internal/party/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/outbox"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
)

// CreateInput 是建立隊伍的輸入。透過 CreateParty 手動建隊時，隊長必須是呼叫者名下的角色並佔第一格，
// 其餘席位可用 SlotInput.CharacterID 放入呼叫者名下的其他角色。
type CreateInput struct {
	LeaderCharacterID uuid.UUID
	Kind              domain.Kind
	Scope             domain.Scope
	GuildID           *uuid.UUID
	Type              domain.Type

	TargetRaidID     *uuid.UUID
	TargetMapID      *int32
	TargetCustomName *string

	Title            string
	Note             string
	Channel          *string
	ScheduledAt      *time.Time
	RequiresPassword bool
	Password         string
	RequiresApproval bool
	AllowUnlinked    bool

	Slots []domain.SlotInput
}

// prepareParty 驗證隊伍並產生 ID。一般建隊在交易外準備，公會配對在交易內依最新名單建立。
func prepareParty(in CreateInput, now time.Time, match *domain.GuildMatch) (*domain.Party, error) {
	// 先檢查席位數量，再為每個席位產生 ID，避免請求帶大量席位時做無謂的工作。
	if err := domain.CheckSlotCount(len(in.Slots)); err != nil {
		return nil, err
	}
	partyID, err := uuid.NewV7()
	if err != nil {
		return nil, fmt.Errorf("party.CreateParty: 產生隊伍 ID 失敗: %w", err)
	}
	slotIDs := make([]uuid.UUID, len(in.Slots))
	for i := range slotIDs {
		if slotIDs[i], err = uuid.NewV7(); err != nil {
			return nil, fmt.Errorf("party.CreateParty: 產生席位 ID 失敗: %w", err)
		}
	}
	memberID, err := uuid.NewV7()
	if err != nil {
		return nil, fmt.Errorf("party.CreateParty: 產生成員 ID 失敗: %w", err)
	}

	return domain.New(domain.NewInput{
		ID: partyID, SlotIDs: slotIDs, LeaderMemberID: memberID, LeaderCharacter: in.LeaderCharacterID,
		Kind: in.Kind, Scope: in.Scope, GuildID: in.GuildID, Type: in.Type,
		TargetRaidID: in.TargetRaidID, TargetMapID: in.TargetMapID, TargetCustomName: in.TargetCustomName,
		Title: in.Title, Note: in.Note, Channel: in.Channel, ScheduledAt: in.ScheduledAt,
		RequiresPassword: in.RequiresPassword, Password: in.Password, RequiresApproval: in.RequiresApproval,
		AllowUnlinked: in.AllowUnlinked,
		Slots:         in.Slots, Match: match, Now: now,
	})
}

// CreateParty 建立隊伍並回傳建立者視角的詳情。
func (m *Module) CreateParty(ctx context.Context, p principal.Principal, in CreateInput) (Detail, error) {
	if !p.HasSession() {
		return Detail{}, apperr.ErrSessionRequired
	}
	agg, err := prepareParty(in, m.clock.Now(), nil)
	if err != nil {
		return Detail{}, err
	}
	snap := agg.Snapshot()
	if err := m.checkCatalogReferences(ctx, snap); err != nil {
		return Detail{}, err
	}
	var ciphertext []byte
	if snap.RequiresPassword {
		ciphertext, err = m.passwordKeys.Encrypt([]byte(snap.Password), snap.ID[:])
		if err != nil {
			return Detail{}, fmt.Errorf("party.CreateParty: 加密隊伍密碼失敗: %w", err)
		}
	}

	var out Detail
	err = m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		// 鎖定帳號、隊長與同行角色，並用最新的帳號身分授權（訪客只能建立公開即時隊伍）。
		fresh, err := m.lockLeaderAndCompanions(ctx, tx, p, in.LeaderCharacterID, snap.AssignedMembers)
		if err != nil {
			return err
		}
		if fresh.IsGuest() && !agg.Policy().GuestsMayParticipate() {
			return domain.ErrGuestNotAllowed
		}
		if _, err := m.lockGuildAccess(ctx, tx, agg.Policy(), snap.GuildID, fresh.AccountID); err != nil {
			return err
		}
		if agg.Policy().Exclusive() {
			if err := m.reserveLeaderActivity(ctx, tx, snap.ID, fresh.AccountID); err != nil {
				return err
			}
		}
		if err := insertNewParty(ctx, tx, m.outbox, snap, agg.Policy(), ciphertext); err != nil {
			return err
		}
		// 在釋放會員與角色鎖前組好回應，避免提交後的資格變動讓已成功的建隊回報失敗。
		out, err = m.getParty(ctx, sqlcgen.New(tx), fresh, snap.ID)
		return err
	})
	if err != nil {
		return Detail{}, err
	}
	return out, nil
}

// lockLeaderAndCompanions 鎖定隊長與隊長指定的其他角色，確認都是呼叫者名下仍啟用的角色，
// 回傳鎖定隊長時取得的最新帳號身分。其他交易會跨帳號鎖定角色，因此全部角色合併後依 ID 升序上鎖。
func (m *Module) lockLeaderAndCompanions(ctx context.Context, tx db.Tx, p principal.Principal, leaderID uuid.UUID, members []domain.AssignedMember) (principal.Principal, error) {
	ids := make([]uuid.UUID, 0, len(members)+1)
	ids = append(ids, leaderID)
	for _, member := range members {
		ids = append(ids, member.CharacterID)
	}
	slices.SortFunc(ids, func(a, b uuid.UUID) int { return slices.Compare(a[:], b[:]) })
	ids = slices.Compact(ids)
	var leader principal.Principal
	for _, id := range ids {
		_, fresh, err := m.identity.LockOwnedCharacter(ctx, tx, p, id)
		if err != nil {
			return principal.Principal{}, err
		}
		if id == leaderID {
			leader = fresh
		}
	}
	return leader, nil
}

// 新隊伍尚未寫入，不用鎖自己的列。帳號鎖會讓同帳號的新申請等建隊交易結束。
func (m *Module) reserveLeaderActivity(ctx context.Context, tx db.Tx, partyID, accountID uuid.UUID) error {
	q := sqlcgen.New(tx)
	if err := checkActivity(ctx, q, partyID, accountID); err != nil {
		return err
	}
	accounts := []uuid.UUID{accountID}
	ids, err := q.ListOtherPendingImmediateParties(ctx, sqlcgen.ListOtherPendingImmediatePartiesParams{AccountIds: accounts, PartyID: partyID})
	if err != nil || len(ids) == 0 {
		return err
	}
	if _, err := q.LockParties(ctx, ids); err != nil {
		return err
	}
	notes, err := cancelConflictingApplications(ctx, q, accounts, ids, m.clock.Now())
	if err != nil {
		return err
	}
	return m.messaging.Notify(ctx, tx, notes)
}

// insertNewParty 寫入隊伍、席位和初始名單，並在同一交易內登記列表失效事件。
func insertNewParty(ctx context.Context, tx db.Tx, writer *outbox.Writer, s domain.Snapshot, policy domain.Policy, ciphertext []byte) error {
	q := sqlcgen.New(tx)
	if err := q.InsertParty(ctx, sqlcgen.InsertPartyParams{
		ID: s.ID, Kind: string(s.Kind), Scope: string(s.Scope), GuildID: s.GuildID, Timing: string(s.Timing),
		ScheduledAt: s.ScheduledAt, Type: string(s.Type),
		TargetRaidID: s.TargetRaidID, TargetMapID: s.TargetMapID, TargetCustomName: s.TargetCustomName,
		Title: s.Title, Note: s.Note, Channel: s.Channel,
		RequiresPassword: s.RequiresPassword, PasswordCiphertext: ciphertext,
		RequiresApproval: s.RequiresApproval, AllowUnlinked: s.AllowUnlinked,
		Status: string(s.Status), LastActivityAt: s.LastActivityAt, ActiveUntil: s.ActiveUntil,
		Revision: s.Revision, CreatedAt: s.CreatedAt,
		GeneratedByMatchRunID: s.GeneratedByMatchRunID,
	}); err != nil {
		return mapTargetViolation(err, "party.CreateParty: 寫入隊伍失敗")
	}
	for _, sl := range s.Slots {
		if err := q.InsertSlot(ctx, sqlcgen.InsertSlotParams{
			ID: sl.ID, PartyID: s.ID, SlotOrder: sl.SlotOrder, JobClassIds: sl.JobClassIDs,
			MinLevel: sl.MinLevel, MaxLevel: sl.MaxLevel, IsRequired: sl.IsRequired, IsOpen: sl.IsOpen, Note: sl.Note,
		}); err != nil {
			return fmt.Errorf("party.CreateParty: 寫入席位失敗: %w", err)
		}
	}
	if err := q.InsertLeaderMember(ctx, sqlcgen.InsertLeaderMemberParams{
		ID: s.Leader.MemberID, PartyID: s.ID, SlotID: &s.Leader.SlotID, CharacterID: &s.Leader.CharacterID,
		Exclusive: s.Leader.Exclusive, JoinedAt: s.Leader.JoinedAt,
	}); err != nil {
		if db.IsUniqueViolation(err, "party_members_exclusive_uq") {
			return ErrActivityConflict
		}
		return fmt.Errorf("party.CreateParty: 寫入隊長成員失敗: %w", err)
	}
	for _, member := range s.AssignedMembers {
		id, err := uuid.NewV7()
		if err != nil {
			return fmt.Errorf("party: 產生成員 ID 失敗: %w", err)
		}
		if err := insertMember(ctx, q, sqlcgen.InsertMemberParams{
			ID: id, PartyID: s.ID, SlotID: &member.SlotID, CharacterID: &member.CharacterID,
			Exclusive: policy.Exclusive(), JoinedAt: s.CreatedAt,
		}); err != nil {
			if db.IsUniqueViolation(err, "party_members_exclusive_uq") {
				return ErrActivityConflict
			}
			return fmt.Errorf("party: 寫入初始成員失敗: %w", err)
		}
	}
	return publishListChanged(ctx, tx, writer, policy, s.ID, s.Revision, s.GuildID)
}

// mapTargetViolation 把目標外鍵違反（清單目標或地圖在檢查之後被刪除）轉成欄位錯誤，其餘原樣包裝。
func mapTargetViolation(err error, op string) error {
	if db.IsForeignKeyViolation(err, "parties_target_raid_id_fk") || db.IsForeignKeyViolation(err, "parties_target_map_id_fk") {
		return domain.ErrInvalid.WithFields(apperr.FieldError{
			Field: "target", Code: domain.ErrInvalid.Code, Message: "找不到指定的目標",
		})
	}
	return fmt.Errorf("%s: %w", op, err)
}

// publishListChanged 只通知隊伍所屬的列表，公會隊伍不會進入公開房間。
func publishListChanged(ctx context.Context, tx db.Tx, writer *outbox.Writer, policy domain.Policy, id uuid.UUID, revision int64, guildID *uuid.UUID) error {
	ev, err := listChangedEvent(policy, id, revision, guildID)
	if err != nil {
		return err
	}
	return writer.Enqueue(ctx, tx, ev)
}

func listChangedEvent(policy domain.Policy, id uuid.UUID, revision int64, guildID *uuid.UUID) (realtime.Event, error) {
	if !policy.ValidGuildID(guildID) {
		return realtime.Event{}, domain.ErrInvalid
	}
	room := realtime.RoomPartiesPublic
	if policy.RequiresGuild() {
		room = realtime.GuildRoom(*guildID)
	}
	return realtime.ToRoom(room, events.TypePartiesChanged, events.PartiesChanged{PartyID: id, Revision: revision}), nil
}

// checkCatalogReferences 在交易外檢查目標與職業。參照資料依部署時的清單新增或更新。
func (m *Module) checkCatalogReferences(ctx context.Context, s domain.Snapshot) error {
	if err := m.checkTargetReferences(ctx, m.pool, s); err != nil {
		return err
	}
	known, err := m.loadJobClasses(ctx)
	if err != nil {
		return err
	}
	var fields []apperr.FieldError
	for i, sl := range s.Slots {
		fields = append(fields, unknownJobClasses(known, i, sl.JobClassIDs)...)
	}
	if len(fields) > 0 {
		return domain.ErrInvalid.WithFields(fields...)
	}
	return nil
}

func (m *Module) loadJobClasses(ctx context.Context) (map[int16]bool, error) {
	jobs, err := m.catalog.ListJobClasses(ctx, m.pool)
	if err != nil {
		return nil, err
	}
	known := make(map[int16]bool, len(jobs))
	for _, j := range jobs {
		known[j.ID] = true
	}
	return known, nil
}

func unknownJobClasses(known map[int16]bool, index int, ids []int16) []apperr.FieldError {
	var fields []apperr.FieldError
	for _, id := range ids {
		if !known[id] {
			fields = append(fields, apperr.FieldError{
				Field: fmt.Sprintf("slots[%d].job_class_ids", index), Code: domain.ErrInvalid.Code, Message: fmt.Sprintf("找不到職業 %d", id),
			})
		}
	}
	return fields
}

func (m *Module) checkTargetReferences(ctx context.Context, q db.Querier, s domain.Snapshot) error {
	bad := func(field, msg string) error {
		return domain.ErrInvalid.WithFields(apperr.FieldError{Field: field, Code: domain.ErrInvalid.Code, Message: msg})
	}
	if s.TargetRaidID != nil {
		rt, found, err := m.catalog.FindRaidTarget(ctx, q, *s.TargetRaidID)
		if err != nil {
			return err
		}
		switch {
		case !found || !rt.IsEnabled:
			return bad("target", "找不到這個目標")
		case string(rt.Kind) != string(s.Type):
			return bad("target", "目標類型與隊伍類型不符")
		}
	}
	if s.TargetMapID != nil {
		_, found, err := m.catalog.FindMap(ctx, q, *s.TargetMapID)
		if err != nil {
			return err
		}
		if !found {
			return bad("target", "找不到這張地圖")
		}
	}
	return nil
}
