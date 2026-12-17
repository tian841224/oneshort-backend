// 用途：鎖定隊伍後管理席位、手動佔位及隊長自己的角色。
package party

import (
	"context"
	"fmt"
	"slices"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/events"
	"github.com/tian841224/oneshort-backend/internal/party/domain"
	"github.com/tian841224/oneshort-backend/internal/party/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
)

type slotChange struct {
	partyID, slotID uuid.UUID
	edit            domain.SlotEdit
	add, remove     bool
}

// AddSlot 在最後一格之後新增席位。
func (m *Module) AddSlot(ctx context.Context, p principal.Principal, partyID uuid.UUID, edit domain.SlotEdit) (Slot, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return Slot{}, fmt.Errorf("party.AddSlot: 產生席位 ID 失敗: %w", err)
	}
	return m.changeSlot(ctx, p, slotChange{partyID: partyID, slotID: id, edit: edit, add: true})
}

// UpdateSlot 允許修改已入隊者所在席位的條件，但不能更換或移除角色。
func (m *Module) UpdateSlot(ctx context.Context, p principal.Principal, partyID, slotID uuid.UUID, edit domain.SlotEdit) (Slot, error) {
	return m.changeSlot(ctx, p, slotChange{partyID: partyID, slotID: slotID, edit: edit})
}

// DeleteSlot 只刪除空位，後面的席位依序前移。
func (m *Module) DeleteSlot(ctx context.Context, p principal.Principal, partyID, slotID uuid.UUID) error {
	_, err := m.changeSlot(ctx, p, slotChange{partyID: partyID, slotID: slotID, remove: true})
	return err
}

func (m *Module) changeSlot(ctx context.Context, p principal.Principal, in slotChange) (Slot, error) {
	if !p.HasSession() {
		return Slot{}, apperr.ErrSessionRequired
	}
	var out Slot
	err := m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		q := sqlcgen.New(tx)
		locked, affected, fresh, err := m.lockSlotChange(ctx, tx, q, p, in)
		if err != nil {
			return err
		}
		rows, err := q.ListPartySlots(ctx, in.partyID)
		if err != nil {
			return fmt.Errorf("party: 查詢席位失敗: %w", err)
		}
		current, err := in.target(slotsFromRows(rows))
		if err != nil {
			return err
		}
		if in.remove {
			return m.removeSlot(ctx, tx, q, locked, current)
		}
		if err := m.writeSlot(ctx, tx, q, in, current, locked.Policy); err != nil {
			return err
		}
		id, place := in.edit.CharacterID.Value()
		if place {
			if err := m.resolveLeaderPlacement(ctx, tx, in.partyID, id, fresh.AccountID, affected, locked.Policy); err != nil {
				return err
			}
		}
		revision, err := m.finishSlotChange(ctx, tx, locked)
		if err != nil {
			return err
		}
		if place {
			if err := m.outbox.Enqueue(ctx, tx, realtime.ToRoom(realtime.PartyRoom(in.partyID), events.TypePartyMemberJoined, events.PartyMemberJoined{PartyID: in.partyID, Revision: revision})); err != nil {
				return err
			}
		}
		rows, err = q.ListPartySlots(ctx, in.partyID)
		if err != nil {
			return fmt.Errorf("party: 重讀席位失敗: %w", err)
		}
		for _, s := range slotsFromRows(rows) {
			if s.ID == in.slotID {
				out = s
				return nil
			}
		}
		return ErrSlotNotFound
	})
	if err != nil {
		return Slot{}, err
	}
	return out, nil
}

func (in slotChange) target(slots []Slot) (Slot, error) {
	if in.add {
		if len(slots) >= domain.MaxSlots {
			return Slot{}, ErrSlotLimit
		}
		if len(slots) == 0 {
			return Slot{}, ErrConcurrentChange
		}
		return Slot{ID: in.slotID, SlotOrder: slots[len(slots)-1].SlotOrder + 1, IsOpen: true}, nil
	}
	for _, slot := range slots {
		if slot.ID != in.slotID {
			continue
		}
		if slot.Member != nil && (in.remove || in.edit.CharacterID.IsSet() || in.edit.IsOpen.IsSet() || (in.edit.PlaceholderLabel.IsSet() && slot.Member.Character != nil)) {
			if in.edit.CharacterID.IsNull() {
				return Slot{}, domain.ErrInvalid
			}
			return Slot{}, ErrSlotOccupied
		}
		return slot, nil
	}
	return Slot{}, ErrSlotNotFound
}

