// 用途：在同一交易結束成員資格、重算隊伍狀態、通知與撤銷訂閱。

package party

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/events"
	"github.com/tian841224/oneshort-backend/internal/messaging"
	"github.com/tian841224/oneshort-backend/internal/party/domain"
	"github.com/tian841224/oneshort-backend/internal/party/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
)

// LeavePartyInput 指定自己的單一角色或所有非隊長角色。
type LeavePartyInput struct {
	PartyID     uuid.UUID
	CharacterID *uuid.UUID
	All         bool
}

// LeaveParty 讓自己的角色離開隊伍。
func (m *Module) LeaveParty(ctx context.Context, p principal.Principal, in LeavePartyInput) error {
	return m.removeMembers(ctx, p, in.PartyID, domain.DepartureRequest{CharacterID: in.CharacterID, All: in.All})
}

// KickMember 讓管理者踢出成員或移除手動佔位。
func (m *Module) KickMember(ctx context.Context, p principal.Principal, partyID, memberID uuid.UUID) error {
	return m.removeMembers(ctx, p, partyID, domain.DepartureRequest{KickID: &memberID})
}

func (m *Module) removeMembers(ctx context.Context, p principal.Principal, partyID uuid.UUID, req domain.DepartureRequest) error {
	return m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		fresh, err := m.identity.LockSession(ctx, tx, p)
		if err != nil {
			return err
		}
		q := sqlcgen.New(tx)
		var locked []uuid.UUID
		if req.KickID == nil {
			// 自行離隊可能要為數個角色寫入進房紀錄，新增外鍵前先取得這些角色的共享鎖。
			locked, err = q.ListAccountPartyCharacters(ctx, sqlcgen.ListAccountPartyCharactersParams{PartyID: partyID, AccountID: fresh.AccountID})
			if err != nil {
				return fmt.Errorf("party.removeMembers: 查詢離隊角色失敗: %w", err)
			}
			if _, err := m.identity.LockCharacters(ctx, tx, locked); err != nil {
				return err
			}
		}
		party, err := m.lockPartySet(ctx, tx, []uuid.UUID{partyID}, partyID, fresh.AccountID)
		if err != nil {
			return err
		}
		if party.Status == string(domain.StatusClosed) {
			return ErrNotFound
		}
		rows, err := q.ListMembersForDeparture(ctx, partyID)
		if err != nil {
			return fmt.Errorf("party.removeMembers: 讀取隊伍成員失敗: %w", err)
		}
		roster := make([]domain.DepartureMember, len(rows))
		member := false
		for i, row := range rows {
			roster[i] = domain.DepartureMember{ID: row.ID, Leader: row.Role == "LEADER", CharacterID: row.CharacterID, AccountID: row.AccountID}
			if row.AccountID != nil && *row.AccountID == fresh.AccountID {
				member = true
			}
		}
		if !member && !party.Policy.CanManage(false, party.GuildOfficer) && party.Status == string(domain.StatusHidden) {
			return ErrNotFound
		}
		plan, err := party.Policy.PlanDeparture(fresh.AccountID, party.GuildOfficer, roster, req)
		if err != nil {
			return err
		}
		if plan.Reason == "LEFT" && party.Policy.VisitorsAllowed() {
			for _, id := range plan.CharacterIDs {
				if !slices.Contains(locked, id) {
					return ErrConcurrentChange
				}
			}
			// 必須在清除成員的驗證資格前讀取，再由同一筆交易結束成員資格。
			if err := m.restoreVisits(ctx, q, party, plan.AccountID, plan.CharacterIDs); err != nil {
				return err
			}
			// 最後一個角色離隊時，分身原有的看房紀錄也必須重新進房才可聊天。
			if plan.Revoke {
				if err := q.ClearAccountVisitorChat(ctx, sqlcgen.ClearAccountVisitorChatParams{PartyID: partyID, AccountID: plan.AccountID}); err != nil {
					return fmt.Errorf("party: 清除離隊帳號的看房隊聊起點失敗: %w", err)
				}
			}
		}
		if err := m.endMemberships(ctx, tx, party, plan); err != nil {
			return err
		}
		revision, err := m.finishPartyChange(ctx, tx, party, nil, m.clock.Now())
		if err != nil || len(plan.CharacterIDs) == 0 {
			return err
		}
		setDepartureActor(&plan, fresh)
		return m.announceDeparture(ctx, tx, partyID, revision, plan)
	})
}

// 隊長以隊長角色署名。公會管理者代為操作時只使用自己目前的角色，沒有角色則不署名。
func setDepartureActor(plan *domain.Departure, actor principal.Principal) {
	plan.ActorAccountID = actor.AccountID
	if actor.AccountID == plan.LeaderID {
		plan.ActorCharacterID = &plan.LeaderCharacterID
	} else if actor.CharacterID != uuid.Nil {
		plan.ActorCharacterID = &actor.CharacterID
	}
}

