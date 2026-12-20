// 用途：比對編輯開始時的席位與目前名單，規劃一次儲存後的席位、成員與離隊清理。

package domain

import (
	"fmt"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/kernel/opt"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
)

// SlotBase 是開始編輯時看到的席位，空位也必須明確指出。
type SlotBase struct {
	ID       uuid.UUID
	MemberID opt.Optional[uuid.UUID]
}

// SlotReplacement 的 ID 為 nil 表示新增席位；沒指定佔用者時保留原成員。
type SlotReplacement struct {
	ID       *uuid.UUID
	MemberID opt.Optional[uuid.UUID]
	Edit     SlotEdit
}

// Replacement 以陣列順序指定最終席位。刪格時可另外明確指定要移出的成員。
type Replacement struct {
	Revision         int64
	BaseSlots        []SlotBase
	Slots            []SlotReplacement
	RemovedMemberIDs []uuid.UUID
}

// RosterMember 包含判斷換位資格及離隊影響所需的現任成員資料。
type RosterMember struct {
	DepartureMember
	Candidate
	PlaceholderLabel *string
}

// RosterSlot 是交易鎖定後的席位，空位沒有 Member。
type RosterSlot struct {
	SlotSnapshot
	Member *RosterMember
}

// PlannedSlot 保留舊成員 ID；無成員 ID 但有名稱時，須建立新的手動佔位。
type PlannedSlot struct {
	SlotSnapshot
	MemberID         uuid.UUID
	PlaceholderLabel *string
}

// ReplacementPlan 只為真正離開的成員建立離隊紀錄，依帳號合併。
type ReplacementPlan struct {
	Slots          []PlannedSlot
	DeletedSlotIDs []uuid.UUID
	Departures     []Departure
}

// TogglesSlotOpen 回報這次編輯是否切換了招募開關：既有席位改成與目前不同的值，或新增一開始就關閉招募的席位。
// 未改變的值與新增開放招募的席位不算切換。
func (in Replacement) TogglesSlotOpen(current []RosterSlot) bool {
	open := make(map[uuid.UUID]bool, len(current))
	for _, s := range current {
		open[s.ID] = s.IsOpen
	}
	for _, s := range in.Slots {
		if s.ID == nil {
			if val, ok := s.Edit.IsOpen.Value(); ok && !val {
				return true
			}
			continue
		}
		val, ok := s.Edit.IsOpen.Value()
		if was, known := open[*s.ID]; ok && known && was != val {
			return true
		}
	}
	return false
}

// PlanReplacement 先判斷衝突，再根據最終名單判斷成員是否離開，交換席位不會造成離隊。
func (p Policy) PlanReplacement(revision int64, current []RosterSlot, in Replacement) (ReplacementPlan, error) {
	if err := in.checkVersion(revision, current); err != nil {
		return ReplacementPlan{}, err
	}
	bySlot := make(map[uuid.UUID]RosterSlot, len(current))
	byMember := make(map[uuid.UUID]RosterSlot, len(current))
	for _, s := range current {
		bySlot[s.ID] = s
		if s.Member != nil {
			byMember[s.Member.ID] = s
		}
	}
	removed := map[uuid.UUID]bool{}
	for _, id := range in.RemovedMemberIDs {
		if _, ok := byMember[id]; !ok || removed[id] {
			return ReplacementPlan{}, ErrInvalid
		}
		removed[id] = true
	}

	var out ReplacementPlan
	retained := map[uuid.UUID]bool{}
	for i, change := range in.Slots {
		var prior RosterSlot
		if change.ID != nil {
			prior = bySlot[*change.ID]
			if prior.ID == uuid.Nil {
				return ReplacementPlan{}, ErrInvalid
			}
			delete(bySlot, prior.ID)
		}
		planned, err := change.resolve(p, i, prior, byMember, removed)
		if err != nil {
			return ReplacementPlan{}, err
		}
		planned.SlotOrder = int16(firstSlotOrder + i)
		if planned.MemberID != uuid.Nil {
			if retained[planned.MemberID] || removed[planned.MemberID] {
				return ReplacementPlan{}, ErrInvalid
			}
			retained[planned.MemberID] = true
		}
		out.Slots = append(out.Slots, planned)
	}

	for _, s := range current {
		if _, deleted := bySlot[s.ID]; deleted {
			out.DeletedSlotIDs = append(out.DeletedSlotIDs, s.ID)
		}
	}
	departures, err := in.departures(current, retained, removed)
	if err != nil {
		return ReplacementPlan{}, err
	}
	out.Departures = departures
	return out, nil
}

