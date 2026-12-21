// 用途：合併席位修改並檢查完整條件，沿用建立隊伍時的席位規則。
package domain

import (
	"fmt"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/kernel/opt"
)

// SlotEdit 的零值可用來新增無條件空位，修改時未指定的欄位維持原值。
type SlotEdit struct {
	JobClassIDs      opt.Optional[[]int16]
	MinLevel         opt.Optional[int16]
	MaxLevel         opt.Optional[int16]
	IsRequired       opt.Optional[bool]
	IsOpen           opt.Optional[bool]
	Note             opt.Optional[string]
	PlaceholderLabel opt.Optional[string]
	CharacterID      opt.Optional[uuid.UUID]
}

// TogglesOpen 回報招募開關是否真的改變。新增席位以預設開放為準。
func (e SlotEdit) TogglesOpen(current bool) bool {
	open, set := e.IsOpen.Value()
	return set && open != current
}

// Apply 只修改席位條件與招募開關；既有角色仍留在原位，不需要重新符合新條件。
func (e SlotEdit) Apply(current SlotSnapshot, policy Policy) (SlotSnapshot, error) {
	var v validator
	if e.CharacterID.IsNull() {
		v.add("character_id", "請使用離隊或踢人移除角色")
	}
	if id, ok := e.CharacterID.Value(); ok && (id == uuid.Nil || e.PlaceholderLabel.IsSet()) {
		v.add("character_id", "請提供有效的角色，且不能同時設定手動佔位")
	}
	if label, ok := e.PlaceholderLabel.Value(); ok && (label == "" || utf8.RuneCountInString(label) > MaxPlaceholderLabel) {
		v.add("placeholder_label", fmt.Sprintf("手動佔位名稱必須為 1–%d 字", MaxPlaceholderLabel))
	}
	if e.IsOpen.IsNull() {
		v.add("is_open", "欄位不可清空")
	}
	isOpen := current.IsOpen
	if val, ok := e.IsOpen.Value(); ok {
		isOpen = val
	}
	if !isOpen && (e.CharacterID.IsSet() || (e.PlaceholderLabel.IsSet() && !e.PlaceholderLabel.IsNull())) {
		v.add("is_open", "已安排成員或手動佔位的席位不能關閉招募")
	}
	sl := SlotInput{
		JobClassIDs: current.JobClassIDs,
		MinLevel:    e.MinLevel.Apply(current.MinLevel),
		MaxLevel:    e.MaxLevel.Apply(current.MaxLevel),
		IsRequired:  current.IsRequired,
		IsOpen:      &isOpen,
		Note:        current.Note,
	}
	if e.JobClassIDs.IsSet() {
		sl.JobClassIDs, _ = e.JobClassIDs.Value()
	}
	if e.Note.IsSet() {
		sl.Note, _ = e.Note.Value()
	}
	out := v.slot(current.ID, current.SlotOrder, sl, policy, true, "")
	if err := v.err(); err != nil {
		return SlotSnapshot{}, err
	}
	return out, nil
}
