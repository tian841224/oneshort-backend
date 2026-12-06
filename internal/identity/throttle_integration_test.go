//go:build integration

// 用途：PIN 錯誤節流的 Redis 整合測試（需要真的 PostgreSQL 與 Redis）：
// 驗證 Redis TTL 自動過期、登入成功只清除來源×帳號計數、Redis 清空僅重置計數不出錯、
// Redis 連不上時退回單機記憶體計算，以及多實例並發共用同一份計數。

package identity_test

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func newRedisQuickLoginModule(t *testing.T, rdb redis.Cmdable, prefix string) (*identity.Module, *testkit.Clock, *recordingPINObserver) {
	t.Helper()
	pool := newDB(t)
	clk := testkit.NewClock()
	obs := &recordingPINObserver{}
	return newRedisInstance(pool, clk, rdb, prefix, obs), clk, obs
}

// uniqueThrottlePrefix 讓每個測試用自己的節流 key（含全站警戒），結束時刪除。
func uniqueThrottlePrefix(t *testing.T, rdb *redis.Client) string {
	t.Helper()
	prefix := "test:pin_throttle:" + uuid.NewString() + ":"
	t.Cleanup(func() {
		ctx := context.Background()
		keys, err := rdb.Keys(ctx, prefix+"*").Result()
		if err == nil && len(keys) > 0 {
			_ = rdb.Del(ctx, keys...).Err()
		}
	})
	return prefix
}

func newRedisInstance(pool *db.Pool, clk *testkit.Clock, rdb redis.Cmdable, prefix string, obs identity.PINObserver) *identity.Module {
	return identity.New(identity.Deps{
		Pool:      pool,
		Tx:        db.NewRunner(pool, db.Hooks{}),
		Redis:     rdb,
		Clock:     clk,
		Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
		Sessions:  &recordingBroadcaster{},
		PINPepper: "test-pin-pepper",

		PINMetrics:        obs,
		PINThrottlePrefix: prefix,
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
	prefix := uniqueThrottlePrefix(t, rdb)
	m, _, _ := newRedisQuickLoginModule(t, rdb, prefix)
	ctx := context.Background()

	reg := registerMember(t, m, "RDSTHR1", "1234", "玩家")
	ip, ipKey := randomIPv6Prefix(t)
	srcKey := prefix + "src:" + ipKey
	srcAcctKey := prefix + "src_acct:" + ipKey + ":" + reg.AccountID.String()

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
	m, _, _ := newRedisQuickLoginModule(t, badRedis, "")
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
	prefix := uniqueThrottlePrefix(t, rdb)
	obs := &recordingPINObserver{}
	a := newRedisInstance(pool, clk, rdb, prefix, obs)
	b := newRedisInstance(pool, clk, rdb, prefix, obs)
	ctx := context.Background()

	registerMember(t, a, "CONC01", "1234", "玩家")
	ip, _ := randomIPv6Prefix(t)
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
	verified, _ := obs.stats()
	require.Equal(t, 5, verified, "並行請求實際驗 PIN 的次數不得超過門檻")
}

func TestPINThrottleRedis_SuccessfulLoginDoesNotCount(t *testing.T) {
	rdb := testkit.NewRedis(t)
	prefix := uniqueThrottlePrefix(t, rdb)
	m, _, _ := newRedisQuickLoginModule(t, rdb, prefix)
	ctx := context.Background()
	reg := registerMember(t, m, "OKCNT1", "1234", "玩家")
	ip, ipKey := randomIPv6Prefix(t)
	srcKey := prefix + "src:" + ipKey
	srcAcctKey := prefix + "src_acct:" + ipKey + ":" + reg.AccountID.String()
	for range 3 {
		_, err := m.QuickLogin(ctx, principal.Principal{}, identity.QuickLoginInput{Code: "OKCNT1", PIN: "0000", IP: ip})
		testkit.RequireCode(t, err, identity.ErrInvalidCredentials.Code)
	}
	before, err := rdb.Get(ctx, srcKey).Result()
	require.NoError(t, err)

	for range 25 {
		_, err := m.QuickLogin(ctx, principal.Principal{}, identity.QuickLoginInput{Code: "OKCNT1", PIN: "1234", IP: ip})
		require.NoError(t, err)
	}

	after, err := rdb.Get(ctx, srcKey).Result()
	require.NoError(t, err)
	require.Equal(t, before, after, "成功登入不得增加來源層計數")
	exists, err := rdb.Exists(ctx, srcAcctKey).Result()
	require.NoError(t, err)
	require.Zero(t, exists)
}

func TestPINThrottleRedis_SourceLayerAndGlobalAlert(t *testing.T) {
	rdb := testkit.NewRedis(t)
	prefix := uniqueThrottlePrefix(t, rdb)
	m, _, _ := newRedisQuickLoginModule(t, rdb, prefix)
	ctx := context.Background()
	codes := []string{"SRC1", "SRC2", "SRC3", "SRC4", "SRC5"}
	for _, c := range codes {
		registerMember(t, m, c, "1234", "玩家")
	}
	guess := func(code string, ip netip.Addr) error {
		_, err := m.QuickLogin(ctx, principal.Principal{}, identity.QuickLoginInput{Code: code, PIN: "0000", IP: ip})
		return err
	}

	// 來源層：同一來源對不同帳號累計第 20 次失敗時鎖定 1 小時
	sprayIP, _ := randomIPv6Prefix(t)
	for i := range 19 {
		testkit.RequireCode(t, guess(codes[i/4], sprayIP), identity.ErrInvalidCredentials.Code)
	}
	err := guess("SRC5", sprayIP)
	testkit.RequireCode(t, err, identity.ErrTooManyAttempts.Code)
	ae, ok := apperr.As(err)
	require.True(t, ok)
	require.Equal(t, time.Hour, ae.RetryAfter)

	// 全站警戒：失敗超過 100 次後，新來源第 2 次失敗即鎖定
	for range 81 {
		ip, _ := randomIPv6Prefix(t)
		testkit.RequireCode(t, guess("SRC1", ip), identity.ErrInvalidCredentials.Code)
	}
	fresh, _ := randomIPv6Prefix(t)
	testkit.RequireCode(t, guess("SRC1", fresh), identity.ErrInvalidCredentials.Code)
	testkit.RequireCode(t, guess("SRC1", fresh), identity.ErrTooManyAttempts.Code)
}

// failScripts 在開啟時讓 Lua 腳本失敗，模擬暫時不可寫的 Redis。
type failScripts struct{ on atomic.Bool }

func (*failScripts) DialHook(next redis.DialHook) redis.DialHook { return next }
func (*failScripts) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}

func (f *failScripts) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		if name := cmd.Name(); f.on.Load() && (name == "eval" || name == "evalsha") {
			err := errors.New("READONLY You can't write against a read only replica.")
			cmd.SetErr(err)
			return err
		}
		return next(ctx, cmd)
	}
}

