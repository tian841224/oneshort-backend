// 用途：快速隊伍進房、恢復看房資格與撤銷隊伍狀態訂閱。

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

// EnterQuickParty 記錄看房身分，不占用席位，也不延長隊伍的活動時間。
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
	spent, charged, err := m.spendApplyPasswordAttempt(ctx, p, pre.RequiresPassword && in.Password != "", ApplyInput{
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
		verified, err := m.checkAdmissionPassword(party, access, in.Password, charged)
		if err != nil {
			return err
		}
		return m.recordVisits(ctx, q, party.ID, []uuid.UUID{in.CharacterID}, verified)
	})
	if charged && !errors.Is(err, ErrPasswordIncorrect) {
		m.refundPasswordAttempt(ctx, spent)
	}
	return err
}

func (m *Module) recordVisits(ctx context.Context, q *sqlcgen.Queries, id uuid.UUID, characters []uuid.UUID, verified bool) error {
	if err := q.RecordPartyVisits(ctx, sqlcgen.RecordPartyVisitsParams{
		PartyID: id, CharacterIds: characters, PasswordVerified: verified, EnteredAt: m.clock.Now(),
	}); err != nil {
		return fmt.Errorf("party: 寫入進房紀錄失敗: %w", err)
	}
	return nil
}

// 主動離隊或取消申請仍可成功，但已達被踢上限的帳號不能藉此回到房間。
func (m *Module) restoreVisits(ctx context.Context, q *sqlcgen.Queries, party lockedParty, accountID uuid.UUID, characters []uuid.UUID) error {
	if !party.Policy.VisitorsAllowed() {
		return nil
	}
	if err := checkKickLimit(ctx, q, party.ID, accountID); err != nil {
		if errors.Is(err, ErrKickLimitReached) {
			return nil
		}
		return err
	}
	access, err := q.GetPartyAccess(ctx, sqlcgen.GetPartyAccessParams{PartyID: party.ID, AccountID: accountID})
	if err != nil {
		return fmt.Errorf("party: 取得目前看房資格失敗: %w", err)
	}
	if access.Pending || (party.RequiresPassword && !access.QuickVerified) {
		return nil
	}
	return m.recordVisits(ctx, q, party.ID, characters, party.RequiresPassword)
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
	return m.outbox.Enqueue(ctx, tx, revokeVisit(id, p.AccountID))
}

func revokeVisit(id, accountID uuid.UUID) realtime.Event {
	return realtime.RevokeSubscriptions(accountID, realtime.SubscriptionRevoked{Room: realtime.PartyRoom(id)})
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
	for i, id := range visits {
		evs[i] = revokeVisit(id, accountID)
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
	for _, accountID := range accounts {
		events = append(events, revokeVisit(id, accountID))
	}
	return m.outbox.Enqueue(ctx, tx, events...)
}
