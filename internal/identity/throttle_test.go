// 用途：PIN 三層節流純函式的單元測試：IPv6 /64 正規化、鎖定檢查、視窗重置、
// 門檻計算與全站警戒模式切換。

package identity

import (
	"net/netip"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestThrottleIPKey(t *testing.T) {
	require.Equal(t, "unknown", throttleIPKey(netip.Addr{}))
	require.Equal(t, "203.0.113.7", throttleIPKey(netip.MustParseAddr("203.0.113.7")))
	require.Equal(t, "203.0.113.7", throttleIPKey(netip.MustParseAddr("::ffff:203.0.113.7")))

	a := throttleIPKey(netip.MustParseAddr("2001:db8:1:2:aaaa::1"))
	b := throttleIPKey(netip.MustParseAddr("2001:db8:1:2:bbbb::9"))
	c := throttleIPKey(netip.MustParseAddr("2001:db8:1:3::1"))
	require.Equal(t, "2001:db8:1:2::/64", a)
	require.Equal(t, a, b, "同一個 /64 網段共用節流鍵")
	require.NotEqual(t, a, c)
}

func TestCheckThrottleLock(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	past := now.Add(-time.Second)
	short := now.Add(5 * time.Minute)
	long := now.Add(20 * time.Minute)

	_, _, locked := checkThrottleLock(&throttleState{lockedUntil: &past}, &throttleState{lockedUntil: &now}, now)
	require.False(t, locked)

	wait, layer, locked := checkThrottleLock(&throttleState{lockedUntil: &long}, &throttleState{lockedUntil: &short}, now)
	require.True(t, locked)
	require.Equal(t, 20*time.Minute, wait)
	require.Equal(t, throttleLayerSource, layer)

	wait, layer, locked = checkThrottleLock(&throttleState{lockedUntil: &short}, &throttleState{lockedUntil: &long}, now)
	require.True(t, locked)
	require.Equal(t, 20*time.Minute, wait)
	require.Equal(t, throttleLayerSourceAccount, layer)
}

func TestRecordLayerFailure_WindowsAndLocks(t *testing.T) {
	t0 := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	var st throttleState

	for i := range 4 {
		var locked bool
		st, locked = recordLayerFailure(st, t0.Add(time.Duration(i)*time.Minute), throttleSrcAcctWindow, throttleSrcAcctNormalLimit, throttleSrcAcctLock)
		require.False(t, locked)
		require.Nil(t, st.lockedUntil)
	}
	var locked bool
	st, locked = recordLayerFailure(st, t0.Add(5*time.Minute), throttleSrcAcctWindow, throttleSrcAcctNormalLimit, throttleSrcAcctLock)
	require.True(t, locked)
	require.NotNil(t, st.lockedUntil)
	require.Equal(t, t0.Add(20*time.Minute), *st.lockedUntil)

	// 鎖定過期後再失敗一次，應重置視窗與計數。
	st, locked = recordLayerFailure(st, t0.Add(20*time.Minute), throttleSrcAcctWindow, throttleSrcAcctNormalLimit, throttleSrcAcctLock)
	require.False(t, locked)
	require.EqualValues(t, 1, st.failures)
	require.Nil(t, st.lockedUntil)
	require.Equal(t, t0.Add(20*time.Minute), st.windowStartedAt)

	// 超過視窗但未達上限時，同樣重置計數。
	st, locked = recordLayerFailure(st, t0.Add(36*time.Minute), throttleSrcAcctWindow, throttleSrcAcctNormalLimit, throttleSrcAcctLock)
	require.False(t, locked)
	require.EqualValues(t, 1, st.failures)
}

func TestRecordGlobalFailure_EntersAndKeepsAlert(t *testing.T) {
	t0 := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	var st throttleState

	for range throttleGlobalThreshold {
		var entered bool
		st, entered = recordGlobalFailure(st, t0)
		require.False(t, entered)
		require.False(t, isGlobalAlertActive(&st, t0))
	}

	var entered bool
	st, entered = recordGlobalFailure(st, t0.Add(time.Minute))
	require.True(t, entered)
	require.True(t, isGlobalAlertActive(&st, t0.Add(time.Minute)))
	require.Equal(t, t0.Add(31*time.Minute), *st.lockedUntil)

	// 同一警戒期間再失敗不重複回傳 enteredAlert，過 5 分鐘視窗重置計數時仍維持有效警戒。
	st, entered = recordGlobalFailure(st, t0.Add(2*time.Minute))
	require.False(t, entered)
	st, entered = recordGlobalFailure(st, t0.Add(10*time.Minute))
	require.False(t, entered)
	require.EqualValues(t, 1, st.failures)
	require.True(t, isGlobalAlertActive(&st, t0.Add(10*time.Minute)))

	// 警戒期滿後解除（第 102 次於 t0+2m 把警戒延展到 t0+32m）。
	require.True(t, isGlobalAlertActive(&st, t0.Add(31*time.Minute)))
	require.False(t, isGlobalAlertActive(&st, t0.Add(32*time.Minute)))
}
