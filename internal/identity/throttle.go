// 用途：PostgreSQL 持久化的三層 PIN 錯誤節流（來源 × 帳號、來源、全站警戒）。
// 只擋可疑來源、不鎖本人，確保 Redis 清空時也不會重置暴力破解計數。

package identity

import (
	"context"
	"fmt"
	"net/netip"
	"time"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/identity/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
)

const (
	// 來源 × 帳號層：15 分鐘內失敗 5 次鎖定 15 分鐘（全站警戒時門檻減半為 2 次）。
	throttleSrcAcctWindow      = 15 * time.Minute
	throttleSrcAcctNormalLimit = int32(5)
	throttleSrcAcctAlertLimit  = int32(2)
	throttleSrcAcctLock        = 15 * time.Minute

	// 來源層：1 小時內失敗 20 次鎖定 1 小時（全站警戒時門檻減半為 10 次）。
	throttleSrcWindow      = time.Hour
	throttleSrcNormalLimit = int32(20)
	throttleSrcAlertLimit  = int32(10)
	throttleSrcLock        = time.Hour

	// 全站警戒：5 分鐘內失敗超過 100 次，進入警戒 30 分鐘。
	throttleGlobalWindow        = 5 * time.Minute
	throttleGlobalThreshold     = int32(100)
	throttleGlobalAlertDuration = 30 * time.Minute

	throttleGlobalKey = "global"

	// 監控指標標籤值。
	throttleLayerSource        = "source"
	throttleLayerSourceAccount = "source_account"
)

type throttleState struct {
	failures        int32
	windowStartedAt time.Time
	lockedUntil     *time.Time
}

// throttleIPKey 把來源 IP 轉成節流鍵：IPv4 直接使用，IPv6 取 /64 前綴，無效時回傳 "unknown"。
func throttleIPKey(addr netip.Addr) string {
	if !addr.IsValid() {
		return "unknown"
	}
	addr = addr.Unmap()
	if addr.Is4() {
		return addr.String()
	}
	p, err := addr.Prefix(64)
	if err != nil {
		return addr.String()
	}
	return p.String()
}

func sourceThrottleKey(ipKey string) string { return "src:" + ipKey }

func sourceAccountThrottleKey(ipKey string, accountID uuid.UUID) string {
	return "src_acct:" + ipKey + ":" + accountID.String()
}

// checkThrottleLock 檢查來源與來源×帳號兩層是否仍在鎖定中；若兩層都鎖定，回傳較長的剩餘時間。
func checkThrottleLock(src, srcAcct *throttleState, now time.Time) (retryAfter time.Duration, layer string, locked bool) {
	if src != nil && src.lockedUntil != nil && src.lockedUntil.After(now) {
		retryAfter = src.lockedUntil.Sub(now)
		layer = throttleLayerSource
		locked = true
	}
	if srcAcct != nil && srcAcct.lockedUntil != nil && srcAcct.lockedUntil.After(now) {
		wait := srcAcct.lockedUntil.Sub(now)
		if !locked || wait > retryAfter {
			retryAfter = wait
			layer = throttleLayerSourceAccount
			locked = true
		}
	}
	return retryAfter, layer, locked
}

// isGlobalAlertActive 回報全站是否處於警戒狀態。
func isGlobalAlertActive(g *throttleState, now time.Time) bool {
	return g != nil && g.lockedUntil != nil && g.lockedUntil.After(now)
}

// recordLayerFailure 推進單一來源層（來源或來源×帳號）的失敗計數，達門檻時設定鎖定到期時間。
func recordLayerFailure(cur throttleState, now time.Time, window time.Duration, limit int32, lockDuration time.Duration) (throttleState, bool) {
	if cur.lockedUntil != nil && cur.lockedUntil.After(now) {
		return cur, true
	}
	if cur.failures == 0 || (cur.lockedUntil != nil && !cur.lockedUntil.After(now)) || !now.Before(cur.windowStartedAt.Add(window)) {
		cur.failures = 0
		cur.windowStartedAt = now
		cur.lockedUntil = nil
	}
	cur.failures++
	if cur.failures >= limit {
		until := now.Add(lockDuration)
		cur.lockedUntil = &until
		return cur, true
	}
	return cur, false
}

// recordGlobalFailure 推進全站 PIN 失敗計數，5 分鐘內超過門檻時進入 30 分鐘警戒。
func recordGlobalFailure(cur throttleState, now time.Time) (next throttleState, enteredAlert bool) {
	wasAlert := cur.lockedUntil != nil && cur.lockedUntil.After(now)
	var activeUntil *time.Time
	if wasAlert {
		t := *cur.lockedUntil
		activeUntil = &t
	}
	if cur.failures == 0 || !now.Before(cur.windowStartedAt.Add(throttleGlobalWindow)) {
		cur.failures = 0
		cur.windowStartedAt = now
	}
	cur.failures++
	cur.lockedUntil = activeUntil
	if cur.failures > throttleGlobalThreshold {
		until := now.Add(throttleGlobalAlertDuration)
		cur.lockedUntil = &until
		enteredAlert = !wasAlert
	}
	return cur, enteredAlert
}