// 放入角色時先鎖定帳號及角色，再一次鎖定可能因活動排他而受影響的隊伍。
func (m *Module) lockSlotChange(ctx context.Context, tx db.Tx, q *sqlcgen.Queries, p principal.Principal, in slotChange) (lockedParty, []uuid.UUID, principal.Principal, error) {
	var fresh principal.Principal
	var err error
	id, place := in.edit.CharacterID.Value()
	if place {
		_, fresh, err = m.identity.LockOwnedCharacter(ctx, tx, p, id)
	} else {
		fresh, err = m.identity.LockSession(ctx, tx, p)
	}
	if err != nil {
		return lockedParty{}, nil, fresh, err
	}
	affected := []uuid.UUID{in.partyID}
	if place {
		policy, err := precheckManagement(ctx, q, in.partyID, fresh, manageParty)
		if err != nil {
			return lockedParty{}, nil, fresh, err
		}
		affected, err = affectedParties(ctx, q, in.partyID, []uuid.UUID{fresh.AccountID}, policy.Exclusive())
		if err != nil {
			return lockedParty{}, nil, fresh, err
		}
	}
	locked, err := m.lockPartySet(ctx, tx, affected, in.partyID, fresh.AccountID)
	if err != nil {
		return lockedParty{}, nil, fresh, err
	}
	leader, err := locked.authorizeManagement(ctx, q, fresh.AccountID, manageParty)
	if err != nil {
		return lockedParty{}, nil, fresh, err
	}
	if place && !locked.Policy.CanPlaceCharacter(leader) {
		return lockedParty{}, nil, fresh, apperr.ErrForbidden
	}
	if in.edit.IsOpen.IsSet() && !locked.Policy.CanToggleSlotOpen(leader) {
		return lockedParty{}, nil, fresh, apperr.ErrForbidden
	}
	if place && locked.Policy.Exclusive() {
		if err := ensureAffectedUnchanged(ctx, q, affected, in.partyID, fresh.AccountID); err != nil {
			return lockedParty{}, nil, fresh, err
		}
		if err := checkActivity(ctx, q, in.partyID, fresh.AccountID); err != nil {
			return lockedParty{}, nil, fresh, err
		}
	}
	return locked, affected, fresh, nil
}

func (s Slot) snapshot() domain.SlotSnapshot {
	return domain.SlotSnapshot{
		ID: s.ID, SlotOrder: s.SlotOrder, Note: s.Note, IsRequired: s.IsRequired, IsOpen: s.IsOpen,
		MinLevel: s.MinLevel, MaxLevel: s.MaxLevel, JobClassIDs: s.JobClassIDs,
	}
}

func (m *Module) writeSlot(ctx context.Context, tx db.Tx, q *sqlcgen.Queries, in slotChange, current Slot, policy domain.Policy) error {
	s, err := in.edit.Apply(current.snapshot(), policy)
	if err != nil {
		return err
	}
	if in.edit.JobClassIDs.IsSet() {
		for _, id := range s.JobClassIDs {
			ok, err := m.catalog.HasJobClass(ctx, tx, id)
			if err != nil {
				return err
			}
			if !ok {
				return domain.ErrInvalid.WithFields(apperr.FieldError{Field: "job_class_ids", Code: domain.ErrInvalid.Code, Message: "找不到指定的職業"})
			}
		}
	}
	if err := saveSlot(ctx, q, in.partyID, s, in.add); err != nil {
		return err
	}
	return m.fillSlot(ctx, q, in, current.Member, policy)
}

func saveSlot(ctx context.Context, q *sqlcgen.Queries, partyID uuid.UUID, s domain.SlotSnapshot, add bool) error {
	var err error
	if add {
		err = q.InsertSlot(ctx, sqlcgen.InsertSlotParams{PartyID: partyID, ID: s.ID, SlotOrder: s.SlotOrder, JobClassIds: s.JobClassIDs, MinLevel: s.MinLevel, MaxLevel: s.MaxLevel, IsRequired: s.IsRequired, IsOpen: s.IsOpen, Note: s.Note})
	} else {
		err = q.UpdateSlot(ctx, sqlcgen.UpdateSlotParams{PartyID: partyID, ID: s.ID, SlotOrder: s.SlotOrder, JobClassIds: s.JobClassIDs, MinLevel: s.MinLevel, MaxLevel: s.MaxLevel, IsRequired: s.IsRequired, IsOpen: s.IsOpen, Note: s.Note})
	}
	if err != nil {
		return fmt.Errorf("party: 寫入席位失敗: %w", err)
	}
	return nil
}

