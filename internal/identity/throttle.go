// 用途：以 Redis Lua 實作快速登入的三層 PIN 錯誤節流（來源 × 帳號、來源、全站警戒），
// 只擋可疑來源、不鎖本人；驗證 PIN 前先預扣一次嘗試，讓並行請求無法超過門檻。Redis 不可用時退回單機記憶體計算，讓登入流程不中斷。

package identity

import (
	"context"
	"log/slog"
	"strconv"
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

// 以下三支 Lua 腳本各自原子地更新節流狀態；所有時間皆由程式傳入，不用 Redis TIME。
const throttleScriptHelpers = `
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
`

// pinReserveScript 檢查兩層來源鎖定，未鎖定時先把這次嘗試記入計數。
//
//	KEYS[1] 來源層、KEYS[2] 來源×帳號層、KEYS[3] 全站警戒
//
// 回傳 {allowed("0"|"1"), retry_ms, layer, src_locked("0"|"1"), src_acct_locked("0"|"1"),
// src_window_start_ms, src_acct_window_start_ms}。
// allowed=0 代表已在鎖定中、計數不變；allowed=1 且 layer 不為空代表本次若失敗即進入鎖定。
var pinReserveScript = redis.NewScript(throttleScriptHelpers + `
local function longest(src_wait, sa_wait)
  local retry_ms = 0
  local layer = ''
  if src_wait > 0 then
    retry_ms = src_wait
    layer = 'source'
  end
  if sa_wait > retry_ms then
    retry_ms = sa_wait
    layer = 'source_account'
  end
  return string.format('%d', retry_ms), layer
end

local sf, sw, sl = parse_state(redis.call('GET', KEYS[1]))
local af, aw, al = parse_state(redis.call('GET', KEYS[2]))
if sl > now or al > now then
  local retry_ms, layer = longest(sl - now, al - now)
  return { '0', retry_ms, layer, '0', '0', '0', '0' }
end

local _, _, gl = parse_state(redis.call('GET', KEYS[3]))
local src_limit = tonumber(ARGV[3])
local sa_limit = tonumber(ARGV[7])
if gl > now then
  src_limit = tonumber(ARGV[4])
  sa_limit = tonumber(ARGV[8])
end

local function reserve(key, f, w, l, window_ms, limit, lock_ms)
  if f == 0 or l > 0 or (now - w >= window_ms) then
    f = 0
    w = now
    l = 0
  end
  f = f + 1
  local wait_ms = 0
  if f >= limit then
    l = now + lock_ms
    wait_ms = lock_ms
  end
  save_state(key, f, w, l, now, window_ms)
  return wait_ms, w
end

local src_wait, src_win = reserve(KEYS[1], sf, sw, sl, tonumber(ARGV[2]), src_limit, tonumber(ARGV[5]))
local sa_wait, sa_win = reserve(KEYS[2], af, aw, al, tonumber(ARGV[6]), sa_limit, tonumber(ARGV[9]))
local retry_ms, layer = longest(src_wait, sa_wait)
return { '1', retry_ms, layer, src_wait > 0 and '1' or '0', sa_wait > 0 and '1' or '0',
  string.format('%d', src_win), string.format('%d', sa_win) }
`)

// pinReleaseScript 在 PIN 驗證通過後退回預扣的一次嘗試，並解除由該次預扣造成的鎖定；
// 計數視窗已換新時不退，避免扣掉新視窗的失敗次數。
//
//	KEYS[1] 來源層、KEYS[2] 來源×帳號層
var pinReleaseScript = redis.NewScript(throttleScriptHelpers + `
local function release(key, window_ms, locked_by_attempt, window_start)
  local f, w, l = parse_state(redis.call('GET', key))
  if f <= 0 or w ~= window_start then
    return
  end
  f = f - 1
  if locked_by_attempt then
    l = 0
  end
  if f == 0 and l <= now then
    redis.call('DEL', key)
    return
  end
  save_state(key, f, w, l, now, window_ms)
end

release(KEYS[1], tonumber(ARGV[2]), ARGV[3] == '1', tonumber(ARGV[4]))
release(KEYS[2], tonumber(ARGV[5]), ARGV[6] == '1', tonumber(ARGV[7]))
return 'OK'
`)

// pinGlobalScript 記錄一次實際的 PIN 失敗到全站計數，回傳是否新進入警戒（"0"|"1"）。
//
//	KEYS[1] 全站警戒
var pinGlobalScript = redis.NewScript(throttleScriptHelpers + `
local f, w, l = parse_state(redis.call('GET', KEYS[1]))
local window_ms = tonumber(ARGV[2])
local was_alert = (l > now)
if not was_alert then
  l = 0
end
if f == 0 or (now - w >= window_ms) then
  f = 0
  w = now
end
f = f + 1
local entered = '0'
if f > tonumber(ARGV[3]) then
  l = now + tonumber(ARGV[4])
  if not was_alert then
    entered = '1'
  end
end
save_state(KEYS[1], f, w, l, now, window_ms)
return entered
`)

// pinAttempt 是一次已預扣的 PIN 嘗試。驗證通過要呼叫 release，失敗要呼叫 recordFailure；
// 兩者都沒呼叫時，這次嘗試維持計入。
type pinAttempt struct {
	srcKey     string
	srcAcctKey string
	inRedis    bool // 預扣記在 Redis；否則記在單機記憶體

	srcLocked     bool // 這次預扣讓來源層進入鎖定
	srcAcctLocked bool // 這次預扣讓來源×帳號層進入鎖定

	// 預扣計入的視窗起點；退回時只扣同一個視窗。
	srcWindow     time.Time
	srcAcctWindow time.Time

	// 這次嘗試驗證失敗時要回給客戶端的鎖定；layer 為空代表尚未達門檻。
	retryAfter time.Duration
	layer      string
}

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

// reserve 在驗證 PIN 之前檢查鎖定並預扣一次嘗試；allowed 為 false 時 retryAfter 與 layer 說明鎖定來源。
// 記憶體內的鎖永遠優先生效，Redis 寫入失敗期間建立的鎖定不會因讀取恢復而失效。
func (t *pinThrottle) reserve(ctx context.Context, ipKey string, accountID uuid.UUID) (att pinAttempt, retryAfter time.Duration, layer string, allowed bool) {
	now := t.clock.Now()
	att = pinAttempt{srcKey: sourceThrottleKey(ipKey), srcAcctKey: sourceAccountThrottleKey(ipKey, accountID)}

	if wait, l, locked := t.memCheck(att.srcKey, att.srcAcctKey, now); locked {
		return att, wait, l, false
	}
	if t.redis != nil && t.shouldTryRedis(now) {
		// 客戶端中途斷線不能讓節流退回另一份計數
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), throttleRedisTimeout)
		res, err := pinReserveScript.Run(rctx, t.redis,
			[]string{t.key(att.srcKey), t.key(att.srcAcctKey), t.key(throttleGlobalKey)},
			now.UnixMilli(),
			throttleSrcWindow.Milliseconds(), throttleSrcNormalLimit, throttleSrcAlertLimit, throttleSrcLock.Milliseconds(),
			throttleSrcAcctWindow.Milliseconds(), throttleSrcAcctNormalLimit, throttleSrcAcctAlertLimit, throttleSrcAcctLock.Milliseconds(),
		).StringSlice()
		cancel()
		if err == nil && len(res) == 7 {
			ms, perr := strconv.ParseInt(res[1], 10, 64)
			srcWin, serr := strconv.ParseInt(res[5], 10, 64)
			acctWin, aerr := strconv.ParseInt(res[6], 10, 64)
			if perr == nil && serr == nil && aerr == nil {
				t.recovered(ctx)
				wait := time.Duration(ms) * time.Millisecond
				if res[0] != "1" {
					return att, wait, res[2], false
				}
				att.inRedis = true
				att.retryAfter, att.layer = wait, res[2]
				att.srcLocked, att.srcAcctLocked = res[3] == "1", res[4] == "1"
				att.srcWindow, att.srcAcctWindow = time.UnixMilli(srcWin).UTC(), time.UnixMilli(acctWin).UTC()
				return att, 0, "", true
			}
		}
		if err != nil {
			t.degrade(ctx, now, err)
		}
	}
	return t.memReserve(att, now)
}