func (s SlotReplacement) resolve(p Policy, index int, old RosterSlot, members map[uuid.UUID]RosterSlot, removed map[uuid.UUID]bool) (PlannedSlot, error) {
	if s.Edit.CharacterID.IsSet() {
		return PlannedSlot{}, ErrReplaceNewMember
	}
	base := old.SlotSnapshot
	if old.ID == uuid.Nil {
		base.IsOpen = true
	}
	snapshot, err := s.Edit.Apply(base, p)
	if err != nil {
		return PlannedSlot{}, err
	}
	slot := PlannedSlot{SlotSnapshot: snapshot}
	id, specified := s.MemberID.Value()
	if specified && id == uuid.Nil {
		return PlannedSlot{}, ErrInvalid
	}
	if !s.MemberID.IsSet() && old.Member != nil && !removed[old.Member.ID] {
		id = old.Member.ID
	}
	if id == uuid.Nil {
		slot.PlaceholderLabel = s.Edit.PlaceholderLabel.Apply(nil)
		if slot.PlaceholderLabel != nil {
			if err := s.keepOccupiedOpen(&slot, index); err != nil {
				return PlannedSlot{}, err
			}
		}
		return slot, nil
	}
	from, ok := members[id]
	if !ok {
		return PlannedSlot{}, ErrReplaceNewMember
	}
	member := from.Member
	slot.MemberID = id
	if member.CharacterID == nil {
		slot.PlaceholderLabel = s.Edit.PlaceholderLabel.Apply(member.PlaceholderLabel)
		if slot.PlaceholderLabel == nil {
			if specified {
				return PlannedSlot{}, ErrInvalid
			}
			slot.MemberID = uuid.Nil
		} else if err := s.keepOccupiedOpen(&slot, index); err != nil {
			return PlannedSlot{}, err
		}
		return slot, nil
	}
	if err := s.keepOccupiedOpen(&slot, index); err != nil {
		return PlannedSlot{}, err
	}
	// 清除原格的手動佔位時，可以在同一筆編輯換入隊員。
	if _, hasLabel := s.Edit.PlaceholderLabel.Value(); hasLabel {
		return PlannedSlot{}, ErrInvalid
	}
	if !member.Leader && from.ID != slot.ID {
		opening := SlotOpening{JobClassIDs: slot.JobClassIDs, MinLevel: slot.MinLevel, MaxLevel: slot.MaxLevel}
		if !opening.Accepts(member.Candidate) {
			return PlannedSlot{}, ErrInvalid.WithFields(apperr.FieldError{
				Field: fmt.Sprintf("slots[%d].member_id", index), Code: ErrInvalid.Code, Message: "成員的職業或等級不符合目標席位條件",
			})
		}
	}
	return slot, nil
}

// keepOccupiedOpen 拒絕把已佔用或手動佔位的席位設為關閉招募，通過時讓席位維持開放。
func (s SlotReplacement) keepOccupiedOpen(slot *PlannedSlot, index int) error {
	if val, ok := s.Edit.IsOpen.Value(); ok && !val {
		return ErrInvalid.WithFields(apperr.FieldError{
			Field: fmt.Sprintf("slots[%d].is_open", index), Code: ErrInvalid.Code, Message: "已佔用的席位不能關閉招募",
		})
	}
	slot.IsOpen = true
	return nil
}

func (in Replacement) departures(current []RosterSlot, retained, removed map[uuid.UUID]bool) ([]Departure, error) {
	var leaderID, leaderCharacterID uuid.UUID
	staying := map[uuid.UUID]bool{}
	for _, slot := range current {
		m := slot.Member
		if m == nil || m.CharacterID == nil {
			continue
		}
		if m.AccountID == nil {
			return nil, ErrRevisionConflict
		}
		if m.Leader {
			if !retained[m.ID] {
				return nil, ErrLeaderCannotLeave
			}
			leaderID, leaderCharacterID = *m.AccountID, *m.CharacterID
		}
		if retained[m.ID] {
			staying[*m.AccountID] = true
		}
	}
	if leaderID == uuid.Nil {
		return nil, ErrRevisionConflict
	}

	var out []Departure
	byAccount := map[uuid.UUID]int{}
	for _, slot := range current {
		m := slot.Member
		if m == nil || retained[m.ID] {
			continue
		}
		if !removed[m.ID] && !in.clears(slot) {
			return nil, ErrInvalid.WithFields(apperr.FieldError{
				Field: "removed_member_ids", Code: ErrInvalid.Code, Message: "請先安排原成員的席位或明確指定移出",
			})
		}
		// 手動佔位沒有帳號，合併結束成員紀錄，不發送通知或訂閱撤銷。
		var account uuid.UUID
		if m.AccountID != nil {
			account = *m.AccountID
		}
		i, exists := byAccount[account]
		if !exists {
			i = len(out)
			byAccount[account] = i
			out = append(out, Departure{
				AccountID: account, LeaderID: leaderID, LeaderCharacterID: leaderCharacterID,
				Reason: "REMOVED_BY_EDIT", Revoke: account != uuid.Nil && !staying[account],
			})
		}
		out[i].MemberIDs = append(out[i].MemberIDs, m.ID)
		if m.CharacterID != nil {
			out[i].CharacterIDs = append(out[i].CharacterIDs, *m.CharacterID)
		}
	}
	return out, nil
}

func (in Replacement) clears(slot RosterSlot) bool {
	for _, s := range in.Slots {
		if s.ID != nil && *s.ID == slot.ID {
			return s.MemberID.IsNull() || (slot.Member.CharacterID == nil && s.Edit.PlaceholderLabel.IsNull())
		}
	}
	return false
}
