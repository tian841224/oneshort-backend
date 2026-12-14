// 用途：訪客身分結束時，在帳號交易內處理離隊、隊長交接、取消申請與看房資格。

package party

import (
	"context"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/party/domain"
	"github.com/tian841224/oneshort-backend/internal/party/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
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
	rosters, err := departureRosters(ctx, q, ids, accountID, principal.KindGuest)
	if err != nil {
		return false, 0, err
	}
	for _, p := range parties {
		roster := rosters[p.ID]
		if len(roster) == 0 {
			continue
		}
		party := lockedParty{ID: p.ID, Policy: policyOf(p.Kind, p.Scope, p.Timing), GuildID: p.GuildID, Status: p.Status, HiddenReason: p.HiddenReason}
		plan, err := party.Policy.PlanGuestDeparture(accountID, roster)
		if err != nil {
			return false, 0, err
		}
		if plan.Close {
			_, err = m.closeLockedParty(ctx, tx, party, domain.CloseLeaderExpired, principal.Principal{AccountID: accountID, Kind: principal.KindGuest})
		} else {
			err = m.applyAccountDeparture(ctx, tx, party, plan)
		}
		if err != nil {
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

func departureRosters(ctx context.Context, q *sqlcgen.Queries, ids []uuid.UUID, accountID uuid.UUID, kind principal.Kind) (map[uuid.UUID][]domain.DepartureMember, error) {
	members, err := q.ListDepartureRosters(ctx, sqlcgen.ListDepartureRostersParams{PartyIds: ids, AccountID: accountID, AccountKind: string(kind)})
	if err != nil {
		return nil, err
	}
	rosters := make(map[uuid.UUID][]domain.DepartureMember)
	for _, member := range members {
		rosters[member.PartyID] = append(rosters[member.PartyID], domain.DepartureMember{
			ID: member.ID, CharacterID: member.CharacterID, AccountID: member.AccountID, Leader: member.Role == "LEADER",
		})
	}
	return rosters, nil
}

func (m *Module) applyAccountDeparture(ctx context.Context, tx db.Tx, party lockedParty, plan domain.AccountDeparture) error {
	if err := m.endMemberships(ctx, tx, party, plan.Departure); err != nil {
		return err
	}
	if plan.Close {
		// 離會者保留 GUILD_LEFT，只有剩下的手動佔位因關團結束。
		revision, err := m.closeLockedParty(ctx, tx, party, domain.CloseEmpty, principal.Principal{})
		if err != nil {
			return err
		}
		return m.announceDeparture(ctx, tx, party.ID, revision, plan.Departure)
	}
	if plan.SuccessorID != uuid.Nil {
		n, err := sqlcgen.New(tx).PromotePartySuccessor(ctx, sqlcgen.PromotePartySuccessorParams{PartyID: party.ID, MemberID: plan.SuccessorID})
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
