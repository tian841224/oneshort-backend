//go:build integration

// 用途：建立訪客的整合測試（需要真的 PostgreSQL，執行 `make test-integration`）：
// 成功時三張表的內容、資料庫只存 token 雜湊、職業不存在與已登入時不寫入任何資料、並發建立互不影響。

package identity_test

import (
	"context"
	"io"
	"log/slog"
	"net/netip"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	catalogdata "github.com/tian841224/oneshort-backend/db/catalog"
	"github.com/tian841224/oneshort-backend/internal/catalog"
	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/platform/crypto"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/outbox"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

// newModule 建立 identity 與寫好參照資料的測試資料庫，廣播用不連 Redis 的 fake。
func newModule(t *testing.T) (*identity.Module, *db.Pool, *testkit.Clock) {
	t.Helper()
	pool := newDB(t)
	clk := testkit.NewClock()
	return newInstance(pool, clk, &recordingBroadcaster{}), pool, clk
}

// newDB 建立寫好參照資料的測試資料庫（角色的職業外鍵指向 catalog.job_classes）。
func newDB(t *testing.T) *db.Pool {
	t.Helper()
	pool := testkit.NewDB(t)
	tx := db.NewRunner(pool, db.Hooks{})
	seed, err := catalogdata.Load()
	require.NoError(t, err)
	cat := catalog.New(catalog.Deps{Pool: pool, Tx: tx, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	_, err = cat.SeedCatalog(context.Background(), seed)
	require.NoError(t, err)
	return pool
}

// newInstance 在既有資料庫上建立一個 identity 模組（模擬一個 api 實例，各自有 session 快取）。
func newInstance(pool *db.Pool, clk *testkit.Clock, b identity.SessionBroadcaster) *identity.Module {
	return identity.New(identity.Deps{
		Pool: pool, Tx: db.NewRunner(pool, db.Hooks{}), Clock: clk,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Sessions: b,
		Outbox:    outbox.NewWriter(clk),
		PINPepper: "test-pin-pepper",
	})
}

// recordingBroadcaster 是 SessionBroadcaster 的手寫 fake：記下廣播的 session 與帳號，不連 Redis。
type recordingBroadcaster struct {
	mu                  sync.Mutex
	revoked             []uuid.UUID
	invalidatedAccounts []uuid.UUID
}

func (b *recordingBroadcaster) PublishSessionRevoked(_ context.Context, sessionID uuid.UUID) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.revoked = append(b.revoked, sessionID)
	return nil
}

func (b *recordingBroadcaster) PublishAccountSessionsInvalidated(_ context.Context, accountID uuid.UUID) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.invalidatedAccounts = append(b.invalidatedAccounts, accountID)
	return nil
}

func (b *recordingBroadcaster) sessions() []uuid.UUID {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.revoked)
}

func (b *recordingBroadcaster) accounts() []uuid.UUID {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.invalidatedAccounts)
}

func validInput() identity.CreateGuestInput {
	return identity.CreateGuestInput{
		Name: "  阿明  ", JobClassID: 112, Level: 120,
		UserAgent: "Mozilla/5.0", IP: netip.MustParseAddr("203.0.113.7"),
	}
}

func count(t *testing.T, pool *db.Pool, table string) int {
	t.Helper()
	var n int
	if table == "accounts" {
		var system int
		require.NoError(t, pool.QueryRow(t.Context(), `SELECT count(*) FILTER (WHERE id <> $1),
			count(*) FILTER (WHERE id = $1 AND kind = 'MEMBER' AND is_admin AND pin_hash IS NULL)
			FROM identity.accounts`, uuid.MustParse(systemAdminID)).Scan(&n, &system))
		require.Equal(t, 1, system, "系統管理員須保留，且不計入玩家帳號")
		return n
	}
	require.NoError(t, pool.QueryRow(context.Background(), "SELECT count(*) FROM identity."+table).Scan(&n))
	return n
}

