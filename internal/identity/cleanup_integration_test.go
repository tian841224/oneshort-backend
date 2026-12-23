//go:build integration

// 用途：identity 排程清理用例的整合測試（需要真的 PostgreSQL 與 Redis），驗證訪客過期標記、
// 已過期訪客刪除、冪等性、跨批次掃描、SKIP LOCKED，以及 Redis 中斷時不處理任何訪客。

package identity_test

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func insertGuestAccountRow(t *testing.T, pool *db.Pool, id uuid.UUID, createdAt time.Time, expiredAt *time.Time) {
	t.Helper()
	_, err := pool.Exec(context.Background(), `
		INSERT INTO identity.accounts (id, kind, created_at, guest_expired_at)
		VALUES ($1, 'GUEST', $2, $3)`,
		id, createdAt, expiredAt,
	)
	require.NoError(t, err)
}

func TestExpireInactiveGuests_LifecycleAndBoundary(t *testing.T) {
	m, pool, clk := newModule(t)
	ctx := context.Background()
	now := clk.Now()

	// 1. session 剛好在 now 到期（expires_at == now 視為已過期）→ 應過期。
	expiredGuest := newGuest(t, m)
	rdb := testkit.NewRedis(t)
	addSession := func(accountID uuid.UUID, expiresAt time.Time) principal.Principal {
		t.Helper()
		_, p := testkit.InsertSession(t, rdb, testkit.Session{AccountID: accountID, Kind: principal.KindGuest, CreatedAt: now, ExpiresAt: expiresAt})
		return p
	}
	// 2. 只有已撤銷 session 且尚未標記過期的訪客 → 應過期。
	revokedGuestID := uuid.Must(uuid.NewV7())
	insertGuestAccountRow(t, pool, revokedGuestID, now, nil)
	testkit.RevokeSession(t, rdb, addSession(revokedGuestID, now.Add(23*time.Hour)))
	// 3. 沒有任何 session 的訪客 → 應過期。
	sessionlessGuestID := uuid.Must(uuid.NewV7())
	insertGuestAccountRow(t, pool, sessionlessGuestID, now, nil)
	// 4. 同時有一筆過期 session 與一筆有效 session 的訪客 → 不可過期。
	mixedGuestID := uuid.Must(uuid.NewV7())
	insertGuestAccountRow(t, pool, mixedGuestID, now, nil)
	addSession(mixedGuestID, now)
	addSession(mixedGuestID, now.Add(25*time.Hour))
	// 5. 帳號剛寫入資料庫、還沒建立 session 的訪客 → 不可過期。
	creatingGuestID := uuid.Must(uuid.NewV7())
	insertGuestAccountRow(t, pool, creatingGuestID, now.Add(time.Second), nil)
	// 6. 有有效 session 的訪客 → 不可過期。
	clk.Advance(30 * time.Minute)
	activeGuest := newGuest(t, m)
	// 7. 已過期 session 的會員 → 不受訪客過期影響。
	_, member := memberSession(t, pool, now.Add(-48*time.Hour), now.Add(-time.Hour), now.Add(90*24*time.Hour))

	n, err := m.ExpireInactiveGuests(ctx)

	require.NoError(t, err)
	require.Equal(t, 3, n)

	for _, id := range []uuid.UUID{expiredGuest.AccountID, revokedGuestID, sessionlessGuestID} {
		var got *time.Time
		require.NoError(t, pool.QueryRow(ctx, `SELECT guest_expired_at FROM identity.accounts WHERE id = $1`, id).Scan(&got))
		require.NotNil(t, got, "訪客 %s 應已標記過期", id)
	}
	for _, id := range []uuid.UUID{mixedGuestID, creatingGuestID, activeGuest.AccountID} {
		var got *time.Time
		require.NoError(t, pool.QueryRow(ctx, `SELECT guest_expired_at FROM identity.accounts WHERE id = $1`, id).Scan(&got))
		require.Nil(t, got, "訪客 %s 不得標記過期", id)
	}
	var memberExpired *time.Time
	require.NoError(t, pool.QueryRow(ctx, `SELECT guest_expired_at FROM identity.accounts WHERE id = $1`, member.AccountID).Scan(&memberExpired))
	require.Nil(t, memberExpired)

	// 重複執行必須冪等。
	n2, err := m.ExpireInactiveGuests(ctx)
	require.NoError(t, err)
	require.Zero(t, n2)
}

