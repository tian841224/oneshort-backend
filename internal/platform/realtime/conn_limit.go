// 用途：WebSocket 同時連線數上限控制（每帳號上限與匿名同 IP 上限）。
// 優先使用 Redis ZSET 搭配連線租約跨實例計數（避免實例異常終止導致計數永久洩漏）；
// Redis 不可用時退回有界容量的單機記憶體計數器。

package realtime

import (
	"context"
	"hash/fnv"
	"log/slog"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/tian841224/oneshort-backend/internal/platform/clock"
)

const (
	connLimitFallbackCooldown = 5 * time.Second
	connLimitMaxLocalBuckets  = 10_000
	connLimitRedisTimeout     = 500 * time.Millisecond
)

// acquireConnScript 補登記本機存活租約、檢查上限，並取得或延長指定連線的租約。
// KEYS[1] = 連線計數 ZSET key
// ARGV[1] = 目前時間（毫秒）
// ARGV[2] = 到期時間（毫秒）
// ARGV[3] = 允許上限
// ARGV[4] = 連線 ID
// ARGV[5] = key TTL（毫秒）
// ARGV[6...] = 本機仍存活的連線 ID
var acquireConnScript = redis.NewScript(`
local key = KEYS[1]
local now = tonumber(ARGV[1])
local exp = tonumber(ARGV[2])
local limit = tonumber(ARGV[3])
local member = ARGV[4]
local ttl = tonumber(ARGV[5])

redis.call('ZREMRANGEBYSCORE', key, '-inf', now)
local count = redis.call('ZCARD', key)
for i = 6, #ARGV do
	if ARGV[i] ~= member and count < limit then
		if not redis.call('ZSCORE', key, ARGV[i]) then
			redis.call('ZADD', key, exp, ARGV[i])
			count = count + 1
		end
	end
end
redis.call('PEXPIRE', key, ttl)
if redis.call('ZSCORE', key, member) then
	if count > limit then
		redis.call('ZREM', key, member)
		return 0
	end
elseif count >= limit then
	return 0
end
redis.call('ZADD', key, exp, member)
redis.call('PEXPIRE', key, ttl)
return 1
`)

type connLimiter struct {
	rdb      *redis.Client
	clock    clock.Clock
	logger   *slog.Logger
	leaseTTL time.Duration
	prefix   string
	ops      [64]sync.Mutex

	mu            sync.Mutex
	fallbackUntil time.Time
	inFallback    bool
	buckets       map[string]map[string]struct{}
}

func newConnLimiter(rdb *redis.Client, clk clock.Clock, logger *slog.Logger, leaseTTL time.Duration, prefix string) *connLimiter {
	if prefix == "" {
		prefix = "ws:conn:"
	}
	return &connLimiter{
		rdb:      rdb,
		clock:    clk,
		logger:   logger,
		leaseTTL: leaseTTL,
		prefix:   prefix,
		buckets:  make(map[string]map[string]struct{}),
	}
}

// Acquire 取得或延長同一連線的租約；超過上限回傳 false，Redis 不可用時依單機存活連線判斷。
func (l *connLimiter) Acquire(ctx context.Context, bucketKey, connID string, limit int) bool {
	if limit <= 0 {
		return false
	}
	op := l.operationLock(bucketKey)
	op.Lock()
	defer op.Unlock()
	l.mu.Lock()
	if l.buckets[bucketKey] == nil {
		if len(l.buckets) >= connLimitMaxLocalBuckets {
			l.mu.Unlock()
			return false
		}
		l.buckets[bucketKey] = make(map[string]struct{})
	}
	l.mu.Unlock()
	now := l.clock.Now()
	if l.rdb != nil && !l.isInCooldown(now) {
		args := []any{now.UnixMilli(), now.Add(l.leaseTTL).UnixMilli(), limit, connID, (l.leaseTTL + 30*time.Second).Milliseconds()}
		l.mu.Lock()
		for id := range l.buckets[bucketKey] {
			args = append(args, id)
		}
		l.mu.Unlock()
		rctx, cancel := context.WithTimeout(ctx, connLimitRedisTimeout)
		res, err := acquireConnScript.Run(rctx, l.rdb, []string{l.prefix + bucketKey}, args...).Int()
		cancel()
		if err == nil {
			l.markRecovered(ctx)
			if res == 1 {
				// 同時登記在單機表，確保若之後切換成記憶體退回時仍記得既有連線。
				l.localAdd(bucketKey, connID)
				return true
			}
			l.localRemove(bucketKey, connID)
			return false
		}
		l.markFallback(ctx, now, err)
	}
	return l.localAcquire(bucketKey, connID, limit)
}

// Release 釋放連線名額。
func (l *connLimiter) Release(ctx context.Context, bucketKey, connID string) {
	op := l.operationLock(bucketKey)
	op.Lock()
	defer op.Unlock()
	l.localRemove(bucketKey, connID)
	if l.rdb == nil {
		return
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), connLimitRedisTimeout)
	_ = l.rdb.ZRem(rctx, l.prefix+bucketKey, connID).Err()
	cancel()
}

// operationLock 讓同一 bucket 的租約操作依序完成，避免已釋放連線被較早的快照補登記。
func (l *connLimiter) operationLock(bucketKey string) *sync.Mutex {
	h := fnv.New32a()
	_, _ = h.Write([]byte(bucketKey))
	return &l.ops[h.Sum32()%uint32(len(l.ops))]
}

func (l *connLimiter) isInCooldown(now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return now.Before(l.fallbackUntil)
}

func (l *connLimiter) markFallback(ctx context.Context, now time.Time, err error) {
	l.mu.Lock()
	was := l.inFallback
	l.inFallback = true
	l.fallbackUntil = now.Add(connLimitFallbackCooldown)
	l.mu.Unlock()
	if !was {
		l.logger.WarnContext(ctx, "WebSocket 連線計數改用單機記憶體退回模式", slog.Any("error", err))
	}
}

func (l *connLimiter) markRecovered(ctx context.Context) {
	l.mu.Lock()
	was := l.inFallback
	l.inFallback = false
	l.mu.Unlock()
	if was {
		l.logger.InfoContext(ctx, "WebSocket 連線計數已恢復使用 Redis")
	}
}

func (l *connLimiter) localAcquire(bucketKey, connID string, limit int) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	b := l.buckets[bucketKey]
	if _, exists := b[connID]; exists {
		return true
	}
	if len(b) >= limit {
		return false
	}
	b[connID] = struct{}{}
	return true
}

func (l *connLimiter) localAdd(bucketKey, connID string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.buckets[bucketKey] == nil {
		l.buckets[bucketKey] = make(map[string]struct{})
	}
	l.buckets[bucketKey][connID] = struct{}{}
}

func (l *connLimiter) localRemove(bucketKey, connID string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	b := l.buckets[bucketKey]
	delete(b, connID)
	if len(b) == 0 {
		delete(l.buckets, bucketKey)
	}
}
