// 用途：gamecalendar 套件的單元測試，驗證遊戲時區常數與 UTC+8 換算是否正確。

package gamecalendar_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/kernel/gamecalendar"
)

func TestLocation_IsAsiaTaipeiUTCPlus8(t *testing.T) {
	require.Equal(t, "Asia/Taipei", gamecalendar.Timezone)
	require.NotNil(t, gamecalendar.Location)
	require.Equal(t, "Asia/Taipei", gamecalendar.Location.String())

	utc := time.Date(2026, 12, 6, 20, 0, 0, 0, time.UTC)
	local := utc.In(gamecalendar.Location)
	_, offset := local.Zone()

	require.Equal(t, 8*3600, offset)
	require.Equal(t, 2026, local.Year())
	require.Equal(t, time.December, local.Month())
	require.Equal(t, 7, local.Day())
	require.Equal(t, 4, local.Hour())
}
