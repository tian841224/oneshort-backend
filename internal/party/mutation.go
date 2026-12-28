// 用途：共用入隊限制、申請連動，以及隊伍狀態、版本和即時事件的更新。

package party

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/events"
	"github.com/tian841224/oneshort-backend/internal/messaging"
	"github.com/tian841224/oneshort-backend/internal/party/domain"
	"github.com/tian841224/oneshort-backend/internal/party/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
)

// kickLimit 是同一帳號被同一支隊伍踢出後不能再加入的次數。
const kickLimit = 3

func checkKickLimit(ctx context.Context, q *sqlcgen.Queries, partyID, accountID uuid.UUID) error {
	count, err := q.CountAccountKicks(ctx, sqlcgen.CountAccountKicksParams{PartyID: partyID, AccountID: accountID})
	if err != nil {
		return fmt.Errorf("party: 查詢被踢次數失敗: %w", err)
	}
	if count >= kickLimit {
		return ErrKickLimitReached
	}
	return nil
}

// 鎖住將取得席位的帳號後，從角色的最新歸屬判斷。既有席位只要仍有一個角色在隊就算佔用。
func checkActivity(ctx context.Context, q *sqlcgen.Queries, partyID uuid.UUID, accounts ...uuid.UUID) error {
	occupied, err := q.ListOccupiedElsewhere(ctx, sqlcgen.ListOccupiedElsewhereParams{PartyID: partyID, AccountIds: accounts})
	if err != nil {
		return fmt.Errorf("party: 查詢其他即時隊伍失敗: %w", err)
	}
	if len(occupied) > 0 {
		return ErrActivityConflict
	}
	return nil
}

// 同帳號已在其他即時隊伍時，審核制申請直接結案，不讓隊長收到無法接受的新申請。
func (m *Module) cancelIfOccupied(ctx context.Context, tx db.Tx, app *Application, accountID uuid.UUID, now time.Time) (bool, error) {
	q := sqlcgen.New(tx)
	if err := checkActivity(ctx, q, app.PartyID, accountID); !errors.Is(err, ErrActivityConflict) {
		return false, err
	}
	notes, err := cancelConflictingApplications(ctx, q, []uuid.UUID{accountID}, []uuid.UUID{app.PartyID}, now)
	if err != nil {
		return false, err
	}
	if err := m.notify(ctx, tx, notes); err != nil {
		return false, err
	}
	app.Status, app.DecidedAt = applicationCancelled, &now
	return true, nil
}

// 呼叫端已鎖定所有受影響的隊伍；本隊的申請由入隊操作自行處理。
func cancelOtherApplications(ctx context.Context, q *sqlcgen.Queries, partyID uuid.UUID, accounts, affected []uuid.UUID, now time.Time) ([]messaging.Notification, error) {
	others := slices.DeleteFunc(slices.Clone(affected), func(id uuid.UUID) bool { return id == partyID })
	return cancelConflictingApplications(ctx, q, accounts, others, now)
}

func cancelConflictingApplications(ctx context.Context, q *sqlcgen.Queries, accounts, parties []uuid.UUID, now time.Time) ([]messaging.Notification, error) {
	if len(parties) == 0 || len(accounts) == 0 {
		return nil, nil
	}
	cancelled, err := q.CancelPendingElsewhere(ctx, sqlcgen.CancelPendingElsewhereParams{AccountIds: accounts, PartyIds: parties, DecidedAt: &now})
	if err != nil {
		return nil, fmt.Errorf("party: 取消其他申請失敗: %w", err)
	}
	notes := make([]messaging.Notification, 0, len(cancelled))
	for _, c := range cancelled {
		notes = append(notes, autoCancelledNote(c.AccountID, messaging.PartyRef{PartyID: c.PartyID}, c.ID, domain.CancelAcceptedElsewhere))
	}
	return notes, nil
}

func (m *Module) resolveLeaderPlacement(ctx context.Context, tx db.Tx, partyID, characterID, accountID uuid.UUID, affected []uuid.UUID, policy domain.Policy) error {
	q := sqlcgen.New(tx)
	if policy.VisitorsAllowed() {
		if err := q.DeleteAccountVisits(ctx, sqlcgen.DeleteAccountVisitsParams{PartyID: partyID, AccountID: accountID}); err != nil {
			return err
		}
	}
	now := m.clock.Now()
	if err := q.AcceptPlacedCharacter(ctx, sqlcgen.AcceptPlacedCharacterParams{PartyID: partyID, CharacterID: characterID, DecidedAt: &now}); err != nil {
		return err
	}
	if !policy.Exclusive() {
		return nil
	}
	notes, err := cancelOtherApplications(ctx, q, partyID, []uuid.UUID{accountID}, affected, now)
	if err != nil {
		return err
	}
	return m.notify(ctx, tx, notes)
}