// release 在 PIN 驗證通過後退回預扣的嘗試。
func (t *pinThrottle) release(ctx context.Context, att pinAttempt) {
	now := t.clock.Now()
	if !att.inRedis {
		t.memRelease(att, now)
		return
	}
	// 即使在重試冷卻期間也嘗試，避免恢復後留下多記的次數
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), throttleRedisTimeout)
	defer cancel()
	err := pinReleaseScript.Run(rctx, t.redis,
		[]string{t.key(att.srcKey), t.key(att.srcAcctKey)},
		now.UnixMilli(),
		throttleSrcWindow.Milliseconds(), luaBool(att.srcLocked), att.srcWindow.UnixMilli(),
		throttleSrcAcctWindow.Milliseconds(), luaBool(att.srcAcctLocked), att.srcAcctWindow.UnixMilli(),
	).Err()
	if err != nil {
		t.degrade(ctx, now, err)
	}
}

// recordFailure 把一次實際的 PIN 失敗計入全站警戒；來源兩層已在 reserve 時計入。
func (t *pinThrottle) recordFailure(ctx context.Context) (enteredGlobalAlert bool) {
	now := t.clock.Now()
	if t.redis != nil && t.shouldTryRedis(now) {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), throttleRedisTimeout)
		res, err := pinGlobalScript.Run(rctx, t.redis, []string{t.key(throttleGlobalKey)},
			now.UnixMilli(), throttleGlobalWindow.Milliseconds(), throttleGlobalThreshold, throttleGlobalAlertDuration.Milliseconds(),
		).Text()
		cancel()
		if err == nil {
			t.recovered(ctx)
			return res == "1"
		}
		t.degrade(ctx, now, err)
	}
	return t.memRecordGlobal(now)
}

