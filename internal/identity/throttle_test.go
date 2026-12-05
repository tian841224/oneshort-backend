// 用途：PIN 三層節流純函式與單機記憶體模式的單元測試：IPv6 /64 正規化、鎖定檢查、
// 視窗重置、門檻計算、全站警戒模式切換與過期清理。

package identity

import (
	"fmt"
	"io"
	"log/slog"
	"net/netip"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/clock"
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

type fakeClock struct{ now time.Time }

func (c *fakeClock) Now() time.Time          { return c.now }
func (c *fakeClock) Advance(d time.Duration) { c.now = c.now.Add(d) }

var _ clock.Clock = (*fakeClock)(nil)

func TestPINThrottleMemory_ThreeLayersResetAndSweep(t *testing.T) {
	clk := &fakeClock{now: time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)}
	th := newPINThrottle(nil, clk, slog.New(slog.NewTextHandler(io.Discard, nil)), "")
	ctx := t.Context()
	acctA := uuid.Must(uuid.NewV7())
	acctB := uuid.Must(uuid.NewV7())
	ip := "203.0.113.7"

	// 前 4 次失敗不鎖定，第 5 次鎖定來源×帳號 15 分鐘
	for range 4 {
		_, layer, _ := th.recordFailure(ctx, ip, acctA)
		require.Empty(t, layer)
	}
	wait, layer, _ := th.recordFailure(ctx, ip, acctA)
	require.Equal(t, throttleLayerSourceAccount, layer)
	require.Equal(t, 15*time.Minute, wait)

	_, _, locked := th.check(ctx, ip, acctA)
	require.True(t, locked)
	_, _, otherLocked := th.check(ctx, ip, acctB)
	require.False(t, otherLocked)

	// 清除 acctA 的來源×帳號計數後，來源層失敗次數仍保留（5 + 14 + 1 = 20 次鎖定來源 1 小時）
	th.resetSourceAccount(ctx, ip, acctA)
	_, _, locked = th.check(ctx, ip, acctA)
	require.False(t, locked)

	for i := range 14 {
		acct := uuid.MustParse(fmt.Sprintf("01938a4e-0000-7000-8000-00000000000%d", i/4))
		_, l, _ := th.recordFailure(ctx, ip, acct)
		require.Empty(t, l)
	}
	wait, layer, _ = th.recordFailure(ctx, ip, acctB)
	require.Equal(t, throttleLayerSource, layer)
	require.Equal(t, time.Hour, wait)

	// 推進超過所有視窗與鎖定期限後，記憶體清理應刪掉過期項目
	clk.Advance(2 * time.Hour)
	_, _, locked = th.check(ctx, ip, acctB)
	require.False(t, locked)
	th.mu.Lock()
	remaining := len(th.mem)
	th.mu.Unlock()
	require.Zero(t, remaining)
}