func lockPINThrottles(ctx context.Context, tx db.Tx, srcKey, srcAcctKey string, now time.Time) (retryAfter time.Duration, layer string, locked bool, err error) {
	rows, err := sqlcgen.New(tx).LockAuthThrottles(ctx, []string{srcKey, srcAcctKey})
	if err != nil {
		return 0, "", false, fmt.Errorf("identity.lockPINThrottles: %w", err)
	}
	var src, srcAcct *throttleState
	for _, r := range rows {
		st := throttleState{failures: r.Failures, windowStartedAt: r.WindowStartedAt, lockedUntil: r.LockedUntil}
		switch r.Key {
		case srcKey:
			src = &st
		case srcAcctKey:
			srcAcct = &st
		}
	}
	wait, l, ok := checkThrottleLock(src, srcAcct, now)
	return wait, l, ok, nil
}

// recordPINFailure 依固定鎖順序（src → src_acct → global）寫入三層失敗計數，
// 並在觸發鎖定時回傳剩餘鎖定時間與觸發層。
func recordPINFailure(ctx context.Context, tx db.Tx, srcKey, srcAcctKey string, now time.Time) (retryAfter time.Duration, lockedLayer string, enteredGlobalAlert bool, err error) {
	q := sqlcgen.New(tx)
	alert := false
	gRow, err := q.FindAuthThrottle(ctx, throttleGlobalKey)
	if err == nil {
		st := throttleState{failures: gRow.Failures, windowStartedAt: gRow.WindowStartedAt, lockedUntil: gRow.LockedUntil}
		alert = isGlobalAlertActive(&st, now)
	} else if !db.IsNoRows(err) {
		return 0, "", false, fmt.Errorf("identity.recordPINFailure read global: %w", err)
	}

	srcLimit, srcAcctLimit := throttleSrcNormalLimit, throttleSrcAcctNormalLimit
	if alert {
		srcLimit, srcAcctLimit = throttleSrcAlertLimit, throttleSrcAcctAlertLimit
	}

	srcNext, srcLocked, err := updateLayerThrottle(ctx, q, srcKey, now, throttleSrcWindow, srcLimit, throttleSrcLock)
	if err != nil {
		return 0, "", false, err
	}
	srcAcctNext, srcAcctLocked, err := updateLayerThrottle(ctx, q, srcAcctKey, now, throttleSrcAcctWindow, srcAcctLimit, throttleSrcAcctLock)
	if err != nil {
		return 0, "", false, err
	}

	if err := q.EnsureAuthThrottle(ctx, sqlcgen.EnsureAuthThrottleParams{Key: throttleGlobalKey, Now: now}); err != nil {
		return 0, "", false, fmt.Errorf("identity.recordPINFailure ensure global: %w", err)
	}
	curGlobal, err := q.GetAuthThrottleForUpdate(ctx, throttleGlobalKey)
	if err != nil {
		return 0, "", false, fmt.Errorf("identity.recordPINFailure lock global: %w", err)
	}
	nextGlobal, entered := recordGlobalFailure(throttleState{
		failures:        curGlobal.Failures,
		windowStartedAt: curGlobal.WindowStartedAt,
		lockedUntil:     curGlobal.LockedUntil,
	}, now)
	if err := q.UpdateAuthThrottle(ctx, sqlcgen.UpdateAuthThrottleParams{
		Key:             throttleGlobalKey,
		Failures:        nextGlobal.failures,
		WindowStartedAt: nextGlobal.windowStartedAt,
		LockedUntil:     nextGlobal.lockedUntil,
	}); err != nil {
		return 0, "", false, fmt.Errorf("identity.recordPINFailure update global: %w", err)
	}

	var srcPtr, srcAcctPtr *throttleState
	if srcLocked {
		srcPtr = &srcNext
	}
	if srcAcctLocked {
		srcAcctPtr = &srcAcctNext
	}
	wait, layer, _ := checkThrottleLock(srcPtr, srcAcctPtr, now)
	return wait, layer, entered, nil
}

func updateLayerThrottle(ctx context.Context, q *sqlcgen.Queries, key string, now time.Time, window time.Duration, limit int32, lockDuration time.Duration) (throttleState, bool, error) {
	if err := q.EnsureAuthThrottle(ctx, sqlcgen.EnsureAuthThrottleParams{Key: key, Now: now}); err != nil {
		return throttleState{}, false, fmt.Errorf("identity.updateLayerThrottle ensure: %w", err)
	}
	cur, err := q.GetAuthThrottleForUpdate(ctx, key)
	if err != nil {
		return throttleState{}, false, fmt.Errorf("identity.updateLayerThrottle lock: %w", err)
	}
	next, lockedNow := recordLayerFailure(throttleState{
		failures:        cur.Failures,
		windowStartedAt: cur.WindowStartedAt,
		lockedUntil:     cur.LockedUntil,
	}, now, window, limit, lockDuration)
	if err := q.UpdateAuthThrottle(ctx, sqlcgen.UpdateAuthThrottleParams{
		Key:             key,
		Failures:        next.failures,
		WindowStartedAt: next.windowStartedAt,
		LockedUntil:     next.lockedUntil,
	}); err != nil {
		return throttleState{}, false, fmt.Errorf("identity.updateLayerThrottle update: %w", err)
	}
	return next, lockedNow, nil
}
