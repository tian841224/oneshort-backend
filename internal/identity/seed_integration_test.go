//go:build integration

// 用途：示範資料寫入（SeedDemo）的整合測試（需要真的 PostgreSQL）：
// 驗證首次建立管理員、一般會員與訪客三種身分與角色（含訪客 24 小時有效 session）、
// 重複執行冪等性、快速登入可用性、既有代碼衝突保護與未先執行 seed-catalog 的外鍵錯誤提示。

package identity_test

import (
	"context"
	"io"
	"log/slog"
	"net/netip"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func TestSeedDemo_CreatesThreeIdentitiesAndIsIdempotent(t *testing.T) {
	m, pool, clk := newModule(t)
	seeder := newDemoSeeder(pool, clk)
	ctx := context.Background()

	counts1, err := seeder.SeedDemo(ctx, identity.DefaultDemoAccounts())
	require.NoError(t, err)
	require.Equal(t, identity.SeedCounts{Accounts: 3, Characters: 4}, counts1)
	require.Equal(t, 3, count(t, pool, "accounts"))
	require.Equal(t, 4, count(t, pool, "characters"))
	require.Equal(t, 1, count(t, pool, "sessions"))

	var assigned int
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(DISTINCT player_code) FROM identity.characters WHERE code IS NOT NULL`).Scan(&assigned))
	require.Equal(t, 3, assigned)

	// 驗證管理員與一般會員都可以直接用 PIN 1234 快速登入，且管理員標記正確。
	adminRes, err := m.QuickLogin(ctx, principal.Principal{}, identity.QuickLoginInput{
		Code: "ADMIN01", PIN: "1234", IP: netip.MustParseAddr("127.0.0.1"),
	})
	require.NoError(t, err)
	require.True(t, adminRes.IsAdmin)
	require.Equal(t, principal.KindMember, adminRes.Kind)

	memberRes, err := m.QuickLogin(ctx, principal.Principal{}, identity.QuickLoginInput{
		Code: "DEMO01", PIN: "1234", IP: netip.MustParseAddr("127.0.0.1"),
	})
	require.NoError(t, err)
	require.False(t, memberRes.IsAdmin)

	memberAltRes, err := m.QuickLogin(ctx, principal.Principal{}, identity.QuickLoginInput{
		Code: "DEMO01B", PIN: "1234", IP: netip.MustParseAddr("127.0.0.1"),
	})
	require.NoError(t, err)
	require.Equal(t, memberRes.AccountID, memberAltRes.AccountID)
	require.False(t, memberAltRes.IsAdmin)

	// 驗證示範訪客無 PIN、無代碼，並附帶 24 小時有效 session，不會立刻被排程清除。
	var (
		guestKind    string
		guestAdmin   bool
		guestPinNull bool
		guestCodeNil bool
		guestExp     time.Time
		guestExpired *time.Time
	)
	err = pool.QueryRow(ctx, `
		SELECT a.kind, a.is_admin, a.pin_hash IS NULL, c.code IS NULL AND c.player_code IS NULL, s.expires_at, a.guest_expired_at
		FROM identity.accounts a
		JOIN identity.characters c ON c.account_id = a.id
		JOIN identity.sessions s ON s.account_id = a.id
		WHERE a.kind = 'GUEST'`,
	).Scan(&guestKind, &guestAdmin, &guestPinNull, &guestCodeNil, &guestExp, &guestExpired)
	require.NoError(t, err)
	require.Equal(t, "GUEST", guestKind)
	require.False(t, guestAdmin)
	require.True(t, guestPinNull)
	require.True(t, guestCodeNil)
	require.Nil(t, guestExpired)
	require.Equal(t, clk.Now().Add(24*time.Hour), guestExp.UTC())

	expiredCount, err := m.ExpireInactiveGuests(ctx)
	require.NoError(t, err)
	require.Zero(t, expiredCount)

	// 重複執行必須完全冪等：不新增帳號、角色或重複建立訪客 session。
	counts2, err := seeder.SeedDemo(ctx, identity.DefaultDemoAccounts())
	require.NoError(t, err)
	require.Equal(t, identity.SeedCounts{}, counts2)
	require.Equal(t, 3, count(t, pool, "accounts"))
	require.Equal(t, 4, count(t, pool, "characters"))
	// 前面 QuickLogin 登入了 3 次，加上原本訪客 1 筆共 4 筆。
	require.Equal(t, 4, count(t, pool, "sessions"))

	// 推進超過 24 小時並執行過期與清除工作後重跑 SeedDemo，只補回示範訪客與新的 24 小時有效 session。
	clk.Advance(25 * time.Hour)
	expiredAfter25h, err := m.ExpireInactiveGuests(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, expiredAfter25h)

	purged, err := m.PurgeExpiredGuests(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, purged)
	require.Equal(t, 2, count(t, pool, "accounts"))
	require.Equal(t, 3, count(t, pool, "characters"))

	counts3, err := seeder.SeedDemo(ctx, identity.DefaultDemoAccounts())
	require.NoError(t, err)
	require.Equal(t, identity.SeedCounts{Accounts: 1, Characters: 1}, counts3)
	require.Equal(t, 3, count(t, pool, "accounts"))
	require.Equal(t, 4, count(t, pool, "characters"))

	var reseededExp time.Time
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT s.expires_at
		FROM identity.accounts a
		JOIN identity.sessions s ON s.account_id = a.id
		WHERE a.kind = 'GUEST'`,
	).Scan(&reseededExp))
	require.Equal(t, clk.Now().Add(24*time.Hour), reseededExp.UTC())
}

