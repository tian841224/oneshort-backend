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
	current := domain.SlotSnapshot{ID: uuid.New(), SlotOrder: 3, Note: "保留", MaxLevel: i16(90)}
	edit := domain.SlotEdit{JobClassIDs: opt.Of([]int16{101, 100, 100}), MinLevel: opt.Of(int16(91))}
	_, err := edit.Apply(current, policy)
	require.Error(t, err)
	edit.MaxLevel = opt.Null[int16]()
	got, err := edit.Apply(current, policy)
	require.NoError(t, err)
	require.Equal(t, current.ID, got.ID)
	require.Equal(t, current.SlotOrder, got.SlotOrder)
	require.Equal(t, "保留", got.Note)
	require.Equal(t, []int16{100, 101}, got.JobClassIDs)
	require.Nil(t, got.MaxLevel)
	require.Equal(t, int16(91), *got.MinLevel)
	got, err = edit.Apply(current, domain.Policy{Kind: domain.KindQuick})
	require.NoError(t, err)
	require.Empty(t, got.JobClassIDs)
	require.Nil(t, got.MinLevel)
	edit.CharacterID = opt.Of(uuid.New())
	edit.PlaceholderLabel = opt.Of("手動")
	_, err = edit.Apply(current, policy)
	require.Error(t, err)
}
