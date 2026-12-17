// 用途：鎖定在隊角色與隊伍，一次套用整份席位及成員配置。

package party

import (
	"context"
	"fmt"
	"slices"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/party/domain"
	"github.com/tian841224/oneshort-backend/internal/party/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

// ReplaceParty 僅編輯席位與現有名單，房間設定由 UpdateParty 負責。
func (m *Module) ReplaceParty(ctx context.Context, p principal.Principal, id uuid.UUID, in domain.Replacement) (Detail, error) {
	if !p.HasSession() {
		return Detail{}, apperr.ErrSessionRequired
	}
	// 共用一次公開職業清單查詢，避免鎖住角色與隊伍後逐格查詢。
	var jobs map[int16]bool
	if slices.ContainsFunc(in.Slots, func(s domain.SlotReplacement) bool { return s.Edit.JobClassIDs.IsSet() }) {
		var err error
		jobs, err = m.loadJobClasses(ctx)
		if err != nil {
			return Detail{}, err
		}
	}
	var out Detail
	err := m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		fresh, err := m.identity.LockSession(ctx, tx, p)
		if err != nil {
			return err
		}
		q := sqlcgen.New(tx)
		locked, leader, current, err := m.lockRoster(ctx, tx, q, id, fresh)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(in.Slots, func(s domain.SlotReplacement) bool { return s.Edit.IsOpen.IsSet() }) && !locked.Policy.CanToggleSlotOpen(leader) {
			return apperr.ErrForbidden
		}
		plan, err := locked.Policy.PlanReplacement(locked.Revision, current, in)
		if err != nil {
			return err
		}
		if err := m.endMemberships(ctx, tx, locked, plan.Departures...); err != nil {
			return err
		}
		var removed []uuid.UUID
		for _, departure := range plan.Departures {
			removed = append(removed, departure.CharacterIDs...)
		}
		for i, slot := range plan.Slots {
			if in.Slots[i].Edit.JobClassIDs.IsSet() {
				if fields := unknownJobClasses(jobs, i, slot.JobClassIDs); len(fields) > 0 {
					return domain.ErrInvalid.WithFields(fields...)
				}
			}
			if err := m.savePlannedSlot(ctx, q, id, slot); err != nil {
				return err
			}
		}
		if err := m.reconcileSlots(ctx, tx, id, plan.DeletedSlotIDs, removed); err != nil {
			return err
		}
		revision, err := m.finishPartyChange(ctx, tx, locked, nil, m.clock.Now())
		if err != nil {
			return err
		}
		for _, departure := range plan.Departures {
			if len(departure.CharacterIDs) == 0 {
				continue
			}
			setDepartureActor(&departure, fresh)
			if err := m.announceDeparture(ctx, tx, id, revision, departure); err != nil {
				return err
			}
		}
		out, err = m.getParty(ctx, q, fresh, id)
		return err
	})
	if err != nil {
		return Detail{}, err
	}
	return out, nil
}

// 只鎖資料庫中的在隊角色，取得隊伍鎖後重新確認管理權和實際名單。
func (m *Module) lockRoster(ctx context.Context, tx db.Tx, q *sqlcgen.Queries, id uuid.UUID, actor principal.Principal) (lockedParty, bool, []domain.RosterSlot, error) {
	if _, err := precheckManagement(ctx, q, id, actor, manageParty); err != nil {
		return lockedParty{}, false, nil, err
	}
	ids, err := q.ListPartyCharacterIDs(ctx, id)
	if err != nil {
		return lockedParty{}, false, nil, err
	}
	characters, err := m.identity.LockCharacters(ctx, tx, ids)
	if err != nil {
		return lockedParty{}, false, nil, err
	}
	locked, err := m.lockPartySet(ctx, tx, []uuid.UUID{id}, id, actor.AccountID)
	if err != nil {
		return lockedParty{}, false, nil, err
	}
	leader, err := locked.authorizeManagement(ctx, q, actor.AccountID, manageParty)
	if err != nil {
		return lockedParty{}, false, nil, err
	}
	rows, err := q.ListPartySlots(ctx, id)
	if err != nil {
		return lockedParty{}, false, nil, err
	}
	return locked, leader, rosterOf(slotsFromRows(rows), characters), nil
}

func rosterOf(slots []Slot, characters []identity.Character) []domain.RosterSlot {
	byID := make(map[uuid.UUID]identity.Character, len(characters))
	for _, c := range characters {
		byID[c.ID] = c
	}
	out := make([]domain.RosterSlot, len(slots))
	for i, s := range slots {
		out[i].SlotSnapshot = s.snapshot()
		if s.Member == nil {
			continue
		}
		member := &domain.RosterMember{
			DepartureMember:  domain.DepartureMember{ID: s.Member.MemberID, Leader: s.Member.Role == "LEADER"},
			PlaceholderLabel: s.Member.PlaceholderLabel,
		}
		if c := s.Member.Character; c != nil {
			member.CharacterID = &c.ID
			// 鎖定期間新加入的角色沒有鎖定資料，保留成員 ID 供判斷衝突，不能套用編輯。
			if locked, ok := byID[c.ID]; ok {
				member.AccountID = &locked.AccountID
				member.Candidate = domain.Candidate{JobClassID: locked.JobClassID, Level: locked.Level}
			}
		}
		out[i].Member = member
	}
	return out
}

// 席位順序及佔用的唯一約束在提交時檢查，交換位置可直接更新原成員紀錄。
func (m *Module) savePlannedSlot(ctx context.Context, q *sqlcgen.Queries, id uuid.UUID, s domain.PlannedSlot) error {
	add := s.ID == uuid.Nil
	if add {
		slotID, err := uuid.NewV7()
		if err != nil {
			return fmt.Errorf("party.ReplaceParty: 產生席位 ID 失敗: %w", err)
		}
		s.ID = slotID
	}
	if err := saveSlot(ctx, q, id, s.SlotSnapshot, add); err != nil {
		return err
	}
	if s.MemberID == uuid.Nil {
		if s.PlaceholderLabel == nil {
			return nil
		}
		return m.insertPlaceholder(ctx, q, id, s.ID, s.PlaceholderLabel)
	}
	n, err := q.MovePartyMember(ctx, sqlcgen.MovePartyMemberParams{
		PartyID: id, ID: s.MemberID, SlotID: &s.ID, PlaceholderLabel: s.PlaceholderLabel,
	})
	if err != nil {
		return fmt.Errorf("party.ReplaceParty: 調整成員席位失敗: %w", err)
	}
	if n != 1 {
		return ErrConcurrentChange
	}
	return nil
}
