//go:build integration

// 用途：ratelimit 的整合測試（需要真的 Redis，執行 `make test-integration`）：驗證 Lua 腳本
// 與記憶體版本的結果一致、多個請求同時進來不會超發額度、key 會自動過期，
// 以及 Redis 被清空後只是額度重算、不會出錯。

package ratelimit_test

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/ratelimit"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

// subject 回傳這個測試專用的對象，避免和共用 Redis 裡其他測試的 key 衝突。
func subject() string { return "test:" + uuid.Must(uuid.NewV7()).String() }

func TestRedis_MatchesMemoryImplementation(t *testing.T) {
	rdb := testkit.NewRedis(t)
	clk := testkit.NewClock()
	var c counters
	viaRedis := ratelimit.New(rdb, clk, quiet, c.hooks())
	inMemory := ratelimit.New(nil, clk, quiet, ratelimit.Hooks{})
	sub := subject()

	// 同一串請求與時間推進，兩邊每一步的結果都要相同。
	steps := []time.Duration{0, 0, 10 * time.Second, 3 * time.Second, 7 * time.Second, time.Hour}
	for _, class := range []ratelimit.Class{ratelimit.Query, ratelimit.Login, ratelimit.GuestCreate} {
		for _, adv := range steps {
			clk.Advance(adv)
			for range 25 {
				got, err := viaRedis.Allow(t.Context(), class, sub)
				require.NoError(t, err)
				want, err := inMemory.Allow(t.Context(), class, sub)
				require.NoError(t, err)
				require.Equal(t, want, got, "class %s at %s", class, clk.Now())
			}
		}
	}
	require.Zero(t, c.fallback, "Redis was available, nothing should fall back")
}

func TestRedis_ConcurrentRequestsNeverExceedQuota(t *testing.T) {
	rdb := testkit.NewRedis(t)
	clk := testkit.NewClock()
	// 兩個 Limiter 模擬兩個 api 實例共用同一個 Redis。
	a := ratelimit.New(rdb, clk, quiet, ratelimit.Hooks{})
	b := ratelimit.New(rdb, clk, quiet, ratelimit.Hooks{})
	sub := subject()

	var allowed atomic.Int32
	errs := testkit.RunConcurrently(60, func(i int) error {
		l := a
		if i%2 == 1 {
			l = b
		}
		d, err := l.Allow(t.Context(), ratelimit.Write, sub)
		if d.Allowed {
			allowed.Add(1)
		}
		return err
	})

	for _, err := range errs {
		require.NoError(t, err)
	}
	require.EqualValues(t, 20, allowed.Load())
}

func TestRedis_KeysExpireWhenQuotaIsFull(t *testing.T) {
	rdb := testkit.NewRedis(t)
	l := ratelimit.New(rdb, testkit.NewClock(), quiet, ratelimit.Hooks{})
	sub := subject()

	_, err := l.Allow(t.Context(), ratelimit.Login, sub)
	require.NoError(t, err)

	// 用了 1 次、每 12 秒回補一次：12 秒後額度就滿了，key 也跟著過期。
	ttl, err := rdb.PTTL(t.Context(), "rl:{login:"+sub+"}:0").Result()
	require.NoError(t, err)
	require.Equal(t, 12*time.Second, ttl.Round(time.Second))
}

func TestRedis_FlushOnlyResetsQuota(t *testing.T) {
	rdb := testkit.NewRedis(t)
	l := ratelimit.New(rdb, testkit.NewClock(), quiet, ratelimit.Hooks{})
	sub := subject()

	allowed, _ := allowN(t, l, ratelimit.Login, sub, 6)
	require.Equal(t, 5, allowed)

	// 模擬 Redis 重啟清空（只刪這個測試的 key，不影響其他測試）。
	require.NoError(t, rdb.Del(t.Context(), "rl:{login:"+sub+"}:0").Err())

	allowed, _ = allowN(t, l, ratelimit.Login, sub, 6)
	require.Equal(t, 5, allowed)
}

func TestRedis_RefundMatchesMemoryImplementation(t *testing.T) {
	rdb := testkit.NewRedis(t)
	clk := testkit.NewClock()
	var c counters
	viaRedis := ratelimit.New(rdb, clk, quiet, c.hooks())
	inMemory := ratelimit.New(nil, clk, quiet, ratelimit.Hooks{})
	sub := subject()

	// 先用掉 4 次，退還 1 次、再退還超過消耗的次數，兩邊每一步結果都要相同，且額度上限仍是 5 次。
	for range 4 {
		got, err := viaRedis.Allow(t.Context(), ratelimit.PartyPassword, sub)
		require.NoError(t, err)
		want, err := inMemory.Allow(t.Context(), ratelimit.PartyPassword, sub)
		require.NoError(t, err)
		require.Equal(t, want, got)
	}
	for range 6 {
		require.NoError(t, viaRedis.Refund(t.Context(), ratelimit.PartyPassword, sub))
		require.NoError(t, inMemory.Refund(t.Context(), ratelimit.PartyPassword, sub))
	}
	allowed := 0
	for range 7 {
		got, err := viaRedis.Allow(t.Context(), ratelimit.PartyPassword, sub)
		require.NoError(t, err)
		want, err := inMemory.Allow(t.Context(), ratelimit.PartyPassword, sub)
		require.NoError(t, err)
		require.Equal(t, want, got)
		if got.Allowed {
			allowed++
		}
	}
	require.Equal(t, 5, allowed)
	require.Zero(t, c.fallback)
}
