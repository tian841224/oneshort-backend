// 用途：ratelimit 的單元測試（不需要 Redis）：驗證 GCRA 的額度與等待時間、多條規則的類別、
// 被擋的請求不消耗額度，以及 Redis 連不上時改用記憶體計算並記指標。

package ratelimit_test

import (
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/ratelimit"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

// quiet 是丟掉所有輸出的 logger。
var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

// counters 記錄 Hooks 被呼叫的次數。
type counters struct {
	rejected map[ratelimit.Class]int
	fallback int
}

func (c *counters) hooks() ratelimit.Hooks {
	c.rejected = map[ratelimit.Class]int{}
	return ratelimit.Hooks{
		OnReject:   func(class ratelimit.Class) { c.rejected[class]++ },
		OnFallback: func() { c.fallback++ },
	}
}

// allowN 連續呼叫 n 次 Allow，回傳放行的次數與最後一次的結果。
func allowN(t *testing.T, l *ratelimit.Limiter, class ratelimit.Class, subject string, n int) (int, ratelimit.Decision) {
	t.Helper()
	allowed := 0
	var last ratelimit.Decision
	for range n {
		d, err := l.Allow(t.Context(), class, subject)
		require.NoError(t, err)
		if d.Allowed {
			allowed++
		}
		last = d
	}
	return allowed, last
}

func TestAllow_QueryAllowsBurstThenRefillsAtRate(t *testing.T) {
	clk := testkit.NewClock()
	l := ratelimit.New(nil, clk, quiet, ratelimit.Hooks{})

	allowed, last := allowN(t, l, ratelimit.Query, "a:1", 101)
	require.Equal(t, 100, allowed)
	require.False(t, last.Allowed)
	require.Equal(t, 600*time.Millisecond, last.RetryAfter) // 每分鐘 100 次 = 每 600ms 回補一次

	clk.Advance(600 * time.Millisecond)
	allowed, _ = allowN(t, l, ratelimit.Query, "a:1", 2)
	require.Equal(t, 1, allowed)

	clk.Advance(time.Minute)
	allowed, _ = allowN(t, l, ratelimit.Query, "a:1", 101)
	require.Equal(t, 100, allowed)
}

func TestAllow_SubjectsAndClassesHaveSeparateQuotas(t *testing.T) {
	l := ratelimit.New(nil, testkit.NewClock(), quiet, ratelimit.Hooks{})

	allowed, _ := allowN(t, l, ratelimit.Write, "a:1", 21)
	require.Equal(t, 20, allowed)

	allowed, _ = allowN(t, l, ratelimit.Write, "a:2", 20)
	require.Equal(t, 20, allowed)
	allowed, _ = allowN(t, l, ratelimit.Query, "a:1", 20)
	require.Equal(t, 20, allowed)
}

func TestAllow_GuestCreateAppliesBothRules(t *testing.T) {
	clk := testkit.NewClock()
	l := ratelimit.New(nil, clk, quiet, ratelimit.Hooks{})

	// 每 10 秒 1 個：第二個要等 10 秒。
	allowed, last := allowN(t, l, ratelimit.GuestCreate, "ip:203.0.113.9", 2)
	require.Equal(t, 1, allowed)
	require.Equal(t, 10*time.Second, last.RetryAfter)

	// 每 10 秒建一個：每小時 20 個的額度（每 180 秒回補一個）在第 22 個時用完，
	// 此時是第 210 秒，額度在第 360 秒回補，要等 150 秒。
	for range 20 {
		clk.Advance(10 * time.Second)
		allowed, _ = allowN(t, l, ratelimit.GuestCreate, "ip:203.0.113.9", 1)
		require.Equal(t, 1, allowed)
	}
	clk.Advance(10 * time.Second)
	allowed, last = allowN(t, l, ratelimit.GuestCreate, "ip:203.0.113.9", 1)
	require.Zero(t, allowed)
	require.Equal(t, 150*time.Second, last.RetryAfter)
}

func TestAllow_RejectedRequestsDoNotConsumeQuota(t *testing.T) {
	clk := testkit.NewClock()
	l := ratelimit.New(nil, clk, quiet, ratelimit.Hooks{})

	allowN(t, l, ratelimit.GuestCreate, "ip:198.51.100.1", 1)
	// 被「每 10 秒 1 個」擋下的請求，不能吃掉「每小時 20 個」的額度。
	allowed, _ := allowN(t, l, ratelimit.GuestCreate, "ip:198.51.100.1", 50)
	require.Zero(t, allowed)
	for range 19 {
		clk.Advance(10 * time.Second)
		allowed, _ = allowN(t, l, ratelimit.GuestCreate, "ip:198.51.100.1", 1)
		require.Equal(t, 1, allowed)
	}
}

func TestAllow_UnknownClassFails(t *testing.T) {
	l := ratelimit.New(nil, testkit.NewClock(), quiet, ratelimit.Hooks{})

	_, err := l.Allow(t.Context(), "nope", "a:1")

	require.Error(t, err)
}

func TestAllow_ReportsRejections(t *testing.T) {
	var c counters
	l := ratelimit.New(nil, testkit.NewClock(), quiet, c.hooks())

	allowN(t, l, ratelimit.Login, "ip:192.0.2.1", 7)

	require.Equal(t, 2, c.rejected[ratelimit.Login])
	require.Zero(t, c.fallback, "memory-only limiter is not a fallback")
}

func TestAllow_FallsBackToMemoryWhenRedisIsDown(t *testing.T) {
	// 連到沒有人監聽的埠：連線立刻被拒絕，模擬 Redis 掛掉（不是 mock）。
	down := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1", MaxRetries: -1})
	t.Cleanup(func() { _ = down.Close() })
	var c counters
	l := ratelimit.New(down, testkit.NewClock(), quiet, c.hooks())

	allowed, last := allowN(t, l, ratelimit.Login, "ip:192.0.2.7", 6)

	require.Equal(t, 5, allowed, "fallback still enforces the limit")
	require.False(t, last.Allowed)
	require.Equal(t, 6, c.fallback)
	require.Equal(t, 1, c.rejected[ratelimit.Login])
}

func TestAllow_GuildChatUsesSeparateAccountQuota(t *testing.T) {
	clk := testkit.NewClock()
	l := ratelimit.New(nil, clk, quiet, ratelimit.Hooks{})
	require.False(t, ratelimit.ChatGuild.ByIP())
	for _, class := range []ratelimit.Class{ratelimit.ChatGuild, ratelimit.ChatParty} {
		n, last := allowN(t, l, class, "a:1", 6)
		require.Equal(t, 5, n)
		require.Equal(t, time.Second, last.RetryAfter)
	}
	clk.Advance(time.Second)
	n, _ := allowN(t, l, ratelimit.ChatGuild, "a:1", 2)
	require.Equal(t, 1, n)
}

func TestAllow_WSSubscribeBurstsThirtyThenTenPerSecondPerAccount(t *testing.T) {
	clk := testkit.NewClock()
	l := ratelimit.New(nil, clk, quiet, ratelimit.Hooks{})
	require.False(t, ratelimit.WSSubscribe.ByIP())

	n, last := allowN(t, l, ratelimit.WSSubscribe, "a:1", 31)
	require.Equal(t, 30, n)
	require.False(t, last.Allowed)
	require.Equal(t, 100*time.Millisecond, last.RetryAfter)

	// 其他帳號各有自己的額度。
	n, _ = allowN(t, l, ratelimit.WSSubscribe, "a:2", 30)
	require.Equal(t, 30, n)

	clk.Advance(time.Second)
	n, _ = allowN(t, l, ratelimit.WSSubscribe, "a:1", 11)
	require.Equal(t, 10, n)
}

func TestClass_Table(t *testing.T) {
	for _, c := range []ratelimit.Class{ratelimit.Query, ratelimit.Write, ratelimit.Login, ratelimit.GuestCreate, ratelimit.BugReport, ratelimit.WSConnect} {
		require.True(t, c.Valid(), c)
	}
	require.False(t, ratelimit.Class("").Valid())
	require.True(t, ratelimit.Login.ByIP())
	require.True(t, ratelimit.GuestCreate.ByIP())
	require.True(t, ratelimit.BugReport.ByIP())
	require.True(t, ratelimit.WSConnect.ByIP())
	require.False(t, ratelimit.Query.ByIP())
	require.False(t, ratelimit.Write.ByIP())
}

func TestRefund_GivesBackOneAllowance(t *testing.T) {
	clk := testkit.NewClock()
	l := ratelimit.New(nil, clk, quiet, ratelimit.Hooks{})

	allowed, last := allowN(t, l, ratelimit.PartyPassword, "acct:party", 6)
	require.Equal(t, 5, allowed)
	require.False(t, last.Allowed)

	require.NoError(t, l.Refund(t.Context(), ratelimit.PartyPassword, "acct:party"))

	allowed, last = allowN(t, l, ratelimit.PartyPassword, "acct:party", 2)
	require.Equal(t, 1, allowed, "退還一次只多出一次額度")
	require.False(t, last.Allowed)
}

func TestRefund_DoesNotBankExtraAllowance(t *testing.T) {
	clk := testkit.NewClock()
	l := ratelimit.New(nil, clk, quiet, ratelimit.Hooks{})

	// 沒有消耗過就退還，或退還次數超過消耗次數，都不能讓額度超過上限。
	require.NoError(t, l.Refund(t.Context(), ratelimit.PartyPassword, "acct:party"))
	allowed, _ := allowN(t, l, ratelimit.PartyPassword, "acct:party", 1)
	require.Equal(t, 1, allowed)
	for range 3 {
		require.NoError(t, l.Refund(t.Context(), ratelimit.PartyPassword, "acct:party"))
	}

	allowed, _ = allowN(t, l, ratelimit.PartyPassword, "acct:party", 7)
	require.Equal(t, 5, allowed, "上限仍是 5 次")
}

func TestRefund_OnlyAffectsTheGivenSubject(t *testing.T) {
	clk := testkit.NewClock()
	l := ratelimit.New(nil, clk, quiet, ratelimit.Hooks{})

	allowN(t, l, ratelimit.PartyPassword, "a:p", 5)
	allowN(t, l, ratelimit.PartyPassword, "b:p", 5)
	require.NoError(t, l.Refund(t.Context(), ratelimit.PartyPassword, "a:p"))

	_, lastB := allowN(t, l, ratelimit.PartyPassword, "b:p", 1)
	require.False(t, lastB.Allowed)
	_, lastA := allowN(t, l, ratelimit.PartyPassword, "a:p", 1)
	require.True(t, lastA.Allowed)
}

func TestRefund_UnknownClass(t *testing.T) {
	l := ratelimit.New(nil, testkit.NewClock(), quiet, ratelimit.Hooks{})
	require.Error(t, l.Refund(t.Context(), ratelimit.Class("nope"), "x"))
}

func TestPartyPasswordClasses(t *testing.T) {
	clk := testkit.NewClock()
	l := ratelimit.New(nil, clk, quiet, ratelimit.Hooks{})

	// 同帳號對同一隊每 10 分鐘 5 次；同一 IP 每小時 30 次。
	allowed, last := allowN(t, l, ratelimit.PartyPassword, "a:p", 6)
	require.Equal(t, 5, allowed)
	require.Equal(t, 2*time.Minute, last.RetryAfter)
	allowed, last = allowN(t, l, ratelimit.PartyPasswordIP, "203.0.113.1", 31)
	require.Equal(t, 30, allowed)
	require.Equal(t, 2*time.Minute, last.RetryAfter)
	require.True(t, ratelimit.PartyPasswordIP.ByIP())
	require.False(t, ratelimit.PartyPassword.ByIP())
}
