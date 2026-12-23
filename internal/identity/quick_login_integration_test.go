//go:build integration

// 用途：快速登入的整合測試（需要真的 PostgreSQL）：狀態查詢（含不揭露軟刪除）、註冊、
// 訪客原地升級與防 session fixation、登入與切換帳號、訪客離開、所有角色停用後仍可登入、
// 封禁撤銷、三層 PIN 錯誤節流濫用情境與並發唯一約束競爭。

package identity_test

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/kernel/opt"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/crypto"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

type recordingPINObserver struct {
	mu        sync.Mutex
	failures  int
	throttled []string
}

func (o *recordingPINObserver) ObservePINFailure() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.failures++
}

func (o *recordingPINObserver) ObservePINThrottled(layer string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.throttled = append(o.throttled, layer)
}

func (o *recordingPINObserver) stats() (int, []string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	cp := make([]string, len(o.throttled))
	copy(cp, o.throttled)
	return o.failures, cp
}

func newQuickLoginModule(t *testing.T) (*identity.Module, *db.Pool, *testkit.Clock, *recordingBroadcaster, *recordingPINObserver) {
	t.Helper()
	pool := newDB(t)
	clk := testkit.NewClock()
	b := &recordingBroadcaster{}
	obs := &recordingPINObserver{}
	rdb := testkit.NewRedis(t)
	m := identity.New(identity.Deps{
		Pool:              pool,
		Tx:                db.NewRunner(pool, db.Hooks{}),
		Redis:             rdb,
		Clock:             clk,
		Logger:            slog.New(slog.NewTextHandler(io.Discard, nil)),
		Sessions:          b,
		PINMetrics:        obs,
		PINPepper:         "test-pin-pepper",
		PINThrottlePrefix: uniqueThrottlePrefix(t, rdb),
	})
	return m, pool, clk, b, obs
}

// quickRegisterInput 是訪客以快速註冊升級的輸入，只有訪客可以附帶角色資料。
func quickRegisterInput(accountName, pin, name string) identity.QuickLoginInput {
	in := accountRegisterInput(accountName, pin)
	job, lvl, playerCode := int16(112), 120, uuid.NewString()[:8]
	in.PlayerCode, in.Name, in.JobClassID, in.Level = &playerCode, &name, &job, &lvl
	return in
}

// accountRegisterInput 是未登入者或會員註冊新帳號的輸入。
func accountRegisterInput(accountName, pin string) identity.QuickLoginInput {
	return identity.QuickLoginInput{
		Intent: identity.QuickLoginIntentRegister, AccountName: accountName, PIN: pin,
		UserAgent: "Mozilla/5.0", IP: netip.MustParseAddr("203.0.113.10"),
	}
}

// registerMember 註冊會員並建立第一隻角色，回傳的 Character 是該角色。
func registerMember(t *testing.T, m *identity.Module, accountName, pin, name string) identity.QuickLoginResult {
	t.Helper()
	return registerMemberWithCharacter(t, m, accountName, pin, name, 112, 120)
}

func registerMemberWithCharacter(t *testing.T, m *identity.Module, accountName, pin, name string, job int16, lvl int) identity.QuickLoginResult {
	t.Helper()
	ctx := context.Background()
	res, err := m.QuickLogin(ctx, principal.Principal{}, accountRegisterInput(accountName, pin))
	require.NoError(t, err)
	require.Nil(t, res.Character)
	p, err := m.Resolve(ctx, res.Token)
	require.NoError(t, err)
	ch, err := m.CreateCharacter(ctx, p, identity.CreateCharacterInput{
		PlayerCode: uuid.NewString()[:8], Name: name, JobClassID: job, Level: lvl,
	})
	require.NoError(t, err)
	res.Character = &identity.LoginCharacter{
		ID: ch.ID, PlayerCode: ch.PlayerCode, Name: ch.Name, JobClassID: ch.JobClassID, Level: ch.Level,
	}
	return res
}