// resetSourceAccount 在登入成功時清除來源×帳號層計數；來源層與全站警戒不清除。
func (t *pinThrottle) resetSourceAccount(ctx context.Context, ipKey string, accountID uuid.UUID) {
	now := t.clock.Now()
	srcAcctKey := sourceAccountThrottleKey(ipKey, accountID)

	t.mu.Lock()
	delete(t.mem, srcAcctKey)
	t.mu.Unlock()

	if t.redis == nil {
		return
	}
	// 即使在重試冷卻期間也嘗試，避免恢復後舊計數讓本人提早被鎖
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), throttleRedisTimeout)
	defer cancel()
	if err := t.redis.Del(rctx, t.key(srcAcctKey)).Err(); err != nil {
		t.degrade(ctx, now, err)
	}
}

func (t *pinThrottle) memCheck(srcKey, srcAcctKey string, now time.Time) (time.Duration, string, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.sweepLocked(now, false)

	src, srcAcct := t.memState(srcKey, now), t.memState(srcAcctKey, now)
	return checkThrottleLock(&src, &srcAcct, now)
}

// memState 回傳尚未過期的記憶體狀態，沒有時回傳零值。呼叫端須持有 t.mu。
func (t *pinThrottle) memState(key string, now time.Time) throttleState {
	if e, ok := t.mem[key]; ok && e.expiresAt.After(now) {
		return e.state
	}
	return throttleState{}
}

const throttleMemMaxEntries = 100_000

