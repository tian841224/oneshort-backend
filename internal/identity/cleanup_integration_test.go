//go:build integration

// 用途：identity 排程清理用例的整合測試（需要真的 PostgreSQL），驗證訪客過期標記、
// 已過期訪客刪除、失效 session 刪除、過期合併憑證刪除、冪等性、跨批次掃描與 SKIP LOCKED。

package identity_test

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/platform/crypto"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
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

func insertSessionRow(t *testing.T, pool *db.Pool, accountID uuid.UUID, createdAt, expiresAt time.Time, absoluteExpiresAt, revokedAt *time.Time) uuid.UUID {
	t.Helper()
	sessionID := uuid.Must(uuid.NewV7())
	_, hash, err := crypto.NewToken()
	require.NoError(t, err)
	_, err = pool.Exec(context.Background(), `
		INSERT INTO identity.sessions (id, token_hash, account_id, created_at, last_seen_at, expires_at, absolute_expires_at, revoked_at)
		VALUES ($1, $2, $3, $4, $4, $5, $6, $7)`,
		sessionID, hash, accountID, createdAt, expiresAt, absoluteExpiresAt, revokedAt,
	)
	require.NoError(t, err)
	return sessionID
}

func insertMergeIntentRow(t *testing.T, pool *db.Pool, sourceID, targetID uuid.UUID, expiresAt time.Time) []byte {
	t.Helper()
	_, hash, err := crypto.NewToken()
	require.NoError(t, err)
	_, err = pool.Exec(context.Background(), `
		INSERT INTO identity.merge_intents (token_hash, source_account_id, target_account_id, expires_at)
		VALUES ($1, $2, $3, $4)`,
		hash, sourceID, targetID, expiresAt,
	)
	require.NoError(t, err)
	return hash
}