func TestGetQuickLoginStatus(t *testing.T) {
	m, pool, clk, _, _ := newQuickLoginModule(t)
	ctx := context.Background()

	// 未使用的帳號（含前後空白與小寫正規化）
	st, err := m.GetQuickLoginStatus(ctx, "  ab12  ")
	require.NoError(t, err)
	require.Equal(t, "AB12", st.AccountName)
	require.Equal(t, identity.QuickLoginStatusAvailable, st.Status)

	reg := registerMember(t, m, "pin1", "1234", "大明")
	st, err = m.GetQuickLoginStatus(ctx, "PIN1")
	require.NoError(t, err)
	require.Equal(t, identity.QuickLoginStatusRequiresPIN, st.Status)

	// 玩家代碼不是登入帳號，查詢時不透露它有人使用
	st, err = m.GetQuickLoginStatus(ctx, *reg.Character.PlayerCode)
	require.NoError(t, err)
	require.Equal(t, identity.QuickLoginStatusAvailable, st.Status)

	// 角色停用不影響帳號狀態
	_, err = pool.Exec(ctx, `UPDATE identity.characters SET deleted_at = $2 WHERE id = $1`, reg.Character.ID, clk.Now())
	require.NoError(t, err)
	st, err = m.GetQuickLoginStatus(ctx, "pin1")
	require.NoError(t, err)
	require.Equal(t, identity.QuickLoginStatusRequiresPIN, st.Status)
}

func TestQuickLogin_RegisterCreatesMemberAndSession(t *testing.T) {
	m, pool, clk, _, _ := newQuickLoginModule(t)
	ctx := context.Background()

	res, err := m.QuickLogin(ctx, principal.Principal{}, accountRegisterInput("  hero1  ", "1234"))

	require.NoError(t, err)
	require.Equal(t, principal.KindMember, res.Kind)
	require.Nil(t, res.Character)
	require.Nil(t, res.GuestEnded)
	require.Equal(t, clk.Now().Add(30*24*time.Hour), res.ExpiresAt)
	require.Equal(t, clk.Now().Add(90*24*time.Hour), res.AbsoluteExpiresAt)
	require.Equal(t, 90*24*time.Hour, res.CookieMaxAge)
	require.NotEmpty(t, res.Token)

	var kind, accountName, pinHash string
	var upgradedAt *time.Time
	require.NoError(t, pool.QueryRow(ctx, `SELECT kind, account_name, pin_hash, upgraded_at FROM identity.accounts WHERE id = $1`, res.AccountID).Scan(&kind, &accountName, &pinHash, &upgradedAt))
	require.Equal(t, "MEMBER", kind)
	require.Equal(t, "HERO1", accountName)
	require.Nil(t, upgradedAt)
	require.NotContains(t, pinHash, "1234")
	ok, err := crypto.VerifyPIN("1234", "test-pin-pepper", pinHash)
	require.NoError(t, err)
	require.True(t, ok)
	require.Zero(t, count(t, pool, "characters"))

	// 非訪客附帶角色資料，或沒有指定用途，都不寫入任何資料
	_, err = m.QuickLogin(ctx, principal.Principal{}, quickRegisterInput("NEW2", "1234", "阿明"))
	testkit.RequireCode(t, err, apperr.CodeRequestValidationFailed)
	noIntent := accountRegisterInput("NEW3", "1234")
	noIntent.Intent = ""
	_, err = m.QuickLogin(ctx, principal.Principal{}, noIntent)
	testkit.RequireCode(t, err, apperr.CodeRequestValidationFailed)
	require.Equal(t, 1, count(t, pool, "accounts"))
}

