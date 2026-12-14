// 用途：驗證 guild 主套件的純輔助邏輯（ILIKE 跳脫、游標驗證、模組建構檢查與房間格式守衛）。

package guild

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/guild/domain"
	"github.com/tian841224/oneshort-backend/internal/kernel/opt"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
)

func TestEscapeILIKE(t *testing.T) {
	require.Equal(t, `%楓葉\_100\%\\團%`, escapeILIKE("  楓葉_100%\\團  "))
	require.Equal(t, `%%`, escapeILIKE(""))
}

func TestListCursor_Valid(t *testing.T) {
	now := time.Now()
	id := uuid.New()
	require.True(t, (ListCursor{CreatedAt: now, ID: id}).Valid())
	require.False(t, (ListCursor{CreatedAt: time.Time{}, ID: id}).Valid())
	require.False(t, (ListCursor{CreatedAt: now, ID: uuid.Nil}).Valid())
}

func TestNew_PanicsOnMissingDeps(t *testing.T) {
	require.Panics(t, func() {
		New(Deps{})
	})
}

func TestAuthorize_RejectsMalformedRoomIDAndAnonymous(t *testing.T) {
	m := &Module{}
	require.Equal(t, realtime.RoomPrefixGuild, m.Prefix())
	require.Len(t, m.Rooms(), 1)

	for _, roomID := range []string{"", "not-a-uuid", uuid.Nil.String(), uuid.New().String() + ":unknown"} {
		access, err := m.Authorize(t.Context(), principal.Principal{AccountID: uuid.New(), Kind: principal.KindMember}, roomID)
		require.NoError(t, err)
		require.False(t, access.Allowed, roomID)
	}

	// 未登入不查資料庫直接回傳未授權。
	access, err := m.Authorize(t.Context(), principal.Principal{}, uuid.New().String())
	require.NoError(t, err)
	require.False(t, access.Allowed)
}

func TestPrepareUpdatePatch_PasswordNullAndModeConflict(t *testing.T) {
	patch, emptySent, err := prepareUpdatePatch(UpdateInput{Password: opt.Null[string]()})
	require.NoError(t, err)
	require.True(t, emptySent)
	require.Nil(t, patch.NewPassword)

	_, _, err = prepareUpdatePatch(UpdateInput{
		JoinMode: opt.Of(domain.JoinModeOpen),
		Password: opt.Of("secret"),
	})
	require.ErrorIs(t, err, domain.ErrInvalid)
}
