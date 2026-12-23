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
	"strings"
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

func TestPINThrottleRedis_SuccessPreservesSourceCountAndResetsAccountCount(t *testing.T) {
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
		_, err := m.QuickLogin(ctx, principal.Principal{}, identity.QuickLoginInput{Intent: identity.QuickLoginIntentLogin, AccountName: "RDSTHR1", PIN: "0000", IP: ip})
		testkit.RequireCode(t, err, identity.ErrInvalidCredentials.Code)
	}
	ttl, err := rdb.PTTL(ctx, srcAcctKey).Result()
	require.NoError(t, err)
	require.Positive(t, ttl)
	before, err := rdb.Get(ctx, srcKey).Result()
	require.NoError(t, err)

	// 第一次成功就要重設帳號計數，連續成功也不可增加來源計數。
	for _, times := range []int{1, 24} {
		for range times {
			_, err := m.QuickLogin(ctx, principal.Principal{}, identity.QuickLoginInput{Intent: identity.QuickLoginIntentLogin, AccountName: "RDSTHR1", PIN: "1234", IP: ip})
			require.NoError(t, err)
		}
		exists, err := rdb.Exists(ctx, srcAcctKey).Result()
		require.NoError(t, err)
		require.Zero(t, exists, "成功登入後應清除來源×帳號計數")
		srcTTL, err := rdb.PTTL(ctx, srcKey).Result()
		require.NoError(t, err)
		require.Positive(t, srcTTL, "成功登入不得清除來源層計數")
		after, err := rdb.Get(ctx, srcKey).Result()
		require.NoError(t, err)
		require.Equal(t, before, after, "成功登入不得增加來源層計數")
	}

	// 再錯 5 次鎖定，接著模擬 Redis 重啟清空（只刪測試 key）後可立即重新計數且不出錯
	for range 4 {
		_, err := m.QuickLogin(ctx, principal.Principal{}, identity.QuickLoginInput{Intent: identity.QuickLoginIntentLogin, AccountName: "RDSTHR1", PIN: "0000", IP: ip})
		testkit.RequireCode(t, err, identity.ErrInvalidCredentials.Code)
	}
	_, err = m.QuickLogin(ctx, principal.Principal{}, identity.QuickLoginInput{Intent: identity.QuickLoginIntentLogin, AccountName: "RDSTHR1", PIN: "0000", IP: ip})
	testkit.RequireCode(t, err, identity.ErrTooManyAttempts.Code)

	require.NoError(t, rdb.Del(ctx, srcKey, srcAcctKey).Err())
	_, err = m.QuickLogin(ctx, principal.Principal{}, identity.QuickLoginInput{Intent: identity.QuickLoginIntentLogin, AccountName: "RDSTHR1", PIN: "0000", IP: ip})
	testkit.RequireCode(t, err, identity.ErrInvalidCredentials.Code)
}

