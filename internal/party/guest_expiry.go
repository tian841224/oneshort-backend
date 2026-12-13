// 用途：訪客身分結束時，在帳號交易內處理離隊、隊長交接、取消申請與看房資格。

package party

import (
	"context"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/party/domain"
	"github.com/tian841224/oneshort-backend/internal/party/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
)

// OnGuestExpired 回報訪客是否離隊及取消的待審申請數。呼叫端須已鎖定訪客帳號。
func (m *Module) OnGuestExpired(ctx context.Context, tx db.Tx, accountID uuid.UUID) (leftParty bool, cancelledApplications int, err error) {
	if tx == nil || accountID == uuid.Nil {
		return false, 0, domain.ErrInvalid
	}
	q := sqlcgen.New(tx)
	ids, err := q.ListGuestParties(ctx, accountID)
	if err != nil || len(ids) == 0 {
		return false, 0, err
	}
	// 帳號鎖擋住新申請、入隊和進房，既有資格可能在等待隊伍鎖期間失效。
	parties, err := q.LockParties(ctx, ids)
	if err != nil {
		return false, 0, err
	}
	if len(parties) != len(ids) {
		return false, 0, ErrConcurrentChange
	}
	count, err := q.CancelGuestApplications(ctx, sqlcgen.CancelGuestApplicationsParams{PartyIds: ids, AccountID: accountID, Now: m.clock.Now()})
	if err != nil {
		return false, 0, err
	}
	members, err := q.ListGuestRosters(ctx, sqlcgen.ListGuestRostersParams{PartyIds: ids, AccountID: accountID})
	if err != nil {
		return false, 0, err
	}
	rosters := make(map[uuid.UUID][]domain.DepartureMember)
	for _, member := range members {
		rosters[member.PartyID] = append(rosters[member.PartyID], domain.DepartureMember{
			ID: member.ID, CharacterID: member.CharacterID, AccountID: member.AccountID, Leader: member.Role == "LEADER",
		})
	}
	for _, p := range parties {
		roster := rosters[p.ID]
		if len(roster) == 0 {
			continue
		}
		party := lockedParty{ID: p.ID, Policy: policyOf(p.Kind, p.Scope, p.Timing), Status: p.Status, HiddenReason: p.HiddenReason}
		if err := m.removeExpiredGuest(ctx, tx, party, accountID, roster); err != nil {
			return false, 0, err
		}
	}
	// 已離隊的帳號在離隊時一次撤銷兩個房間，剩餘的看房紀錄只撤銷狀態訂閱。
	if err := q.DeleteGuestPasswordGrants(ctx, sqlcgen.DeleteGuestPasswordGrantsParams{PartyIds: ids, AccountID: accountID}); err != nil {
		return false, 0, err
	}
	visits, err := q.DeleteGuestVisits(ctx, sqlcgen.DeleteGuestVisitsParams{PartyIds: ids, AccountID: accountID})
	if err != nil {
		return false, 0, err
	}
	evs := make([]realtime.Event, len(visits))
	for i, id := range visits {
		evs[i] = revokeVisit(id, accountID)
	}
	if err := m.outbox.Enqueue(ctx, tx, evs...); err != nil {
		return false, 0, err
	}
	return len(rosters) > 0, int(count), nil
}

func (m *Module) removeExpiredGuest(ctx context.Context, tx db.Tx, party lockedParty, accountID uuid.UUID, roster []domain.DepartureMember) error {
	plan, err := party.Policy.PlanGuestDeparture(accountID, roster)
	if err != nil {
		return err
	}
	if plan.Close {
		_, err := m.closeLockedParty(ctx, tx, party, domain.CloseLeaderExpired, accountID)
		return err
	}
	if err := m.endMemberships(ctx, tx, party, plan.Departure); err != nil {
		return err
	}
	if plan.SuccessorID != uuid.Nil {
		n, err := sqlcgen.New(tx).PromoteGuestSuccessor(ctx, sqlcgen.PromoteGuestSuccessorParams{PartyID: party.ID, MemberID: plan.SuccessorID})
		if err != nil {
			return err
		}
		if n != 1 {
			return ErrConcurrentChange
		}
	}
	revision, err := m.finishPartyChange(ctx, tx, party, nil, m.clock.Now())
	if err != nil {
		return err
	}
	return m.announceDeparture(ctx, tx, party.ID, revision, plan.Departure)
}
