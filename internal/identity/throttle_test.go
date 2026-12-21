// 用途：PIN 三層節流純函式與單機記憶體模式的單元測試：鎖定檢查、預扣與退回、
// 視窗重置、門檻計算、全站警戒模式切換與過期清理。

package identity

import (
	"fmt"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/clock"
)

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

	fail := func(acct uuid.UUID) pinAttempt {
		att, _, _, allowed := th.reserve(ctx, ip, acct)
		require.True(t, allowed)
		th.recordFailure(ctx)
		return att
	}
	locked := func(acct uuid.UUID) bool {
		_, _, l := th.memCheck(sourceThrottleKey(ip), sourceAccountThrottleKey(ip, acct), clk.Now())
		return l
	}

	// 前 4 次失敗不鎖定，第 5 次鎖定來源×帳號 15 分鐘
	for range 4 {
		require.Empty(t, fail(acctA).layer)
	}
	att := fail(acctA)
	require.Equal(t, throttleLayerSourceAccount, att.layer)
	require.Equal(t, 15*time.Minute, att.retryAfter)

	require.True(t, locked(acctA))
	require.False(t, locked(acctB))
	_, wait, layer, allowed := th.reserve(ctx, ip, acctA)
	require.False(t, allowed)
	require.Equal(t, throttleLayerSourceAccount, layer)
	require.Equal(t, 15*time.Minute, wait)

	// 清除 acctA 的來源×帳號計數後，來源層失敗次數仍保留（5 + 14 + 1 = 20 次鎖定來源 1 小時）
	th.resetSourceAccount(ctx, ip, acctA)
	require.False(t, locked(acctA))

	for i := range 14 {
		acct := uuid.MustParse(fmt.Sprintf("01938a4e-0000-7000-8000-00000000000%d", i/4))
		require.Empty(t, fail(acct).layer)
	}
	// 第 20 次驗證通過時退回預扣：來源層解除鎖定，也不累積次數
	att, _, _, allowed = th.reserve(ctx, ip, acctB)
	require.True(t, allowed)
	require.True(t, locked(acctB))
	th.release(ctx, att)
	require.False(t, locked(acctB))

	att = fail(acctB)
	require.Equal(t, throttleLayerSource, att.layer)
	require.Equal(t, time.Hour, att.retryAfter)

	// 推進超過所有視窗與鎖定期限後，記憶體清理應刪掉過期項目
	clk.Advance(2 * time.Hour)
	require.False(t, locked(acctB))
	th.mu.Lock()
	remaining := len(th.mem)
	th.mu.Unlock()
	require.Zero(t, remaining)
}

func TestPINThrottleMemory_ReleaseRechecksConcurrentLocks(t *testing.T) {
	for _, tc := range []struct {
		name  string
		limit int
		alert bool
		layer string
	}{
		{"來源", 20, false, "source"},
		{"來源與帳號", 5, false, "source_account"},
		{"警戒來源", 10, true, "source"},
		{"警戒來源與帳號", 2, true, "source_account"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clk := &fakeClock{now: time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)}
			th := newPINThrottle(nil, clk, nil, "")
			ctx := t.Context()
			if tc.alert {
				for range 101 {
					th.recordFailure(ctx)
				}
			}
			acct := uuid.New()
			reserve := func() (pinAttempt, bool) {
				t.Helper()
				if tc.layer == "source" {
					acct = uuid.New()
				}
				att, _, _, allowed := th.reserve(ctx, "203.0.113.8", acct)
				return att, allowed
			}
			for range tc.limit - 2 {
				_, allowed := reserve()
				require.True(t, allowed)
				th.recordFailure(ctx)
			}
			first, allowed := reserve()
			require.True(t, allowed)
			last, allowed := reserve()
			require.True(t, allowed)
			require.Equal(t, tc.layer, last.layer)
			th.recordFailure(ctx)
			_, allowed = reserve()
			require.False(t, allowed)

			th.release(ctx, first)
			next, allowed := reserve()
			require.True(t, allowed, "較早的預扣退回後，應只剩一次額度")
			require.Equal(t, tc.layer, next.layer)
			th.recordFailure(ctx)
			_, allowed = reserve()
			require.False(t, allowed)
		})
	}
}

func TestPINThrottleMemory_ReleaseKeepsEarnedAlertLock(t *testing.T) {
	clk := &fakeClock{now: time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)}
	th := newPINThrottle(nil, clk, nil, "")
	ctx := t.Context()
	const ip = "203.0.113.9"
	for range 10 {
		_, _, _, allowed := th.reserve(ctx, ip, uuid.New())
		require.True(t, allowed)
		th.recordFailure(ctx)
	}
	for range 91 {
		th.recordFailure(ctx)
	}
	att, _, _, allowed := th.reserve(ctx, ip, uuid.New())
	require.True(t, allowed)
	th.release(ctx, att)
	clk.Advance(31 * time.Minute)
	_, wait, layer, allowed := th.reserve(ctx, ip, uuid.New())
	require.False(t, allowed, "警戒時已有 10 次失敗，警戒結束後仍應保留來源鎖")
	require.Equal(t, "source", layer)
	require.Equal(t, 29*time.Minute, wait)
}

func TestPINThrottleMemory_ReleaseIgnoresRolledOverWindow(t *testing.T) {
	clk := &fakeClock{now: time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)}
	th := newPINThrottle(nil, clk, slog.New(slog.NewTextHandler(io.Discard, nil)), "")
	ctx := t.Context()
	acct := uuid.Must(uuid.NewV7())
	ip := "203.0.113.8"
	old, _, _, allowed := th.reserve(ctx, ip, acct)
	require.True(t, allowed)

	// 兩層視窗都換新後記下一次新的失敗，舊視窗的預扣退回時不得扣掉它
	clk.Advance(throttleSrcWindow)
	_, _, _, allowed = th.reserve(ctx, ip, acct)
	require.True(t, allowed)
	th.release(ctx, old)

	th.mu.Lock()
	defer th.mu.Unlock()
	require.EqualValues(t, 1, th.memState(sourceThrottleKey(ip), clk.Now()).failures)
	require.EqualValues(t, 1, th.memState(sourceAccountThrottleKey(ip, acct), clk.Now()).failures)
}