// memPut 寫回記憶體狀態，並在超過上限時先清過期項目、仍滿則淘汰舊項目（保留全站警戒 key）。呼叫端須持有 t.mu。
func (t *pinThrottle) memPut(key string, st throttleState, window time.Duration, now time.Time) {
	if _, exists := t.mem[key]; !exists && len(t.mem) >= throttleMemMaxEntries {
		t.sweepLocked(now, true)
		for k := range t.mem {
			if len(t.mem) < throttleMemMaxEntries {
				break
			}
			if k == throttleGlobalKey {
				continue
			}
			delete(t.mem, k)
		}
	}
	t.mem[key] = memThrottleEntry{state: st, expiresAt: entryExpiry(st, window)}
}

func (t *pinThrottle) memReserve(att pinAttempt, now time.Time) (pinAttempt, time.Duration, string, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.sweepLocked(now, false)

	src, srcAcct := t.memState(att.srcKey, now), t.memState(att.srcAcctKey, now)
	if wait, layer, locked := checkThrottleLock(&src, &srcAcct, now); locked {
		return att, wait, layer, false
	}
	g := t.memState(throttleGlobalKey, now)
	srcLimit, srcAcctLimit := throttleSrcNormalLimit, throttleSrcAcctNormalLimit
	if isGlobalAlertActive(&g, now) {
		srcLimit, srcAcctLimit = throttleSrcAlertLimit, throttleSrcAcctAlertLimit
	}

	srcNext, srcLocked := recordLayerFailure(src, now, throttleSrcWindow, srcLimit, throttleSrcLock)
	srcAcctNext, srcAcctLocked := recordLayerFailure(srcAcct, now, throttleSrcAcctWindow, srcAcctLimit, throttleSrcAcctLock)
	t.memPut(att.srcKey, srcNext, throttleSrcWindow, now)
	t.memPut(att.srcAcctKey, srcAcctNext, throttleSrcAcctWindow, now)

	att.srcLocked, att.srcAcctLocked = srcLocked, srcAcctLocked
	att.srcWindow, att.srcAcctWindow = srcNext.windowStartedAt, srcAcctNext.windowStartedAt
	att.retryAfter, att.layer, _ = checkThrottleLock(&srcNext, &srcAcctNext, now)
	return att, 0, "", true
}

func (t *pinThrottle) memRelease(att pinAttempt, now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	release := func(key string, window time.Duration, lockedByAttempt bool, windowStart time.Time) {
		st := t.memState(key, now)
		if st.failures <= 0 || !st.windowStartedAt.Equal(windowStart) {
			return
		}
		st = releaseLayerAttempt(st, lockedByAttempt)
		if st.failures == 0 && st.lockedUntil == nil {
			delete(t.mem, key)
			return
		}
		t.memPut(key, st, window, now)
	}
	release(att.srcKey, throttleSrcWindow, att.srcLocked, att.srcWindow)
	release(att.srcAcctKey, throttleSrcAcctWindow, att.srcAcctLocked, att.srcAcctWindow)
}

func (t *pinThrottle) memRecordGlobal(now time.Time) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.sweepLocked(now, false)
	next, entered := recordGlobalFailure(t.memState(throttleGlobalKey, now), now)
	t.memPut(throttleGlobalKey, next, throttleGlobalWindow, now)
	return entered
}

func entryExpiry(st throttleState, window time.Duration) time.Time {
	exp := st.windowStartedAt.Add(window)
	if st.lockedUntil != nil && st.lockedUntil.After(exp) {
		exp = *st.lockedUntil
	}
	return exp
}

func (t *pinThrottle) sweepLocked(now time.Time, force bool) {
	if !force && !t.lastSweep.IsZero() && now.Sub(t.lastSweep) < throttleMemSweepInterval {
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

func luaBool(b bool) string {
	if b {
		return "1"
	}
	return "0"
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

// releaseLayerAttempt 退回單一來源層的一次預扣；lockedByAttempt 表示鎖定是該次預扣造成的。
func releaseLayerAttempt(cur throttleState, lockedByAttempt bool) throttleState {
	cur.failures--
	if lockedByAttempt {
		cur.lockedUntil = nil
	}
	return cur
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
