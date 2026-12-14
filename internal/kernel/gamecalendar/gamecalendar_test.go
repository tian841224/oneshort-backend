// 用途：gamecalendar 套件的單元測試，驗證遊戲時區常數、配對週期計算與 336 時段編解碼。

package gamecalendar_test

import (
	"strings"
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

func TestConstants_WeekSlots(t *testing.T) {
	require.Equal(t, 48, gamecalendar.SlotsPerDay)
	require.Equal(t, 7, gamecalendar.DaysPerWeek)
	require.Equal(t, 336, gamecalendar.SlotsPerWeek)
	require.Equal(t, 30*time.Minute, gamecalendar.SlotDuration)
}

func TestNextCycle_StrictlyNextMondayInTaipei(t *testing.T) {
	cases := map[string]struct {
		now            time.Time
		wantStartUTC   time.Time
		wantEndUTC     time.Time
		wantDisplayEnd time.Time
	}{
		"週日23:59:59進下週一": {
			now:            time.Date(2026, 12, 13, 23, 59, 59, 0, gamecalendar.Location),
			wantStartUTC:   time.Date(2026, 12, 13, 16, 0, 0, 0, time.UTC),
			wantEndUTC:     time.Date(2026, 12, 20, 16, 0, 0, 0, time.UTC),
			wantDisplayEnd: time.Date(2026, 12, 20, 15, 59, 59, 0, time.UTC),
		},
		"週一00:00:00仍取下下週一": {
			now:            time.Date(2026, 12, 14, 0, 0, 0, 0, gamecalendar.Location),
			wantStartUTC:   time.Date(2026, 12, 20, 16, 0, 0, 0, time.UTC),
			wantEndUTC:     time.Date(2026, 12, 27, 16, 0, 0, 0, time.UTC),
			wantDisplayEnd: time.Date(2026, 12, 27, 15, 59, 59, 0, time.UTC),
		},
		"週四早上取下週一": {
			now:            time.Date(2026, 12, 17, 8, 0, 0, 0, gamecalendar.Location),
			wantStartUTC:   time.Date(2026, 12, 20, 16, 0, 0, 0, time.UTC),
			wantEndUTC:     time.Date(2026, 12, 27, 16, 0, 0, 0, time.UTC),
			wantDisplayEnd: time.Date(2026, 12, 27, 15, 59, 59, 0, time.UTC),
		},
		"跨年週三取隔年週一": {
			now:            time.Date(2026, 12, 30, 12, 0, 0, 0, gamecalendar.Location),
			wantStartUTC:   time.Date(2027, 1, 3, 16, 0, 0, 0, time.UTC),
			wantEndUTC:     time.Date(2027, 1, 10, 16, 0, 0, 0, time.UTC),
			wantDisplayEnd: time.Date(2027, 1, 10, 15, 59, 59, 0, time.UTC),
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			c := gamecalendar.NextCycle(tc.now)
			require.Equal(t, time.UTC, c.Start.Location())
			require.Equal(t, time.UTC, c.End.Location())
			require.True(t, c.Start.Equal(tc.wantStartUTC))
			require.True(t, c.End.Equal(tc.wantEndUTC))
			require.True(t, c.DisplayEnd().Equal(tc.wantDisplayEnd))
			require.Equal(t, time.UTC, c.DisplayEnd().Location())
		})
	}
}

func TestCycle_SlotTimeAndContains(t *testing.T) {
	c := gamecalendar.NextCycle(time.Date(2026, 12, 13, 10, 0, 0, 0, gamecalendar.Location))

	t0, ok := c.SlotTime(0)
	require.True(t, ok)
	require.True(t, t0.Equal(c.Start))

	t48, ok := c.SlotTime(48)
	require.True(t, ok)
	require.True(t, t48.Equal(time.Date(2026, 12, 15, 0, 0, 0, 0, gamecalendar.Location)))

	t335, ok := c.SlotTime(335)
	require.True(t, ok)
	require.True(t, t335.Equal(time.Date(2026, 12, 20, 23, 30, 0, 0, gamecalendar.Location)))

	_, ok = c.SlotTime(-1)
	require.False(t, ok)
	_, ok = c.SlotTime(336)
	require.False(t, ok)

	require.True(t, c.Contains(c.Start))
	require.True(t, c.Contains(c.End.Add(-time.Nanosecond)))
	require.False(t, c.Contains(c.Start.Add(-time.Nanosecond)))
	require.False(t, c.Contains(c.End))
}

func TestSlotDayAndValidSlot(t *testing.T) {
	require.False(t, gamecalendar.ValidSlot(-1))
	require.True(t, gamecalendar.ValidSlot(0))
	require.True(t, gamecalendar.ValidSlot(335))
	require.False(t, gamecalendar.ValidSlot(336))

	require.Equal(t, 0, gamecalendar.SlotDay(0))
	require.Equal(t, 0, gamecalendar.SlotDay(47))
	require.Equal(t, 1, gamecalendar.SlotDay(48))
	require.Equal(t, 6, gamecalendar.SlotDay(335))
}

func TestBitString_EncodeAndDecode(t *testing.T) {
	emptyBits, ok := gamecalendar.EncodeBitString(nil)
	require.True(t, ok)
	require.Len(t, emptyBits, 336)
	require.Equal(t, strings.Repeat("0", 336), emptyBits)

	decodedEmpty, ok := gamecalendar.DecodeBitString(emptyBits)
	require.True(t, ok)
	require.NotNil(t, decodedEmpty)
	require.Empty(t, decodedEmpty)

	bits, ok := gamecalendar.EncodeBitString([]int{335, 0, 48, 0})
	require.True(t, ok)
	require.Equal(t, byte('1'), bits[0])
	require.Equal(t, byte('1'), bits[48])
	require.Equal(t, byte('1'), bits[335])
	require.Equal(t, byte('0'), bits[1])

	slots, ok := gamecalendar.DecodeBitString(bits)
	require.True(t, ok)
	require.Equal(t, []int{0, 48, 335}, slots)

	_, ok = gamecalendar.EncodeBitString([]int{-1})
	require.False(t, ok)
	_, ok = gamecalendar.EncodeBitString([]int{336})
	require.False(t, ok)

	_, ok = gamecalendar.DecodeBitString("0101")
	require.False(t, ok)
	_, ok = gamecalendar.DecodeBitString(strings.Repeat("0", 335) + "2")
	require.False(t, ok)
}
