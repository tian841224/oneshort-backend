// 用途：隊長解散，以及閒置、隊長過期或無人接任時共用的關團處理。

package party

import (
	"context"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/events"
	"github.com/tian841224/oneshort-backend/internal/messaging"
	"github.com/tian841224/oneshort-backend/internal/party/domain"
	"github.com/tian841224/oneshort-backend/internal/party/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
)

// CloseParty 讓隊長解散尚未關閉的隊伍。
func (m *Module) CloseParty(ctx context.Context, p principal.Principal, id uuid.UUID) error {
	return m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		fresh, err := m.identity.LockSession(ctx, tx, p)
		if err != nil {
			return err
		}
		q := sqlcgen.New(tx)
		party, err := lockPartySet(ctx, q, []uuid.UUID{id}, id)
		if err != nil {
			return err
		}
		if err := party.authorizeManagement(ctx, q, fresh.AccountID); err != nil {
			return err
		}
		_, err = m.closeLockedParty(ctx, tx, party, domain.CloseByLeader, uuid.Nil)
		return err
	})
}

// closeLockedParty 沿用呼叫端已鎖定隊伍的交易，回傳關團版本。endedGuestID 指定本次結束身分的訪客。
func (m *Module) closeLockedParty(ctx context.Context, tx db.Tx, party lockedParty, reason domain.CloseReason, endedGuestID uuid.UUID) (int64, error) {
	q := sqlcgen.New(tx)
	id := party.ID
	rev, err := q.CloseParty(ctx, sqlcgen.ClosePartyParams{PartyID: id, Reason: string(reason), Now: m.clock.Now()})
	if db.IsNoRows(err) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, err
	}
	// 看房者兼成員時，由成員離隊一次收回兩個房間，先清看房紀錄才能辨識這些帳號。
	if err := m.invalidateVisits(ctx, tx, id); err != nil {
		return 0, err
	}
	members, err := q.EndMembershipsForClosure(ctx, id)
	if err != nil {
		return 0, err
	}
	// 結束成員資格會等待已取得發言資格的交易，下一條查詢才能清除剛提交的訊息。
	if err := m.messaging.DeletePartyChat(ctx, tx, id); err != nil {
		return 0, err
	}
	if err := q.DeletePartyPasswordGrants(ctx, id); err != nil {
		return 0, err
	}
	cancelled, err := q.CancelPendingForClosure(ctx, id)
	if err != nil {
		return 0, err
	}
	if err := m.announceClosure(ctx, tx, party, reason, rev, endedGuestID, members, cancelled); err != nil {
		return 0, err
	}
	return rev, nil
}

func (m *Module) announceClosure(ctx context.Context, tx db.Tx, party lockedParty, reason domain.CloseReason, rev int64, endedGuestID uuid.UUID,
	members []sqlcgen.EndMembershipsForClosureRow, cancelled []sqlcgen.CancelPendingForClosureRow,
) error {
	id := party.ID
	var actor *uuid.UUID
	if reason == domain.CloseByLeader {
		for _, member := range members {
			if member.Role == "LEADER" {
				actor = &member.CharacterID
				break
			}
		}
	}
	notes := make([]messaging.Notification, 0, len(members)+len(cancelled))
	for _, app := range cancelled {
		notes = append(notes, autoCancelledNote(app.AccountID, id, app.ID, "PARTY_CLOSED"))
	}
	room := realtime.PartyRoom(id)
	evs := []realtime.Event{realtime.ToRoom(room, events.TypePartyClosed,
		events.PartyClosed{PartyID: id, Revision: rev, CloseReason: string(reason)})}
	for _, member := range members {
		evs = append(evs, realtime.RevokeSubscriptions(member.AccountID, realtime.SubscriptionRevoked{
			Rooms: []string{room, realtime.PartyChatRoom(id)},
		}))
		if member.AccountID != endedGuestID && party.Policy.NotifyOnClose(reason, member.Role == "LEADER") {
			notes = append(notes, messaging.Notification{
				AccountID: member.AccountID, Type: messaging.NotifyPartyClosed, ActorCharacterID: actor,
				Data: map[string]any{"party_id": id, "close_reason": reason},
			})
		}
	}
	if err := m.messaging.Notify(ctx, tx, notes); err != nil {
		return err
	}
	if err := m.outbox.Enqueue(ctx, tx, evs...); err != nil {
		return err
	}
	if party.Status == string(domain.StatusHidden) {
		return nil
	}
	return publishListChanged(ctx, tx, m.outbox, party.Policy, id, rev)
}