func TestCreateGuest_CreatesAccountCharacterAndSession(t *testing.T) {
	m, pool, clk := newModule(t)
	ctx := context.Background()

	out, err := m.CreateGuest(ctx, principal.Principal{}, validInput())

	require.NoError(t, err)
	require.Equal(t, "阿明", out.Name, "暱稱去除前後空白")
	require.Equal(t, clk.Now().Add(24*time.Hour), out.ExpiresAt)
	require.NotEmpty(t, out.Token)

	var kind string
	var isAdmin bool
	var pinHash *string
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT kind, is_admin, pin_hash FROM identity.accounts WHERE id = $1`, out.AccountID).Scan(&kind, &isAdmin, &pinHash))
	require.Equal(t, "GUEST", kind)
	require.False(t, isAdmin)
	require.Nil(t, pinHash)

	var name string
	var code *string
	var job, lvl int16
	var primary bool
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT name, player_code, job_class_id, level, is_primary FROM identity.characters WHERE id = $1 AND account_id = $2`,
		out.CharacterID, out.AccountID).Scan(&name, &code, &job, &lvl, &primary))
	require.Equal(t, "阿明", name)
	require.Nil(t, code, "訪客角色沒有玩家代碼")
	require.Equal(t, int16(112), job)
	require.Equal(t, int16(120), lvl)
	require.True(t, primary)

	var current uuid.UUID
	var expires time.Time
	var absolute *time.Time
	var ua string
	var ip netip.Addr
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT current_character_id, expires_at, absolute_expires_at, user_agent, ip FROM identity.sessions WHERE token_hash = $1 AND account_id = $2`,
		crypto.HashToken(out.Token), out.AccountID).Scan(&current, &expires, &absolute, &ua, &ip))
	require.Equal(t, out.CharacterID, current)
	require.True(t, out.ExpiresAt.Equal(expires))
	require.Nil(t, absolute, "訪客沒有絕對上限")
	require.Equal(t, "Mozilla/5.0", ua)
	require.Equal(t, netip.MustParseAddr("203.0.113.7"), ip)

	var plain int
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*) FROM identity.sessions WHERE token_hash = convert_to($1, 'UTF8')`, out.Token).Scan(&plain))
	require.Zero(t, plain, "資料庫只存 token 的雜湊")
}

func TestCreateGuest_UnknownJobClassWritesNothing(t *testing.T) {
	m, pool, _ := newModule(t)
	in := validInput()
	in.JobClassID = 101 // 舊編號，參照資料裡沒有

	out, err := m.CreateGuest(context.Background(), principal.Principal{}, in)

	testkit.RequireCode(t, err, identity.ErrProfileInvalid.Code)
	require.Equal(t, identity.GuestSession{}, out, "失敗時回傳零值")
	for _, table := range []string{"accounts", "characters", "sessions"} {
		require.Zerof(t, count(t, pool, table), "%s 不能留下資料", table)
	}
}

func TestCreateGuest_RejectsCallerWithSession(t *testing.T) {
	m, pool, _ := newModule(t)
	id := uuid.MustParse("01938a4e-0000-7000-8000-000000000001")

	for _, p := range []principal.Principal{
		{AccountID: id, Kind: principal.KindGuest, SessionID: id},
		{AccountID: id, Kind: principal.KindMember, SessionID: id},
	} {
		_, err := m.CreateGuest(context.Background(), p, validInput())

		testkit.RequireCode(t, err, identity.ErrAlreadyAuthenticated.Code)
	}
	require.Zero(t, count(t, pool, "accounts"))
}

func TestCreateGuest_InvalidProfileWritesNothing(t *testing.T) {
	m, pool, _ := newModule(t)
	in := validInput()
	in.Level = 0

	_, err := m.CreateGuest(context.Background(), principal.Principal{}, in)

	testkit.RequireCode(t, err, identity.ErrProfileInvalid.Code)
	require.Zero(t, count(t, pool, "accounts"))
}

func TestCreateGuest_ConcurrentCreationsAreIndependent(t *testing.T) {
	m, pool, _ := newModule(t)
	const n = 10
	results := make([]identity.GuestSession, n)

	errs := testkit.RunConcurrently(n, func(i int) error {
		out, err := m.CreateGuest(context.Background(), principal.Principal{}, validInput())
		results[i] = out
		return err
	})

	for _, err := range errs {
		require.NoError(t, err)
	}
	accounts, tokens := map[uuid.UUID]bool{}, map[string]bool{}
	for _, r := range results {
		accounts[r.AccountID] = true
		tokens[r.Token] = true
	}
	require.Len(t, accounts, n)
	require.Len(t, tokens, n)
	for _, table := range []string{"accounts", "characters", "sessions"} {
		require.Equalf(t, n, count(t, pool, table), "%s 每次建立恰好一列", table)
	}
}
