//go:build integration

// 用途：PIN 錯誤節流的 Redis 整合測試（需要真的 PostgreSQL 與 Redis）：
// 驗證 Redis TTL 自動過期、登入成功只清除來源×帳號計數、Redis 清空僅重置計數不出錯、
// Redis 連不上時退回單機記憶體計算，以及多實例並發共用同一份計數。

package identity_test

import (
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"log/slog"
	"net/netip"
	"testing"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func newRedisQuickLoginModule(t *testing.T, rdb redis.Cmdable) (*identity.Module, *testkit.Clock) {
	t.Helper()
	pool := newDB(t)
	clk := testkit.NewClock()
	m := newRedisInstance(pool, clk, rdb)
	return m, clk
}

func newRedisInstance(pool *db.Pool, clk *testkit.Clock, rdb redis.Cmdable) *identity.Module {
	return identity.New(identity.Deps{
		Pool:      pool,
		Tx:        db.NewRunner(pool, db.Hooks{}),
		Redis:     rdb,
		Clock:     clk,
		Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
		Sessions:  &recordingBroadcaster{},
		PINPepper: "test-pin-pepper",
	})
}

func randomIPv6Prefix(t *testing.T) (netip.Addr, string) {
	t.Helper()
	b := make([]byte, 4)
	_, err := rand.Read(b)
	require.NoError(t, err)
	addr := netip.MustParseAddr(fmt.Sprintf("2001:db8:%02x%02x:%02x%02x::1", b[0], b[1], b[2], b[3]))
	prefix, err := addr.Prefix(64)
	require.NoError(t, err)
	return addr, prefix.String()
}

func TestPINThrottleRedis_EnforcesLockExpiresKeysAndFlushesCleanly(t *testing.T) {
	rdb := testkit.NewRedis(t)
	m, _ := newRedisQuickLoginModule(t, rdb)
	ctx := context.Background()

	reg := registerMember(t, m, "RDSTHR1", "1234", "玩家")
	ip, ipKey := randomIPv6Prefix(t)
	srcKey := "pin_throttle:src:" + ipKey
	srcAcctKey := "pin_throttle:src_acct:" + ipKey + ":" + reg.AccountID.String()

	// 先錯 3 次 → 成功登入一次：src_acct key 被刪除，src key 仍保留
	for range 3 {
		_, err := m.QuickLogin(ctx, principal.Principal{}, identity.QuickLoginInput{Code: "RDSTHR1", PIN: "0000", IP: ip})
		testkit.RequireCode(t, err, identity.ErrInvalidCredentials.Code)
	}
	ttl, err := rdb.PTTL(ctx, srcAcctKey).Result()
	require.NoError(t, err)
	require.Positive(t, ttl)

	_, err = m.QuickLogin(ctx, principal.Principal{}, identity.QuickLoginInput{Code: "RDSTHR1", PIN: "1234", IP: ip})
	require.NoError(t, err)
	exists, err := rdb.Exists(ctx, srcAcctKey).Result()
	require.NoError(t, err)
	require.Zero(t, exists, "成功登入後應清除來源×帳號計數")
	srcTTL, err := rdb.PTTL(ctx, srcKey).Result()
	require.NoError(t, err)
	require.Positive(t, srcTTL, "成功登入不得清除來源層計數")

	// 再錯 5 次鎖定，接著模擬 Redis 重啟清空（只刪測試 key）後可立即重新計數且不出錯
	for range 4 {
		_, err := m.QuickLogin(ctx, principal.Principal{}, identity.QuickLoginInput{Code: "RDSTHR1", PIN: "0000", IP: ip})
		testkit.RequireCode(t, err, identity.ErrInvalidCredentials.Code)
	}
	_, err = m.QuickLogin(ctx, principal.Principal{}, identity.QuickLoginInput{Code: "RDSTHR1", PIN: "0000", IP: ip})
	testkit.RequireCode(t, err, identity.ErrTooManyAttempts.Code)

	require.NoError(t, rdb.Del(ctx, srcKey, srcAcctKey).Err())
	_, err = m.QuickLogin(ctx, principal.Principal{}, identity.QuickLoginInput{Code: "RDSTHR1", PIN: "0000", IP: ip})
	testkit.RequireCode(t, err, identity.ErrInvalidCredentials.Code)
}

func TestPINThrottleRedis_FallsBackToMemoryWhenRedisUnavailable(t *testing.T) {
	badRedis := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1"})
	t.Cleanup(func() { _ = badRedis.Close() })
	m, _ := newRedisQuickLoginModule(t, badRedis)
	ctx := context.Background()

	_ = registerMember(t, m, "FALLBK1", "1234", "玩家")
	ip, _ := randomIPv6Prefix(t)

	for range 4 {
		_, err := m.QuickLogin(ctx, principal.Principal{}, identity.QuickLoginInput{Code: "FALLBK1", PIN: "0000", IP: ip})
		testkit.RequireCode(t, err, identity.ErrInvalidCredentials.Code)
	}
	_, err := m.QuickLogin(ctx, principal.Principal{}, identity.QuickLoginInput{Code: "FALLBK1", PIN: "0000", IP: ip})
	testkit.RequireCode(t, err, identity.ErrTooManyAttempts.Code)
}

func TestPINThrottleRedis_ConcurrentInstancesShareCounter(t *testing.T) {
	rdb := testkit.NewRedis(t)
	pool := newDB(t)
	clk := testkit.NewClock()
	a := newRedisInstance(pool, clk, rdb)
	b := newRedisInstance(pool, clk, rdb)
	ctx := context.Background()

	reg := registerMember(t, a, "CONC01", "1234", "玩家")
	ip, ipKey := randomIPv6Prefix(t)
	t.Cleanup(func() {
		_ = rdb.Del(context.Background(), "pin_throttle:src:"+ipKey, "pin_throttle:src_acct:"+ipKey+":"+reg.AccountID.String()).Err()
	})

	var invalidCount, throttledCount int
	errs := testkit.RunConcurrently(10, func(i int) error {
		mod := a
		if i%2 == 1 {
			mod = b
		}
		_, err := mod.QuickLogin(ctx, principal.Principal{}, identity.QuickLoginInput{Code: "CONC01", PIN: "0000", IP: ip})
		return err
	})
	for _, err := range errs {
		require.Error(t, err)
		switch apperr.CodeOf(err) {
		case identity.ErrInvalidCredentials.Code:
			invalidCount++
		case identity.ErrTooManyAttempts.Code:
			throttledCount++
		default:
			t.Fatalf("非預期錯誤：%v", err)
		}
	}
	require.Equal(t, 4, invalidCount, "前 4 次失敗回 INVALID_CREDENTIALS，第 5 次起即鎖定")
	require.Equal(t, 6, throttledCount)
}
