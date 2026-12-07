// 用途：rt:control 控制訊息序列化的單元測試，確認零值 UUID 欄位不會輸出。

package realtime

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestControlMessage_OmitsZeroUUIDFields(t *testing.T) {
	sid := uuid.MustParse("01938a4e-0000-7000-8000-000000000001")
	aid := uuid.MustParse("01938a4e-0000-7000-8000-000000000002")

	b1, err := json.Marshal(ControlMessage{Type: ControlSessionRevoked, SessionID: sid})
	require.NoError(t, err)
	var m1 map[string]any
	require.NoError(t, json.Unmarshal(b1, &m1))
	require.Equal(t, map[string]any{"type": "session.revoked", "session_id": sid.String()}, m1)

	b2, err := json.Marshal(ControlMessage{Type: ControlAccountSessionsInvalidated, AccountID: aid})
	require.NoError(t, err)
	var m2 map[string]any
	require.NoError(t, json.Unmarshal(b2, &m2))
	require.Equal(t, map[string]any{"type": "account.sessions_invalidated", "account_id": aid.String()}, m2)

	b3, err := MarshalControl(ControlMessage{Type: ControlSystemResync})
	require.NoError(t, err)
	var m3 map[string]any
	require.NoError(t, json.Unmarshal(b3, &m3))
	require.Equal(t, map[string]any{"type": "system.resync"}, m3)
}