func TestPINThrottleRedis_FallsBackToMemoryWhenRedisUnavailable(t *testing.T) {
	badRedis := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1"})
	t.Cleanup(func() { _ = badRedis.Close() })
	rdb := testkit.NewRedis(t)
	pool, clk := newDB(t), testkit.NewClock()
	online := newRedisInstance(pool, clk, rdb, uniqueThrottlePrefix(t, rdb), &recordingPINObserver{})
	offline := newRedisInstance(pool, clk, badRedis, "", &recordingPINObserver{})
	ctx := context.Background()

	_, p := registerMemberPrincipal(t, online, "FALLBK1", "1234", "玩家")
	ip, _ := randomIPv6Prefix(t)
	wrong := "0000"
	changePIN := func() error {
		return pinErr(offline.UpdatePIN(ctx, p, identity.UpdatePINInput{PIN: "5678", CurrentPIN: &wrong, IP: ip}))
	}

	for range 4 {
		testkit.RequireCode(t, changePIN(), identity.ErrInvalidCredentials.Code)
	}
	testkit.RequireCode(t, changePIN(), identity.ErrTooManyAttempts.Code)

	// 登入需要 Redis 建立 session，連不上時不驗證 PIN。
	_, err := offline.QuickLogin(ctx, principal.Principal{}, identity.QuickLoginInput{Intent: identity.QuickLoginIntentLogin, AccountName: "FALLBK1", PIN: "1234", IP: ip})
	testkit.RequireCode(t, err, "SYSTEM_SESSION_VERIFYING")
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
		_, err := mod.QuickLogin(ctx, principal.Principal{}, identity.QuickLoginInput{Intent: identity.QuickLoginIntentLogin, AccountName: "CONC01", PIN: "0000", IP: ip})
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

func TestPINThrottleRedis_SuccessReleasesConcurrentSourceLock(t *testing.T) {
	rdb := testkit.NewRedis(t)
	pool := newDB(t)
	clk := testkit.NewClock()
	prefix := uniqueThrottlePrefix(t, rdb)
	a := newRedisInstance(pool, clk, rdb, prefix, &recordingPINObserver{})
	b := newRedisInstance(pool, clk, rdb, prefix, &recordingPINObserver{})
	player := registerMember(t, a, "REFUND", "1234", "玩家")
	registerMember(t, a, "REF2", "1234", "玩家")
	for _, tc := range []struct {
		name        string
		lost, stale bool
		lostAttempt bool
	}{
		{name: "一般門檻鎖定"},
		{name: "缺少鎖定紀錄", lost: true},
		{name: "前次鎖定的紀錄", stale: true},
		{name: "預扣紀錄已被淘汰", lostAttempt: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			ip, ipKey := randomIPv6Prefix(t)
			login := func(m *identity.Module, code, pin string) error {
				_, err := m.QuickLogin(ctx, principal.Principal{}, identity.QuickLoginInput{Intent: identity.QuickLoginIntentLogin, AccountName: code, PIN: pin, IP: ip})
				return err
			}
			// 沿用升級前已有的三欄來源計數。
			require.NoError(t, rdb.Set(ctx, prefix+"src:"+ipKey, fmt.Sprintf("18:%d:0", clk.Now().UnixMilli()), time.Hour).Err())

			// 讓第 19 筆正確 PIN 等待帳號鎖，第 20 筆錯誤 PIN 在另一個執行個體先完成。
			blocker, err := pool.Begin(ctx)
			require.NoError(t, err)
			defer func() { _ = testkit.Rollback(blocker) }()
			var pid int
			require.NoError(t, blocker.QueryRow(ctx, `SELECT pg_backend_pid() FROM identity.accounts WHERE id = $1 FOR UPDATE`, player.AccountID).Scan(&pid))
			done := make(chan error, 1)
			go func() { done <- login(a, "REFUND", "1234") }()
			banWaitForBlocker(t, pool, pid)
			testkit.RequireCode(t, login(b, "REF2", "0000"), identity.ErrTooManyAttempts.Code)
			marker := prefix + "src:" + ipKey + ":normal_lock"
			ttl, err := rdb.PTTL(ctx, marker).Result()
			require.NoError(t, err)
			require.Positive(t, ttl)
			require.LessOrEqual(t, ttl, time.Hour)
			if tc.lost {
				require.NoError(t, rdb.Del(ctx, marker).Err())
			} else if tc.stale {
				old := fmt.Sprintf("20:%d:%d", clk.Now().UnixMilli(), clk.Now().Add(59*time.Minute).UnixMilli())
				require.NoError(t, rdb.Set(ctx, marker, old, time.Hour).Err())
			} else if tc.lostAttempt {
				keys, err := rdb.Keys(ctx, prefix+"src_acct:"+ipKey+":"+player.AccountID.String()+":attempt:*").Result()
				require.NoError(t, err)
				require.Len(t, keys, 1)
				require.NoError(t, rdb.Del(ctx, keys[0]).Err())
			}
			require.NoError(t, blocker.Commit(ctx))
			require.NoError(t, <-done)

			if tc.lost || tc.stale || tc.lostAttempt {
				testkit.RequireCode(t, login(b, "REFUND", "1234"), identity.ErrTooManyAttempts.Code)
				return
			}
			// 實際只錯 19 次。成功可繼續登入，但下一次錯誤就要鎖定整個來源。
			require.NoError(t, login(b, "REFUND", "1234"))
			testkit.RequireCode(t, login(a, "REFUND", "0000"), identity.ErrTooManyAttempts.Code)
			testkit.RequireCode(t, login(b, "REF2", "1234"), identity.ErrTooManyAttempts.Code)
		})
	}
}