func TestExpireInactiveGuests_CommitFailureIsRetriedNextRun(t *testing.T) {
	m, pool, clk := newModule(t)
	ctx := t.Context()
	id := uuid.New()
	insertGuestAccountRow(t, pool, id, clk.Now().Add(-time.Hour), nil)
	_, err := pool.Exec(ctx, `CREATE FUNCTION identity.fail_guest_expiry() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION '訪客過期提交失敗' USING ERRCODE = '40001'; END $$;
		CREATE CONSTRAINT TRIGGER fail_guest_expiry AFTER UPDATE ON identity.accounts
		DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION identity.fail_guest_expiry()`)
	require.NoError(t, err)

	n, err := m.ExpireInactiveGuests(ctx)
	require.ErrorContains(t, err, "訪客過期提交失敗")
	require.Zero(t, n)

	_, err = pool.Exec(ctx, `DROP TRIGGER fail_guest_expiry ON identity.accounts`)
	require.NoError(t, err)
	n, err = m.ExpireInactiveGuests(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, n)
	n, err = m.ExpireInactiveGuests(ctx)
	require.NoError(t, err)
	require.Zero(t, n)
}

// failAfterFirstScript 讓第一次之後的腳本查詢都失敗，模擬掃描途中 Redis 中斷。
type failAfterFirstScript struct{ scripts atomic.Int32 }

func (h *failAfterFirstScript) DialHook(next redis.DialHook) redis.DialHook { return next }

func (h *failAfterFirstScript) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}

func (h *failAfterFirstScript) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		if strings.HasPrefix(cmd.Name(), "eval") && h.scripts.Add(1) > 2 {
			err := errors.New("連線中斷")
			cmd.SetErr(err)
			return err
		}
		return next(ctx, cmd)
	}
}

func TestExpireInactiveGuests_OutageMidScanExpiresNobody(t *testing.T) {
	pool := newDB(t)
	clk := testkit.NewClock()
	for range 205 {
		insertGuestAccountRow(t, pool, uuid.Must(uuid.NewV7()), clk.Now().Add(-time.Hour), nil)
	}
	rdb := testkit.NewRedis(t)
	hook := new(failAfterFirstScript)
	rdb.AddHook(hook)
	m := identity.New(identity.Deps{Pool: pool, Tx: db.NewRunner(pool, db.Hooks{}), Redis: rdb, Clock: clk, Logger: slog.New(slog.DiscardHandler)})

	n, err := m.ExpireInactiveGuests(t.Context())

	testkit.RequireCode(t, err, "SYSTEM_SESSION_VERIFYING")
	require.Zero(t, n)
	require.GreaterOrEqual(t, hook.scripts.Load(), int32(3), "必須在查過至少一批之後才中斷")
	var expired int
	require.NoError(t, pool.QueryRow(t.Context(), `SELECT count(*) FROM identity.accounts WHERE guest_expired_at IS NOT NULL`).Scan(&expired))
	require.Zero(t, expired)
}