// 同一次操作移出的所有成員必須在同一筆更新結束，才能保留相同的離隊前人數。
func (m *Module) endMemberships(ctx context.Context, tx db.Tx, party lockedParty, plans ...domain.Departure) error {
	if len(plans) == 0 {
		return nil
	}
	reason := plans[0].Reason
	var ids []uuid.UUID
	for _, plan := range plans {
		if plan.Reason != reason {
			return errors.New("party: 同一次移出的離隊原因必須相同")
		}
		ids = append(ids, plan.MemberIDs...)
	}
	q := sqlcgen.New(tx)
	n, err := q.EndPartyMemberships(ctx, sqlcgen.EndPartyMembershipsParams{
		PartyID: party.ID, MemberIds: ids, LeaveReason: &reason, LeftAt: ptr(m.clock.Now()),
	})
	if err != nil {
		return fmt.Errorf("party: 結束成員資格失敗: %w", err)
	}
	if n != int64(len(ids)) {
		return ErrConcurrentChange
	}
	for _, plan := range plans {
		if err := m.revokeDepartureAccess(ctx, tx, party, plan); err != nil {
			return err
		}
	}
	return nil
}

// 看房資格與訂閱按帳號處理，最後一個角色離開才撤銷訂閱。
func (m *Module) revokeDepartureAccess(ctx context.Context, tx db.Tx, party lockedParty, plan domain.Departure) error {
	partyID := party.ID
	if party.Policy.VisitorsAllowed() && plan.AccountID != uuid.Nil && plan.Reason != "LEFT" {
		q := sqlcgen.New(tx)
		clearVisits := plan.Revoke
		if !clearVisits && plan.Reason == "KICKED" {
			err := checkKickLimit(ctx, q, partyID, plan.AccountID)
			if err != nil && !errors.Is(err, ErrKickLimitReached) {
				return err
			}
			clearVisits = errors.Is(err, ErrKickLimitReached)
		}
		if clearVisits {
			if err := q.DeleteAccountVisits(ctx, sqlcgen.DeleteAccountVisitsParams{PartyID: partyID, AccountID: plan.AccountID}); err != nil {
				return fmt.Errorf("party: 清除看房紀錄失敗: %w", err)
			}
		}
	}
	if !plan.Revoke {
		return nil
	}
	rooms := []string{realtime.PartyRoom(partyID), realtime.PartyChatRoom(partyID)}
	if party.Policy.RequiresGuild() && plan.Reason != "GUILD_LEFT" {
		officer, err := partyGuildOfficer(ctx, sqlcgen.New(tx), party.Policy, party.GuildID, plan.AccountID)
		if err != nil {
			return err
		}
		// 幹部離隊後仍可管理隊伍，但不再有隊聊資格。
		if party.Policy.CanManage(false, officer) {
			rooms = rooms[1:]
		}
	}
	return m.outbox.Enqueue(ctx, tx, realtime.RevokeSubscriptions(plan.AccountID, realtime.SubscriptionRevoked{Rooms: rooms}))
}

func (m *Module) announceDeparture(ctx context.Context, tx db.Tx, partyID uuid.UUID, revision int64, plan domain.Departure) error {
	var notes []messaging.Notification
	if plan.LeaderID != uuid.Nil && plan.LeaderID != plan.AccountID {
		notes = append(notes, messaging.Notification{
			AccountID: plan.LeaderID, Type: messaging.NotifyPartyMemberLeft,
			Data:             map[string]any{"party_id": partyID, "character_ids": plan.CharacterIDs, "reason": plan.Reason},
			ActorCharacterID: &plan.CharacterIDs[0],
		})
	}
	if plan.AccountID != plan.ActorAccountID {
		switch plan.Reason {
		case "KICKED":
			notes = append(notes, messaging.Notification{
				AccountID: plan.AccountID, Type: messaging.NotifyPartyMemberKicked,
				Data:             map[string]any{"party_id": partyID, "character_id": plan.CharacterIDs[0]},
				ActorCharacterID: plan.ActorCharacterID,
			})
		case "REMOVED_BY_EDIT":
			notes = append(notes, messaging.Notification{
				AccountID: plan.AccountID, Type: messaging.NotifyPartyMemberRemoved,
				Data:             map[string]any{"party_id": partyID, "character_ids": plan.CharacterIDs, "reason": plan.Reason},
				ActorCharacterID: plan.ActorCharacterID,
			})
		}
	}
	if err := m.messaging.Notify(ctx, tx, notes); err != nil {
		return err
	}
	return m.outbox.Enqueue(ctx, tx, realtime.ToRoom(realtime.PartyRoom(partyID),
		events.TypePartyMemberLeft, events.PartyMemberLeft{PartyID: partyID, Revision: revision}))
}
