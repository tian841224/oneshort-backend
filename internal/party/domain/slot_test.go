// 用途：檢查席位部分修改的合併結果、職業排序去重與快速隊伍的條件限制。

package domain_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/kernel/opt"
	"github.com/tian841224/oneshort-backend/internal/party/domain"
)

func TestSlotEdit_Apply(t *testing.T) {
	policy := domain.Policy{Kind: domain.KindStandard}
	current := domain.SlotSnapshot{ID: uuid.New(), SlotOrder: 3, IsOpen: true, Note: "保留", MaxLevel: i16(90)}
	edit := domain.SlotEdit{JobClassIDs: opt.Of([]int16{101, 100, 100}), MinLevel: opt.Of(int16(91))}
	_, err := edit.Apply(current, policy)
	require.Error(t, err)
	edit.MaxLevel = opt.Null[int16]()
	edit.IsRequired = opt.Of(true)
	got, err := edit.Apply(current, policy)
	require.NoError(t, err)
	require.Equal(t, current.ID, got.ID)
	require.Equal(t, current.SlotOrder, got.SlotOrder)
	require.Equal(t, "保留", got.Note)
	require.Equal(t, []int16{100, 101}, got.JobClassIDs)
	require.Nil(t, got.MaxLevel)
	require.Equal(t, int16(91), *got.MinLevel)
	require.False(t, got.IsRequired, "一般房編輯席位不再採用 is_required")
	require.True(t, got.IsOpen)

	_, err = (domain.SlotEdit{IsOpen: opt.Null[bool]()}).Apply(got, policy)
	require.Contains(t, fieldsOf(t, err), "is_open", "招募開關不能清空")

	_, err = (domain.SlotEdit{CharacterID: opt.Null[uuid.UUID]()}).Apply(got, policy)
	require.Contains(t, fieldsOf(t, err), "character_id", "角色不能清空")

	// 切換招募開關保留既有條件與順序，快速房也支援。
	closed, err := (domain.SlotEdit{IsOpen: opt.Of(false)}).Apply(got, policy)
	require.NoError(t, err)
	require.False(t, closed.IsOpen)
	require.Equal(t, []int16{100, 101}, closed.JobClassIDs)
	require.Equal(t, "保留", closed.Note)

	// 既有的 is_required=true（如公會自動配對產生的席位）編輯其他欄位時須保留原值。
	requiredSlot := domain.SlotSnapshot{ID: uuid.New(), SlotOrder: 2, IsRequired: true, IsOpen: true, Note: "原備註"}
	preserved, err := (domain.SlotEdit{Note: opt.Of("新備註")}).Apply(requiredSlot, policy)
	require.NoError(t, err)
	require.True(t, preserved.IsRequired, "編輯席位不應將既有的 is_required 清為 false")
	require.Equal(t, "新備註", preserved.Note)

	quickClosed, err := (domain.SlotEdit{IsOpen: opt.Of(false)}).Apply(current, domain.Policy{Kind: domain.KindQuick})
	require.NoError(t, err)
	require.False(t, quickClosed.IsOpen)

	_, err = (domain.SlotEdit{IsOpen: opt.Null[bool]()}).Apply(current, policy)
	require.Error(t, err)
	_, err = (domain.SlotEdit{IsOpen: opt.Of(false), PlaceholderLabel: opt.Of("手動")}).Apply(current, policy)
	require.Error(t, err)

	got, err = edit.Apply(current, domain.Policy{Kind: domain.KindQuick})
	require.NoError(t, err)
	require.Empty(t, got.JobClassIDs)
	require.Nil(t, got.MinLevel)
	edit.CharacterID = opt.Of(uuid.New())
	edit.PlaceholderLabel = opt.Of("手動")
	_, err = edit.Apply(current, policy)
	require.Error(t, err)
}
