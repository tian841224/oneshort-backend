//go:build integration

// 用途：角色管理、切換目前角色與設定 PIN 的整合測試（需要真的 PostgreSQL 與 Redis）。

package identity_test

import (
	"context"
	"encoding/json"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/events"
	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/kernel/opt"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/crypto"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

// registerMemberPrincipal 註冊會員並建立主角色，回傳登入結果與 Principal。
func registerMemberPrincipal(t *testing.T, m *identity.Module, accountName, pin, name string) (identity.QuickLoginResult, principal.Principal) {
	t.Helper()
	res := registerMemberWithCharacter(t, m, accountName, pin, name, 100, 50)
	p, err := m.Resolve(context.Background(), res.Token)
	require.NoError(t, err)
	require.True(t, p.IsMember())
	require.Equal(t, res.Character.ID, p.CharacterID)
	return res, p
}

func TestListAndCreateCharacters_SuccessAndConstraints(t *testing.T) {
	m, pool, clk := newModule(t)
	ctx := context.Background()
	res, p := registerMemberPrincipal(t, m, "MAIN1", "1234", "主角色")

	clk.Advance(time.Minute)
	second, err := m.CreateCharacter(ctx, p, identity.CreateCharacterInput{
		PlayerCode: "  test0001 ", Name: "  分身  ", JobClassID: 0, Level: 120,
	})
	require.NoError(t, err)
	require.NotNil(t, second.PlayerCode)
	require.Equal(t, "TEST0001", *second.PlayerCode)
	require.Equal(t, "分身", second.Name)
	require.Equal(t, int16(0), second.JobClassID)
	require.Equal(t, int16(120), second.Level)
	require.False(t, second.IsPrimary)
	require.True(t, second.IsActive)

	chars, err := m.ListMyCharacters(ctx, p)
	require.NoError(t, err)
	require.Len(t, chars, 2)
	require.Equal(t, res.Character.ID, chars[0].ID)
	require.True(t, chars[0].IsPrimary)
	require.Equal(t, second.ID, chars[1].ID)
	require.False(t, chars[1].IsPrimary)

	// 停用後仍出現在列表中並保留玩家代碼；明確刪除後從列表移除並釋放玩家代碼
	deactivated, err := m.UpdateCharacter(ctx, p, identity.UpdateCharacterInput{
		CharacterID: second.ID,
		IsActive:    opt.Of(false),
	})
	require.NoError(t, err)
	require.False(t, deactivated.IsActive)
	require.NotNil(t, deactivated.DeletedAt)
	require.NotNil(t, deactivated.PlayerCode)
	require.Equal(t, "TEST0001", *deactivated.PlayerCode)
	chars, err = m.ListMyCharacters(ctx, p)
	require.NoError(t, err)
	require.Len(t, chars, 2)
	require.False(t, chars[1].IsActive)
	require.NotNil(t, chars[1].PlayerCode)

	require.NoError(t, m.DeleteCharacter(ctx, p, second.ID))
	chars, err = m.ListMyCharacters(ctx, p)
	require.NoError(t, err)
	require.Len(t, chars, 1)
	require.Equal(t, res.Character.ID, chars[0].ID)

	_, err = m.UpdateCharacter(ctx, p, identity.UpdateCharacterInput{
		CharacterID: second.ID,
		IsActive:    opt.Of(true),
		PlayerCode:  opt.Of("REBOOT1"),
	})
	testkit.RequireCode(t, err, identity.ErrCharacterNotFound.Code)

	reused, err := m.CreateCharacter(ctx, p, identity.CreateCharacterInput{
		PlayerCode: "TEST0001", Name: "沿用代碼", JobClassID: 0, Level: 10,
	})
	require.NoError(t, err)
	require.Equal(t, "TEST0001", *reused.PlayerCode)
	_, err = m.CreateCharacter(ctx, p, identity.CreateCharacterInput{
		PlayerCode: "TEST0001", Name: "撞號", JobClassID: 0, Level: 10,
	})
	testkit.RequireCode(t, err, identity.ErrPlayerCodeTaken.Code)

	_, err = m.CreateCharacter(ctx, p, identity.CreateCharacterInput{
		PlayerCode: "TEST0003", Name: "未知職業", JobClassID: 101, Level: 10,
	})
	testkit.RequireCode(t, err, identity.ErrProfileInvalid.Code)

	// 沒有角色的會員回傳空陣列
	tok, _ := memberSession(t, pool, clk.Now(), clk.Now().Add(time.Hour), clk.Now().Add(90*24*time.Hour))
	emptyP, err := m.Resolve(ctx, tok)
	require.NoError(t, err)
	emptyList, err := m.ListMyCharacters(ctx, emptyP)
	require.NoError(t, err)
	require.Empty(t, emptyList)
}

func TestCreateCharacter_FirstActiveCharacterBecomesPrimaryAndCurrent(t *testing.T) {
	pool := newDB(t)
	clk := testkit.NewClock()
	a := newInstance(t, pool, clk, &recordingBroadcaster{})
	b := newInstance(t, pool, clk, &recordingBroadcaster{})
	ctx := context.Background()

	// 沒有任何角色的會員（例如 Discord 新註冊）
	tok, _ := memberSession(t, pool, clk.Now(), clk.Now().Add(time.Hour), clk.Now().Add(90*24*time.Hour))
	p, err := a.Resolve(ctx, tok)
	require.NoError(t, err)
	require.Equal(t, uuid.Nil, p.CharacterID)

	first, err := a.CreateCharacter(ctx, p, identity.CreateCharacterInput{PlayerCode: "TEST0004", Name: "第一隻", JobClassID: 0, Level: 1})
	require.NoError(t, err)
	require.True(t, first.IsPrimary)

	after, err := a.Resolve(ctx, tok)
	require.NoError(t, err)
	require.Equal(t, first.ID, after.CharacterID, "新角色成為目前 session 的目前角色")
	require.Equal(t, after, principalOf(t, b, tok), "其他實例立即看到新角色")

	// 已有啟用角色時維持原狀：不成為主角色，也不改目前角色
	second, err := a.CreateCharacter(ctx, after, identity.CreateCharacterInput{PlayerCode: "TEST0005", Name: "第二隻", JobClassID: 0, Level: 1})
	require.NoError(t, err)
	require.False(t, second.IsPrimary)
	again, err := a.Resolve(ctx, tok)
	require.NoError(t, err)
	require.Equal(t, first.ID, again.CharacterID)
}

func TestCreateCharacter_RejectsGuestAndInvalidSession(t *testing.T) {
	m, _, _ := newModule(t)
	ctx := context.Background()
	g := newGuest(t, m)
	gp, err := m.Resolve(ctx, g.Token)
	require.NoError(t, err)

	_, err = m.CreateCharacter(ctx, gp, identity.CreateCharacterInput{
		PlayerCode: "TEST0006", Name: "訪客", JobClassID: 0, Level: 1,
	})
	testkit.RequireCode(t, err, apperr.CodeAccessMemberRequired)

	_, err = m.CreateCharacter(ctx, principal.Principal{}, identity.CreateCharacterInput{
		PlayerCode: "TEST0007", Name: "匿名", JobClassID: 0, Level: 1,
	})
	testkit.RequireCode(t, err, apperr.CodeAccessSessionRequired)
}

func TestCreateCharacter_ConcurrentSamePlayerCodeAllowsOnlyOne(t *testing.T) {
	m, _, _ := newModule(t)
	ctx := context.Background()
	_, p1 := registerMemberPrincipal(t, m, "MEMB1", "1234", "一號")
	_, p2 := registerMemberPrincipal(t, m, "MEMB2", "1234", "二號")

	const n = 6
	var okCount atomic.Int32
	errs := testkit.RunConcurrently(n, func(i int) error {
		p := p1
		if i%2 == 1 {
			p = p2
		}
		_, err := m.CreateCharacter(ctx, p, identity.CreateCharacterInput{
			PlayerCode: "RACE01", Name: "競速", JobClassID: 0, Level: 20,
		})
		if err == nil {
			okCount.Add(1)
		}
		return err
	})

	require.Equal(t, int32(1), okCount.Load())
	taken := 0
	for _, err := range errs {
		if err != nil {
			testkit.RequireCode(t, err, identity.ErrPlayerCodeTaken.Code)
			taken++
		}
	}
	require.Equal(t, n-1, taken)
}

func TestCreateCharacter_ConcurrentPlayerCodeAcrossAccounts(t *testing.T) {
	m, pool, _ := newModule(t)
	_, a := registerMemberPrincipal(t, m, "OWNER1", "1234", "甲")
	_, b := registerMemberPrincipal(t, m, "OWNER2", "1234", "乙")
	inputs := []identity.CreateCharacterInput{
		{PlayerCode: "  ab12CD ", Name: "甲分身", JobClassID: 0, Level: 20},
		{PlayerCode: "Ab12cD", Name: "乙分身", JobClassID: 0, Level: 20},
	}
	errs := testkit.RunConcurrently(2, func(i int) error {
		_, err := m.CreateCharacter(t.Context(), []principal.Principal{a, b}[i], inputs[i])
		return err
	})
	var winner, taken int
	for _, err := range errs {
		if err == nil {
			winner++
		} else {
			testkit.RequireCode(t, err, "IDENTITY_PLAYER_CODE_TAKEN")
			taken++
		}
	}
	require.Equal(t, 1, winner)
	require.Equal(t, 1, taken)
	var persisted int
	require.NoError(t, pool.QueryRow(t.Context(), `SELECT count(*) FROM identity.characters WHERE player_code = 'AB12CD'`).Scan(&persisted))
	require.Equal(t, 1, persisted)
}

func TestUpdateCharacter_GuestAndMemberRules(t *testing.T) {
	pool := newDB(t)
	clk := testkit.NewClock()
	b := &recordingBroadcaster{}
	m := newInstance(t, pool, clk, b)
	ctx := context.Background()

	// 訪客可以改自己的顯示資料，但不能改玩家代碼或啟用狀態
	g := newGuest(t, m)
	gp, err := m.Resolve(ctx, g.Token)
	require.NoError(t, err)

	updatedGuest, err := m.UpdateCharacter(ctx, gp, identity.UpdateCharacterInput{
		CharacterID: g.CharacterID,
		Name:        opt.Of("  新訪客  "),
		Level:       opt.Of(99),
	})
	require.NoError(t, err)
	require.Equal(t, "新訪客", updatedGuest.Name)
	require.Equal(t, int16(99), updatedGuest.Level)
	require.Nil(t, updatedGuest.PlayerCode)

	_, err = m.UpdateCharacter(ctx, gp, identity.UpdateCharacterInput{
		CharacterID: g.CharacterID,
		PlayerCode:  opt.Of("GCODE1"),
	})
	testkit.RequireCode(t, err, apperr.CodeAccessMemberRequired)

	_, err = m.UpdateCharacter(ctx, gp, identity.UpdateCharacterInput{
		CharacterID: g.CharacterID,
		IsActive:    opt.Of(false),
	})
	testkit.RequireCode(t, err, apperr.CodeAccessMemberRequired)

	// 會員修改自己的與別人的角色
	res1, mp1 := registerMemberPrincipal(t, m, "MEMB1", "1234", "會員一")
	_, mp2 := registerMemberPrincipal(t, m, "MEMB2", "1234", "會員二")

	chars2, err := m.ListMyCharacters(ctx, mp2)
	require.NoError(t, err)
	_, err = m.UpdateCharacter(ctx, mp1, identity.UpdateCharacterInput{
		CharacterID: chars2[0].ID,
		Name:        opt.Of("偷改"),
	})
	testkit.RequireCode(t, err, identity.ErrCharacterNotFound.Code)
	_, err = m.UpdateCharacter(ctx, mp1, identity.UpdateCharacterInput{
		CharacterID: uuid.New(),
		Name:        opt.Of("不存在"),
	})
	testkit.RequireCode(t, err, identity.ErrCharacterNotFound.Code)

	// 停用目前主要角色：有其他啟用角色時被擋，沒有其他啟用角色時允許且清掉 session 的目前角色
	chars1, err := m.ListMyCharacters(ctx, mp1)
	require.NoError(t, err)
	primaryID := chars1[0].ID

	backup, err := m.CreateCharacter(ctx, mp1, identity.CreateCharacterInput{
		PlayerCode: "TEST0008", Name: "備用", JobClassID: 112, Level: 50,
	})
	require.NoError(t, err)

	_, err = m.UpdateCharacter(ctx, mp1, identity.UpdateCharacterInput{
		CharacterID: primaryID,
		IsActive:    opt.Of(false),
	})
	testkit.RequireCode(t, err, identity.ErrPrimaryCharacterProtected.Code)

	require.NoError(t, m.DeleteCharacter(ctx, mp1, backup.ID))
	// 現在沒有其他啟用角色，停用最後一個主要角色應成功並清除 session 指向
	deactivated, err := m.UpdateCharacter(ctx, mp1, identity.UpdateCharacterInput{
		CharacterID: primaryID,
		IsActive:    opt.Of(false),
	})
	require.NoError(t, err)
	require.False(t, deactivated.IsActive)
	require.False(t, deactivated.IsPrimary)
	require.Equal(t, uuid.Nil, principalOf(t, m, res1.Token).CharacterID)

	me, err := m.GetMe(ctx, mp1)
	require.NoError(t, err)
	require.Nil(t, me.Character)

	// 重新啟用不會自動設回主角色，之後可用 SwitchSessionCharacter 選回
	reactivated, err := m.UpdateCharacter(ctx, mp1, identity.UpdateCharacterInput{
		CharacterID: primaryID,
		IsActive:    opt.Of(true),
		PlayerCode:  opt.Of("newer1"),
	})
	require.NoError(t, err)
	require.True(t, reactivated.IsActive)
	require.False(t, reactivated.IsPrimary)
	require.Equal(t, "NEWER1", *reactivated.PlayerCode)
}

func TestDeleteCharacter_ConcurrentPrimaryProtection(t *testing.T) {
	m, _, _ := newModule(t)
	ctx := context.Background()
	res, p := registerMemberPrincipal(t, m, "PRIM", "1234", "主力")
	backup, err := m.CreateCharacter(ctx, p, identity.CreateCharacterInput{
		PlayerCode: "TEST0009", Name: "備援", JobClassID: 100, Level: 30,
	})
	require.NoError(t, err)

	errs := testkit.RunConcurrently(2, func(i int) error {
		if i == 0 {
			return m.DeleteCharacter(ctx, p, res.Character.ID)
		}
		return m.DeleteCharacter(ctx, p, backup.ID)
	})

	// 無論執行順序為何：若主力被擋下，備援已停用且主力仍為啟用；若備援先停用，主力隨後停用成功。
	// 不允許出現「主力已停用、但還有其他啟用角色沒有主角色」的狀態。
	chars, listErr := m.ListMyCharacters(ctx, p)
	require.NoError(t, listErr)
	activeCount := 0
	primaryCount := 0
	for _, c := range chars {
		if c.IsActive {
			activeCount++
		}
		if c.IsPrimary {
			primaryCount++
		}
	}
	if activeCount > 0 {
		require.Equal(t, 1, primaryCount, "仍有啟用角色時必須保留一個主角色")
	}
	for _, err := range errs {
		if err != nil {
			testkit.RequireCode(t, err, identity.ErrPrimaryCharacterProtected.Code)
		}
	}
}

func TestSwitchSessionCharacter_UpdatesPrimaryAndAppliesAcrossInstances(t *testing.T) {
	pool := newDB(t)
	clk := testkit.NewClock()
	a := newInstance(t, pool, clk, &recordingBroadcaster{})
	b := newInstance(t, pool, clk, &recordingBroadcaster{})

	ctx := context.Background()
	res, p := registerMemberPrincipal(t, a, "CHAR1", "1234", "角色一")
	c2, err := a.CreateCharacter(ctx, p, identity.CreateCharacterInput{
		PlayerCode: "TEST0010", Name: "角色二", JobClassID: 112, Level: 88,
	})
	require.NoError(t, err)
	c3, err := a.CreateCharacter(ctx, p, identity.CreateCharacterInput{
		PlayerCode: "TEST0011", Name: "已停用", JobClassID: 0, Level: 10,
	})
	require.NoError(t, err)
	_, err = a.UpdateCharacter(ctx, p, identity.UpdateCharacterInput{
		CharacterID: c3.ID,
		IsActive:    opt.Of(false),
	})
	require.NoError(t, err)

	c4, err := a.CreateCharacter(ctx, p, identity.CreateCharacterInput{
		PlayerCode: "TEST0019", Name: "已刪除", JobClassID: 0, Level: 10,
	})
	require.NoError(t, err)
	require.NoError(t, a.DeleteCharacter(ctx, p, c4.ID))

	require.Equal(t, res.Character.ID, principalOf(t, b, res.Token).CharacterID)

	// 切換到已停用角色回傳 ErrCharacterUnavailable；切換到已刪除角色回傳 ErrCharacterNotFound
	_, err = a.SwitchSessionCharacter(ctx, p, c3.ID)
	testkit.RequireCode(t, err, identity.ErrCharacterUnavailable.Code)
	_, err = a.SwitchSessionCharacter(ctx, p, c4.ID)
	testkit.RequireCode(t, err, identity.ErrCharacterNotFound.Code)

	// 切換到角色二：不換發 session、同步更新主角色，實例 B 立即看到新角色
	switched, err := a.SwitchSessionCharacter(ctx, p, c2.ID)
	require.NoError(t, err)
	require.True(t, switched.IsPrimary)
	require.Equal(t, c2.ID, switched.ID)

	chars, err := a.ListMyCharacters(ctx, p)
	require.NoError(t, err)
	require.False(t, chars[0].IsPrimary)
	require.True(t, chars[1].IsPrimary)

	want := p
	want.CharacterID = c2.ID
	require.Equal(t, want, principalOf(t, b, res.Token), "沿用同一個 session，只改變目前角色")
}

func TestUpdatePIN_RequiresCurrentPINAndRevokesAllSessions(t *testing.T) {
	m, pool, clk, b, obs := newQuickLoginModule(t)
	ctx := context.Background()
	ip := netip.MustParseAddr("203.0.113.20")

	res, p := registerMemberPrincipal(t, m, "PIN1", "1234", "小改")
	other, err := m.QuickLogin(ctx, principal.Principal{}, identity.QuickLoginInput{Intent: identity.QuickLoginIntentLogin, AccountName: "PIN1", PIN: "1234", IP: ip})
	require.NoError(t, err)
	otherP, err := m.Resolve(ctx, other.Token)
	require.NoError(t, err)

	// 已有 PIN 時必須帶舊 PIN；缺少或格式不對回 IDENTITY_PIN_INVALID，欄位是 current_pin
	_, err = m.UpdatePIN(ctx, p, identity.UpdatePINInput{PIN: "5678", IP: ip})
	testkit.RequireCode(t, err, identity.ErrPINInvalid.Code)
	requireFieldError(t, err, "current_pin")
	bad := "12"
	_, err = m.UpdatePIN(ctx, p, identity.UpdatePINInput{PIN: "5678", CurrentPIN: &bad, IP: ip})
	testkit.RequireCode(t, err, identity.ErrPINInvalid.Code)
	requireFieldError(t, err, "current_pin")

	// 舊 PIN 錯誤回 IDENTITY_INVALID_CREDENTIALS，計入 PIN 錯誤次數，session 與 PIN 都不變
	wrong := "0000"
	_, err = m.UpdatePIN(ctx, p, identity.UpdatePINInput{PIN: "5678", CurrentPIN: &wrong, IP: ip})
	testkit.RequireCode(t, err, identity.ErrInvalidCredentials.Code)
	failures, _ := obs.stats()
	require.Equal(t, 1, failures)
	stillValid, err := m.Resolve(ctx, res.Token)
	require.NoError(t, err)
	require.Equal(t, p.SessionID, stillValid.SessionID)

	// 舊 PIN 正確：更新 PIN 並撤銷帳號所有 session（含目前這個），並廣播撤銷
	current := "1234"
	_, err = m.UpdatePIN(ctx, p, identity.UpdatePINInput{PIN: "5678", CurrentPIN: &current, AccountName: ptrStr("RENAME1"), IP: ip})
	testkit.RequireCode(t, err, identity.ErrAccountNameInvalid.Code)
	requireFieldError(t, err, "account_name")
	require.NoError(t, pinErr(m.UpdatePIN(ctx, p, identity.UpdatePINInput{PIN: "5678", CurrentPIN: &current, IP: ip})))
	require.Subset(t, b.sessions(), []uuid.UUID{p.SessionID, otherP.SessionID})
	for _, tok := range []string{res.Token, other.Token} {
		after, err := m.Resolve(ctx, tok)
		require.NoError(t, err)
		require.True(t, after.IsAnonymous(), "改 PIN 後舊 session 必須失效")
	}
	_, err = m.GetMe(ctx, p)
	testkit.RequireCode(t, err, apperr.CodeAccessSessionRequired)

	_, err = m.QuickLogin(ctx, principal.Principal{}, identity.QuickLoginInput{Intent: identity.QuickLoginIntentLogin, AccountName: "PIN1", PIN: "1234", IP: netip.MustParseAddr("203.0.113.22")})
	testkit.RequireCode(t, err, identity.ErrInvalidCredentials.Code)
	loggedIn, err := m.QuickLogin(ctx, principal.Principal{}, identity.QuickLoginInput{Intent: identity.QuickLoginIntentLogin, AccountName: "PIN1", PIN: "5678", IP: netip.MustParseAddr("203.0.113.21")})
	require.NoError(t, err)
	require.Equal(t, res.AccountID, loggedIn.AccountID)

	// 原本未設 PIN 的會員第一次設定不需要舊 PIN
	now := clk.Now()
	tok, noPINPrincipal := memberSession(t, pool, now, now.Add(time.Hour), now.Add(90*24*time.Hour))
	accID := noPINPrincipal.AccountID
	_, err = m.UpdatePIN(ctx, noPINPrincipal, identity.UpdatePINInput{PIN: "9012", IP: ip})
	testkit.RequireCode(t, err, identity.ErrAccountNameInvalid.Code)
	requireFieldError(t, err, "account_name")
	_, err = m.UpdatePIN(ctx, noPINPrincipal, identity.UpdatePINInput{PIN: "9012", AccountName: ptrStr("pin1"), IP: ip})
	testkit.RequireCode(t, err, identity.ErrAccountNameTaken.Code)
	var untouched bool
	require.NoError(t, pool.QueryRow(ctx, `SELECT pin_hash IS NULL AND account_name IS NULL FROM identity.accounts WHERE id = $1`, accID).Scan(&untouched))
	require.True(t, untouched, "帳號被占用時不能只寫入 PIN")
	revoked, err := m.UpdatePIN(ctx, noPINPrincipal, identity.UpdatePINInput{PIN: "9012", AccountName: ptrStr("first1"), IP: ip})
	require.NoError(t, err)
	require.False(t, revoked)
	var hasPIN bool
	var accountName string
	require.NoError(t, pool.QueryRow(ctx, `SELECT pin_hash IS NOT NULL, account_name FROM identity.accounts WHERE id = $1`, accID).Scan(&hasPIN, &accountName))
	require.True(t, hasPIN)
	require.Equal(t, "FIRST1", accountName)
	after, err := m.Resolve(ctx, tok)
	require.NoError(t, err)
	require.Equal(t, noPINPrincipal.SessionID, after.SessionID, "第一次設定 PIN 不撤銷 session")

	// 訪客不可呼叫 UpdatePIN
	g := newGuest(t, m)
	gp, err := m.Resolve(ctx, g.Token)
	require.NoError(t, err)
	testkit.RequireCode(t, pinErr(m.UpdatePIN(ctx, gp, identity.UpdatePINInput{PIN: "1234", IP: ip})), apperr.CodeAccessMemberRequired)
}

func TestUpdatePIN_CurrentPINUsesPINThrottle(t *testing.T) {
	m, _, _, _, obs := newQuickLoginModule(t)
	ctx := context.Background()
	ip := netip.MustParseAddr("203.0.113.40")
	_, p := registerMemberPrincipal(t, m, "PINTH", "1234", "節流")

	wrong := "0000"
	for range 5 {
		_, err := m.UpdatePIN(ctx, p, identity.UpdatePINInput{PIN: "5678", CurrentPIN: &wrong, IP: ip})
		require.Error(t, err)
	}
	// 同一來源對同一帳號已鎖定：正確的舊 PIN 也先被節流擋下，快速登入共用同一份計數
	current := "1234"
	_, err := m.UpdatePIN(ctx, p, identity.UpdatePINInput{PIN: "5678", CurrentPIN: &current, IP: ip})
	testkit.RequireCode(t, err, identity.ErrTooManyAttempts.Code)
	_, err = m.QuickLogin(ctx, principal.Principal{}, identity.QuickLoginInput{Intent: identity.QuickLoginIntentLogin, AccountName: "PINTH", PIN: "1234", IP: ip})
	testkit.RequireCode(t, err, identity.ErrTooManyAttempts.Code)
	_, throttled := obs.stats()
	require.NotEmpty(t, throttled)

	// 其他來源不受影響
	require.NoError(t, pinErr(m.UpdatePIN(ctx, p, identity.UpdatePINInput{PIN: "5678", CurrentPIN: &current, IP: netip.MustParseAddr("203.0.113.41")})))
}

// pinRace 建立一個沒有 PIN 的會員，讓 UpdatePIN 在交易外讀到「沒有 PIN」後，
// 於等待帳號鎖期間由另一個交易把 PIN 設為 1234 並提交，回傳 UpdatePIN 的結果與 session token。
func pinRace(t *testing.T, m *identity.Module, pool *db.Pool, clk *testkit.Clock, in identity.UpdatePINInput) (principal.Principal, string, bool, error) {
	t.Helper()
	ctx := context.Background()
	now := clk.Now()
	tok, p := memberSession(t, pool, now, now.Add(time.Hour), now.Add(90*24*time.Hour))
	accID := p.AccountID

	pinHash, err := crypto.HashPIN("1234", "test-pin-pepper")
	require.NoError(t, err)
	holder, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = holder.Rollback(ctx) }()
	_, err = holder.Exec(ctx, `UPDATE identity.accounts SET pin_hash = $2, account_name = 'PINRACE1' WHERE id = $1`, accID, pinHash)
	require.NoError(t, err)

	type result struct {
		revoked bool
		err     error
	}
	done := make(chan result, 1)
	go func() {
		revoked, err := m.UpdatePIN(ctx, p, in)
		done <- result{revoked, err}
	}()
	require.Eventually(t, func() bool {
		var waiting int
		_ = pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&waiting)
		return waiting > 0
	}, 5*time.Second, 10*time.Millisecond)
	require.NoError(t, holder.Commit(ctx))
	r := <-done
	return p, tok, r.revoked, r.err
}