func TestExpireInactiveGuests_LifecycleAndBoundary(t *testing.T) {
	m, pool, clk := newModule(t)
	ctx := context.Background()
	now := clk.Now()

	// 1. session 剛好在 now 到期（expires_at == now 視為已過期）→ 應過期。
	expiredGuest := newGuest(t, m)
	// 2. 只有已撤銷 session 且尚未標記過期的訪客 → 應過期。
	revokedGuestID := uuid.Must(uuid.NewV7())
	insertGuestAccountRow(t, pool, revokedGuestID, now, nil)
	revokedAt := now.Add(-time.Minute)
	insertSessionRow(t, pool, revokedGuestID, now.Add(-time.Hour), now.Add(23*time.Hour), nil, &revokedAt)
	// 3. 沒有任何 session 的訪客 → 應過期。
	sessionlessGuestID := uuid.Must(uuid.NewV7())
	insertGuestAccountRow(t, pool, sessionlessGuestID, now, nil)
	// 4. 同時有一筆過期 session 與一筆有效 session 的訪客 → 不可過期。
	mixedGuestID := uuid.Must(uuid.NewV7())
	insertGuestAccountRow(t, pool, mixedGuestID, now, nil)
	insertSessionRow(t, pool, mixedGuestID, now.Add(-time.Hour), now, nil, nil)
	insertSessionRow(t, pool, mixedGuestID, now, now.Add(25*time.Hour), nil, nil)
	// 5. 有有效 session 的訪客 → 不可過期。
	clk.Advance(24 * time.Hour)
	activeGuest := newGuest(t, m)
	// 6. 已過期 session 的會員 → 不受訪客過期影響。
	_, memberSessID := memberSession(t, pool, now.Add(-48*time.Hour), now.Add(-time.Hour), now.Add(90*24*time.Hour))

	n, err := m.ExpireInactiveGuests(ctx)

	require.NoError(t, err)
	require.Equal(t, 3, n)

	for _, id := range []uuid.UUID{expiredGuest.AccountID, revokedGuestID, sessionlessGuestID} {
		var got *time.Time
		require.NoError(t, pool.QueryRow(ctx, `SELECT guest_expired_at FROM identity.accounts WHERE id = $1`, id).Scan(&got))
		require.NotNil(t, got, "訪客 %s 應已標記過期", id)
	}
	var expiredSessionRevokedAt *time.Time
	require.NoError(t, pool.QueryRow(ctx, `SELECT revoked_at FROM identity.sessions WHERE account_id = $1`, expiredGuest.AccountID).Scan(&expiredSessionRevokedAt))
	require.NotNil(t, expiredSessionRevokedAt, "訪客標記過期時必須一併撤銷其過期 session")
	for _, id := range []uuid.UUID{mixedGuestID, activeGuest.AccountID} {
		var got *time.Time
		require.NoError(t, pool.QueryRow(ctx, `SELECT guest_expired_at FROM identity.accounts WHERE id = $1`, id).Scan(&got))
		require.Nil(t, got, "仍有有效 session 的訪客 %s 不得標記過期", id)
	}
	var memberExpired *time.Time
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT a.guest_expired_at FROM identity.accounts AS a
		JOIN identity.sessions AS s ON s.account_id = a.id
		WHERE s.id = $1`, memberSessID).Scan(&memberExpired))
	require.Nil(t, memberExpired)

	// 重複執行必須冪等。
	n2, err := m.ExpireInactiveGuests(ctx)
	require.NoError(t, err)
	require.Zero(t, n2)
}

func TestExpireInactiveGuests_BroadcastsOnlyCommittedRevocations(t *testing.T) {
	ctx := t.Context()
	pool := testkit.NewDB(t)
	clk := testkit.NewClock()
	b := &recordingBroadcaster{}
	m := newInstance(pool, clk, b)
	now := clk.Now()
	id := uuid.New()
	insertGuestAccountRow(t, pool, id, now.Add(-time.Hour), nil)
	first := insertSessionRow(t, pool, id, now.Add(-time.Hour), now, nil, nil)
	second := insertSessionRow(t, pool, id, now.Add(-time.Hour), now, nil, nil)
	insertSessionRow(t, pool, id, now.Add(-time.Hour), now, nil, &now)

	// 延遲到提交才失敗，確保交易內已取得要撤銷的 session ID。
	_, err := pool.Exec(ctx, `CREATE FUNCTION identity.fail_guest_expiry() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION '訪客過期提交失敗' USING ERRCODE = '40001'; END $$;
		CREATE CONSTRAINT TRIGGER fail_guest_expiry AFTER UPDATE ON identity.accounts
		DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION identity.fail_guest_expiry()`)
	require.NoError(t, err)
	n, err := m.ExpireInactiveGuests(ctx)
	require.ErrorContains(t, err, "訪客過期提交失敗")
	require.Zero(t, n)
	require.Empty(t, b.sessions())

	// 另一個請求在重試前延長效期，最後一次交易略過這個帳號。
	runner := db.NewRunner(pool, db.Hooks{OnRetry: func(string) {
		_, err := pool.Exec(ctx, `UPDATE identity.sessions SET expires_at = $1 WHERE id = $2`, now.Add(time.Hour), first)
		require.NoError(t, err)
	}})
	worker := identity.New(identity.Deps{Pool: pool, Tx: runner, Clock: clk, Logger: slog.Default(), Sessions: b})
	n, err = worker.ExpireInactiveGuests(ctx)
	require.NoError(t, err)
	require.Zero(t, n)
	require.Empty(t, b.sessions())

	_, err = pool.Exec(ctx, `DROP TRIGGER fail_guest_expiry ON identity.accounts`)
	require.NoError(t, err)
	clk.Advance(time.Hour)
	n, err = m.ExpireInactiveGuests(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, n)
	require.ElementsMatch(t, []uuid.UUID{first, second}, b.sessions())

	n, err = m.ExpireInactiveGuests(ctx)
	require.NoError(t, err)
	require.Zero(t, n)
	require.ElementsMatch(t, []uuid.UUID{first, second}, b.sessions())
}

func TestExpireInactiveGuests_SkipsLockedRowAndPaginates(t *testing.T) {
	m, pool, clk := newModule(t)
	ctx := context.Background()
	now := clk.Now()

	// 建立超過單批上限（100 筆）的待過期訪客，與少數有效訪客混合，驗證游標分頁不會重複掃描或遺漏。
	inactiveIDs := make([]uuid.UUID, 0, 105)
	for range 105 {
		id := uuid.Must(uuid.NewV7())
		insertGuestAccountRow(t, pool, id, now, nil)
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

	// 已過期的訪客（透過登出立即標記 guest_expired_at），含角色與 session。
	expiredGuest := newGuest(t, m)
	require.NoError(t, m.Logout(ctx, expiredGuest.Token))
	// 另一個已過期的訪客（由鎖定測試使用）。
	lockedGuest := newGuest(t, m)
	require.NoError(t, m.Logout(ctx, lockedGuest.Token))
	// 尚未過期的訪客與會員帳號都必須保留。
	activeGuest := newGuest(t, m)
	_, memberSessID := memberSession(t, pool, now, now.Add(30*24*time.Hour), now.Add(90*24*time.Hour))

	lockTx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = lockTx.Rollback(ctx) }()
	var locked uuid.UUID
	require.NoError(t, lockTx.QueryRow(ctx, `SELECT id FROM identity.accounts WHERE id = $1 FOR UPDATE`, lockedGuest.AccountID).Scan(&locked))

	n, err := m.PurgeExpiredGuests(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, n)

	// expiredGuest 連同角色與 session 皆已刪除；lockedGuest 與 activeGuest、會員仍在。
	var exists bool
	require.NoError(t, pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM identity.accounts WHERE id = $1)`, expiredGuest.AccountID).Scan(&exists))
	require.False(t, exists)
	require.NoError(t, pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM identity.characters WHERE account_id = $1)`, expiredGuest.AccountID).Scan(&exists))
	require.False(t, exists)
	require.NoError(t, pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM identity.sessions WHERE account_id = $1)`, expiredGuest.AccountID).Scan(&exists))
	require.False(t, exists)

	require.NoError(t, pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM identity.accounts WHERE id = $1)`, activeGuest.AccountID).Scan(&exists))
	require.True(t, exists)
	require.NoError(t, pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM identity.sessions WHERE id = $1)`, memberSessID).Scan(&exists))
	require.True(t, exists)

	require.NoError(t, lockTx.Rollback(ctx))

	n2, err := m.PurgeExpiredGuests(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, n2)

	n3, err := m.PurgeExpiredGuests(ctx)
	require.NoError(t, err)
	require.Zero(t, n3)
}