func TestPINThrottleRedis_RefundRechecksConcurrentSourceAccountLock(t *testing.T) {
	rdb := testkit.NewRedis(t)
	pool := newDB(t)
	clk := testkit.NewClock()
	for _, tc := range []struct {
		name     string
		failures int
		alert    bool
	}{
		{name: "一般門檻退額後剩四次", failures: 3},
		{name: "警戒門檻退額後仍達兩次", failures: 1, alert: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			prefix := uniqueThrottlePrefix(t, rdb)
			m := newRedisInstance(pool, clk, rdb, prefix, &recordingPINObserver{})
			code := fmt.Sprintf("ACC%d", tc.failures)
			player, caller := registerMemberPrincipal(t, m, code, "1234", "玩家")
			// 讓正確 PIN 通過驗證後遇到已撤銷的 session，只退回預扣，不會成功登入而重設整層。
			require.NoError(t, m.Logout(ctx, player.Token))
			ip, ipKey := randomIPv6Prefix(t)
			login := func(p principal.Principal, pin string) error {
				_, err := m.QuickLogin(ctx, p, identity.QuickLoginInput{Intent: identity.QuickLoginIntentLogin, AccountName: code, PIN: pin, IP: ip})
				return err
			}
			now := clk.Now()
			key := prefix + "src_acct:" + ipKey + ":" + player.AccountID.String()
			require.NoError(t, rdb.Set(ctx, key, fmt.Sprintf("%d:%d:0", tc.failures, now.UnixMilli()), 15*time.Minute).Err())

			blocker, err := pool.Begin(ctx)
			require.NoError(t, err)
			defer func() { _ = testkit.Rollback(blocker) }()
			var pid int
			require.NoError(t, blocker.QueryRow(ctx, `SELECT pg_backend_pid() FROM identity.accounts WHERE id = $1 FOR UPDATE`, player.AccountID).Scan(&pid))
			done := make(chan error, 1)
			go func() { done <- login(caller, "1234") }()
			banWaitForBlocker(t, pool, pid)
			if tc.alert {
				alert := fmt.Sprintf("101:%d:%d", now.UnixMilli(), now.Add(30*time.Minute).UnixMilli())
				require.NoError(t, rdb.Set(ctx, prefix+"global", alert, 30*time.Minute).Err())
			}
			testkit.RequireCode(t, login(principal.Principal{}, "0000"), identity.ErrTooManyAttempts.Code)
			require.NoError(t, blocker.Commit(ctx))
			testkit.RequireCode(t, <-done, apperr.ErrSessionRequired.Code)

			state, err := rdb.Get(ctx, key).Result()
			require.NoError(t, err)
			if tc.alert {
				require.Equal(t, fmt.Sprintf("2:%d:%d", now.UnixMilli(), now.Add(15*time.Minute).UnixMilli()), state)
				testkit.RequireCode(t, login(principal.Principal{}, "1234"), identity.ErrTooManyAttempts.Code)
				return
			}
			require.Equal(t, fmt.Sprintf("4:%d:0", now.UnixMilli()), state)
			require.NoError(t, login(principal.Principal{}, "1234"))
		})
	}
}

