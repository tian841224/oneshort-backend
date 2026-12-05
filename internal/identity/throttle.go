// 用途：以 Redis Lua 實作快速登入的三層 PIN 錯誤節流（來源 × 帳號、來源、全站警戒），
// 只擋可疑來源、不鎖本人；Redis 不可用時退回單機記憶體計算，讓登入流程不中斷。

package identity

import (
	"context"
	"log/slog"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"github.com/tian841224/oneshort-backend/internal/platform/clock"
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

	throttleGlobalKey     = "global"
	throttleDefaultPrefix = "pin_throttle:"

	throttleRedisTimeout     = 300 * time.Millisecond
	throttleRedisRetryAfter  = 5 * time.Second
	throttleMemSweepInterval = time.Minute

	// 監控指標標籤值。
	throttleLayerSource        = "source"
	throttleLayerSourceAccount = "source_account"
)

type throttleState struct {
	failures        int32
	windowStartedAt time.Time
	lockedUntil     *time.Time
}

type memThrottleEntry struct {
	state     throttleState
	expiresAt time.Time
}

// pinFailureScript 在 Redis 內以單一原子操作更新來源、來源×帳號與全站警戒三層計數。
//
//	KEYS[1]  來源層 key
//	KEYS[2]  來源×帳號層 key
//	KEYS[3]  全站警戒 key
//
// 回傳 {retry_ms, layer, entered_global_alert("0"|"1")}；所有時間皆由程式傳入，不用 Redis TIME。
var pinFailureScript = redis.NewScript(`
local function parse_state(raw)
  if not raw then
    return 0, 0, 0
  end
  local f, w, l = string.match(raw, '^(-?%d+):(-?%d+):(-?%d+)$')
  if not f then
    return 0, 0, 0
  end
  return tonumber(f), tonumber(w), tonumber(l)
end

local function save_state(key, failures, win_start, locked_until, now, window_ms)
  local exp = win_start + window_ms
  if locked_until > exp then
    exp = locked_until
  end
  local ttl = exp - now
  if ttl < 1000 then
    ttl = 1000
  end
  local val = string.format('%d:%d:%d', failures, win_start, locked_until)
  redis.call('SET', key, val, 'PX', string.format('%d', ttl))
end

local now = tonumber(ARGV[1])
local gf, gw, gl = parse_state(redis.call('GET', KEYS[3]))
local alert = (gl > now)

local src_limit = tonumber(ARGV[3])
local src_acct_limit = tonumber(ARGV[7])
if alert then
  src_limit = tonumber(ARGV[4])
  src_acct_limit = tonumber(ARGV[8])
end

local function update_layer(key, window_ms, limit, lock_ms)
  local f, w, l = parse_state(redis.call('GET', key))
  if l > now then
    return true, l - now
  end
  if f == 0 or (l > 0 and l <= now) or (now - w >= window_ms) then
    f = 0
    w = now
    l = 0
  end
  f = f + 1
  local locked_now = false
  local wait_ms = 0
  if f >= limit then
    l = now + lock_ms
    locked_now = true
    wait_ms = lock_ms
  end
  save_state(key, f, w, l, now, window_ms)
  return locked_now, wait_ms
end

local src_locked, src_wait = update_layer(KEYS[1], tonumber(ARGV[2]), src_limit, tonumber(ARGV[5]))
local sa_locked, sa_wait = update_layer(KEYS[2], tonumber(ARGV[6]), src_acct_limit, tonumber(ARGV[9]))

local was_alert = (gl > now)
local active_gl = 0
if was_alert then
  active_gl = gl
end
local global_win = tonumber(ARGV[10])
if gf == 0 or (now - gw >= global_win) then
  gf = 0
  gw = now
end
gf = gf + 1
local next_gl = active_gl
local entered_alert = 0
if gf > tonumber(ARGV[11]) then
  next_gl = now + tonumber(ARGV[12])
  if not was_alert then
    entered_alert = 1
  end
end
save_state(KEYS[3], gf, gw, next_gl, now, global_win)

local retry_ms = 0
local layer = ''
if src_locked then
  retry_ms = src_wait
  layer = 'source'
end
if sa_locked and (retry_ms == 0 or sa_wait > retry_ms) then
  retry_ms = sa_wait
  layer = 'source_account'
end
return { string.format('%d', retry_ms), layer, tostring(entered_alert) }
`)

// pinThrottle 管理三層 PIN 錯誤節流：優先用 Redis，出錯時退回單機記憶體計算。
type pinThrottle struct {
	redis  redis.Cmdable // nil 時只用單機記憶體（測試用）
	clock  clock.Clock
	logger *slog.Logger
	prefix string

	mu            sync.Mutex
	fallbackUntil time.Time
	degraded      bool
	mem           map[string]memThrottleEntry
	lastSweep     time.Time
}