func TestPurgeInactiveSessions_RetentionBoundaryAndSkipLocked(t *testing.T) {
	m, pool, clk := newModule(t)
	ctx := context.Background()
	now := clk.Now()
	cutoff := now.Add(-7 * 24 * time.Hour)

	accountID := uuid.Must(uuid.NewV7())
	_, err := pool.Exec(ctx, `INSERT INTO identity.accounts (id, kind, created_at) VALUES ($1, 'MEMBER', $2)`, accountID, now.Add(-30*24*time.Hour))
	require.NoError(t, err)
	abs := now.Add(60 * 24 * time.Hour)

	// 1. 過期剛好滿 7 天（expires_at == cutoff）→ 應刪除。
	expiredOld := insertSessionRow(t, pool, accountID, cutoff.Add(-time.Hour), cutoff, &abs, nil)
	// 2. 過期未滿 7 天 → 保留。
	expiredRecent := insertSessionRow(t, pool, accountID, cutoff, cutoff.Add(time.Minute), &abs, nil)
	// 3. 撤銷剛好滿 7 天（即使 expires_at 尚未到期）→ 應刪除。
	revokedAtOld := cutoff
	revokedOld := insertSessionRow(t, pool, accountID, cutoff.Add(-time.Hour), now.Add(20*24*time.Hour), &abs, &revokedAtOld)
	// 4. 撤銷未滿 7 天 → 保留。
	revokedAtRecent := cutoff.Add(time.Minute)
	revokedRecent := insertSessionRow(t, pool, accountID, cutoff, now.Add(20*24*time.Hour), &abs, &revokedAtRecent)
	// 5. 仍有效的 session → 保留。
	active := insertSessionRow(t, pool, accountID, now, now.Add(30*24*time.Hour), &abs, nil)
	// 6. 被鎖定中的過期 session → SKIP LOCKED 略過，釋放後才刪除。
	lockedExpired := insertSessionRow(t, pool, accountID, cutoff.Add(-2*time.Hour), cutoff.Add(-time.Hour), &abs, nil)

	lockTx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = lockTx.Rollback(ctx) }()
	var locked uuid.UUID
	require.NoError(t, lockTx.QueryRow(ctx, `SELECT id FROM identity.sessions WHERE id = $1 FOR UPDATE`, lockedExpired).Scan(&locked))

	deleted, err := m.PurgeInactiveSessions(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 2, deleted)

	for _, id := range []uuid.UUID{expiredOld, revokedOld} {
		var exists bool
		require.NoError(t, pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM identity.sessions WHERE id = $1)`, id).Scan(&exists))
		require.False(t, exists, "session %s 應已清除", id)
	}
	for _, id := range []uuid.UUID{expiredRecent, revokedRecent, active, lockedExpired} {
		var exists bool
		require.NoError(t, pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM identity.sessions WHERE id = $1)`, id).Scan(&exists))
		require.True(t, exists, "session %s 應保留", id)
	}

	require.NoError(t, lockTx.Rollback(ctx))

	deleted2, err := m.PurgeInactiveSessions(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 1, deleted2)

	deleted3, err := m.PurgeInactiveSessions(ctx)
	require.NoError(t, err)
	require.Zero(t, deleted3)
}