func TestQuickLogin_UpgradesGuestInPlaceAndRotatesSession(t *testing.T) {
	m, pool, clk, b, _ := newQuickLoginModule(t)
	ctx := context.Background()

	g := newGuest(t, m)
	gp, err := m.Resolve(ctx, g.Token)
	require.NoError(t, err)
	clk.Advance(10 * time.Minute)

	in := quickRegisterInput("upg01", "5678", "升級後")
	res, err := m.QuickLogin(ctx, gp, in)

	require.NoError(t, err)
	require.Equal(t, g.AccountID, res.AccountID, "原地升級沿用原帳號 ID")
	require.Equal(t, g.CharacterID, res.Character.ID, "原地升級沿用訪客角色 ID")
	require.Equal(t, strings.ToUpper(*in.PlayerCode), *res.Character.PlayerCode)
	require.Equal(t, "升級後", res.Character.Name)
	require.Equal(t, int16(112), res.Character.JobClassID)
	require.Equal(t, int16(120), res.Character.Level)
	require.Nil(t, res.GuestEnded)
	require.NotEqual(t, g.Token, res.Token)

	var kind string
	var upgradedAt *time.Time
	require.NoError(t, pool.QueryRow(ctx, `SELECT kind, upgraded_at FROM identity.accounts WHERE id = $1`, g.AccountID).Scan(&kind, &upgradedAt))
	require.Equal(t, "MEMBER", kind)
	require.NotNil(t, upgradedAt)
	require.True(t, clk.Now().Equal(*upgradedAt))

	// 舊訪客 session 必須立即撤銷並廣播，防止 session fixation
	require.Equal(t, []uuid.UUID{gp.SessionID}, b.sessions())
	oldP, err := m.Resolve(ctx, g.Token)
	require.NoError(t, err)
	require.True(t, oldP.IsAnonymous(), "舊訪客 token 立即失效")

	newP, err := m.Resolve(ctx, res.Token)
	require.NoError(t, err)
	require.True(t, newP.IsMember())
	require.Equal(t, g.AccountID, newP.AccountID)
	require.Equal(t, g.CharacterID, newP.CharacterID)

	// 若以已撤銷的舊 Principal（模擬快取滯後）再次升級，應回傳 401 且不得建立新帳號
	_, err = m.QuickLogin(ctx, gp, quickRegisterInput("upg02", "5678", "重試"))
	testkit.RequireCode(t, err, apperr.CodeAccessSessionRequired)
	require.Equal(t, 1, count(t, pool, "accounts"))
}

func TestQuickLogin_LoginSelectsPrimaryCharacterAndSwitchAccount(t *testing.T) {
	m, pool, clk, b, _ := newQuickLoginModule(t)
	ctx := context.Background()

	memberA := registerMember(t, m, "HERO1", "1111", "主角色")
	subCharID := uuid.Must(uuid.NewV7())
	_, err := pool.Exec(ctx, `
		INSERT INTO identity.characters (id, account_id, player_code, name, job_class_id, level, is_primary, created_at, updated_at)
		VALUES ($1, $2, 'HEROSUB2', '副角色', 0, 50, false, $3, $3)`,
		subCharID, memberA.AccountID, clk.Now())
	require.NoError(t, err)

	// 玩家代碼不能登入
	_, err = m.QuickLogin(ctx, principal.Principal{}, identity.QuickLoginInput{
		Intent: identity.QuickLoginIntentLogin, AccountName: "HEROSUB2", PIN: "1111", IP: netip.MustParseAddr("203.0.113.11"),
	})
	testkit.RequireCode(t, err, identity.ErrInvalidCredentials.Code)

	login := func() identity.QuickLoginResult {
		t.Helper()
		res, err := m.QuickLogin(ctx, principal.Principal{}, identity.QuickLoginInput{
			Intent: identity.QuickLoginIntentLogin, AccountName: " hero1 ", PIN: "1111", IP: netip.MustParseAddr("203.0.113.11"),
		})
		require.NoError(t, err)
		require.Equal(t, memberA.AccountID, res.AccountID)
		return res
	}
	loginA := login()
	require.Equal(t, memberA.Character.ID, loginA.Character.ID)

	// 切換角色會改變主角色，下次登入選用新的主角色
	pA, err := m.Resolve(ctx, loginA.Token)
	require.NoError(t, err)
	_, err = m.SwitchSessionCharacter(ctx, pA, subCharID)
	require.NoError(t, err)
	loginA = login()
	require.Equal(t, subCharID, loginA.Character.ID)
	require.Equal(t, "HEROSUB2", *loginA.Character.PlayerCode)

	// 會員 B 登入並切換到會員 A：撤銷會員 B 的目前 session、不合併資料
	memberB := registerMember(t, m, "MEMB1", "2222", "會員B")
	pB, err := m.Resolve(ctx, memberB.Token)
	require.NoError(t, err)

	switched, err := m.QuickLogin(ctx, pB, identity.QuickLoginInput{
		Intent: identity.QuickLoginIntentLogin, AccountName: "HERO1", PIN: "1111", IP: netip.MustParseAddr("203.0.113.12"),
	})
	require.NoError(t, err)
	require.Equal(t, memberA.AccountID, switched.AccountID)
	require.Nil(t, switched.GuestEnded, "會員切換帳號不走訪客離開")
	require.Contains(t, b.sessions(), pB.SessionID)

	resolvedB, err := m.Resolve(ctx, memberB.Token)
	require.NoError(t, err)
	require.True(t, resolvedB.IsAnonymous(), "舊會員 session 已撤銷")
	require.Equal(t, 2, count(t, pool, "accounts"), "兩個會員帳號都保留")
}