func TestPINThrottleRedis_KeepsMemoryLockWhenWritesFail(t *testing.T) {
	rdb := testkit.NewRedis(t)
	fault := &failScripts{}
	fault.on.Store(true)
	rdb.AddHook(fault)
	m, clk, _ := newRedisQuickLoginModule(t, rdb, uniqueThrottlePrefix(t, rdb))
	ctx := context.Background()
	registerMember(t, m, "RDONLY1", "1234", "玩家")
	ip, _ := randomIPv6Prefix(t)
	for range 4 {
		_, err := m.QuickLogin(ctx, principal.Principal{}, identity.QuickLoginInput{Code: "RDONLY1", PIN: "0000", IP: ip})
		testkit.RequireCode(t, err, identity.ErrInvalidCredentials.Code)
	}
	_, err := m.QuickLogin(ctx, principal.Principal{}, identity.QuickLoginInput{Code: "RDONLY1", PIN: "0000", IP: ip})
	testkit.RequireCode(t, err, identity.ErrTooManyAttempts.Code)

	// Redis 恢復寫入且超過重試冷卻：Redis 裡沒有鎖，仍須以記憶體內的鎖拒絕
	fault.on.Store(false)
	clk.Advance(6 * time.Second)
	_, err = m.QuickLogin(ctx, principal.Principal{}, identity.QuickLoginInput{Code: "RDONLY1", PIN: "1234", IP: ip})

	testkit.RequireCode(t, err, identity.ErrTooManyAttempts.Code)
}
