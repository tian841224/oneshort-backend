// Package ratelimit 是請求限流（docs/framework/07 §6）：GCRA 演算法，平常在 Redis 上計算
// 讓所有實例共用額度；Redis 出錯時退回單機記憶體計算並記指標，服務不會因為 Redis 掛掉而停擺。
//
// 用途：本檔案提供 Limiter.Allow，給 HTTP 中介層（之後還有 WebSocket gateway）判斷要不要放行。
// 限流只是保護系統的機制，不保護業務不變量；需要耐 Redis 清空的節流（PIN）存在 PostgreSQL。
package ratelimit

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/tian841224/oneshort-backend/internal/platform/clock"
)

// redisRetryAfter 是 Redis 出錯後，直接用記憶體計算多久才再試 Redis。
// 避免 Redis 掛掉時每個請求都要等連線逾時。
const redisRetryAfter = 5 * time.Second

// redisCallTimeout 是一次限流判斷等 Redis 的上限。
const redisCallTimeout = 300 * time.Millisecond

// Hooks 是限流事件的回呼（由組裝層接到監控指標），欄位可以是 nil。
type Hooks struct {
	OnReject   func(class Class) // 請求被擋下
	OnFallback func()            // 這次判斷改用記憶體計算
}

// Decision 是一次限流判斷的結果。
type Decision struct {
	Allowed    bool
	RetryAfter time.Duration // 被擋時要等多久才會有額度
}

// Limiter 判斷請求是否超過限流。可以被多個 goroutine 同時使用。
type Limiter struct {
	redis  redis.Scripter // nil 時只用記憶體（測試用）
	mem    *memory
	clock  clock.Clock
	logger *slog.Logger
	hooks  Hooks

	mu            sync.Mutex
	fallbackUntil time.Time // 在這之前不試 Redis
	degraded      bool      // 目前是否在用記憶體計算（只用來決定要不要寫 log）
}

// New 建立 Limiter。client 為 nil 時只用單機記憶體計算（只給測試使用）。
func New(client redis.Scripter, clk clock.Clock, logger *slog.Logger, hooks Hooks) *Limiter {
	return &Limiter{redis: client, mem: newMemory(), clock: clk, logger: logger, hooks: hooks}
}

// Allow 對 subject（帳號 ID 或來源 IP 的 key）在 class 消耗一次額度。
// 只有 class 不在類別表時回傳錯誤；Redis 的錯誤會改用記憶體計算，不會回傳。
func (l *Limiter) Allow(ctx context.Context, class Class, subject string) (Decision, error) {
	sp, ok := classes[class]
	if !ok {
		return Decision{}, fmt.Errorf("ratelimit: unknown class %q", class)
	}
	keys := make([]string, len(sp.rules))
	for i := range sp.rules {
		// 大括號是 Redis Cluster 的 hash tag，讓同一個類別與對象的 key 落在同一個 slot。
		keys[i] = "rl:{" + string(class) + ":" + subject + "}:" + strconv.Itoa(i)
	}
	now := l.clock.Now()
	wait := l.decide(ctx, now, keys, sp.rules)
	if wait > 0 {
		if l.hooks.OnReject != nil {
			l.hooks.OnReject(class)
		}
		return Decision{Allowed: false, RetryAfter: wait}, nil
	}
	return Decision{Allowed: true}, nil
}

// decide 優先用 Redis 判斷，失敗或還在冷卻時間內就用記憶體判斷。
func (l *Limiter) decide(ctx context.Context, now time.Time, keys []string, rules []Rule) time.Duration {
	ms := now.UnixMilli()
	if l.redis != nil && l.shouldTryRedis(now) {
		rctx, cancel := context.WithTimeout(ctx, redisCallTimeout)
		wait, err := redisAllow(rctx, l.redis, ms, keys, rules)
		cancel()
		if err == nil {
			l.recovered(ctx)
			return wait
		}
		if ctx.Err() != nil {
			// 請求本身已取消，不是 Redis 的問題；照樣用記憶體判斷，但不進入退化狀態。
			return l.memAllow(ms, keys, rules)
		}
		l.degrade(ctx, now, err)
	}
	return l.memAllow(ms, keys, rules)
}

// memAllow 用記憶體判斷；有設定 Redis 時記一次退回指標。
func (l *Limiter) memAllow(ms int64, keys []string, rules []Rule) time.Duration {
	if l.redis != nil && l.hooks.OnFallback != nil {
		l.hooks.OnFallback()
	}
	return l.mem.allow(ms, keys, rules)
}

// shouldTryRedis 回報現在是否已過冷卻時間。
func (l *Limiter) shouldTryRedis(now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return !now.Before(l.fallbackUntil)
}

// degrade 記下 Redis 出錯，之後 redisRetryAfter 內都用記憶體計算；第一次出錯時寫 warn log。
func (l *Limiter) degrade(ctx context.Context, now time.Time, err error) {
	l.mu.Lock()
	l.fallbackUntil = now.Add(redisRetryAfter)
	first := !l.degraded
	l.degraded = true
	l.mu.Unlock()
	if first && l.logger != nil {
		l.logger.WarnContext(ctx, "Redis 無法使用，限流改用單機記憶體計算", slog.Any("error", err))
	}
}

// recovered 在 Redis 恢復時寫 info log。
func (l *Limiter) recovered(ctx context.Context) {
	l.mu.Lock()
	was := l.degraded
	l.degraded = false
	l.mu.Unlock()
	if was && l.logger != nil {
		l.logger.InfoContext(ctx, "Redis 已恢復，限流改回 Redis 計算")
	}
}
