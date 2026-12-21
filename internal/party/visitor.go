// 用途：看房者進房、離房、恢復看房資格，以及撤銷隊伍狀態與隊聊訂閱。

package party

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/party/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
)

// EnterQuickParty 記錄看房身分，不占用席位，也不延長隊伍的活動時間。開放房與已通過密碼的房間同時取得隊聊起點。
func (m *Module) EnterQuickParty(ctx context.Context, p principal.Principal, in JoinInput) error {
	if !p.HasSession() {
		return apperr.ErrSessionRequired
	}
	pre, err := partyAccess(ctx, sqlcgen.New(m.pool), in.PartyID, p)
	if err != nil {
		return err
	}
	policy := policyOf(pre.Kind, pre.Scope, pre.Timing)
	if !joinable(pre.Status) {
		return ErrNotFound
	}
	if !policy.VisitorsAllowed() {
		return ErrJoinMethodInvalid
	}
	spent, err := m.spendApplyPasswordAttempt(ctx, p, pre.RequiresPassword && in.Password != "", ApplyInput{
		PartyID: in.PartyID, Password: in.Password, ClientIP: in.ClientIP,
	})
	if err != nil {
		return err
	}
	err = m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		_, fresh, err := m.identity.LockOwnedCharacter(ctx, tx, p, in.CharacterID)
		if err != nil {
			return err
		}
		q := sqlcgen.New(tx)
		party, err := m.lockPartySet(ctx, tx, []uuid.UUID{in.PartyID}, in.PartyID, fresh.AccountID)
		if err != nil {
			return err
		}
		if !joinable(party.Status) {
			return ErrNotFound
		}
		if !party.Policy.VisitorsAllowed() {
			return ErrJoinMethodInvalid
		}
		if err := checkKickLimit(ctx, q, party.ID, fresh.AccountID); err != nil {
			return err
		}
		access, err := q.GetPartyAccess(ctx, sqlcgen.GetPartyAccessParams{PartyID: party.ID, AccountID: fresh.AccountID})
		if err != nil {
			return fmt.Errorf("party.EnterQuickParty: 讀取帳號資格失敗: %w", err)
		}
		if access.Pending {
			return nil
		}
		if access.IsMember {
			member, err := q.IsCharacterMember(ctx, sqlcgen.IsCharacterMemberParams{PartyID: party.ID, CharacterID: &in.CharacterID})
			if err != nil || member {
				return err
			}
		}
		verified, err := m.checkAdmissionPassword(party, access, false, in.Password, len(spent) != 0)
		if err != nil {
			return err
		}
		chat := party.Policy.VisitorChatAllowed(party.RequiresApproval) && (!party.RequiresPassword || verified || access.QuickVerified)
		if chat {
			if err := lockChatSenders(ctx, q, party.ID); err != nil {
				return err
			}
		}
		return m.recordVisits(ctx, q, sqlcgen.RecordPartyVisitsParams{
			PartyID: party.ID, CharacterIds: []uuid.UUID{in.CharacterID}, PasswordVerified: verified, GrantChat: chat,
		})
	})
	m.finishPasswordAttempt(ctx, spent, err)
	return err
}

// lockChatSenders 先等已取得成員或看房者共享鎖的發言提交，之後讀到的最新訊息編號才不會漏掉尚未提交的訊息。
func lockChatSenders(ctx context.Context, q *sqlcgen.Queries, partyID uuid.UUID) error {
	if err := q.LockPartyChatMembers(ctx, partyID); err != nil {
		return fmt.Errorf("party: 鎖定聊天成員失敗: %w", err)
	}
	if err := q.LockPartyChatVisitors(ctx, partyID); err != nil {
		return fmt.Errorf("party: 鎖定聊天看房者失敗: %w", err)
	}
	return nil
}

func (m *Module) recordVisits(ctx context.Context, q *sqlcgen.Queries, visits sqlcgen.RecordPartyVisitsParams) error {
	visits.EnteredAt = m.clock.Now()
	if err := q.RecordPartyVisits(ctx, visits); err != nil {
		return fmt.Errorf("party: 寫入進房紀錄失敗: %w", err)
	}
	return nil
}

// restoreVisits 在主動離隊或取消申請時恢復看房，回報能否延續原有的隊聊。
func (m *Module) restoreVisits(ctx context.Context, q *sqlcgen.Queries, party lockedParty, accountID uuid.UUID, characters []uuid.UUID) (bool, error) {
	if !party.Policy.VisitorsAllowed() {
		return false, nil
	}
	if err := checkKickLimit(ctx, q, party.ID, accountID); err != nil {
		if errors.Is(err, ErrKickLimitReached) {
			return false, nil
		}
		return false, err
	}
	access, err := q.GetPartyAccess(ctx, sqlcgen.GetPartyAccessParams{PartyID: party.ID, AccountID: accountID})
	if err != nil {
		return false, fmt.Errorf("party: 取得目前看房資格失敗: %w", err)
	}
	if access.Pending || (party.RequiresPassword && !access.QuickVerified) {
		return false, nil
	}
	visits := sqlcgen.RecordPartyVisitsParams{
		PartyID: party.ID, CharacterIds: characters, PasswordVerified: party.RequiresPassword,
	}
	if access.IsMember && joinable(party.Status) && party.Policy.VisitorChatAllowed(party.RequiresApproval) {
		visits.GrantChat = true
		visits.MemberChatAfterID = &access.ChatAfterID
	}
	if err := m.recordVisits(ctx, q, visits); err != nil {
		return false, err
	}
	return visits.GrantChat, nil
}

