// 用途：驗證封禁狀態的解析與管理查詢接受的範圍。

package identity_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func TestBanStatus(t *testing.T) {
	for _, raw := range []string{"ACTIVE", "EXPIRED", "LIFTED"} {
		status, err := identity.ParseBanStatus(raw)
		require.NoError(t, err)
		require.Equal(t, identity.BanStatus(raw), status)
		require.True(t, status.Valid())
	}
	for _, raw := range []string{"", "active", " ACTIVE", "LIFTED ", "DISABLED"} {
		_, err := identity.ParseBanStatus(raw)
		testkit.RequireCode(t, err, identity.ErrBanInvalid.Code)
		require.False(t, identity.BanStatus(raw).Valid())
	}
}