// 錯誤的舊 PIN 仍要計入 PIN 錯誤節流。
func TestUpdatePIN_PINSetConcurrentlyCountsThrottle(t *testing.T) {
	m, pool, clk, _, _ := newQuickLoginModule(t)
	ctx := context.Background()
	ip := netip.MustParseAddr("203.0.113.50")
	wrong := "0000"
	p, _, _, err := pinRace(t, m, pool, clk, identity.UpdatePINInput{PIN: "5678", CurrentPIN: &wrong, IP: ip})
	testkit.RequireCode(t, err, identity.ErrInvalidCredentials.Code)

	// 並發那次已計入，再錯 3 次共 4 次；第 5 次錯誤達到上限即回節流。
	for range 3 {
		_, err := m.UpdatePIN(ctx, p, identity.UpdatePINInput{PIN: "5678", CurrentPIN: &wrong, IP: ip})
		testkit.RequireCode(t, err, identity.ErrInvalidCredentials.Code)
	}
	_, err = m.UpdatePIN(ctx, p, identity.UpdatePINInput{PIN: "5678", CurrentPIN: &wrong, IP: ip})
	testkit.RequireCode(t, err, identity.ErrTooManyAttempts.Code)
}

// 舊 PIN 正確時視為變更既有 PIN：更新 PIN 並撤銷 session。
func TestUpdatePIN_PINSetConcurrentlyWithCorrectCurrentPIN(t *testing.T) {
	m, pool, clk, _, _ := newQuickLoginModule(t)
	ctx := context.Background()
	ip := netip.MustParseAddr("203.0.113.51")
	current := "1234"
	p, tok, revoked, err := pinRace(t, m, pool, clk, identity.UpdatePINInput{PIN: "5678", CurrentPIN: &current, IP: ip})
	require.NoError(t, err)
	require.True(t, revoked)
	after, err := m.Resolve(ctx, tok)
	require.NoError(t, err)
	require.True(t, after.IsAnonymous(), "變更既有 PIN 後須重新登入")
	var matched bool
	var stored string
	require.NoError(t, pool.QueryRow(ctx, `SELECT pin_hash FROM identity.accounts WHERE id = $1`, p.AccountID).Scan(&stored))
	matched, err = crypto.VerifyPIN("5678", "test-pin-pepper", stored)
	require.NoError(t, err)
	require.True(t, matched)
}

