// 用途：建立隊伍請求轉成輸入時的單元測試，確認不經過 binding 也不會因格式錯誤的角色 ID 而 panic。

package party

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
)

func TestCreatePartyRequestToInput_RejectsMalformedCompanionID(t *testing.T) {
	bad := "abc"
	req := createPartyRequest{
		LeaderCharacterID: uuid.NewString(), Kind: "STANDARD", Scope: "PUBLIC", Type: "BOSS",
		Slots: []slotRequest{{}, {CharacterID: &bad}},
	}

	var err error
	require.NotPanics(t, func() { _, err = req.toInput() })

	var ae *apperr.Error
	require.ErrorAs(t, err, &ae)
	require.Len(t, ae.Fields, 1)
	require.Equal(t, "slots[1].character_id", ae.Fields[0].Field)
}