func (m *Module) fillSlot(ctx context.Context, q *sqlcgen.Queries, in slotChange, member *SlotMember, policy domain.Policy) error {
	id, place := in.edit.CharacterID.Value()
	if !place && !in.edit.PlaceholderLabel.IsSet() {
		return nil
	}
	label := in.edit.PlaceholderLabel.Apply(nil)
	now := m.clock.Now()
	if member != nil {
		if label == nil {
			return q.EndPlaceholder(ctx, sqlcgen.EndPlaceholderParams{PartyID: in.partyID, ID: member.MemberID, LeftAt: &now})
		}
		return q.RenamePlaceholder(ctx, sqlcgen.RenamePlaceholderParams{PartyID: in.partyID, ID: member.MemberID, PlaceholderLabel: label})
	}
	if !place {
		if label == nil {
			return nil
		}
		return m.insertPlaceholder(ctx, q, in.partyID, in.slotID, label)
	}
	memberID, err := uuid.NewV7()
	if err != nil {
		return fmt.Errorf("party: 產生成員 ID 失敗: %w", err)
	}
	exists, err := q.IsCharacterMember(ctx, sqlcgen.IsCharacterMemberParams{PartyID: in.partyID, CharacterID: &id})
	if err != nil {
		return err
	}
	if exists {
		return ErrAlreadyMember
	}
	err = insertMember(ctx, q, sqlcgen.InsertMemberParams{ID: memberID, PartyID: in.partyID, SlotID: &in.slotID, CharacterID: &id, Exclusive: policy.Exclusive(), JoinedAt: now})
	if db.IsUniqueViolation(err, "party_members_exclusive_uq") {
		return ErrActivityConflict
	}
	return err
}

func (m *Module) insertPlaceholder(ctx context.Context, q *sqlcgen.Queries, partyID, slotID uuid.UUID, label *string) error {
	id, err := uuid.NewV7()
	if err != nil {
		return fmt.Errorf("party: 產生手動佔位 ID 失敗: %w", err)
	}
	return q.InsertPlaceholder(ctx, sqlcgen.InsertPlaceholderParams{PartyID: partyID, ID: id, SlotID: &slotID, PlaceholderLabel: label, JoinedAt: m.clock.Now()})
}

func (m *Module) reconcileSlots(ctx context.Context, tx db.Tx, partyID uuid.UUID, deleted, removedCharacters []uuid.UUID) error {
	// 刪除會將偏好席位外鍵清空，必須先保留申請人的偏好並改指向可用席位。
	q := sqlcgen.New(tx)
	rows, err := q.ListSlotOpenings(ctx, partyID)
	if err != nil {
		return err
	}
	remaining := slices.DeleteFunc(openingsOf(rows), func(s domain.SlotOpening) bool { return slices.Contains(deleted, s.ID) })
	notes, err := m.reevaluatePending(ctx, q, partyID, remaining, m.clock.Now(), removedCharacters...)
	if err != nil {
		return err
	}
	if err := m.messaging.Notify(ctx, tx, notes); err != nil {
		return err
	}
	for _, id := range deleted {
		if err := q.DeleteSlot(ctx, sqlcgen.DeleteSlotParams{PartyID: partyID, ID: id}); err != nil {
			return err
		}
	}
	return nil
}

func (m *Module) removeSlot(ctx context.Context, tx db.Tx, q *sqlcgen.Queries, locked lockedParty, current Slot) error {
	if err := m.reconcileSlots(ctx, tx, locked.ID, []uuid.UUID{current.ID}, nil); err != nil {
		return err
	}
	if err := q.CloseSlotGap(ctx, sqlcgen.CloseSlotGapParams{PartyID: locked.ID, SlotOrder: current.SlotOrder}); err != nil {
		return err
	}
	_, err := m.finishPartyChange(ctx, tx, locked, nil, m.clock.Now())
	return err
}