// 兩個請求同時第一次設定 PIN：較晚取得鎖、沒帶舊 PIN 的請求依最新資料要求舊 PIN，不覆蓋先設定的 PIN。
func TestUpdatePIN_TwoFirstTimeSetsConcurrently(t *testing.T) {
	m, pool, clk, _, _ := newQuickLoginModule(t)
	ctx := context.Background()
	p, tok, revoked, err := pinRace(t, m, pool, clk, identity.UpdatePINInput{PIN: "5678", AccountName: ptrStr("PINRACE2"), IP: netip.MustParseAddr("203.0.113.52")})
	testkit.RequireCode(t, err, identity.ErrPINInvalid.Code)
	requireFieldError(t, err, "current_pin")
	require.False(t, revoked)
	still, err := m.Resolve(ctx, tok)
	require.NoError(t, err)
	require.Equal(t, p.SessionID, still.SessionID)
	var stored string
	require.NoError(t, pool.QueryRow(ctx, `SELECT pin_hash FROM identity.accounts WHERE id = $1`, p.AccountID).Scan(&stored))
	matched, err := crypto.VerifyPIN("1234", "test-pin-pepper", stored)
	require.NoError(t, err)
	require.True(t, matched)
}

// requireFieldError 確認 err 是帶有指定欄位錯誤的 apperr。
func requireFieldError(t *testing.T, err error, field string) {
	t.Helper()
	ae, ok := apperr.As(err)
	require.True(t, ok, "預期是 apperr：%v", err)
	require.Len(t, ae.Fields, 1)
	require.Equal(t, field, ae.Fields[0].Field)
}

