//go:build integration

// 用途：開發環境免 PIN 登入（CreateDevSession）的整合測試（需要真的 PostgreSQL）：
// 驗證自動建立會員、免 PIN 登入既有帳號、
// 撤銷呼叫者舊 session、軟刪除與封禁阻擋、停用時回 404，以及並發建立同代碼競爭。

package identity_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/netip"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func newDevModule(t *testing.T, allowDev bool) (*identity.Module, *db.Pool, *testkit.Clock, *recordingBroadcaster) {
	t.Helper()
	pool := newDB(t)
	clk := testkit.NewClock()
	b := &recordingBroadcaster{}
	m := identity.New(identity.Deps{
		Pool:             pool,
		Tx:               db.NewRunner(pool, db.Hooks{}),
		Redis:            testkit.NewRedis(t),
		Clock:            clk,
		Logger:           slog.New(slog.NewTextHandler(io.Discard, nil)),
		Sessions:         b,
		PINPepper:        "test-pin-pepper",
		AllowDevSessions: allowDev,
	})
	return m, pool, clk, b
}

func TestCreateDevSession_AutoCreatesAndLogsInExisting(t *testing.T) {
	m, pool, _, b := newDevModule(t, true)
	ctx := context.Background()

	// 第一次呼叫：註冊帳號不存在時以預設顯示資料自動建立一般會員與主角色。
	res1, err := m.CreateDevSession(ctx, principal.Principal{}, identity.CreateDevSessionInput{
		AccountName: " dev1 ",
		UserAgent:   "dev-client",
		IP:          netip.MustParseAddr("127.0.0.1"),
	})
	require.NoError(t, err)
	require.Equal(t, principal.KindMember, res1.Kind)
	var playerCode *string
	require.NoError(t, pool.QueryRow(ctx, `SELECT player_code FROM identity.characters WHERE id = $1`, res1.Character.ID).Scan(&playerCode))
	require.NotNil(t, playerCode)
	require.Regexp(t, "^[A-Z0-9]{6,8}$", *playerCode)
	require.Equal(t, "DEV1", res1.Character.Name)
	require.Equal(t, int16(0), res1.Character.JobClassID)
	require.Equal(t, int16(100), res1.Character.Level)
	require.NotEmpty(t, res1.Token)

	p1, err := m.Resolve(ctx, res1.Token)
	require.NoError(t, err)
	require.Equal(t, res1.AccountID, p1.AccountID)
	require.Equal(t, res1.Character.ID, p1.CharacterID)

	// 第二次呼叫：帶入已登入身分登入既有帳號並撤銷舊 session。
	res2, err := m.CreateDevSession(ctx, p1, identity.CreateDevSessionInput{
		AccountName: "DEV1",
	})
	require.NoError(t, err)
	require.Equal(t, res1.AccountID, res2.AccountID)
	require.Contains(t, b.sessions(), p1.SessionID)

	oldP, err := m.Resolve(ctx, res1.Token)
	require.NoError(t, err)
	require.False(t, oldP.HasSession())

	newP, err := m.Resolve(ctx, res2.Token)
	require.NoError(t, err)
	require.True(t, newP.HasSession())

	// 第三次呼叫：自動建立自訂資料的新帳號，並撤銷前一個呼叫者 session。
	customName := "  測試勇者  "
	customJob := int16(112)
	customLevel := 200
	res3, err := m.CreateDevSession(ctx, newP, identity.CreateDevSessionInput{
		AccountName: "DEVADM",
		Name:        &customName,
		JobClassID:  &customJob,
		Level:       &customLevel,
	})
	require.NoError(t, err)
	require.NotEqual(t, res1.AccountID, res3.AccountID)
	require.Equal(t, "測試勇者", res3.Character.Name)
	require.Equal(t, int16(112), res3.Character.JobClassID)
	require.Equal(t, int16(200), res3.Character.Level)
	require.Contains(t, b.sessions(), newP.SessionID)

	// 有註冊帳號就一定有 PIN，自動建立的會員也能走正式登入。
	login, err := m.QuickLogin(ctx, principal.Principal{}, identity.QuickLoginInput{
		Intent: identity.QuickLoginIntentLogin, AccountName: "DEV1", PIN: "1234", IP: netip.MustParseAddr("127.0.0.1"),
	})
	require.NoError(t, err)
	require.Equal(t, res1.AccountID, login.AccountID)
	require.Equal(t, res1.Character.ID, login.Character.ID)
}