// LeaveVisit 離開看房：移除帳號在本房的看房紀錄，撤銷狀態與隊聊訂閱。沒有看房紀錄時也回傳成功。
func (m *Module) LeaveVisit(ctx context.Context, p principal.Principal, partyID uuid.UUID) error {
	if !p.HasSession() {
		return apperr.ErrSessionRequired
	}
	return m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		fresh, err := m.identity.LockSession(ctx, tx, p)
		if err != nil {
			return err
		}
		if _, err := m.lockPartySet(ctx, tx, []uuid.UUID{partyID}, partyID, fresh.AccountID); err != nil {
			return err
		}
		before, err := m.GetMemberCapabilities(ctx, tx, partyID, fresh)
		if err != nil {
			return err
		}
		if err := sqlcgen.New(tx).DeleteAccountVisits(ctx, sqlcgen.DeleteAccountVisitsParams{PartyID: partyID, AccountID: fresh.AccountID}); err != nil {
			return fmt.Errorf("party: 移除離房帳號的進房紀錄失敗: %w", err)
		}
		if before.IsMember || (!before.IsVisitor && !before.chat.Allowed) {
			return nil
		}
		return m.outbox.Enqueue(ctx, tx, revokeVisit(partyID, fresh.AccountID, before.chat.Allowed))
	})
}

// 送出待審申請會失去看房者的訂閱資格；同帳號有成員時不受影響。
func (m *Module) suspendVisitForApplication(ctx context.Context, tx db.Tx, id uuid.UUID, p principal.Principal) error {
	before, err := m.GetMemberCapabilities(ctx, tx, id, p)
	if err != nil {
		return err
	}
	if err := sqlcgen.New(tx).DeleteAccountVisits(ctx, sqlcgen.DeleteAccountVisitsParams{PartyID: id, AccountID: p.AccountID}); err != nil {
		return fmt.Errorf("party: 移除申請帳號的進房紀錄失敗: %w", err)
	}
	if !before.IsVisitor {
		return nil
	}
	return m.outbox.Enqueue(ctx, tx, revokeVisit(id, p.AccountID, before.chat.Allowed))
}

// revokeVisit 撤銷看房者的狀態訂閱；withChat 為真時同時撤銷隊聊訂閱。
func revokeVisit(id, accountID uuid.UUID, withChat bool) realtime.Event {
	revoked := realtime.SubscriptionRevoked{Room: realtime.PartyRoom(id)}
	if withChat {
		revoked = realtime.SubscriptionRevoked{Rooms: []string{realtime.PartyRoom(id), realtime.PartyChatRoom(id)}}
	}
	return realtime.RevokeSubscriptions(accountID, revoked)
}

// 同帳號多個角色進入同一個房間時，只撤銷一次狀態訂閱。
func clearAccountVisits(ctx context.Context, q *sqlcgen.Queries, ids []uuid.UUID, accountID uuid.UUID, kind principal.Kind) ([]realtime.Event, error) {
	visits, err := q.DeleteVisitsByAccountKind(ctx, sqlcgen.DeleteVisitsByAccountKindParams{
		PartyIds: ids, AccountID: accountID, AccountKind: string(kind),
	})
	if err != nil {
		return nil, err
	}
	evs := make([]realtime.Event, len(visits))
	for i, v := range visits {
		evs[i] = revokeVisit(v.PartyID, accountID, v.HadChat)
	}
	return evs, nil
}

// 新增或改密碼要收回舊看房資格。取消密碼只清除驗證，保留現有看房者。
func (m *Module) resetVisitPasswords(ctx context.Context, tx db.Tx, id uuid.UUID, requiresPassword bool) error {
	q := sqlcgen.New(tx)
	if err := q.ClearQuickMemberPasswords(ctx, id); err != nil {
		return err
	}
	if !requiresPassword {
		return q.ClearVisitorPasswords(ctx, id)
	}
	return m.invalidateVisits(ctx, tx, id)
}

func (m *Module) invalidateVisits(ctx context.Context, tx db.Tx, id uuid.UUID) error {
	if err := m.suspendVisitSubscriptions(ctx, tx, id); err != nil {
		return err
	}
	return sqlcgen.New(tx).DeletePartyVisits(ctx, id)
}

// 隱藏時只撤銷訂閱。保留看房紀錄與密碼驗證，公開後即可重新訂閱。
func (m *Module) suspendVisitSubscriptions(ctx context.Context, tx db.Tx, id uuid.UUID) error {
	accounts, err := sqlcgen.New(tx).ListVisitorOnlyAccounts(ctx, id)
	if err != nil {
		return fmt.Errorf("party: 撤銷看房資格失敗: %w", err)
	}
	events := make([]realtime.Event, 0, len(accounts))
	for _, a := range accounts {
		events = append(events, revokeVisit(id, a.AccountID, a.HasChat))
	}
	return m.outbox.Enqueue(ctx, tx, events...)
}

// revokeVisitorChat 收回所有看房者的隊聊資格並撤銷訂閱，看房狀態維持不變，需重新進房才會恢復聊天。
func (m *Module) revokeVisitorChat(ctx context.Context, tx db.Tx, id uuid.UUID) error {
	q := sqlcgen.New(tx)
	accounts, err := q.ListVisitorChatOnlyAccounts(ctx, id)
	if err != nil {
		return fmt.Errorf("party: 撤銷看房隊聊失敗: %w", err)
	}
	if err := q.ClearVisitorChat(ctx, id); err != nil {
		return fmt.Errorf("party: 清除看房隊聊起點失敗: %w", err)
	}
	events := make([]realtime.Event, 0, len(accounts))
	for _, accountID := range accounts {
		events = append(events, realtime.RevokeSubscriptions(accountID, realtime.SubscriptionRevoked{Room: realtime.PartyChatRoom(id)}))
	}
	return m.outbox.Enqueue(ctx, tx, events...)
}