func TestCleanupExpiredMergeIntents_DeletesExpiredAndSkipsLocked(t *testing.T) {
	m, pool, clk := newModule(t)
	ctx := context.Background()
	now := clk.Now()

	sourceID := uuid.Must(uuid.NewV7())
	targetID := uuid.Must(uuid.NewV7())
	for _, id := range []uuid.UUID{sourceID, targetID} {
		_, err := pool.Exec(ctx, `INSERT INTO identity.accounts (id, kind, created_at) VALUES ($1, 'MEMBER', $2)`, id, now)
		require.NoError(t, err)
	}

	expiredBoundary := insertMergeIntentRow(t, pool, sourceID, targetID, now)
	expiredLocked := insertMergeIntentRow(t, pool, sourceID, targetID, now.Add(-time.Minute))
	validIntent := insertMergeIntentRow(t, pool, sourceID, targetID, now.Add(time.Minute))

	lockTx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = lockTx.Rollback(ctx) }()
	var locked []byte
	require.NoError(t, lockTx.QueryRow(ctx, `SELECT token_hash FROM identity.merge_intents WHERE token_hash = $1 FOR UPDATE`, expiredLocked).Scan(&locked))

	deleted, err := m.CleanupExpiredMergeIntents(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 1, deleted)

	var exists bool
	require.NoError(t, pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM identity.merge_intents WHERE token_hash = $1)`, expiredBoundary).Scan(&exists))
	require.False(t, exists)
	require.NoError(t, pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM identity.merge_intents WHERE token_hash = $1)`, expiredLocked).Scan(&exists))
	require.True(t, exists)
	require.NoError(t, pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM identity.merge_intents WHERE token_hash = $1)`, validIntent).Scan(&exists))
	require.True(t, exists)

	require.NoError(t, lockTx.Rollback(ctx))

	deleted2, err := m.CleanupExpiredMergeIntents(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 1, deleted2)

	deleted3, err := m.CleanupExpiredMergeIntents(ctx)
	require.NoError(t, err)
	require.Zero(t, deleted3)
}

func TestExpireInactiveGuests_ConcurrentTouchPreventsFalseExpiry(t *testing.T) {
	m, pool, clk := newModule(t)
	ctx := context.Background()
	g := newGuest(t, m)

	// 推進至 session 剛到期且超過延展節流間隔，使掃描階段會挑出此訪客。
	clk.Advance(24 * time.Hour)
	now := clk.Now()

	// 模擬另一條 API 交易先鎖住 session 列並延長效期，尚未提交。
	touchTx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = touchTx.Rollback(ctx) }()
	extendedAt := now.Add(24 * time.Hour)
	tag, err := touchTx.Exec(ctx, `
		UPDATE identity.sessions
		SET last_seen_at = $1, expires_at = $2
		WHERE account_id = $3 AND revoked_at IS NULL`,
		now, extendedAt, g.AccountID,
	)
	require.NoError(t, err)
	require.EqualValues(t, 1, tag.RowsAffected())

	type result struct {
		n   int
		err error
	}
	done := make(chan result, 1)
	go func() {
		n, err := m.ExpireInactiveGuests(ctx)
		done <- result{n: n, err: err}
	}()

	// 等待清理交易取得 accounts 列鎖並阻塞在 sessions 列鎖，確保雙方交易確實重疊。
	require.Eventually(t, func() bool {
		var waiting bool
		err := pool.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1 FROM pg_stat_activity
				WHERE datname = current_database() AND wait_event_type = 'Lock'
			)`).Scan(&waiting)
		return err == nil && waiting
	}, 3*time.Second, 10*time.Millisecond)

	require.NoError(t, touchTx.Commit(ctx))

	res := <-done
	require.NoError(t, res.err)
	require.Zero(t, res.n)

	var expiredAt *time.Time
	require.NoError(t, pool.QueryRow(ctx, `SELECT guest_expired_at FROM identity.accounts WHERE id = $1`, g.AccountID).Scan(&expiredAt))
	require.Nil(t, expiredAt, "並發續期成功的訪客不得被誤標為過期")
}