// 請求通過登入檢查後帳號才結束時，讀寫都要依資料庫的最新狀態拒絕。
func TestCharactersAndPIN_RejectsAccountEndedAfterSessionCheck(t *testing.T) {
	m, pool, clk := newModule(t)
	ctx := context.Background()

	cases := map[string]func(principal.Principal) error{
		"list": func(pr principal.Principal) error {
			_, err := m.ListMyCharacters(ctx, pr)
			return err
		},
		"create": func(pr principal.Principal) error {
			_, err := m.CreateCharacter(ctx, pr, identity.CreateCharacterInput{
				PlayerCode: "TEST0012", Name: "新增", JobClassID: 0, Level: 1,
			})
			return err
		},
		"update": func(pr principal.Principal) error {
			_, err := m.UpdateCharacter(ctx, pr, identity.UpdateCharacterInput{
				CharacterID: pr.CharacterID,
				Name:        opt.Of("改名"),
			})
			return err
		},
		"delete": func(pr principal.Principal) error {
			return m.DeleteCharacter(ctx, pr, pr.CharacterID)
		},
		"switch": func(pr principal.Principal) error {
			_, err := m.SwitchSessionCharacter(ctx, pr, pr.CharacterID)
			return err
		},
		"pin": func(pr principal.Principal) error {
			current := "1234"
			return pinErr(m.UpdatePIN(ctx, pr, identity.UpdatePINInput{PIN: "5678", CurrentPIN: &current, IP: netip.MustParseAddr("203.0.113.31")}))
		},
	}

	for name, call := range cases {
		t.Run(name, func(t *testing.T) {
			_, p := registerMemberPrincipal(t, m, "END"+strings.ToUpper(name), "1234", "帳號結束")
			_, err := pool.Exec(ctx, `WITH target AS (
					INSERT INTO identity.accounts (id, kind, created_at) VALUES ($2, 'MEMBER', $3) RETURNING id)
				UPDATE identity.accounts SET merged_into = $2 WHERE id = $1`, p.AccountID, uuid.New(), clk.Now())
			require.NoError(t, err)

			testkit.RequireCode(t, call(p), apperr.CodeAccessSessionRequired)
		})
	}
}