// 席位條件或佔用變更後，重新判斷所有待審申請。
func (m *Module) finishSlotChange(ctx context.Context, tx db.Tx, party lockedParty) (int64, error) {
	id := party.ID
	q := sqlcgen.New(tx)
	slots, err := q.ListSlotOpenings(ctx, id)
	if err != nil {
		return 0, err
	}
	notes, err := m.reevaluatePending(ctx, q, id, openingsOf(slots), m.clock.Now())
	if err != nil {
		return 0, err
	}
	if err := m.notify(ctx, tx, notes); err != nil {
		return 0, err
	}
	return m.saveRevision(ctx, tx, party, slots, nil, m.clock.Now())
}

func (m *Module) finishPartyChange(ctx context.Context, tx db.Tx, party lockedParty, hidden *bool, activity time.Time) (int64, error) {
	slots, err := sqlcgen.New(tx).ListSlotOpenings(ctx, party.ID)
	if err != nil {
		return 0, err
	}
	return m.saveRevision(ctx, tx, party, slots, hidden, activity)
}

func (m *Module) saveRevision(ctx context.Context, tx db.Tx, party lockedParty, slots []sqlcgen.ListSlotOpeningsRow, hidden *bool, activity time.Time) (int64, error) {
	visibility, err := domain.AfterActivity(domain.Status(party.Status), party.HiddenReason, hidden, len(slots), len(slots)-len(openingsOf(slots)))
	if err != nil {
		return 0, err
	}
	rev, err := sqlcgen.New(tx).UpdatePartyAfterActivity(ctx, sqlcgen.UpdatePartyAfterActivityParams{
		ID: party.ID, Status: string(visibility.Status), HiddenReason: visibility.HiddenReason, LastActivityAt: activity, Now: m.clock.Now(),
	})
	if err != nil {
		return 0, err
	}
	return rev, m.announcePartyChange(ctx, tx, party, visibility.Status, rev)
}

func (m *Module) announcePartyChange(ctx context.Context, tx db.Tx, party lockedParty, status domain.Status, rev int64) error {
	id := party.ID
	changed := string(status) != party.Status
	if changed && status == domain.StatusHidden && party.Policy.VisitorsAllowed() {
		if err := m.suspendVisitSubscriptions(ctx, tx, id); err != nil {
			return err
		}
		if err := sqlcgen.New(tx).ClearVisitorChat(ctx, id); err != nil {
			return fmt.Errorf("party: 清除看房隊聊起點失敗: %w", err)
		}
	}
	room := realtime.PartyRoom(id)
	evs := []realtime.Event{realtime.ToRoom(room, events.TypePartyUpdated, events.PartyUpdated{PartyID: id, Revision: rev})}
	if changed {
		evs = append(evs, realtime.ToRoom(room, events.TypePartyStatusChanged, events.PartyStatusChanged{PartyID: id, Revision: rev, Status: string(status)}))
	}
	if err := m.outbox.Enqueue(ctx, tx, evs...); err != nil {
		return err
	}
	// 從大廳移除時更新一次；仍在隱藏期間的異動只通知房內。
	if !changed && status == domain.StatusHidden {
		return nil
	}
	return publishListChanged(ctx, tx, m.outbox, party.Policy, id, rev, party.GuildID)
}

type managementTarget uint8

const (
	manageParty managementTarget = iota
	manageApplications
)

// 待審列表與寫入前的預查共用同一個權限判斷。寫入時在鎖定後仍會重驗。
func precheckManagement(ctx context.Context, q *sqlcgen.Queries, partyID uuid.UUID, actor principal.Principal, target managementTarget) (domain.Policy, error) {
	pre, err := partyAccess(ctx, q, partyID, actor)
	if err != nil {
		return domain.Policy{}, err
	}
	return policyOf(pre.Kind, pre.Scope, pre.Timing), target.check(pre.Status, viewerOf(pre).IsManager, pre.IsMember)
}

// authorizeManagement 以鎖定後的職務和席位重驗管理權，並回傳操作者是否為隊長。
func (p lockedParty) authorizeManagement(ctx context.Context, q *sqlcgen.Queries, accountID uuid.UUID, target managementTarget) (bool, error) {
	access, err := q.GetPartyAccess(ctx, sqlcgen.GetPartyAccessParams{PartyID: p.ID, AccountID: accountID})
	if err != nil {
		return false, err
	}
	return access.IsLeader, target.check(p.Status, p.Policy.CanManage(access.IsLeader, p.GuildOfficer), access.IsMember)
}

func (target managementTarget) check(status string, allowed, member bool) error {
	if status == string(domain.StatusClosed) {
		return ErrNotFound
	}
	if allowed {
		return nil
	}
	// 隱藏隊伍的編輯與關團一律向非管理者隱藏。待審列表與審核則讓在隊者知道自己無管理權。
	if status == string(domain.StatusHidden) && (target != manageApplications || !member) {
		return ErrNotFound
	}
	return apperr.ErrForbidden
}