func TestExpireInactiveGuests_SkipsLockedRowAndPaginates(t *testing.T) {
	m, pool, clk := newModule(t)
	ctx := context.Background()
	now := clk.Now()

	// 建立超過單批上限（100 筆）的待過期訪客，與少數有效訪客混合，驗證游標分頁不會重複掃描或遺漏。
	inactiveIDs := make([]uuid.UUID, 0, 105)
	for range 105 {
		id := uuid.Must(uuid.NewV7())
		insertGuestAccountRow(t, pool, id, now.Add(-time.Hour), nil)
		inactiveIDs = append(inactiveIDs, id)
	}
	for range 5 {
		_ = newGuest(t, m)
	}

	// 鎖定第一筆待過期訪客，驗證 SKIP LOCKED 會直接略過而不阻塞或失敗。
	lockTx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = lockTx.Rollback(ctx) }()
	var locked uuid.UUID
	require.NoError(t, lockTx.QueryRow(ctx, `SELECT id FROM identity.accounts WHERE id = $1 FOR UPDATE`, inactiveIDs[0]).Scan(&locked))

	n, err := m.ExpireInactiveGuests(ctx)
	require.NoError(t, err)
	require.Equal(t, 104, n)

	var lockedExpired *time.Time
	require.NoError(t, pool.QueryRow(ctx, `SELECT guest_expired_at FROM identity.accounts WHERE id = $1`, inactiveIDs[0]).Scan(&lockedExpired))
	require.Nil(t, lockedExpired)

	require.NoError(t, lockTx.Rollback(ctx))

	n2, err := m.ExpireInactiveGuests(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, n2)
}

func TestPurgeExpiredGuests_DeletesExpiredAndSkipsLocked(t *testing.T) {
	m, pool, clk := newModule(t)
	ctx := context.Background()
	now := clk.Now()

	// 已過期的訪客（透過登出立即標記 guest_expired_at），含角色。
	expiredGuest := newGuest(t, m)
	require.NoError(t, m.Logout(ctx, expiredGuest.Token))
	// 另一個已過期的訪客（由鎖定測試使用）。
	lockedGuest := newGuest(t, m)
	require.NoError(t, m.Logout(ctx, lockedGuest.Token))
	// 尚未過期的訪客與會員帳號都必須保留。
	activeGuest := newGuest(t, m)
	_, member := memberSession(t, pool, now, now.Add(30*24*time.Hour), now.Add(90*24*time.Hour))

	lockTx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = lockTx.Rollback(ctx) }()
	var locked uuid.UUID
	require.NoError(t, lockTx.QueryRow(ctx, `SELECT id FROM identity.accounts WHERE id = $1 FOR UPDATE`, lockedGuest.AccountID).Scan(&locked))

	n, err := m.PurgeExpiredGuests(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, n)

	// expiredGuest 連同角色皆已刪除；lockedGuest 與 activeGuest、會員仍在。
	var exists bool
	require.NoError(t, pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM identity.accounts WHERE id = $1)`, expiredGuest.AccountID).Scan(&exists))
	require.False(t, exists)
	require.NoError(t, pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM identity.characters WHERE account_id = $1)`, expiredGuest.AccountID).Scan(&exists))
	require.False(t, exists)

	require.NoError(t, pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM identity.accounts WHERE id = $1)`, activeGuest.AccountID).Scan(&exists))
	require.True(t, exists)
	require.NoError(t, pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM identity.accounts WHERE id = $1)`, member.AccountID).Scan(&exists))
	require.True(t, exists)

	require.NoError(t, lockTx.Rollback(ctx))

	n2, err := m.PurgeExpiredGuests(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, n2)

	n3, err := m.PurgeExpiredGuests(ctx)
	require.NoError(t, err)
	require.Zero(t, n3)
}

func TestExpireInactiveGuests_KeepsGuestWithExtendedSession(t *testing.T) {
	m, pool, clk := newModule(t)
	g := newGuest(t, m)
	id := sessionIDOf(t, m, g.Token)

	clk.Advance(29 * time.Minute)
	ext, err := m.Touch(t.Context(), id)
	require.NoError(t, err)
	require.True(t, ext.Extended)
	clk.Advance(29 * time.Minute)

	n, err := m.ExpireInactiveGuests(t.Context())
	require.NoError(t, err)
	require.Zero(t, n)
	var expiredAt *time.Time
	require.NoError(t, pool.QueryRow(t.Context(), `SELECT guest_expired_at FROM identity.accounts WHERE id = $1`, g.AccountID).Scan(&expiredAt))
	require.Nil(t, expiredAt)
}