func newPINThrottle(client redis.Cmdable, clk clock.Clock, logger *slog.Logger, prefix string) *pinThrottle {
	if prefix == "" {
		prefix = throttleDefaultPrefix
	}
	return &pinThrottle{
		redis:  client,
		clock:  clk,
		logger: logger,
		prefix: prefix,
		mem:    make(map[string]memThrottleEntry),
	}
}

func (t *pinThrottle) key(name string) string { return t.prefix + name }

// check 檢查來源與來源×帳號兩層目前是否已處於鎖定狀態。
func (t *pinThrottle) check(ctx context.Context, ipKey string, accountID uuid.UUID) (retryAfter time.Duration, layer string, locked bool) {
	now := t.clock.Now()
	srcKey := sourceThrottleKey(ipKey)
	srcAcctKey := sourceAccountThrottleKey(ipKey, accountID)

	if t.redis != nil && t.shouldTryRedis(now) {
		rctx, cancel := context.WithTimeout(ctx, throttleRedisTimeout)
		vals, err := t.redis.MGet(rctx, t.key(srcKey), t.key(srcAcctKey)).Result()
		cancel()
		if err == nil && len(vals) == 2 {
			t.recovered(ctx)
			src := parseRedisThrottleValue(vals[0])
			srcAcct := parseRedisThrottleValue(vals[1])
			return checkThrottleLock(src, srcAcct, now)
		}
		if err != nil && ctx.Err() == nil {
			t.degrade(ctx, now, err)
		}
	}
	return t.memCheck(srcKey, srcAcctKey, now)
}

// recordFailure 記錄一次 PIN 驗證失敗並更新三層節流狀態；觸發鎖定時回傳等待時間與觸發層。
func (t *pinThrottle) recordFailure(ctx context.Context, ipKey string, accountID uuid.UUID) (retryAfter time.Duration, layer string, enteredGlobalAlert bool) {
	now := t.clock.Now()
	srcKey := sourceThrottleKey(ipKey)
	srcAcctKey := sourceAccountThrottleKey(ipKey, accountID)

	if t.redis != nil && t.shouldTryRedis(now) {
		rctx, cancel := context.WithTimeout(ctx, throttleRedisTimeout)
		res, err := pinFailureScript.Run(rctx, t.redis,
			[]string{t.key(srcKey), t.key(srcAcctKey), t.key(throttleGlobalKey)},
			now.UnixMilli(),
			throttleSrcWindow.Milliseconds(), throttleSrcNormalLimit, throttleSrcAlertLimit, throttleSrcLock.Milliseconds(),
			throttleSrcAcctWindow.Milliseconds(), throttleSrcAcctNormalLimit, throttleSrcAcctAlertLimit, throttleSrcAcctLock.Milliseconds(),
			throttleGlobalWindow.Milliseconds(), throttleGlobalThreshold, throttleGlobalAlertDuration.Milliseconds(),
		).StringSlice()
		cancel()
		if err == nil && len(res) == 3 {
			if ms, perr := strconv.ParseInt(res[0], 10, 64); perr == nil {
				t.recovered(ctx)
				return time.Duration(ms) * time.Millisecond, res[1], res[2] == "1"
			}
		}
		if err != nil && ctx.Err() == nil {
			t.degrade(ctx, now, err)
		}
	}
	return t.memRecordFailure(srcKey, srcAcctKey, now)
}

// resetSourceAccount 在 PIN 驗證並登入成功時清除來源×帳號層計數；來源層與全站警戒不清除。
func (t *pinThrottle) resetSourceAccount(ctx context.Context, ipKey string, accountID uuid.UUID) {
	now := t.clock.Now()
	srcAcctKey := sourceAccountThrottleKey(ipKey, accountID)

	t.mu.Lock()
	delete(t.mem, srcAcctKey)
	t.mu.Unlock()

	if t.redis != nil && t.shouldTryRedis(now) {
		rctx, cancel := context.WithTimeout(ctx, throttleRedisTimeout)
		err := t.redis.Del(rctx, t.key(srcAcctKey)).Err()
		cancel()
		if err == nil {
			t.recovered(ctx)
			return
		}
		if ctx.Err() == nil {
			t.degrade(ctx, now, err)
		}
	}
}

func (t *pinThrottle) memCheck(srcKey, srcAcctKey string, now time.Time) (time.Duration, string, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.sweepLocked(now)

	var src, srcAcct *throttleState
	if e, ok := t.mem[srcKey]; ok && e.expiresAt.After(now) {
		st := e.state
		src = &st
	}
	if e, ok := t.mem[srcAcctKey]; ok && e.expiresAt.After(now) {
		st := e.state
		srcAcct = &st
	}
	return checkThrottleLock(src, srcAcct, now)
}

