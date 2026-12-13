// 用途：訪客登入時沿用帳號交易，保留歷史與隊聊起點，處理跨隊佔位、失效申請及隊長交接。

package party

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/events"
	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/messaging"
	"github.com/tian841224/oneshort-backend/internal/party/domain"
	"github.com/tian841224/oneshort-backend/internal/party/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
)

// MergeGuest 在雙方帳號及角色已鎖定後執行。收養時訪客角色已歸會員，必須以角色 ID 區分原會員席位。
func (m *Module) MergeGuest(ctx context.Context, tx db.Tx, in identity.GuestMergeInput) error {
	if tx == nil || in.Result == nil || in.GuestAccountID == in.TargetAccountID || in.GuestAccountID == uuid.Nil || in.TargetAccountID == uuid.Nil || in.GuestCharacterID == uuid.Nil || in.TargetCharacterID == uuid.Nil {
		return fmt.Errorf("party.MergeGuest: 缺少合併交易或身分")
	}
	q := sqlcgen.New(tx)
	accounts := []uuid.UUID{in.GuestAccountID, in.TargetAccountID}
	guestParties, err := q.ListGuestMembershipParties(ctx, in.GuestCharacterID)
	if err != nil {
		return err
	}
	seats, err := q.ListMergeActivities(ctx, accounts)
	if err != nil || (len(seats) == 0 && len(guestParties) == 0) {
		return err
	}
	var pending []uuid.UUID
	if len(seats) != 0 {
		pending, err = q.ListOtherPendingImmediateParties(ctx, sqlcgen.ListOtherPendingImmediatePartiesParams{AccountIds: accounts})
		if err != nil {
			return err
		}
	}
	ids := make([]uuid.UUID, 0, len(guestParties)+len(seats)+len(pending))
	ids = append(ids, guestParties...)
	for _, seat := range seats {
		ids = append(ids, seat.PartyID)
	}
	parties, err := q.LockParties(ctx, append(ids, pending...))
	if err != nil {
		return err
	}
	if err := preserveGuestHistory(ctx, q, in, guestParties); err != nil || len(seats) == 0 {
		return err
	}

	// 帳號鎖擋住新增席位和申請，但等待隊伍鎖時原成員可能被移出。
	seats, err = q.ListMergeActivities(ctx, accounts)
	if err != nil {
		return err
	}
	var guest uuid.UUID
	var member []uuid.UUID
	for _, seat := range seats {
		if seat.CharacterID == in.GuestCharacterID {
			guest = seat.PartyID
		} else {
			member = append(member, seat.PartyID)
		}
	}
	plan := domain.PlanGuestActivity(member, guest, in.GuestCharacterID == in.TargetCharacterID, pending)
	if plan.RemoveGuest {
		if err := m.removeGuestConflict(ctx, tx, in, parties, guest); err != nil {
			return err
		}
		in.Result.Skipped = append(in.Result.Skipped, identity.GuestMergeItem{PartyID: guest, Reason: "ACTIVITY_CONFLICT"})
	}
	if len(plan.CancelAt) == 0 {
		return nil
	}
	now := m.clock.Now()
	cancelled, err := q.CancelGuestApplicationsForMerge(ctx, sqlcgen.CancelGuestApplicationsForMergeParams{
		PartyIds: plan.CancelAt, GuestCharacterID: in.GuestCharacterID, TargetCharacterID: in.TargetCharacterID, DecidedAt: &now,
	})
	if err != nil {
		return err
	}
	notes, err := cancelConflictingApplications(ctx, q, []uuid.UUID{in.TargetAccountID}, plan.CancelAt, now)
	if err != nil {
		return err
	}
	// 通知要送至登入後仍存在的帳號，並套用該會員的通知設定。
	for _, app := range cancelled {
		notes = append(notes, autoCancelledNote(in.TargetAccountID, app.PartyID, app.ID, cancelAcceptedElsewhere))
	}
	return m.messaging.Notify(ctx, tx, notes)
}

// 收養時只需延續在隊起點，其他情形則要在刪除原角色前移轉所有已離隊紀錄。
func preserveGuestHistory(ctx context.Context, q *sqlcgen.Queries, in identity.GuestMergeInput, parties []uuid.UUID) error {
	if len(parties) == 0 {
		return nil
	}
	if in.GuestCharacterID == in.TargetCharacterID {
		return q.ShareAdoptedChatStart(ctx, sqlcgen.ShareAdoptedChatStartParams{
			PartyIds: parties, GuestCharacterID: in.GuestCharacterID, TargetAccountID: in.TargetAccountID,
		})
	}
	return q.MoveGuestPartyHistory(ctx, sqlcgen.MoveGuestPartyHistoryParams{
		PartyIds: parties, GuestCharacterID: in.GuestCharacterID, TargetCharacterID: in.TargetCharacterID,
	})
}