// 會改動 session 本身的操作在寫入 Redis 時仍會發現已撤銷，不會復原已登出的 session。
func TestSwitchCharacterAndPIN_RejectSessionRevokedAfterCheck(t *testing.T) {
	m, _, _ := newModule(t)
	ctx := context.Background()
	rdb := testkit.NewRedis(t)
	current := "1234"
	for name, call := range map[string]func(principal.Principal) error{
		"switch": func(p principal.Principal) error {
			_, err := m.SwitchSessionCharacter(ctx, p, p.CharacterID)
			return err
		},
		"pin": func(p principal.Principal) error {
			return pinErr(m.UpdatePIN(ctx, p, identity.UpdatePINInput{PIN: "5678", CurrentPIN: &current, IP: netip.MustParseAddr("203.0.113.31")}))
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, p := registerMemberPrincipal(t, m, "REV"+strings.ToUpper(name), "1234", "撤銷測試")
			testkit.RevokeSession(t, rdb, p)

			testkit.RequireCode(t, call(p), apperr.CodeAccessSessionRequired)

			require.Empty(t, testkit.AccountSessions(t, rdb, p.AccountID))
			_, err := m.QuickLogin(ctx, principal.Principal{}, identity.QuickLoginInput{
				Intent: identity.QuickLoginIntentLogin, AccountName: "REV" + strings.ToUpper(name), PIN: "1234", IP: netip.MustParseAddr("203.0.113.30"),
			})
			require.NoError(t, err, "PIN 不得變更")
		})
	}
}

