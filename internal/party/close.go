// 用途：管理者關團，以及閒置、隊長過期、無人接任或公會解散時共用的關團處理。

package party

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/events"
	"github.com/tian841224/oneshort-backend/internal/messaging"
	"github.com/tian841224/oneshort-backend/internal/party/domain"
	"github.com/tian841224/oneshort-backend/internal/party/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
)

// CloseParty 讓隊長或公會管理者解散尚未關閉的隊伍。
func (m *Module) CloseParty(ctx context.Context, p principal.Principal, id uuid.UUID) error {
	return m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		fresh, err := m.identity.LockSession(ctx, tx, p)
		if err != nil {
			return err
		}
		q := sqlcgen.New(tx)
		party, err := m.lockPartySet(ctx, tx, []uuid.UUID{id}, id, fresh.AccountID)
		if err != nil {
			return err
		}
		if _, err := party.authorizeManagement(ctx, q, fresh.AccountID, manageParty); err != nil {
			return err
		}
		_, err = m.closeLockedParty(ctx, tx, party, domain.CloseByLeader, fresh)
		return err
	})
}

// closeLockedParty 沿用呼叫端已鎖定隊伍的交易，回傳關團版本。訪客過期時傳入結束身分的帳號以排除通知。
func (m *Module) closeLockedParty(ctx context.Context, tx db.Tx, party lockedParty, reason domain.CloseReason, actor principal.Principal) (int64, error) {
	revisions, err := m.closeLockedParties(ctx, tx, []lockedParty{party}, reason, actor)
	if err != nil {
		return 0, err
	}
	return revisions[0], nil
}

// closeLockedParties 一次關閉呼叫端已鎖定的多支隊伍，依 parties 順序回傳各隊關團版本。單支與公會解散共用這份關團語意，
// 各步驟都以一道語句涵蓋所有隊伍，通知與事件也各合併成一次寫入，資料庫來回次數不隨隊伍數成長。
func (m *Module) closeLockedParties(ctx context.Context, tx db.Tx, parties []lockedParty, reason domain.CloseReason, actor principal.Principal) ([]int64, error) {
	if len(parties) == 0 {
		return nil, nil
	}
	q := sqlcgen.New(tx)
	ids := make([]uuid.UUID, len(parties))
	for i, party := range parties {
		ids[i] = party.ID
	}
	closed, err := q.CloseParties(ctx, sqlcgen.ClosePartiesParams{PartyIds: ids, Reason: string(reason), Now: m.clock.Now()})
	if err != nil {
		return nil, err
	}
	revisions := make(map[uuid.UUID]int64, len(closed))
	for _, row := range closed {
		revisions[row.ID] = row.Revision
	}
	if len(revisions) != len(ids) {
		return nil, ErrNotFound
	}
	// 看房者兼成員時，由成員離隊一次收回兩個房間，先清看房紀錄才能辨識這些帳號。
	visitors, err := q.ListVisitorOnlyAccountsForParties(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("party: 撤銷看房資格失敗: %w", err)
	}
	if err := q.DeleteVisitsForParties(ctx, ids); err != nil {
		return nil, err
	}
	endedRows, err := q.EndMembershipsForClosures(ctx, ids)
	if err != nil {
		return nil, err
	}
	// 結束成員資格會等待已取得發言資格的交易，下一條查詢才能清除剛提交的訊息。
	if err := m.messaging.DeletePartiesChat(ctx, tx, ids); err != nil {
		return nil, err
	}
	if err := q.DeletePasswordGrantsForParties(ctx, ids); err != nil {
		return nil, err
	}
	cancelledRows, err := q.CancelPendingForClosures(ctx, ids)
	if err != nil {
		return nil, err
	}

	visitorsBy := make(map[uuid.UUID][]sqlcgen.ListVisitorOnlyAccountsForPartiesRow, len(ids))
	for _, row := range visitors {
		visitorsBy[row.PartyID] = append(visitorsBy[row.PartyID], row)
	}
	membersBy := make(map[uuid.UUID][]sqlcgen.EndMembershipsForClosuresRow, len(ids))
	for _, row := range endedRows {
		membersBy[row.PartyID] = append(membersBy[row.PartyID], row)
	}
	cancelledBy := make(map[uuid.UUID][]sqlcgen.CancelPendingForClosuresRow, len(ids))
	for _, row := range cancelledRows {
		cancelledBy[row.PartyID] = append(cancelledBy[row.PartyID], row)
	}
	managersByGuild := map[uuid.UUID][]uuid.UUID{}
	out := make([]int64, len(parties))
	var notes []messaging.Notification
	var evs []realtime.Event
	for i, party := range parties {
		for _, v := range visitorsBy[party.ID] {
			evs = append(evs, revokeVisit(party.ID, v.AccountID, v.HasChat))
		}
		var managers []uuid.UUID
		if party.Policy.RequiresGuild() {
			if party.GuildID == nil {
				return nil, ErrConcurrentChange
			}
			cached, ok := managersByGuild[*party.GuildID]
			if !ok {
				if cached, err = q.ListGuildPartyManagers(ctx, *party.GuildID); err != nil {
					return nil, err
				}
				managersByGuild[*party.GuildID] = cached
			}
			managers = cached
		}
		out[i] = revisions[party.ID]
		partyNotes, partyEvs, err := closureAnnouncement(party, reason, out[i], actor, membersBy[party.ID], cancelledBy[party.ID], managers)
		if err != nil {
			return nil, err
		}
		notes = append(notes, partyNotes...)
		evs = append(evs, partyEvs...)
		if party.Status == string(domain.StatusHidden) && !party.Policy.RequiresGuild() {
			continue
		}
		ev, err := listChangedEvent(party.Policy, party.ID, out[i], party.GuildID)
		if err != nil {
			return nil, err
		}
		evs = append(evs, ev)
	}
	if err := m.notify(ctx, tx, notes); err != nil {
		return nil, err
	}
	if err := m.outbox.Enqueue(ctx, tx, evs...); err != nil {
		return nil, err
	}
	return out, nil
}

