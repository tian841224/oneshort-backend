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

func TestRedis_RefundUsesReservationStore(t *testing.T) {
	ctx, clk, rdb := t.Context(), testkit.NewClock(), testkit.NewRedis(t)
	var c counters
	l := ratelimit.New(rdb, clk, quiet, c.hooks())
	peer := ratelimit.New(rdb, clk, quiet, ratelimit.Hooks{})
	const class = ratelimit.GuildPassword
	// 只讓測試專用的 key 讀不到數字，觸發同一個限流器的單機降級。
	bad := subject()
	require.NoError(t, rdb.Set(ctx, "rl:{guild_password:"+bad+"}:0", "非數字", time.Minute).Err())
	fallback := func() {
		t.Helper()
		before := c.fallback
		_, err := l.Allow(ctx, class, bad)
		require.NoError(t, err)
		require.Equal(t, before+1, c.fallback)
	}
	remote, local := subject(), subject()
	redisCharge, err := l.Reserve(ctx, class, remote)
	require.NoError(t, err)
	require.True(t, redisCharge.Allowed)
	fallback()
	memoryCharge, err := l.Reserve(ctx, class, local)
	require.NoError(t, err)
	require.True(t, memoryCharge.Allowed)
	require.NoError(t, redisCharge.Refund(ctx))
	n, _ := allowN(t, peer, class, remote, 6)
	require.Equal(t, 5, n, "降級後仍須退回 Redis")

	// 恢復 Redis 後，單機預留的額度不能拿來退還另一個實例的用量。
	clk.Advance(6 * time.Second)
	d, err := peer.Allow(ctx, class, local)
	require.NoError(t, err)
	require.True(t, d.Allowed)
	require.NoError(t, memoryCharge.Refund(ctx))
	n, _ = allowN(t, peer, class, local, 6)
	require.Equal(t, 4, n)
	fallback()
	n, _ = allowN(t, l, class, local, 6)
	require.Equal(t, 5, n, "恢復後仍須退回原單機計數")
}

func TestRedis_RefundFailureKeepsLocalQuota(t *testing.T) {
	ctx, rdb := t.Context(), testkit.NewRedis(t)
	var c counters
	l := ratelimit.New(rdb, testkit.NewClock(), quiet, c.hooks())
	sub := subject()
	charge, err := l.Reserve(ctx, ratelimit.GuildPassword, sub)
	require.NoError(t, err)
	require.True(t, charge.Allowed)
	require.Zero(t, c.fallback)

	// 只關閉這個測試的連線，讓同一個對象在單機另有一次用量。
	require.NoError(t, rdb.Close())
	d, err := l.Allow(ctx, ratelimit.GuildPassword, sub)
	require.NoError(t, err)
	require.True(t, d.Allowed)
	require.Equal(t, 1, c.fallback)
	require.Error(t, charge.Refund(ctx))
	n, last := allowN(t, l, ratelimit.GuildPassword, sub, 5)
	require.Equal(t, 4, n)
	require.False(t, last.Allowed)
	require.Equal(t, 2*time.Minute, last.RetryAfter)
}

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
