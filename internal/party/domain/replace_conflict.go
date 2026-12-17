// 用途：把需要隊長重新確認的席位佔用衝突，與可以重新讀取後再處理的版本差異分開。

package domain

import (
	"slices"

	"github.com/google/uuid"
)

func (in Replacement) checkVersion(revision int64, current []RosterSlot) error {
	if in.Revision < 1 || len(in.BaseSlots) < 1 || len(in.BaseSlots) > MaxSlots ||
		len(in.Slots) < 1 || len(in.Slots) > MaxSlots || len(in.RemovedMemberIDs) > MaxSlots {
		return ErrInvalid
	}
	base := make(map[uuid.UUID]int, len(in.BaseSlots))
	members := make(map[uuid.UUID]bool, len(in.BaseSlots))
	for i, s := range in.BaseSlots {
		if _, duplicate := base[s.ID]; duplicate || s.ID == uuid.Nil || !s.MemberID.IsSet() {
			return ErrInvalid
		}
		if id, ok := s.MemberID.Value(); ok {
			if id == uuid.Nil || members[id] {
				return ErrInvalid
			}
			members[id] = true
		}
		base[s.ID] = i
	}
	target := make(map[uuid.UUID]int, len(in.Slots))
	for i, s := range in.Slots {
		if s.ID == nil {
			continue
		}
		if _, ok := base[*s.ID]; !ok {
			return ErrInvalid
		}
		if _, duplicate := target[*s.ID]; duplicate {
			return ErrInvalid
		}
		target[*s.ID] = i
	}

	// 即使送來的版本相同，原名單有缺漏或不一致也不能覆寫最新名單。
	conflict := revision != in.Revision || len(current) != len(in.BaseSlots)
	for i, slot := range current {
		initial, known := base[slot.ID]
		if !known {
			conflict = true
			continue
		}
		seen, _ := in.BaseSlots[initial].MemberID.Value()
		var actual uuid.UUID
		if slot.Member != nil {
			actual = slot.Member.ID
		}
		if initial != i || seen != actual {
			conflict = true
		}
		if actual == uuid.Nil || actual == seen {
			continue
		}
		pos, kept := target[slot.ID]
		if !kept || pos != initial || in.Slots[pos].edits(seen) || slices.Contains(in.RemovedMemberIDs, seen) {
			return ErrSlotConflict
		}
	}
	if conflict {
		return ErrRevisionConflict
	}
	return nil
}

func (s SlotReplacement) edits(seen uuid.UUID) bool {
	e := s.Edit
	id, specified := s.MemberID.Value()
	// 原格即使是空位，明確清空也必須讓隊長確認編輯期間新加入的人。
	return s.MemberID.IsNull() || (specified && id != seen) || e.PlaceholderLabel.IsSet() || e.CharacterID.IsSet() ||
		e.JobClassIDs.IsSet() || e.MinLevel.IsSet() || e.MaxLevel.IsSet() || e.IsRequired.IsSet() || e.IsOpen.IsSet() || e.Note.IsSet()
}