// closureAnnouncement 組出單支隊伍關團要送的個人通知與即時事件，不碰資料庫。
// managers 是公會隊伍所屬公會的幹部帳號，非公會隊伍傳入 nil。
func closureAnnouncement(party lockedParty, reason domain.CloseReason, rev int64, actor principal.Principal,
	members []sqlcgen.EndMembershipsForClosuresRow, cancelled []sqlcgen.CancelPendingForClosuresRow, managers []uuid.UUID,
) ([]messaging.Notification, []realtime.Event, error) {
	id := party.ID
	var characterID *uuid.UUID
	if reason == domain.CloseByLeader {
		characterID = closingCharacter(actor, members)
	}
	notes := make([]messaging.Notification, 0, len(members)+len(cancelled))
	for _, app := range cancelled {
		notes = append(notes, autoCancelledNote(app.AccountID, messaging.PartyRef{PartyID: id}, app.ID, domain.CancelPartyClosed))
	}
	room := realtime.PartyRoom(id)
	evs := []realtime.Event{realtime.ToRoom(room, events.TypePartyClosed,
		events.PartyClosed{PartyID: id, Revision: rev, CloseReason: string(reason)})}
	for _, member := range members {
		evs = append(evs, realtime.RevokeSubscriptions(member.AccountID, realtime.SubscriptionRevoked{
			Rooms: []string{room, realtime.PartyChatRoom(id)},
		}))
		if party.Policy.NotifyOnClose(reason, member.Role == "LEADER", member.AccountID == actor.AccountID) {
			notes = append(notes, messaging.Notification{
				AccountID: member.AccountID, Type: messaging.NotifyPartyClosed, ActorCharacterID: characterID,
				Data: &messaging.PartyClosedData{PartyRef: messaging.PartyRef{PartyID: id}, CloseReason: string(reason)},
			})
		}
	}
	if party.Policy.RequiresGuild() {
		extra, err := guildClosureRevocations(party, managers, members)
		if err != nil {
			return nil, nil, err
		}
		evs = append(evs, extra...)
	}
	return notes, evs, nil
}

// 隊長可用同帳號其他角色操作；幹部代為關團時以實際操作者目前的角色署名。
func closingCharacter(actor principal.Principal, members []sqlcgen.EndMembershipsForClosuresRow) *uuid.UUID {
	for _, member := range members {
		if member.Role == "LEADER" && member.AccountID == actor.AccountID {
			return &member.CharacterID
		}
	}
	if actor.CharacterID == uuid.Nil {
		return nil
	}
	return &actor.CharacterID
}