func TestPINThrottleRedis_AlertLockSurvivesNormalLockRefund(t *testing.T) {
	rdb := testkit.NewRedis(t)
	prefix := uniqueThrottlePrefix(t, rdb)
	m, clk, _ := newRedisQuickLoginModule(t, rdb, prefix)
	registerMember(t, m, "ALERT", "1234", "玩家")
	ctx := t.Context()
	ip, ipKey := randomIPv6Prefix(t)
	login := func() error {
		_, err := m.QuickLogin(ctx, principal.Principal{}, identity.QuickLoginInput{Intent: identity.QuickLoginIntentLogin, AccountName: "ALERT", PIN: "1234", IP: ip})
		return err
	}
	now := clk.Now()
	src := prefix + "src:" + ipKey
	require.NoError(t, rdb.Set(ctx, src, fmt.Sprintf("19:%d:0", now.UnixMilli()), time.Hour).Err())
	require.NoError(t, login())

	// 同一毫秒內進入全站警戒，預扣再次觸發鎖定。退回後仍有 19 次失敗，超過警戒門檻。
	alert := fmt.Sprintf("101:%d:%d", now.UnixMilli(), now.Add(30*time.Minute).UnixMilli())
	require.NoError(t, rdb.Set(ctx, prefix+"global", alert, 30*time.Minute).Err())
	require.NoError(t, login())
	clk.Advance(31 * time.Minute)
	err := login()
	testkit.RequireCode(t, err, identity.ErrTooManyAttempts.Code)
	ae, ok := apperr.As(err)
	require.True(t, ok)
	require.Equal(t, 29*time.Minute, ae.RetryAfter)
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
		_, err := m.QuickLogin(ctx, principal.Principal{}, identity.QuickLoginInput{Intent: identity.QuickLoginIntentLogin, AccountName: code, PIN: "0000", IP: ip})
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

// retryPINScript 模擬 Redis 完成 PIN 節流腳本後回覆遺失，將同一條指令再送一次，只回傳第二次的結果。
type retryPINScript struct {
	prefix      string
	remaining   int
	beforeRetry func()
}

func (*retryPINScript) DialHook(next redis.DialHook) redis.DialHook { return next }
func (*retryPINScript) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}

func (h *retryPINScript) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		err := next(ctx, cmd)
		if err != nil || (cmd.Name() != "eval" && cmd.Name() != "evalsha") || h.remaining == 0 {
			return err
		}
		// 第一個 key 在指令名稱、腳本與 key 數量之後；登入也會執行 session 腳本，不算在內。
		if key, ok := cmd.Args()[3].(string); !ok || !strings.HasPrefix(key, h.prefix) {
			return err
		}
		h.remaining--
		if h.remaining != 0 {
			return nil
		}
		if h.beforeRetry != nil {
			h.beforeRetry()
		}
		retryCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		return next(retryCtx, cmd)
	}
}

func TestPINThrottleRedis_RetriedReservationCountsOnce(t *testing.T) {
	rdb := testkit.NewRedis(t)
	prefix := uniqueThrottlePrefix(t, rdb)
	m, clk, _ := newRedisQuickLoginModule(t, rdb, prefix)
	reg := registerMember(t, m, "RETRY1", "1234", "玩家")
	ctx := t.Context()
	ip, ipKey := randomIPv6Prefix(t)
	acct := prefix + "src_acct:" + ipKey + ":" + reg.AccountID.String()
	require.NoError(t, rdb.Set(ctx, acct, fmt.Sprintf("3:%d:0", clk.Now().UnixMilli()), 15*time.Minute).Err())

	hook := &retryPINScript{prefix: prefix, remaining: 1}
	rdb.AddHook(hook)
	guess := func() error {
		_, err := m.QuickLogin(ctx, principal.Principal{}, identity.QuickLoginInput{Intent: identity.QuickLoginIntentLogin, AccountName: "RETRY1", PIN: "0000", IP: ip})
		return err
	}
	testkit.RequireCode(t, guess(), identity.ErrInvalidCredentials.Code)
	require.Zero(t, hook.remaining)
	testkit.RequireCode(t, guess(), identity.ErrTooManyAttempts.Code)
	testkit.RequireCode(t, guess(), identity.ErrTooManyAttempts.Code)
	keys, err := rdb.Keys(ctx, acct+":attempt:*").Result()
	require.NoError(t, err)
	require.Len(t, keys, 2, "同一筆預扣共用一個識別值，不同請求各有一筆")
	for _, key := range keys {
		ttl, err := rdb.PTTL(ctx, key).Result()
		require.NoError(t, err)
		require.Positive(t, ttl)
		require.LessOrEqual(t, ttl, time.Minute)
	}
}