func TestCreateDevSession_RejectsDisabledAndBanned(t *testing.T) {
	ctx := context.Background()

	disabledMod, poolDisabled, _, _ := newDevModule(t, false)
	_, err := disabledMod.CreateDevSession(ctx, principal.Principal{}, identity.CreateDevSessionInput{AccountName: "NOPE"})
	testkit.RequireCode(t, err, apperr.CodeRequestNotFound)
	require.Zero(t, count(t, poolDisabled, "accounts"))

	m, pool, clk, b := newDevModule(t, true)
	now := clk.Now()

	// 先正常登入後再測試軟刪除與封禁。
	res, err := m.CreateDevSession(ctx, principal.Principal{}, identity.CreateDevSessionInput{AccountName: "BANME"})
	require.NoError(t, err)

	// 角色全部停用時仍可登入，但沒有目前角色。
	_, err = pool.Exec(ctx, `UPDATE identity.characters SET deleted_at = $1 WHERE id = $2`, now, res.Character.ID)
	require.NoError(t, err)
	withoutCharacter, err := m.CreateDevSession(ctx, principal.Principal{}, identity.CreateDevSessionInput{AccountName: "BANME"})
	require.NoError(t, err)
	require.Equal(t, res.AccountID, withoutCharacter.AccountID)
	require.Nil(t, withoutCharacter.Character)

	// 恢復角色並加上有效封禁：拒絕登入且撤銷該帳號所有 session。
	_, err = pool.Exec(ctx, `UPDATE identity.characters SET deleted_at = NULL WHERE id = $1`, res.Character.ID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO identity.auth_identities (id, account_id, provider, subject, created_at) VALUES ($1, $2, 'DISCORD', 'dc-ban', $3)`,
		uuid.Must(uuid.NewV7()), res.AccountID, now)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO identity.bans (id, provider, subject, reason, created_at) VALUES ($1, 'DISCORD', 'dc-ban', 'test', $2)`,
		uuid.Must(uuid.NewV7()), now)
	require.NoError(t, err)

	_, err = m.CreateDevSession(ctx, principal.Principal{}, identity.CreateDevSessionInput{AccountName: "BANME"})
	testkit.RequireCode(t, err, identity.ErrAccountBanned.Code)
	p, err := m.Resolve(ctx, res.Token)
	require.NoError(t, err)
	require.False(t, p.HasSession())
	require.NotEmpty(t, b.sessions())
}

func TestCreateDevSession_ConcurrentSameAccountName(t *testing.T) {
	m, pool, _, _ := newDevModule(t, true)
	ctx := context.Background()

	errs := testkit.RunConcurrently(6, func(_ int) error {
		_, err := m.CreateDevSession(ctx, principal.Principal{}, identity.CreateDevSessionInput{
			AccountName: "RACE1",
		})
		return err
	})

	var succeeded, taken int
	for _, err := range errs {
		switch {
		case err == nil:
			succeeded++
		case errors.Is(err, identity.ErrAccountNameTaken):
			taken++
		default:
			t.Fatalf("非預期錯誤: %v", err)
		}
	}

	require.GreaterOrEqual(t, succeeded, 1)
	require.Equal(t, 6, succeeded+taken)
	require.Equal(t, 1, count(t, pool, "accounts"))
	require.Equal(t, 1, count(t, pool, "characters"))
}