func TestQuickLogin_EndsGuestOnExistingAccountLogin(t *testing.T) {
	m, pool, _, b, _ := newQuickLoginModule(t)
	ctx := context.Background()

	member := registerMember(t, m, "TARGET1", "9999", "目標")
	g := newGuest(t, m)
	gp, err := m.Resolve(ctx, g.Token)
	require.NoError(t, err)

	res, err := m.QuickLogin(ctx, gp, identity.QuickLoginInput{
		Intent: identity.QuickLoginIntentLogin, AccountName: "target1", PIN: "9999", IP: netip.MustParseAddr("203.0.113.13"),
	})

	require.NoError(t, err)
	require.Equal(t, member.AccountID, res.AccountID)
	require.NotNil(t, res.GuestEnded)
	require.False(t, res.GuestEnded.LeftParty)
	require.Zero(t, res.GuestEnded.CancelledApplications)
	var expired bool
	require.NoError(t, pool.QueryRow(ctx, `SELECT guest_expired_at IS NOT NULL FROM identity.accounts WHERE id=$1 AND kind='GUEST'`, g.AccountID).Scan(&expired))
	require.True(t, expired)
	require.Contains(t, b.sessions(), gp.SessionID)
	oldGuest, err := m.Resolve(ctx, g.Token)
	require.NoError(t, err)
	require.True(t, oldGuest.IsAnonymous())
}

func TestQuickLogin_AllCharactersDeactivated(t *testing.T) {
	m, _, _, _, _ := newQuickLoginModule(t)
	ctx := context.Background()

	// 所有角色都停用時：錯 PIN 照樣驗證失敗；PIN 正確就登入帳號，但不選目前角色
	reg := registerMember(t, m, "DEL0", "4321", "主角")
	regP, err := m.Resolve(ctx, reg.Token)
	require.NoError(t, err)
	deletedID := reg.Character.ID
	require.NoError(t, m.DeleteCharacter(ctx, regP, deletedID))
	rdb := testkit.NewRedis(t)
	sessionsBefore := testkit.AccountSessions(t, rdb, reg.AccountID)
	require.Len(t, sessionsBefore, 1)

	_, err = m.QuickLogin(ctx, principal.Principal{}, identity.QuickLoginInput{
		Intent: identity.QuickLoginIntentLogin, AccountName: "DEL0", PIN: "0000", IP: netip.MustParseAddr("203.0.113.14"),
	})
	testkit.RequireCode(t, err, identity.ErrInvalidCredentials.Code)
	require.Equal(t, sessionsBefore, testkit.AccountSessions(t, rdb, reg.AccountID), "錯 PIN 不得寫入新 session")

	res, err := m.QuickLogin(ctx, principal.Principal{}, identity.QuickLoginInput{
		Intent: identity.QuickLoginIntentLogin, AccountName: "DEL0", PIN: "4321", IP: netip.MustParseAddr("203.0.113.14"),
	})
	require.NoError(t, err)
	require.Equal(t, reg.AccountID, res.AccountID)
	require.Nil(t, res.Character)

	p, err := m.Resolve(ctx, res.Token)
	require.NoError(t, err)
	require.True(t, p.IsMember())
	require.Equal(t, uuid.Nil, p.CharacterID)
	me, err := m.GetMe(ctx, p)
	require.NoError(t, err)
	require.Nil(t, me.Character)

	// 刪除已釋放玩家代碼，登入後須先補填才能重新啟用與切換。
	_, err = m.UpdateCharacter(ctx, p, identity.UpdateCharacterInput{CharacterID: deletedID, IsActive: opt.Of(true)})
	testkit.RequireCode(t, err, identity.ErrPlayerCodeInvalid.Code)
	reactivated, err := m.UpdateCharacter(ctx, p, identity.UpdateCharacterInput{
		CharacterID: deletedID, IsActive: opt.Of(true), PlayerCode: opt.Of("RETURN01"),
	})
	require.NoError(t, err)
	require.True(t, reactivated.IsActive)
	switched, err := m.SwitchSessionCharacter(ctx, p, deletedID)
	require.NoError(t, err)
	require.True(t, switched.IsPrimary)
	me, err = m.GetMe(ctx, p)
	require.NoError(t, err)
	require.NotNil(t, me.Character)
	require.Equal(t, deletedID, me.Character.ID)
}