func TestUpdateCharacter_PlayerCodeConflictSameCodeAndNoOp(t *testing.T) {
	m, _, clk := newModule(t)
	ctx := context.Background()
	resA, pA := registerMemberPrincipal(t, m, "CODEA", "1234", "甲")
	resB, _ := registerMemberPrincipal(t, m, "CODEB", "1234", "乙")

	// 撞到他人的玩家代碼
	_, err := m.UpdateCharacter(ctx, pA, identity.UpdateCharacterInput{
		CharacterID: resA.Character.ID,
		PlayerCode:  opt.Of(strings.ToLower(*resB.Character.PlayerCode)),
	})
	testkit.RequireCode(t, err, identity.ErrPlayerCodeTaken.Code)

	// 改為自己原本的代碼（含小寫正規化）應成功
	before, err := m.UpdateCharacter(ctx, pA, identity.UpdateCharacterInput{
		CharacterID: resA.Character.ID,
		PlayerCode:  opt.Of(strings.ToLower(*resA.Character.PlayerCode)),
	})
	require.NoError(t, err)

	// 推進時間後送空 patch，不應改動 updated_at
	clk.Advance(time.Hour)
	noOpEmpty, err := m.UpdateCharacter(ctx, pA, identity.UpdateCharacterInput{
		CharacterID: resA.Character.ID,
	})
	require.NoError(t, err)
	require.True(t, before.UpdatedAt.Equal(noOpEmpty.UpdatedAt))

	// 已停用角色重複傳 is_active=false 也不應改動 updated_at
	backup, err := m.CreateCharacter(ctx, pA, identity.CreateCharacterInput{
		PlayerCode: "TEST0013", Name: "備用", JobClassID: 0, Level: 1,
	})
	require.NoError(t, err)
	_, err = m.UpdateCharacter(ctx, pA, identity.UpdateCharacterInput{
		CharacterID: backup.ID,
		IsActive:    opt.Of(false),
	})
	require.NoError(t, err)
	chars, err := m.ListMyCharacters(ctx, pA)
	require.NoError(t, err)
	deletedAtBefore := chars[1].UpdatedAt

	clk.Advance(time.Hour)
	noOpDeactivate, err := m.UpdateCharacter(ctx, pA, identity.UpdateCharacterInput{
		CharacterID: backup.ID,
		IsActive:    opt.Of(false),
	})
	require.NoError(t, err)
	require.True(t, deletedAtBefore.Equal(noOpDeactivate.UpdatedAt))

	// 已刪除角色不可再編輯或重新啟用
	require.NoError(t, m.DeleteCharacter(ctx, pA, backup.ID))
	_, err = m.UpdateCharacter(ctx, pA, identity.UpdateCharacterInput{
		CharacterID: backup.ID,
		IsActive:    opt.Of(false),
	})
	testkit.RequireCode(t, err, identity.ErrCharacterNotFound.Code)
}

func TestDeleteCharacter_ClearsOtherDeviceSessionUsingDeletedNonPrimary(t *testing.T) {
	pool := newDB(t)
	clk := testkit.NewClock()
	b := &recordingBroadcaster{}
	m := newInstance(t, pool, clk, b)
	ctx := context.Background()

	res1, p1 := registerMemberPrincipal(t, m, "DEV1", "1234", "主裝置")
	sec, err := m.CreateCharacter(ctx, p1, identity.CreateCharacterInput{
		PlayerCode: "TEST0014", Name: "分身", JobClassID: 112, Level: 70,
	})
	require.NoError(t, err)

	// 裝置二登入後切到分身，再由裝置一切回主裝置角色，留下目前角色為非主角色的 session
	dev2, err := m.QuickLogin(ctx, principal.Principal{}, identity.QuickLoginInput{
		Intent: identity.QuickLoginIntentLogin, AccountName: "DEV1", PIN: "1234", IP: netip.MustParseAddr("203.0.113.40"),
	})
	require.NoError(t, err)
	p2, err := m.Resolve(ctx, dev2.Token)
	require.NoError(t, err)
	_, err = m.SwitchSessionCharacter(ctx, p2, sec.ID)
	require.NoError(t, err)
	_, err = m.SwitchSessionCharacter(ctx, p1, res1.Character.ID)
	require.NoError(t, err)
	p2, err = m.Resolve(ctx, dev2.Token)
	require.NoError(t, err)
	require.Equal(t, sec.ID, p2.CharacterID)

	// 裝置一刪除分身後，裝置二變成沒有目前角色
	require.NoError(t, m.DeleteCharacter(ctx, p1, sec.ID))
	require.Equal(t, uuid.Nil, principalOf(t, m, dev2.Token).CharacterID)

	me2, err := m.GetMe(ctx, p2)
	require.NoError(t, err)
	require.Nil(t, me2.Character)
}

func TestGuest_SwitchSessionCharacter(t *testing.T) {
	m, _, _ := newModule(t)
	ctx := context.Background()
	g1 := newGuest(t, m)
	g2 := newGuest(t, m)
	gp1, err := m.Resolve(ctx, g1.Token)
	require.NoError(t, err)

	own, err := m.SwitchSessionCharacter(ctx, gp1, g1.CharacterID)
	require.NoError(t, err)
	require.Equal(t, g1.CharacterID, own.ID)
	require.True(t, own.IsPrimary)

	_, err = m.SwitchSessionCharacter(ctx, gp1, g2.CharacterID)
	testkit.RequireCode(t, err, identity.ErrCharacterNotFound.Code)

	_, err = m.SwitchSessionCharacter(ctx, gp1, uuid.New())
	testkit.RequireCode(t, err, identity.ErrCharacterNotFound.Code)
}

type outboxRow struct {
	Room    string
	Type    string
	Payload []byte
}

func listOutboxEvents(t *testing.T, pool *db.Pool) []outboxRow {
	t.Helper()
	rows, err := pool.Query(context.Background(), `SELECT room, type, data FROM platform.outbox_events ORDER BY id ASC`)
	require.NoError(t, err)
	defer rows.Close()

	var out []outboxRow
	for rows.Next() {
		var r outboxRow
		require.NoError(t, rows.Scan(&r.Room, &r.Type, &r.Payload))
		out = append(out, r)
	}
	require.NoError(t, rows.Err())
	return out
}

func TestCharacterEvents_PublishPlayerCodeWithoutAccountName(t *testing.T) {
	m, pool, _ := newModule(t)
	ctx := t.Context()
	_, p := registerMemberPrincipal(t, m, "EVENTOWNER", "1234", "主角")
	ch, err := m.CreateCharacter(ctx, p, identity.CreateCharacterInput{
		PlayerCode: "SHOWN01", Name: "分身", JobClassID: 100, Level: 50,
	})
	require.NoError(t, err)
	check := func(want int, playerCode *string) {
		t.Helper()
		rows := listOutboxEvents(t, pool)
		require.Len(t, rows, want)
		for _, event := range rows {
			require.Equal(t, realtime.AccountRoom(p.AccountID), event.Room)
			require.Equal(t, events.TypeCharacterUpdated, event.Type)
			require.NotContains(t, string(event.Payload), "EVENTOWNER")
			require.NotContains(t, string(event.Payload), "account_name")
		}
		var got events.CharacterUpdated
		require.NoError(t, json.Unmarshal(rows[want-1].Payload, &got))
		require.Equal(t, playerCode, got.PlayerCode)
	}
	_, err = m.UpdateCharacter(ctx, p, identity.UpdateCharacterInput{CharacterID: ch.ID, PlayerCode: opt.Of("SHOWN02")})
	require.NoError(t, err)
	check(1, ptrStr("SHOWN02"))
	_, err = m.UpdateCharacter(ctx, p, identity.UpdateCharacterInput{CharacterID: ch.ID, PlayerCode: opt.Of("shown02")})
	require.NoError(t, err)
	check(1, ptrStr("SHOWN02"))
	_, err = m.UpdateCharacter(ctx, p, identity.UpdateCharacterInput{CharacterID: ch.ID, IsActive: opt.Of(false)})
	require.NoError(t, err)
	check(2, ptrStr("SHOWN02"))
	require.NoError(t, m.DeleteCharacter(ctx, p, ch.ID))
	check(3, nil)
	require.NoError(t, m.DeleteCharacter(ctx, p, ch.ID))
	check(3, nil)
}