func TestCreateDevSession_GuestCallerExpiresOnSwitch(t *testing.T) {
	m, pool, _, b := newDevModule(t, true)
	ctx := context.Background()

	// 訪客切換到新建立與既有開發帳號時，原訪客帳號應一併標記過期。
	for _, targetName := range []string{"SWNEW", "SWEXIST"} {
		if targetName == "SWEXIST" {
			_, err := m.CreateDevSession(ctx, principal.Principal{}, identity.CreateDevSessionInput{AccountName: targetName})
			require.NoError(t, err)
		}
		guest := newGuest(t, m)
		guestP, err := m.Resolve(ctx, guest.Token)
		require.NoError(t, err)

		_, err = m.CreateDevSession(ctx, guestP, identity.CreateDevSessionInput{AccountName: targetName})
		require.NoError(t, err)

		afterGuestP, err := m.Resolve(ctx, guest.Token)
		require.NoError(t, err)
		require.False(t, afterGuestP.HasSession())
		require.Contains(t, b.sessions(), guestP.SessionID)

		var expired bool
		require.NoError(t, pool.QueryRow(ctx, `SELECT guest_expired_at IS NOT NULL FROM identity.accounts WHERE id = $1`, guest.AccountID).Scan(&expired))
		require.True(t, expired)
	}
}

func TestCreateDevSession_ReadsClockAfterAccountLock(t *testing.T) {
	m, pool, clk, _ := newDevModule(t, true)
	ctx := context.Background()
	first, err := m.CreateDevSession(ctx, principal.Principal{}, identity.CreateDevSessionInput{AccountName: "LOCK1"})
	require.NoError(t, err)

	blocker, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = blocker.Rollback(ctx) }()
	var blockerPID int
	require.NoError(t, blocker.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&blockerPID))
	_, err = blocker.Exec(ctx, `SELECT 1 FROM identity.accounts WHERE id = $1 FOR UPDATE`, first.AccountID)
	require.NoError(t, err)

	type outcome struct {
		res identity.DevSessionResult
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		res, err := m.CreateDevSession(ctx, principal.Principal{}, identity.CreateDevSessionInput{AccountName: "LOCK1"})
		done <- outcome{res, err}
	}()
	banWaitForBlocker(t, pool, blockerPID)
	clk.Advance(time.Hour)
	require.NoError(t, blocker.Commit(ctx))

	got := <-done
	require.NoError(t, got.err)
	require.True(t, clk.Now().Add(30*24*time.Hour).Equal(got.res.ExpiresAt), "session 期限要以取得帳號鎖後的時間計算")
	fields := testkit.SessionFields(t, testkit.NewRedis(t), sessionIDOf(t, m, got.res.Token))
	require.Equal(t, strconv.FormatInt(clk.Now().UnixMicro(), 10), fields["created"])
}

func TestCreateDevSession_DropsSessionOfEndedAccount(t *testing.T) {
	m, pool, clk, _ := newDevModule(t, true)
	g := newGuest(t, m)
	p := principalOf(t, m, g.Token)
	_, err := pool.Exec(t.Context(), `UPDATE identity.accounts SET guest_expired_at = $2 WHERE id = $1`, g.AccountID, clk.Now())
	require.NoError(t, err)
	member, err := m.CreateDevSession(t.Context(), principal.Principal{}, identity.CreateDevSessionInput{AccountName: "DEVDROP"})
	require.NoError(t, err)
	require.NotEmpty(t, member.Token)

	_, err = m.CreateDevSession(t.Context(), p, identity.CreateDevSessionInput{AccountName: "DEVDROP"})

	testkit.RequireCode(t, err, apperr.CodeAccessSessionRequired)
	stale, err := m.Resolve(t.Context(), g.Token)
	require.NoError(t, err)
	require.True(t, stale.IsAnonymous(), "殘留的 session 已清除，下次登入不再被擋")
}