func (m *Module) removeGuestConflict(ctx context.Context, tx db.Tx, in identity.GuestMergeInput, parties []sqlcgen.LockPartiesRow, id uuid.UUID) error {
	for _, p := range parties {
		if p.ID != id {
			continue
		}
		policy := policyOf(p.Kind, p.Scope, p.Timing)
		if !policy.GuestsMayParticipate() || p.Status == string(domain.StatusClosed) {
			return ErrConcurrentChange
		}
		return m.endGuestSeat(ctx, tx, in, lockedParty{ID: id, Policy: policy, Status: p.Status})
	}
	return ErrConcurrentChange
}

func (m *Module) endGuestSeat(ctx context.Context, tx db.Tx, in identity.GuestMergeInput, party lockedParty) error {
	q := sqlcgen.New(tx)
	id := party.ID
	role, err := q.EndGuestConflict(ctx, sqlcgen.EndGuestConflictParams{
		PartyID: id, GuestCharacterID: in.GuestCharacterID, TargetCharacterID: in.TargetCharacterID, LeftAt: ptr(m.clock.Now()),
	})
	if err != nil {
		return err
	}
	if err := m.outbox.Enqueue(ctx, tx, realtime.RevokeSubscriptions(in.GuestAccountID, realtime.SubscriptionRevoked{
		Rooms: []string{realtime.PartyRoom(id), realtime.PartyChatRoom(id)},
	})); err != nil {
		return err
	}
	data := map[string]any{"party_id": id, "character_ids": []uuid.UUID{in.GuestCharacterID}, "reason": "MERGE_CONFLICT"}
	notes := []messaging.Notification{{AccountID: in.TargetAccountID, Type: messaging.NotifyPartyMemberRemoved, Data: data}}
	var revision int64
	if role == "LEADER" {
		promoted, err := q.PromoteFirstMember(ctx, id)
		if err != nil {
			return err
		}
		if promoted == 0 {
			revision, err = m.closeEmptyParty(ctx, tx, party)
			if err != nil {
				return err
			}
		}
	} else {
		leader, err := q.GetLeaderCharacter(ctx, id)
		if err != nil {
			return err
		}
		notes = append(notes, messaging.Notification{AccountID: leader.AccountID, Type: messaging.NotifyPartyMemberLeft, Data: data, ActorCharacterID: &in.TargetCharacterID})
	}
	if revision == 0 {
		revision, err = m.finishPartyChange(ctx, tx, id, party.Status, party.Policy)
		if err != nil {
			return err
		}
	}
	if err := m.messaging.Notify(ctx, tx, notes); err != nil {
		return err
	}
	return m.outbox.Enqueue(ctx, tx, realtime.ToRoom(realtime.PartyRoom(id), events.TypePartyMemberLeft, events.PartyMemberLeft{PartyID: id, Revision: revision}))
}

// 訪客隊長離開後無人可接任，關閉隊伍、取消待審並收回看房者的訂閱。
func (m *Module) closeEmptyParty(ctx context.Context, tx db.Tx, party lockedParty) (int64, error) {
	q := sqlcgen.New(tx)
	now := m.clock.Now()
	id := party.ID
	rev, err := q.CloseEmptyParty(ctx, sqlcgen.CloseEmptyPartyParams{PartyID: id, Now: &now})
	if err != nil {
		return 0, err
	}
	if err := m.messaging.DeletePartyChat(ctx, tx, id); err != nil {
		return 0, err
	}
	cancelled, err := q.CancelPendingForClosure(ctx, sqlcgen.CancelPendingForClosureParams{PartyID: id, DecidedAt: &now})
	if err != nil {
		return 0, err
	}
	notes := make([]messaging.Notification, 0, len(cancelled))
	for _, app := range cancelled {
		notes = append(notes, autoCancelledNote(app.AccountID, id, app.ID, "PARTY_CLOSED"))
	}
	if err := m.messaging.Notify(ctx, tx, notes); err != nil {
		return 0, err
	}
	if err := q.DeletePartyPasswordGrants(ctx, id); err != nil {
		return 0, err
	}
	if err := m.invalidateVisits(ctx, tx, id); err != nil {
		return 0, err
	}
	if err := m.outbox.Enqueue(ctx, tx, realtime.ToRoom(realtime.PartyRoom(id), events.TypePartyClosed,
		events.PartyClosed{PartyID: id, Revision: rev, CloseReason: "EMPTY"})); err != nil {
		return 0, err
	}
	if party.Status == string(domain.StatusHidden) {
		return rev, nil
	}
	return rev, m.publishListChanged(ctx, tx, party.Policy, id, rev)
}