func (t *pinThrottle) memRecordFailure(srcKey, srcAcctKey string, now time.Time) (retryAfter time.Duration, layer string, enteredGlobalAlert bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.sweepLocked(now)

	var g throttleState
	if e, ok := t.mem[throttleGlobalKey]; ok && e.expiresAt.After(now) {
		g = e.state
	}
	alert := isGlobalAlertActive(&g, now)
	srcLimit, srcAcctLimit := throttleSrcNormalLimit, throttleSrcAcctNormalLimit
	if alert {
		srcLimit, srcAcctLimit = throttleSrcAlertLimit, throttleSrcAcctAlertLimit
	}

	var srcCur, srcAcctCur throttleState
	if e, ok := t.mem[srcKey]; ok && e.expiresAt.After(now) {
		srcCur = e.state
	}
	if e, ok := t.mem[srcAcctKey]; ok && e.expiresAt.After(now) {
		srcAcctCur = e.state
	}

	srcNext, srcLocked := recordLayerFailure(srcCur, now, throttleSrcWindow, srcLimit, throttleSrcLock)
	srcAcctNext, srcAcctLocked := recordLayerFailure(srcAcctCur, now, throttleSrcAcctWindow, srcAcctLimit, throttleSrcAcctLock)
	gNext, entered := recordGlobalFailure(g, now)

	t.mem[srcKey] = memThrottleEntry{state: srcNext, expiresAt: entryExpiry(srcNext, throttleSrcWindow)}
	t.mem[srcAcctKey] = memThrottleEntry{state: srcAcctNext, expiresAt: entryExpiry(srcAcctNext, throttleSrcAcctWindow)}
	t.mem[throttleGlobalKey] = memThrottleEntry{state: gNext, expiresAt: entryExpiry(gNext, throttleGlobalWindow)}

	var srcPtr, srcAcctPtr *throttleState
	if srcLocked {
		srcPtr = &srcNext
	}
	if srcAcctLocked {
		srcAcctPtr = &srcAcctNext
	}
	wait, l, _ := checkThrottleLock(srcPtr, srcAcctPtr, now)
	return wait, l, entered
}

func entryExpiry(st throttleState, window time.Duration) time.Time {
	exp := st.windowStartedAt.Add(window)
	if st.lockedUntil != nil && st.lockedUntil.After(exp) {
		exp = *st.lockedUntil
	}
	return exp
}

func (t *pinThrottle) sweepLocked(now time.Time) {
	if !t.lastSweep.IsZero() && now.Sub(t.lastSweep) < throttleMemSweepInterval {
		return
	}
	t.lastSweep = now
	for k, e := range t.mem {
		if !e.expiresAt.After(now) {
			delete(t.mem, k)
		}
	}
}

func (t *pinThrottle) shouldTryRedis(now time.Time) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return !now.Before(t.fallbackUntil)
}

func (t *pinThrottle) degrade(ctx context.Context, now time.Time, err error) {
	t.mu.Lock()
	t.fallbackUntil = now.Add(throttleRedisRetryAfter)
	first := !t.degraded
	t.degraded = true
	t.mu.Unlock()
	if first && t.logger != nil {
		t.logger.WarnContext(ctx, "Redis 無法使用，PIN 錯誤節流改用單機記憶體計算", slog.Any("error", err))
	}
}

func (t *pinThrottle) recovered(ctx context.Context) {
	t.mu.Lock()
	was := t.degraded
	t.degraded = false
	t.mu.Unlock()
	if was && t.logger != nil {
		t.logger.InfoContext(ctx, "Redis 已恢復，PIN 錯誤節流改回 Redis 計算")
	}
}

func parseRedisThrottleValue(v any) *throttleState {
	if v == nil {
		return nil
	}
	s, ok := v.(string)
	if !ok {
		return nil
	}
	st, ok := parseThrottleState(s)
	if !ok {
		return nil
	}
	return &st
}

func parseThrottleState(raw string) (throttleState, bool) {
	parts := strings.Split(raw, ":")
	if len(parts) != 3 {
		return throttleState{}, false
	}
	f, err := strconv.ParseInt(parts[0], 10, 32)
	if err != nil {
		return throttleState{}, false
	}
	w, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil {
		return throttleState{}, false
	}
	l, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil {
		return throttleState{}, false
	}
	st := throttleState{
		failures:        int32(f),
		windowStartedAt: time.UnixMilli(w).UTC(),
	}
	if l > 0 {
		lt := time.UnixMilli(l).UTC()
		st.lockedUntil = &lt
	}
	return st, true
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
