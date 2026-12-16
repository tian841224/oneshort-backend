// 用途：以 Redis Lua 腳本執行 GCRA，讓所有實例共用同一份額度。
// 腳本在 Redis 內一次執行完，同一個 key 的並發請求不會互相覆蓋。

package ratelimit

import (
	"context"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"
)

// gcraScript 與 gcra.go 的 step 是同一套算法。
//
//	KEYS[i]  每條規則一個 key
//	ARGV[1]  現在時間（Unix 毫秒）
//	ARGV[2i]、ARGV[2i+1]  第 i 條規則的間隔（毫秒）與 burst
//
// 回傳要等待的毫秒數；0 代表放行（並已寫入所有 key）。所有規則都通過才寫入，
// 被擋的請求不消耗額度。數字用 %d 轉字串，避免 Lua 把大數字寫成科學記號。
var gcraScript = redis.NewScript(`
local now = tonumber(ARGV[1])
local new_tats = {}
local retry = 0
for i = 1, #KEYS do
  local interval = tonumber(ARGV[2 * i])
  local burst = tonumber(ARGV[2 * i + 1])
  local tat = now
  local stored = redis.call('GET', KEYS[i])
  if stored then
    tat = math.max(tonumber(stored), now)
  end
  local new_tat = tat + interval
  local allow_at = new_tat - burst * interval
  if now < allow_at then
    retry = math.max(retry, allow_at - now)
  end
  new_tats[i] = new_tat
end
if retry > 0 then
  return string.format('%d', retry)
end
for i = 1, #KEYS do
  redis.call('SET', KEYS[i], string.format('%d', new_tats[i]), 'PX', string.format('%d', new_tats[i] - now))
end
return '0'
`)

// refundScript 與 memory.refund 是同一套算法：KEYS 與 ARGV 的排列同 gcraScript，沒有紀錄的 key 不處理。
var refundScript = redis.NewScript(`
local now = tonumber(ARGV[1])
for i = 1, #KEYS do
  local interval = tonumber(ARGV[2 * i])
  local stored = redis.call('GET', KEYS[i])
  if stored then
    local back = tonumber(stored) - interval
    if back > now then
      redis.call('SET', KEYS[i], string.format('%d', back), 'PX', string.format('%d', back - now))
    else
      redis.call('DEL', KEYS[i])
    end
  end
end
return 0
`)

// redisRefund 在 Redis 上執行 refundScript。
func redisRefund(ctx context.Context, c redis.Scripter, now int64, keys []string, rules []Rule) error {
	ctx, cancel := context.WithTimeout(ctx, redisCallTimeout)
	defer cancel()
	args := make([]any, 0, 1+2*len(rules))
	args = append(args, now)
	for _, r := range rules {
		args = append(args, r.interval().Milliseconds(), r.Burst)
	}
	return refundScript.Run(ctx, c, keys, args...).Err()
}

// redisAllow 在 Redis 上執行 gcraScript。
func redisAllow(ctx context.Context, c redis.Scripter, now int64, keys []string, rules []Rule) (time.Duration, error) {
	args := make([]any, 0, 1+2*len(rules))
	args = append(args, now)
	for _, r := range rules {
		args = append(args, r.interval().Milliseconds(), r.Burst)
	}
	res, err := gcraScript.Run(ctx, c, keys, args...).Text()
	if err != nil {
		return 0, err
	}
	ms, err := strconv.ParseInt(res, 10, 64)
	if err != nil {
		return 0, err
	}
	return time.Duration(ms) * time.Millisecond, nil
}