func TestPINThrottleRedis_RetriedRefundPreservesNewLock(t *testing.T) {
	rdb := testkit.NewRedis(t)
	prefix := uniqueThrottlePrefix(t, rdb)
	pool := newDB(t)
	clk := testkit.NewClock()
	a := newRedisInstance(pool, clk, rdb, prefix, &recordingPINObserver{})
	b := newRedisInstance(pool, clk, testkit.NewRedis(t), prefix, &recordingPINObserver{})
	registerMember(t, a, "RETRY2", "1234", "玩家")
	ctx := t.Context()
	ip, ipKey := randomIPv6Prefix(t)
	require.NoError(t, rdb.Set(ctx, prefix+"src:"+ipKey, fmt.Sprintf("19:%d:0", clk.Now().UnixMilli()), time.Hour).Err())
	login := func(m *identity.Module, pin string) error {
		_, err := m.QuickLogin(ctx, principal.Principal{}, identity.QuickLoginInput{Intent: identity.QuickLoginIntentLogin, AccountName: "RETRY2", PIN: pin, IP: ip})
		return err
	}

	// 先預扣，再退額。退額已完成但回覆遺失時，另一個執行個體恰好累積第 20 次失敗。
	hook := &retryPINScript{prefix: prefix, remaining: 2, beforeRetry: func() {
		testkit.RequireCode(t, login(b, "0000"), identity.ErrTooManyAttempts.Code)
	}}
	rdb.AddHook(hook)
	require.NoError(t, login(a, "1234"))
	require.Zero(t, hook.remaining)
	err := login(b, "1234")
	testkit.RequireCode(t, err, identity.ErrTooManyAttempts.Code)
	ae, ok := apperr.As(err)
	require.True(t, ok)
	require.Equal(t, time.Hour, ae.RetryAfter)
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
	rdb.AddHook(fault)
	m, clk, _ := newRedisQuickLoginModule(t, rdb, uniqueThrottlePrefix(t, rdb))
	ctx := context.Background()
	registerMember(t, m, "RDONLY1", "1234", "玩家")
	fault.on.Store(true)
	ip, _ := randomIPv6Prefix(t)
	for range 4 {
		_, err := m.QuickLogin(ctx, principal.Principal{}, identity.QuickLoginInput{Intent: identity.QuickLoginIntentLogin, AccountName: "RDONLY1", PIN: "0000", IP: ip})
		testkit.RequireCode(t, err, identity.ErrInvalidCredentials.Code)
	}
	_, err := m.QuickLogin(ctx, principal.Principal{}, identity.QuickLoginInput{Intent: identity.QuickLoginIntentLogin, AccountName: "RDONLY1", PIN: "0000", IP: ip})
	testkit.RequireCode(t, err, identity.ErrTooManyAttempts.Code)

	// Redis 恢復寫入且超過重試冷卻：Redis 裡沒有鎖，仍須以記憶體內的鎖拒絕
	fault.on.Store(false)
	clk.Advance(6 * time.Second)
	_, err = m.QuickLogin(ctx, principal.Principal{}, identity.QuickLoginInput{Intent: identity.QuickLoginIntentLogin, AccountName: "RDONLY1", PIN: "1234", IP: ip})

	testkit.RequireCode(t, err, identity.ErrTooManyAttempts.Code)
}
