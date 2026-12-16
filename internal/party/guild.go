// 用途：在公會寫入交易內移除所有相關角色、取消申請、收回管理權與關閉隊伍。

package party

import (
	"context"
	"slices"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/messaging"
	"github.com/tian841224/oneshort-backend/internal/party/domain"
	"github.com/tian841224/oneshort-backend/internal/party/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
)

// EvictFromGuildParties 移除離會者在該公會所有未關閉隊伍的資格。呼叫端已鎖定公會。
func (m *Module) EvictFromGuildParties(ctx context.Context, tx db.Tx, guildID, accountID uuid.UUID) error {
	if tx == nil || guildID == uuid.Nil || accountID == uuid.Nil {
		return domain.ErrInvalid
	}
	q := sqlcgen.New(tx)
	ids, err := q.ListGuildDepartureParties(ctx, sqlcgen.ListGuildDeparturePartiesParams{GuildID: guildID, AccountID: accountID})
	if err != nil || len(ids) == 0 {
		return err
	}
	parties, err := lockGuildParties(ctx, q, guildID, ids)
	if err != nil {
		return err
	}
	if len(parties) == 0 {
		return nil
	}
	// 排除等鎖期間已關閉的隊伍，連申請與密碼授權也不再寫入。
	ids = ids[:0]
	for _, party := range parties {
		ids = append(ids, party.ID)
	}
	cancelled, err := q.CancelGuildPartyApplications(ctx, sqlcgen.CancelGuildPartyApplicationsParams{
		PartyIds: ids, AccountID: accountID, Now: m.clock.Now(),
	})
	if err != nil {
		return err
	}
	notes := make([]messaging.Notification, 0, len(cancelled))
	for _, app := range cancelled {
		notes = append(notes, autoCancelledNote(accountID, app.PartyID, app.ID, "GUILD_LEFT"))
	}
	if err := q.DeleteAccountPartyGrants(ctx, sqlcgen.DeleteAccountPartyGrantsParams{PartyIds: ids, AccountID: accountID}); err != nil {
		return err
	}
	rosters, err := departureRosters(ctx, q, ids, accountID, principal.KindMember)
	if err != nil {
		return err
	}
	for _, party := range parties {
		roster := rosters[party.ID]
		if len(roster) == 0 {
			continue
		}
		plan, err := party.Policy.PlanGuildDeparture(accountID, roster)
		if err != nil {
			return err
		}
		if err := m.applyAccountDeparture(ctx, tx, party, plan); err != nil {
			return err
		}
	}
	return m.messaging.Notify(ctx, tx, notes)
}

// CloseGuildParties 在公會停用前關閉所有仍開放的隊伍，保留已關閉的原因和歷史。
func (m *Module) CloseGuildParties(ctx context.Context, tx db.Tx, guildID uuid.UUID) error {
	if tx == nil || guildID == uuid.Nil {
		return domain.ErrInvalid
	}
	q := sqlcgen.New(tx)
	ids, err := q.ListOpenGuildParties(ctx, guildID)
	if err != nil || len(ids) == 0 {
		return err
	}
	parties, err := lockGuildParties(ctx, q, guildID, ids)
	if err != nil {
		return err
	}
	for _, party := range parties {
		if _, err := m.closeLockedParty(ctx, tx, party, domain.CloseGuildDisbanded, principal.Principal{}); err != nil {
			return err
		}
	}
	return nil
}

// 公會鎖阻止新增隊伍和參與資格。等候隊伍鎖期間，閒置排程仍可能先行關團。
func lockGuildParties(ctx context.Context, q *sqlcgen.Queries, guildID uuid.UUID, ids []uuid.UUID) ([]lockedParty, error) {
	rows, err := q.LockParties(ctx, ids)
	if err != nil {
		return nil, err
	}
	if len(rows) != len(ids) {
		return nil, ErrConcurrentChange
	}
	parties := make([]lockedParty, 0, len(rows))
	for _, row := range rows {
		policy := policyOf(row.Kind, row.Scope, row.Timing)
		if !policy.ValidGuildID(row.GuildID) || row.GuildID == nil || *row.GuildID != guildID {
			return nil, ErrConcurrentChange
		}
		if row.Status != string(domain.StatusClosed) {
			parties = append(parties, lockedParty{ID: row.ID, Policy: policy, GuildID: row.GuildID, Status: row.Status, HiddenReason: row.HiddenReason})
		}
	}
	return parties, nil
}

// RevokeGuildManagement 撤銷僅憑職務取得的隊伍狀態訂閱，保留本人的在隊資格。
func (m *Module) RevokeGuildManagement(ctx context.Context, tx db.Tx, guildIDs []uuid.UUID, accountID uuid.UUID) error {
	if tx == nil || slices.Contains(guildIDs, uuid.Nil) || accountID == uuid.Nil {
		return domain.ErrInvalid
	}
	if len(guildIDs) == 0 {
		return nil
	}
	ids, err := sqlcgen.New(tx).ListGuildManagementRooms(ctx, sqlcgen.ListGuildManagementRoomsParams{GuildIds: guildIDs, AccountID: accountID})
	if err != nil {
		return err
	}
	evs := make([]realtime.Event, 0, len(ids))
	for _, id := range ids {
		evs = append(evs, revokeVisit(id, accountID, false))
	}
	return m.outbox.Enqueue(ctx, tx, evs...)
}

// 已在隊的幹部由關團流程一次收回兩個房間。未在隊的幹部只有隊伍狀態訂閱。
func guildClosureRevocations(ctx context.Context, q *sqlcgen.Queries, party lockedParty, members []sqlcgen.EndMembershipsForClosureRow) ([]realtime.Event, error) {
	if party.GuildID == nil {
		return nil, ErrConcurrentChange
	}
	managers, err := q.ListGuildPartyManagers(ctx, *party.GuildID)
	if err != nil {
		return nil, err
	}
	evs := make([]realtime.Event, 0, len(managers))
	for _, id := range managers {
		if !slices.ContainsFunc(members, func(member sqlcgen.EndMembershipsForClosureRow) bool { return member.AccountID == id }) {
			evs = append(evs, revokeVisit(party.ID, id, false))
		}
	}
	return evs, nil
}