func TestTouch_DoesNotExtendExpiredGuestSession(t *testing.T) {
	m, pool, clk := newModule(t)
	ctx := context.Background()
	g := newGuest(t, m)

	p, err := m.Resolve(ctx, g.Token)
	require.NoError(t, err)
	require.True(t, p.HasSession())

	clk.Advance(15 * time.Minute)
	now := clk.Now()
	_, err = pool.Exec(ctx, `UPDATE identity.accounts SET guest_expired_at = $1 WHERE id = $2`, now, g.AccountID)
	require.NoError(t, err)

	before := readSession(t, pool, p.SessionID)

	ext, err := m.Touch(ctx, p.SessionID)
	require.NoError(t, err)
	require.False(t, ext.Extended)

	after := readSession(t, pool, p.SessionID)
	require.Equal(t, before.expiresAt, after.expiresAt)
}

func TestPurgeInactiveSessions_DeletesAcrossMultipleBatches(t *testing.T) {
	m, pool, clk := newModule(t)
	ctx := context.Background()
	now := clk.Now()
	cutoff := now.Add(-7 * 24 * time.Hour)

	accountID := uuid.Must(uuid.NewV7())
	_, err := pool.Exec(ctx, `INSERT INTO identity.accounts (id, kind, created_at) VALUES ($1, 'MEMBER', $2)`, accountID, now.Add(-30*24*time.Hour))
	require.NoError(t, err)
	abs := now.Add(60 * 24 * time.Hour)

	_, err = pool.Exec(ctx, `
		INSERT INTO identity.sessions (id, token_hash, account_id, created_at, last_seen_at, expires_at, absolute_expires_at)
		SELECT gen_random_uuid(), decode(md5(g::text) || md5((g + 10000)::text), 'hex'), $1, $2, $2, $3, $4
		FROM generate_series(1, 505) AS g`,
		accountID, cutoff.Add(-time.Hour), cutoff.Add(-time.Minute), abs,
	)
	require.NoError(t, err)
	active1 := insertSessionRow(t, pool, accountID, now, now.Add(30*24*time.Hour), &abs, nil)
	active2 := insertSessionRow(t, pool, accountID, now, now.Add(30*24*time.Hour), &abs, nil)

	deleted, err := m.PurgeInactiveSessions(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 505, deleted)

	require.Equal(t, 2, count(t, pool, "sessions"))
	for _, id := range []uuid.UUID{active1, active2} {
		var exists bool
		require.NoError(t, pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM identity.sessions WHERE id = $1)`, id).Scan(&exists))
		require.True(t, exists)
	}
}

func TestCleanupExpiredMergeIntents_DeletesAcrossMultipleBatches(t *testing.T) {
	m, pool, clk := newModule(t)
	ctx := context.Background()
	now := clk.Now()

	sourceID := uuid.Must(uuid.NewV7())
	targetID := uuid.Must(uuid.NewV7())
	for _, id := range []uuid.UUID{sourceID, targetID} {
		_, err := pool.Exec(ctx, `INSERT INTO identity.accounts (id, kind, created_at) VALUES ($1, 'MEMBER', $2)`, id, now)
		require.NoError(t, err)
	}

	_, err := pool.Exec(ctx, `
		INSERT INTO identity.merge_intents (token_hash, source_account_id, target_account_id, expires_at)
		SELECT decode(md5(g::text) || md5((g + 20000)::text), 'hex'), $1, $2, $3
		FROM generate_series(1, 505) AS g`,
		sourceID, targetID, now.Add(-time.Minute),
	)
	require.NoError(t, err)
	valid1 := insertMergeIntentRow(t, pool, sourceID, targetID, now.Add(time.Minute))
	valid2 := insertMergeIntentRow(t, pool, sourceID, targetID, now.Add(2*time.Minute))

	deleted, err := m.CleanupExpiredMergeIntents(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 505, deleted)

	require.Equal(t, 2, count(t, pool, "merge_intents"))
	for _, hash := range [][]byte{valid1, valid2} {
		var exists bool
		require.NoError(t, pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM identity.merge_intents WHERE token_hash = $1)`, hash).Scan(&exists))
		require.True(t, exists)
	}
}