func TestCharacterEvents_UpdateAndDeleteEnqueueOutbox(t *testing.T) {
	m, pool, _ := newModule(t)
	ctx := context.Background()

	// 建立會員與分身，建角與註冊不應寫入 character.updated。
	res, p := registerMemberPrincipal(t, m, "EVT01", "1234", "主角")
	sec, err := m.CreateCharacter(ctx, p, identity.CreateCharacterInput{
		PlayerCode: "TEST0015", Name: "分身", JobClassID: 112, Level: 70,
	})
	require.NoError(t, err)
	require.Empty(t, listOutboxEvents(t, pool))

	// 無變更的更新不應寫入 outbox。
	_, err = m.UpdateCharacter(ctx, p, identity.UpdateCharacterInput{
		CharacterID: sec.ID,
		Name:        opt.Of("分身"),
	})
	require.NoError(t, err)
	require.Empty(t, listOutboxEvents(t, pool))

	// 驗證失敗或代碼重複衝突回滾時不應殘留 outbox。
	_, err = m.UpdateCharacter(ctx, p, identity.UpdateCharacterInput{
		CharacterID: sec.ID,
		PlayerCode:  opt.Of(*res.Character.PlayerCode),
		Name:        opt.Of("應該回滾"),
	})
	testkit.RequireCode(t, err, identity.ErrPlayerCodeTaken.Code)
	require.Empty(t, listOutboxEvents(t, pool))

	// 成功更新會員角色資料應在同交易寫入 character.updated。
	updated, err := m.UpdateCharacter(ctx, p, identity.UpdateCharacterInput{
		CharacterID: sec.ID,
		PlayerCode:  opt.Of("evt02b"),
		Name:        opt.Of("  新分身  "),
		JobClassID:  opt.Of(int16(132)),
		Level:       opt.Of(155),
	})
	require.NoError(t, err)
	evs := listOutboxEvents(t, pool)
	require.Len(t, evs, 1)
	require.Equal(t, realtime.AccountRoom(res.AccountID), evs[0].Room)
	require.Equal(t, events.TypeCharacterUpdated, evs[0].Type)

	var got events.CharacterUpdated
	require.NoError(t, json.Unmarshal(evs[0].Payload, &got))
	require.Equal(t, updated.ID, got.CharacterID)
	require.NotNil(t, got.PlayerCode)
	require.Equal(t, "EVT02B", *got.PlayerCode)
	require.Equal(t, "新分身", got.Name)
	require.Equal(t, int16(132), got.JobClassID)
	require.Equal(t, int16(155), got.Level)
	require.True(t, got.IsActive)

	// 切換目前角色與主角色不應新增 character.updated 事件。
	_, err = m.SwitchSessionCharacter(ctx, p, sec.ID)
	require.NoError(t, err)
	_, err = m.SwitchSessionCharacter(ctx, p, p.CharacterID)
	require.NoError(t, err)
	require.Len(t, listOutboxEvents(t, pool), 1)

	// 軟刪除分身應寫入 is_active=false 的 character.updated；重複刪除具冪等性，不重寫 outbox。
	require.NoError(t, m.DeleteCharacter(ctx, p, sec.ID))
	evs = listOutboxEvents(t, pool)
	require.Len(t, evs, 2)
	require.Equal(t, realtime.AccountRoom(res.AccountID), evs[1].Room)
	require.Equal(t, events.TypeCharacterUpdated, evs[1].Type)
	require.NoError(t, json.Unmarshal(evs[1].Payload, &got))
	require.Equal(t, sec.ID, got.CharacterID)
	require.False(t, got.IsActive)

	require.NoError(t, m.DeleteCharacter(ctx, p, sec.ID))
	require.Len(t, listOutboxEvents(t, pool), 2)

	// 訪客角色更新（player_code 為 null）也應寫入 character.updated。
	g := newGuest(t, m)
	gp, err := m.Resolve(ctx, g.Token)
	require.NoError(t, err)
	gUpdated, err := m.UpdateCharacter(ctx, gp, identity.UpdateCharacterInput{
		CharacterID: g.CharacterID,
		Name:        opt.Of("訪客改名"),
		JobClassID:  opt.Of(int16(231)),
		Level:       opt.Of(88),
	})
	require.NoError(t, err)

	evs = listOutboxEvents(t, pool)
	require.Len(t, evs, 3)
	require.Equal(t, realtime.AccountRoom(g.AccountID), evs[2].Room)
	require.Equal(t, events.TypeCharacterUpdated, evs[2].Type)
	require.NoError(t, json.Unmarshal(evs[2].Payload, &got))
	require.Equal(t, gUpdated.ID, got.CharacterID)
	require.Nil(t, got.PlayerCode)
	require.Equal(t, "訪客改名", got.Name)
	require.Equal(t, int16(231), got.JobClassID)
	require.Equal(t, int16(88), got.Level)
	require.True(t, got.IsActive)
}