func TestQuickLogin_BanChecksAndSessionRevocation(t *testing.T) {
	m, pool, clk, b, _ := newQuickLoginModule(t)
	ctx := context.Background()

	reg := registerMember(t, m, "BAN1", "1234", "受測")
	_, err := pool.Exec(ctx, `INSERT INTO identity.auth_identities (id, account_id, provider, subject, created_at) VALUES ($1, $2, 'DISCORD', 'dc-ban-1', $3)`,
		uuid.Must(uuid.NewV7()), reg.AccountID, clk.Now())
	require.NoError(t, err)
	banID := uuid.Must(uuid.NewV7())
	until := clk.Now().Add(time.Hour)
	_, err = pool.Exec(ctx, `INSERT INTO identity.bans (id, provider, subject, reason, banned_until, created_at) VALUES ($1, 'DISCORD', 'dc-ban-1', '違規', $2, $3)`,
		banID, &until, clk.Now())
	require.NoError(t, err)

	// 訪客帶著被封禁帳號的密碼登入：被拒絕、撤銷目標所有 session，但不得刪除訪客帳號
	g := newGuest(t, m)
	gp, err := m.Resolve(ctx, g.Token)
	require.NoError(t, err)

	_, err = m.QuickLogin(ctx, gp, identity.QuickLoginInput{
		Intent: identity.QuickLoginIntentLogin, AccountName: "BAN1", PIN: "1234", IP: netip.MustParseAddr("203.0.113.15"),
	})
	testkit.RequireCode(t, err, identity.ErrAccountBanned.Code)

	existingResolved, err := m.Resolve(ctx, reg.Token)
	require.NoError(t, err)
	require.True(t, existingResolved.IsAnonymous(), "命中封禁後原帳號的 session 必須被撤銷")
	require.NotEmpty(t, b.sessions())

	var guestCount int
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM identity.accounts WHERE id = $1`, g.AccountID).Scan(&guestCount))
	require.Equal(t, 1, guestCount, "被封禁拒絕時不得刪除訪客帳號")

	// 封禁過期後允許登入
	clk.Advance(time.Hour + time.Second)
	okRes, err := m.QuickLogin(ctx, principal.Principal{}, identity.QuickLoginInput{
		Intent: identity.QuickLoginIntentLogin, AccountName: "BAN1", PIN: "1234", IP: netip.MustParseAddr("203.0.113.15"),
	})
	require.NoError(t, err)
	require.Equal(t, reg.AccountID, okRes.AccountID)

	// 永久封禁，解除（lifted_at）後也允許登入
	permBanID := uuid.Must(uuid.NewV7())
	_, err = pool.Exec(ctx, `INSERT INTO identity.bans (id, provider, subject, reason, created_at) VALUES ($1, 'DISCORD', 'dc-ban-1', '永久', $2)`,
		permBanID, clk.Now())
	require.NoError(t, err)
	_, err = m.QuickLogin(ctx, principal.Principal{}, identity.QuickLoginInput{
		Intent: identity.QuickLoginIntentLogin, AccountName: "BAN1", PIN: "1234", IP: netip.MustParseAddr("203.0.113.15"),
	})
	testkit.RequireCode(t, err, identity.ErrAccountBanned.Code)

	_, err = pool.Exec(ctx, `UPDATE identity.bans SET lifted_at = $2 WHERE id = $1`, permBanID, clk.Now())
	require.NoError(t, err)
	_, err = m.QuickLogin(ctx, principal.Principal{}, identity.QuickLoginInput{
		Intent: identity.QuickLoginIntentLogin, AccountName: "BAN1", PIN: "1234", IP: netip.MustParseAddr("203.0.113.15"),
	})
	require.NoError(t, err)
}

func TestQuickLogin_PINThrottlingThreeLayers(t *testing.T) {
	m, _, clk, _, obs := newQuickLoginModule(t)
	ctx := context.Background()

	target := registerMember(t, m, "VICTIM1", "7777", "本人")
	otherAcct := registerMember(t, m, "OTHER1", "8888", "其他")
	attackerIP := netip.MustParseAddr("2001:db8:abcd:0001:0000::1")
	attackerSame64 := netip.MustParseAddr("2001:db8:abcd:0001:ffff::9")
	victimIP := netip.MustParseAddr("203.0.113.99")

	// 來源×帳號：前 4 次失敗（穿插大小寫與空白、同一 /64 不同尾碼）回 INVALID_CREDENTIALS，第 5 次觸發鎖定
	for i := range 4 {
		code := "victim1"
		if i%2 == 1 {
			code = "  VICTIM1  "
		}
		ip := attackerIP
		if i == 2 {
			ip = attackerSame64
		}
		_, err := m.QuickLogin(ctx, principal.Principal{}, identity.QuickLoginInput{Intent: identity.QuickLoginIntentLogin, AccountName: code, PIN: "0000", IP: ip})
		testkit.RequireCode(t, err, identity.ErrInvalidCredentials.Code)
	}
	_, err := m.QuickLogin(ctx, principal.Principal{}, identity.QuickLoginInput{Intent: identity.QuickLoginIntentLogin, AccountName: "VICTIM1", PIN: "0000", IP: attackerSame64})
	testkit.RequireCode(t, err, identity.ErrTooManyAttempts.Code)
	ae, ok := apperr.As(err)
	require.True(t, ok)
	require.Equal(t, 15*time.Minute, ae.RetryAfter)

	// 已被鎖後就算送對 PIN 也會被擋下（且不會額外增加 pinFailures）
	_, err = m.QuickLogin(ctx, principal.Principal{}, identity.QuickLoginInput{Intent: identity.QuickLoginIntentLogin, AccountName: "VICTIM1", PIN: "7777", IP: attackerIP})
	testkit.RequireCode(t, err, identity.ErrTooManyAttempts.Code)

	// 本人從另一個 IP 仍可正常登入
	res, err := m.QuickLogin(ctx, principal.Principal{}, identity.QuickLoginInput{Intent: identity.QuickLoginIntentLogin, AccountName: "VICTIM1", PIN: "7777", IP: victimIP})
	require.NoError(t, err)
	require.Equal(t, target.AccountID, res.AccountID)

	// 來源層：過 15 分鐘後 src_acct 解鎖；在 1 小時內再對其他帳號與本人噴灑
	// 先對 OTHER1 錯 4 次 → 成功登入一次（只清除 OTHER1 的 src_acct，不清除 src），累計 src 失敗 5+4=9 次
	clk.Advance(16 * time.Minute)
	for range 4 {
		_, err := m.QuickLogin(ctx, principal.Principal{}, identity.QuickLoginInput{Intent: identity.QuickLoginIntentLogin, AccountName: "OTHER1", PIN: "0000", IP: attackerIP})
		testkit.RequireCode(t, err, identity.ErrInvalidCredentials.Code)
	}
	res2, err := m.QuickLogin(ctx, principal.Principal{}, identity.QuickLoginInput{Intent: identity.QuickLoginIntentLogin, AccountName: "OTHER1", PIN: "8888", IP: attackerIP})
	require.NoError(t, err)
	require.Equal(t, otherAcct.AccountID, res2.AccountID)

	// 接著再對另外三個帳號各錯 3～4 次，累積到達 src 層第 20 次失敗時直接觸發來源鎖定 1 小時
	registerMember(t, m, "SPRAY1", "1111", "一")
	registerMember(t, m, "SPRAY2", "1111", "二")
	registerMember(t, m, "SPRAY3", "1111", "三")
	codes := []string{
		"SPRAY1", "SPRAY1", "SPRAY1", "SPRAY1",
		"SPRAY2", "SPRAY2", "SPRAY2", "SPRAY2",
		"SPRAY3", "SPRAY3",
	}
	for _, c := range codes {
		_, err := m.QuickLogin(ctx, principal.Principal{}, identity.QuickLoginInput{Intent: identity.QuickLoginIntentLogin, AccountName: c, PIN: "0000", IP: attackerIP})
		testkit.RequireCode(t, err, identity.ErrInvalidCredentials.Code)
	}
	// 5(VICTIM1) + 4(OTHER1) + 10(SPRAY1..3) = 19；第 20 次應鎖定來源 1 小時
	_, err = m.QuickLogin(ctx, principal.Principal{}, identity.QuickLoginInput{Intent: identity.QuickLoginIntentLogin, AccountName: "SPRAY3", PIN: "0000", IP: attackerIP})
	testkit.RequireCode(t, err, identity.ErrTooManyAttempts.Code)
	ae, _ = apperr.As(err)
	require.Equal(t, time.Hour, ae.RetryAfter)

	// 全站警戒：用不同 IP 累積超過 100 次失敗後進入 30 分鐘警戒，之後新 IP 對帳號第 2 次失敗即鎖定
	clk.Advance(2 * time.Hour)
	for i := range 101 {
		ip := netip.MustParseAddr(fmt.Sprintf("198.51.100.%d", (i%200)+1))
		_, err := m.QuickLogin(ctx, principal.Principal{}, identity.QuickLoginInput{Intent: identity.QuickLoginIntentLogin, AccountName: "VICTIM1", PIN: "0000", IP: ip})
		require.Error(t, err)
	}
	freshAttacker := netip.MustParseAddr("192.0.2.55")
	_, err = m.QuickLogin(ctx, principal.Principal{}, identity.QuickLoginInput{Intent: identity.QuickLoginIntentLogin, AccountName: "VICTIM1", PIN: "0000", IP: freshAttacker})
	testkit.RequireCode(t, err, identity.ErrInvalidCredentials.Code)
	_, err = m.QuickLogin(ctx, principal.Principal{}, identity.QuickLoginInput{Intent: identity.QuickLoginIntentLogin, AccountName: "VICTIM1", PIN: "0000", IP: freshAttacker})
	testkit.RequireCode(t, err, identity.ErrTooManyAttempts.Code)

	failures, throttled := obs.stats()
	require.Positive(t, failures)
	require.Contains(t, throttled, "source_account")
	require.Contains(t, throttled, "source")
}

func TestQuickLoginIntent_RegistrationDoesNotAttemptPIN(t *testing.T) {
	m, _, _, _, observer := newQuickLoginModule(t)
	registerMember(t, m, "TAKEN1", "1234", "原會員")
	in := accountRegisterInput("TAKEN1", "5678")
	for range 6 {
		_, err := m.QuickLogin(t.Context(), principal.Principal{}, in)
		testkit.RequireCode(t, err, identity.ErrAccountNameTaken.Code)
	}
	failures, throttled := observer.stats()
	require.Zero(t, failures)
	require.Empty(t, throttled)
	_, err := m.QuickLogin(t.Context(), principal.Principal{}, identity.QuickLoginInput{Intent: identity.QuickLoginIntentLogin, AccountName: in.AccountName, PIN: "1234", IP: in.IP})
	require.NoError(t, err, "重複送出註冊不可占用原會員的 PIN 驗證額度")
}

func TestQuickLogin_ConcurrentAccountRegistrationAndGuestUpgrade(t *testing.T) {
	m, pool, _, _, _ := newQuickLoginModule(t)
	ctx := context.Background()

	// 10 個並發註冊同一個註冊帳號、PIN 各不相同：只建立一個帳號。
	// 在交易前或交易中發現帳號已被占用，都只回註冊衝突。
	const n = 10
	errs := testkit.RunConcurrently(n, func(i int) error {
		in := accountRegisterInput("RACE1", fmt.Sprintf("12%02d", i))
		in.IP = netip.MustParseAddr(fmt.Sprintf("198.51.100.%d", i+1))
		_, err := m.QuickLogin(ctx, principal.Principal{}, in)
		return err
	})
	var okCount int
	for _, err := range errs {
		if err == nil {
			okCount++
			continue
		}
		testkit.RequireCode(t, err, identity.ErrAccountNameTaken.Code)
	}
	require.Equal(t, 1, okCount)
	require.Equal(t, 1, count(t, pool, "accounts"))

	// 5 個並發以同一個訪客 session 升級：恰好 1 個成功，且不會多建立新帳號
	g := newGuest(t, m)
	gp, err := m.Resolve(ctx, g.Token)
	require.NoError(t, err)
	upErrs := testkit.RunConcurrently(5, func(i int) error {
		_, err := m.QuickLogin(ctx, gp, quickRegisterInput(fmt.Sprintf("UPGR%d", i), "1234", "同時升級"))
		return err
	})
	var upOK, upRejected int
	for _, err := range upErrs {
		if err == nil {
			upOK++
			continue
		}
		testkit.RequireCode(t, err, apperr.CodeAccessSessionRequired)
		upRejected++
	}
	require.Equal(t, 1, upOK)
	require.Equal(t, 4, upRejected)
	require.Equal(t, 2, count(t, pool, "accounts"), "只有原註冊帳號與原訪客升級後的帳號")
}

// beforeTxRunner 在第一個寫入交易開始前執行 before，用來固定「預查之後、交易之前」的時序。
type beforeTxRunner struct {
	db.TxRunner
	before func()
}

func (r *beforeTxRunner) Run(ctx context.Context, fn db.TxFunc) error {
	if f := r.before; f != nil {
		r.before = nil
		f()
	}
	return r.TxRunner.Run(ctx, fn)
}

func TestQuickLogin_AccountNameTakenWhenRegisteredBetweenPrecheckAndTx(t *testing.T) {
	m, pool, clk, _, _ := newQuickLoginModule(t)
	ctx := context.Background()
	runner := &beforeTxRunner{TxRunner: db.NewRunner(pool, db.Hooks{})}
	rdb := testkit.NewRedis(t)
	late := identity.New(identity.Deps{
		Pool: pool, Tx: runner, Redis: rdb, PINThrottlePrefix: uniqueThrottlePrefix(t, rdb), Clock: clk, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Sessions: &recordingBroadcaster{}, PINPepper: "test-pin-pepper",
	})
	g := newGuest(t, m)
	gp, err := late.Resolve(ctx, g.Token)
	require.NoError(t, err)
	// PIN 相同也不能登入別人剛註冊的帳號
	var first identity.QuickLoginResult
	runner.before = func() { first = registerMember(t, m, "SAME1", "1234", "先到") }

	_, err = late.QuickLogin(ctx, gp, quickRegisterInput("SAME1", "1234", "後到"))

	testkit.RequireCode(t, err, identity.ErrAccountNameTaken.Code)
	require.Equal(t, 2, count(t, pool, "accounts"), "訪客帳號保留")
	require.Len(t, testkit.AccountSessions(t, rdb, g.AccountID), 1, "訪客的 session 保留")
	require.Len(t, testkit.AccountSessions(t, rdb, first.AccountID), 1, "後到者不得取得先到者帳號的 session")
	still, err := m.Resolve(ctx, g.Token)
	require.NoError(t, err)
	require.True(t, still.IsGuest())
}

func TestQuickLogin_UpgradeCollisionKeepsGuestAndExpiredGuestSessionRejected(t *testing.T) {
	m, pool, clk, _, _ := newQuickLoginModule(t)
	ctx := context.Background()
	g := newGuest(t, m)
	gp, err := m.Resolve(ctx, g.Token)
	require.NoError(t, err)

	badJob := quickRegisterInput("BADJOB", "1234", "阿明")
	badJobID := int16(101)
	badJob.JobClassID = &badJobID
	_, err = m.QuickLogin(ctx, gp, badJob)
	testkit.RequireCode(t, err, identity.ErrProfileInvalid.Code)
	var kind string
	require.NoError(t, pool.QueryRow(ctx, `SELECT kind FROM identity.accounts WHERE id = $1`, g.AccountID).Scan(&kind))
	require.Equal(t, "GUEST", kind, "升級失敗時訪客保持原狀")
	still, err := m.Resolve(ctx, g.Token)
	require.NoError(t, err)
	require.True(t, still.IsGuest())

	// 已結束的訪客即使 session 尚未撤銷也不再有效：不原地升級，也不建立新帳號
	_, err = pool.Exec(ctx, `UPDATE identity.accounts SET guest_expired_at = $2 WHERE id = $1`, g.AccountID, clk.Now())
	require.NoError(t, err)
	accountsBefore := count(t, pool, "accounts")
	_, err = m.QuickLogin(ctx, gp, quickRegisterInput("FRESH1", "1234", "新帳號"))
	testkit.RequireCode(t, err, apperr.CodeAccessSessionRequired)
	require.Equal(t, accountsBefore, count(t, pool, "accounts"))
	require.NoError(t, pool.QueryRow(ctx, `SELECT kind FROM identity.accounts WHERE id = $1`, g.AccountID).Scan(&kind))
	require.Equal(t, "GUEST", kind)
	after, err := m.Resolve(ctx, g.Token)
	require.NoError(t, err)
	require.True(t, after.IsAnonymous(), "帳號已結束，登入被拒時一併撤銷 session")
}
