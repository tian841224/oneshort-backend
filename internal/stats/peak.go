// 用途：在連線租約異動時記住當日在線峰值，供跨日彙整判斷是否有活動及首次達到峰值的時間。

package stats

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"github.com/tian841224/oneshort-backend/internal/kernel/gamecalendar"
)

const dailyTTL = 72 * time.Hour

type dailyPeak struct {
	Online int32
	At     *time.Time
}

func (m *Module) dailyKey(dayStart time.Time) string {
	return m.presenceKey + ":daily:" + dayStart.In(gamecalendar.Location).Format(time.DateOnly)
}

// 查詢和異動都以最後處理過的時間為下限，避免時鐘較慢的實例重算到期租約。
const presenceLua = `
local leases, observed = KEYS[1], KEYS[2]
local now = math.max(tonumber(ARGV[1]), tonumber(redis.call('GET', observed) or 0))
local function countAt(at)
	return redis.call('ZCOUNT', leases, '(' .. at, '+inf')
end
`

var countPresenceScript = redis.NewScript(presenceLua + `return countAt(now)`)

// 若指令晚到且已跨日，先回傳目前時點，讓呼叫端依遊戲時區重新選鍵。
var updatePresenceScript = redis.NewScript(presenceLua + `
local daily, tomorrow = KEYS[3], KEYS[4]
local op, member = ARGV[2], ARGV[3]
local midnight = tonumber(ARGV[4])
if now >= midnight then return {-1, now} end

local lease, keyTTL, dailyTTL = tonumber(ARGV[5]), ARGV[6], ARGV[7]
redis.call('SET', observed, now, 'PX', keyTTL)
if op == 'upsert' then
	redis.call('ZADD', leases, now + lease, member)
	redis.call('PEXPIRE', leases, keyTTL)
elseif op == 'remove' then
	redis.call('ZREM', leases, member)
elseif op == 'prune' then
	redis.call('ZREMRANGEBYSCORE', leases, '-inf', now)
end

local function savePeak(key, count, at)
	local saved = redis.pcall('HSET', key, 'peak', count, 'peak_at_ms', at)
	if type(saved) == 'number' then redis.call('PEXPIRE', key, dailyTTL) end
end

local online = countAt(now)
local old = redis.pcall('HGET', daily, 'peak')
if online > 0 and (not old or (tonumber(old) and online > tonumber(old))) then
	savePeak(daily, online, now)
end

-- 午夜前可隨登記、續租與離線增減。過了午夜，這筆數字就是當天的初始峰值。
if now + lease > midnight then
	local carried = countAt(midnight)
	if carried > 0 then
		savePeak(tomorrow, carried, midnight)
	else
		redis.pcall('HDEL', tomorrow, 'peak', 'peak_at_ms')
	end
end
return {online, now}
`)

func (m *Module) updatePresence(ctx context.Context, op string, connID uuid.UUID) (int64, time.Time, error) {
	ctx, cancel := context.WithTimeout(ctx, redisOpTimeout)
	defer cancel()
	now := m.clock.Now()
	for {
		tomorrow := gamecalendar.DayStartOffset(now, 1)
		keys := []string{m.presenceKey, m.presenceKey + ":observed", m.dailyKey(now), m.dailyKey(tomorrow)}
		values, err := updatePresenceScript.Run(ctx, m.rdb, keys,
			now.UnixMilli(), op, connID.String(), tomorrow.UnixMilli(), m.presenceLeaseTTL.Milliseconds(),
			(m.presenceLeaseTTL + presenceKeyExtraTTL).Milliseconds(), dailyTTL.Milliseconds()).Int64Slice()
		if err != nil {
			return 0, time.Time{}, err
		}
		if len(values) != 2 {
			return 0, time.Time{}, errors.New("stats: 租約回應格式錯誤")
		}
		if values[1] > now.UnixMilli() {
			now = time.UnixMilli(values[1]).UTC()
		}
		if values[0] >= 0 {
			return values[0], now, nil
		}
		if err := ctx.Err(); err != nil {
			return 0, time.Time{}, err
		}
	}
}

// ObserveActivity 只標記當日曾有業務請求。依請求完成的分鐘限制重複寫入，
// 暫時失敗時下一秒即可重試，避免 Redis 中斷拖慢每筆請求。
func (m *Module) ObserveActivity(ctx context.Context) {
	now := m.clock.Now()
	until := now.Truncate(time.Minute).Add(time.Minute).Unix()
	for {
		next := m.activityUntil.Load()
		// 較早的請求若在換分鐘後才執行，保留原日期，不能倒退目前的節流時間。
		if next > until {
			break
		}
		if now.Unix() < next {
			return
		}
		if m.activityUntil.CompareAndSwap(next, until) {
			break
		}
	}
	if err := m.markActivity(context.WithoutCancel(ctx), now); err != nil {
		m.activityUntil.CompareAndSwap(until, now.Unix()+1)
		m.logger.WarnContext(ctx, "未能記錄當日業務活動")
	}
}

// 只有業務請求的日期也要留下零峰值，重複請求只保留同一個活動記號。
var markActivityScript = redis.NewScript(`
redis.call('HSET', KEYS[1], 'activity', '1')
return redis.call('PEXPIRE', KEYS[1], ARGV[1])
`)

func (m *Module) markActivity(ctx context.Context, now time.Time) error {
	if m.rdb == nil {
		return errors.New("stats: 未設定 Redis 用戶端")
	}
	ctx, cancel := context.WithTimeout(ctx, redisOpTimeout)
	defer cancel()
	return markActivityScript.Run(ctx, m.rdb, []string{m.dailyKey(gamecalendar.DayStart(now))}, dailyTTL.Milliseconds()).Err()
}

// readDaily 找不到活動時回傳 false。資料缺漏或讀取失敗須重試，避免寫入錯誤的零峰值。
func (m *Module) readDaily(ctx context.Context, dayStart time.Time) (dailyPeak, bool, error) {
	if m.rdb == nil {
		return dailyPeak{}, false, errors.New("stats: 未設定 Redis 用戶端")
	}
	ctx, cancel := context.WithTimeout(ctx, redisOpTimeout)
	defer cancel()
	fields, err := m.rdb.HGetAll(ctx, m.dailyKey(dayStart)).Result()
	if err != nil {
		return dailyPeak{}, false, fmt.Errorf("stats: 讀取每日活動失敗: %w", err)
	}
	if len(fields) == 0 {
		return dailyPeak{}, false, nil
	}
	if activity, ok := fields["activity"]; ok {
		if activity != "1" {
			return dailyPeak{}, false, errors.New("stats: 每日活動記號無效")
		}
		if len(fields) == 1 {
			return dailyPeak{}, true, nil
		}
	}

	online, err := strconv.ParseInt(fields["peak"], 10, 32)
	if err != nil || online <= 0 {
		return dailyPeak{}, false, errors.New("stats: 每日在線峰值無效")
	}
	ms, err := strconv.ParseInt(fields["peak_at_ms"], 10, 64)
	at := time.UnixMilli(ms).UTC()
	if err != nil || !gamecalendar.DayStart(at).Equal(dayStart) {
		return dailyPeak{}, false, errors.New("stats: 每日在線峰值時間無效")
	}
	return dailyPeak{Online: int32(online), At: &at}, true, nil
}