func TestSeedDemo_SkipsAccountWhenCodeAlreadyTaken(t *testing.T) {
	m, pool, clk := newModule(t)
	seeder := newDemoSeeder(pool, clk)
	ctx := context.Background()

	// 先讓另一個帳號註冊 DEMO01，模擬資料庫已有手動建立的同代碼帳號。
	_, err := m.QuickLogin(ctx, principal.Principal{}, identity.QuickLoginInput{
		Code: "DEMO01", PlayerCode: "TEST0034", PIN: "5678", Name: ptrStr("既有玩家"), JobClassID: ptrInt16(0), Level: ptrInt(50),
		IP: netip.MustParseAddr("127.0.0.1"),
	})
	require.NoError(t, err)

	counts, err := seeder.SeedDemo(ctx, identity.DefaultDemoAccounts())
	require.NoError(t, err)
	// 管理員（1 角色）與訪客（1 角色）照常寫入，衝突的一般會員整組略過、不留下空帳號。
	require.Equal(t, identity.SeedCounts{Accounts: 2, Characters: 2}, counts)
	require.Equal(t, 3, count(t, pool, "accounts"))
	require.Equal(t, 3, count(t, pool, "characters"))
}

func TestSeedDemo_MissingCatalogReturnsClearError(t *testing.T) {
	pool := testkit.NewDB(t)
	clk := testkit.NewClock()
	m := identity.NewSeeder(identity.SeederDeps{
		Tx:        db.NewRunner(pool, db.Hooks{}),
		Clock:     clk,
		Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
		PINPepper: "test-pin-pepper",
	})

	_, err := m.SeedDemo(context.Background(), identity.DefaultDemoAccounts())
	require.ErrorContains(t, err, "seed-catalog")
	require.Zero(t, count(t, pool, "accounts"))
}

func newDemoSeeder(pool *db.Pool, clk *testkit.Clock) *identity.Seeder {
	return identity.NewSeeder(identity.SeederDeps{
		Tx:        db.NewRunner(pool, db.Hooks{}),
		Clock:     clk,
		Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
		PINPepper: "test-pin-pepper",
	})
}

func ptrStr(v string) *string { return &v }
func ptrInt16(v int16) *int16 { return &v }
func ptrInt(v int) *int       { return &v }