func TestCharacterRemoved_LegacyDeactivatedIconsAndProfiles(t *testing.T) {
	m, pool, clk := newModule(t)
	ctx := t.Context()
	_, p := registerMemberPrincipal(t, m, "RMV01", "1234", "主力")

	// 建立無玩家代碼的舊已停用角色：仍在清單中、可補碼重新啟用；刪除另一隻後消失並發送事件且冪等
	legacyKeep, err := m.CreateCharacter(ctx, p, identity.CreateCharacterInput{
		PlayerCode: "OLD001", Name: "保留舊角", JobClassID: 100, Level: 40,
	})
	require.NoError(t, err)
	legacyDel, err := m.CreateCharacter(ctx, p, identity.CreateCharacterInput{
		PlayerCode: "OLD002", Name: "待刪舊角", JobClassID: 112, Level: 45,
	})
	require.NoError(t, err)
	past := clk.Now().Add(-time.Hour)
	_, err = pool.Exec(ctx, `
		UPDATE identity.characters
		SET deleted_at = $2, player_code = NULL, is_primary = false, updated_at = $2
		WHERE id = ANY($1::uuid[])`, []uuid.UUID{legacyKeep.ID, legacyDel.ID}, past)
	require.NoError(t, err)

	chars, err := m.ListMyCharacters(ctx, p)
	require.NoError(t, err)
	require.Len(t, chars, 3)
	require.False(t, chars[1].IsActive)
	require.Nil(t, chars[1].PlayerCode)
	require.False(t, chars[2].IsActive)
	require.Nil(t, chars[2].PlayerCode)

	// 重新啟用無碼角色時，缺碼與撞碼皆須拒絕。
	_, err = m.UpdateCharacter(ctx, p, identity.UpdateCharacterInput{
		CharacterID: legacyKeep.ID,
		IsActive:    opt.Of(true),
	})
	testkit.RequireCode(t, err, identity.ErrPlayerCodeInvalid.Code)
	require.NotNil(t, chars[0].PlayerCode)
	_, err = m.UpdateCharacter(ctx, p, identity.UpdateCharacterInput{
		CharacterID: legacyKeep.ID,
		IsActive:    opt.Of(true),
		PlayerCode:  opt.Of(*chars[0].PlayerCode),
	})
	testkit.RequireCode(t, err, identity.ErrPlayerCodeTaken.Code)

	reactivated, err := m.UpdateCharacter(ctx, p, identity.UpdateCharacterInput{
		CharacterID: legacyKeep.ID,
		IsActive:    opt.Of(true),
		PlayerCode:  opt.Of("OLDNEW1"),
	})
	require.NoError(t, err)
	require.True(t, reactivated.IsActive)
	require.Equal(t, "OLDNEW1", *reactivated.PlayerCode)

	eventsBefore := len(listOutboxEvents(t, pool))
	deleteTime := clk.Now()
	require.NoError(t, m.DeleteCharacter(ctx, p, legacyDel.ID))
	evs := listOutboxEvents(t, pool)
	require.Len(t, evs, eventsBefore+1)
	var got events.CharacterUpdated
	require.NoError(t, json.Unmarshal(evs[len(evs)-1].Payload, &got))
	require.Equal(t, legacyDel.ID, got.CharacterID)
	require.False(t, got.IsActive)
	require.Nil(t, got.PlayerCode)

	var (
		gotDeletedAt  *time.Time
		gotRemovedAt  *time.Time
		gotUpdatedAt  time.Time
		gotPlayerCode *string
		gotIsPrimary  bool
	)
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT deleted_at, removed_at, updated_at, player_code, is_primary
		FROM identity.characters WHERE id = $1`, legacyDel.ID).
		Scan(&gotDeletedAt, &gotRemovedAt, &gotUpdatedAt, &gotPlayerCode, &gotIsPrimary))
	require.NotNil(t, gotDeletedAt)
	require.True(t, past.Equal(*gotDeletedAt), "刪除已停用角色應保留原 deleted_at")
	require.NotNil(t, gotRemovedAt)
	require.True(t, deleteTime.Equal(*gotRemovedAt), "首次刪除應寫入 removed_at")
	require.True(t, deleteTime.Equal(gotUpdatedAt), "首次刪除應更新 updated_at")
	require.Nil(t, gotPlayerCode)
	require.False(t, gotIsPrimary)

	// 重複刪除冪等：推進時鐘後不覆寫 removed_at／updated_at、不重發事件；刪除後不可再編輯
	clk.Advance(time.Minute)
	require.NoError(t, m.DeleteCharacter(ctx, p, legacyDel.ID))
	require.Len(t, listOutboxEvents(t, pool), eventsBefore+1)
	var (
		gotRemovedAtAgain *time.Time
		gotUpdatedAtAgain time.Time
	)
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT removed_at, updated_at FROM identity.characters WHERE id = $1`, legacyDel.ID).
		Scan(&gotRemovedAtAgain, &gotUpdatedAtAgain))
	require.NotNil(t, gotRemovedAtAgain)
	require.True(t, deleteTime.Equal(*gotRemovedAtAgain), "重複刪除不應覆寫 removed_at")
	require.True(t, deleteTime.Equal(gotUpdatedAtAgain), "重複刪除不應覆寫 updated_at")
	_, err = m.UpdateCharacter(ctx, p, identity.UpdateCharacterInput{
		CharacterID: legacyDel.ID,
		Name:        opt.Of("偷改"),
	})
	testkit.RequireCode(t, err, identity.ErrCharacterNotFound.Code)

	chars, err = m.ListMyCharacters(ctx, p)
	require.NoError(t, err)
	require.Len(t, chars, 2)

	// 歷史顯示 view 仍能讀到已刪除角色
	var profileName string
	var profileCode *string
	err = pool.QueryRow(ctx, `SELECT name, player_code FROM identity.character_profiles_v WHERE id = $1`, legacyDel.ID).Scan(&profileName, &profileCode)
	require.NoError(t, err)
	require.Equal(t, "待刪舊角", profileName)
	require.Nil(t, profileCode)

	// 頭像：停用期間保留但不可公開讀取，重新啟用恢復，刪除後一併清除（含停用後再刪除）
	const tinyPNG = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII="
	icon := tinyPNG
	withIcon1, err := m.CreateCharacter(ctx, p, identity.CreateCharacterInput{
		PlayerCode: "ICO001", Name: "圖示一", JobClassID: 0, Level: 10, IconBase64: &icon,
	})
	require.NoError(t, err)
	_, err = m.UpdateCharacter(ctx, p, identity.UpdateCharacterInput{
		CharacterID: withIcon1.ID,
		IsActive:    opt.Of(false),
	})
	require.NoError(t, err)
	var iconCount int
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM identity.character_icons WHERE character_id = $1`, withIcon1.ID).Scan(&iconCount))
	require.Equal(t, 1, iconCount, "停用期間應保留圖示資料")
	_, err = m.CharacterAvatar(ctx, withIcon1.ID)
	require.Error(t, err)
	_, err = m.UpdateCharacter(ctx, p, identity.UpdateCharacterInput{
		CharacterID: withIcon1.ID,
		IsActive:    opt.Of(true),
	})
	require.NoError(t, err)
	_, err = m.CharacterAvatar(ctx, withIcon1.ID)
	require.NoError(t, err)
	require.NoError(t, m.DeleteCharacter(ctx, p, withIcon1.ID))
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM identity.character_icons WHERE character_id = $1`, withIcon1.ID).Scan(&iconCount))
	require.Equal(t, 0, iconCount, "刪除啟用角色應一併清除圖示")

	withIcon2, err := m.CreateCharacter(ctx, p, identity.CreateCharacterInput{
		PlayerCode: "ICO002", Name: "圖示二", JobClassID: 0, Level: 10, IconBase64: &icon,
	})
	require.NoError(t, err)
	_, err = m.UpdateCharacter(ctx, p, identity.UpdateCharacterInput{
		CharacterID: withIcon2.ID,
		IsActive:    opt.Of(false),
	})
	require.NoError(t, err)
	require.NoError(t, m.DeleteCharacter(ctx, p, withIcon2.ID))
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM identity.character_icons WHERE character_id = $1`, withIcon2.ID).Scan(&iconCount))
	require.Equal(t, 0, iconCount, "刪除已停用角色也應一併清除圖示")
}

// pinErr 只取 UpdatePIN 的錯誤，供不關心是否撤銷 session 的斷言使用。
func pinErr(_ bool, err error) error { return err }
