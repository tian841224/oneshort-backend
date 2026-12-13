//go:build integration

// 用途：Discord OAuth（授權、登入、訪客升級與合併、綁定與解除綁定）與會員帳號合併的整合測試
// （需要真的 PostgreSQL 與 Redis）。

package identity_test

import (
	"context"
	"io"
	"log/slog"
	"net/netip"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/identity/discord"
	"github.com/tian841224/oneshort-backend/internal/party"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func newDiscordModule(t *testing.T) (*identity.Module, *discord.Fake, *db.Pool, *testkit.Clock, *recordingBroadcaster) {
	t.Helper()
	pool := newDB(t)
	rdb := testkit.NewRedis(t)
	clk := testkit.NewClock()
	b := &recordingBroadcaster{}
	dc := discord.NewFake("https://app.example/auth/discord/callback")
	m := identity.New(identity.Deps{
		Pool:                pool,
		Tx:                  db.NewRunner(pool, db.Hooks{}),
		Redis:               rdb,
		Clock:               clk,
		Logger:              slog.New(slog.NewTextHandler(io.Discard, nil)),
		Sessions:            b,
		PINPepper:           "test-pin-pepper",
		Discord:             dc,
		DiscordClientSecret: "test-discord-client-secret",
		OAuthStatePrefix:    "test-oauth-" + uuid.NewString() + ":",
	})
	// 會員合併查詢只使用呼叫端交易，不需要啟動其他隊伍功能。
	m.Wire(new(party.Module))
	return m, dc, pool, clk, b
}

func extractStateFromAuthURL(t *testing.T, rawURL string) string {
	t.Helper()
	u, err := url.Parse(rawURL)
	require.NoError(t, err)
	state := u.Query().Get("state")
	require.NotEmpty(t, state)
	return state
}

func discordLoginAs(t *testing.T, m *identity.Module, dc *discord.Fake, p principal.Principal, discordUserID string) (identity.DiscordLoginResult, principal.Principal) {
	t.Helper()
	ctx := context.Background()
	authRes, err := m.AuthorizeDiscord(ctx, p, identity.DiscordIntentLogin)
	require.NoError(t, err)
	state := extractStateFromAuthURL(t, authRes.AuthorizeURL)
	code := "code-" + uuid.NewString()
	dc.SetUser(code, discord.User{ID: discordUserID})

	res, err := m.CompleteDiscordLogin(ctx, p, identity.DiscordCallbackInput{
		Code:        code,
		State:       state,
		StateCookie: authRes.StateCookie,
		UserAgent:   "test-agent",
		IP:          netip.MustParseAddr("203.0.113.20"),
	})
	require.NoError(t, err)
	newP, err := m.Resolve(ctx, res.Token)
	require.NoError(t, err)
	return res, newP
}

func TestDiscordLogin_NewMemberExistingAndSwitchAccount(t *testing.T) {
	m, dc, _, _, b := newDiscordModule(t)
	ctx := context.Background()

	// 首次以未綁定 Discord 登入：建立無角色、無 PIN 的正式會員帳號
	first, p1 := discordLoginAs(t, m, dc, principal.Principal{}, "dc-user-1")
	require.Equal(t, principal.KindMember, first.Kind)
	require.Nil(t, first.Character)
	require.Nil(t, first.GuestMerge)

	me, err := m.GetMe(ctx, p1)
	require.NoError(t, err)
	require.Nil(t, me.Character)
	require.False(t, me.HasPIN)
	require.True(t, me.HasDiscord)

	// 同一 Discord 再次登入：登入同一帳號
	second, p2 := discordLoginAs(t, m, dc, principal.Principal{}, "dc-user-1")
	require.Equal(t, first.AccountID, second.AccountID)
	require.NotEqual(t, first.Token, second.Token)
	require.Equal(t, first.AccountID, p2.AccountID)

	// 另一個已登入會員走 Discord 登入：切換帳號、撤銷舊會員 session、不合併資料
	memberRes, memberP := registerMemberPrincipal(t, m, "SW1", "1234", "原本帳號")
	switched, _ := discordLoginAs(t, m, dc, memberP, "dc-user-1")
	require.Equal(t, first.AccountID, switched.AccountID)
	require.Contains(t, b.sessions(), memberP.SessionID)
	resolvedOld, err := m.Resolve(ctx, memberRes.Token)
	require.NoError(t, err)
	require.False(t, resolvedOld.HasSession())

	// 確認舊會員原本的 session 已被撤銷
	_, err = m.GetMe(ctx, memberP)
	testkit.RequireCode(t, err, apperr.CodeAccessSessionRequired)
}

func TestDiscordLogin_UpgradesUnexpiredGuest(t *testing.T) {
	m, dc, pool, _, b := newDiscordModule(t)
	ctx := context.Background()

	g, err := m.CreateGuest(ctx, principal.Principal{}, identity.CreateGuestInput{
		Name: "訪客小名", JobClassID: 100, Level: 55, IP: netip.MustParseAddr("203.0.113.30"),
	})
	require.NoError(t, err)
	guestP, err := m.Resolve(ctx, g.Token)
	require.NoError(t, err)

	res, memberP := discordLoginAs(t, m, dc, guestP, "dc-guest-upgrade")
	require.Equal(t, g.AccountID, res.AccountID)
	require.Equal(t, principal.KindMember, res.Kind)
	require.Nil(t, res.GuestMerge)
	require.NotNil(t, res.Character)
	require.Equal(t, g.CharacterID, res.Character.ID)
	require.Nil(t, res.Character.Code)
	require.Equal(t, "訪客小名", res.Character.Name)

	// 原訪客 session 必須撤銷以防 session fixation
	require.Contains(t, b.sessions(), guestP.SessionID)
	afterOld, err := m.Resolve(ctx, g.Token)
	require.NoError(t, err)
	require.False(t, afterOld.HasSession())

	var kind string
	var upgradedAt *time.Time
	require.NoError(t, pool.QueryRow(ctx, `SELECT kind, upgraded_at FROM identity.accounts WHERE id = $1`, g.AccountID).Scan(&kind, &upgradedAt))
	require.Equal(t, "MEMBER", kind)
	require.NotNil(t, upgradedAt)

	me, err := m.GetMe(ctx, memberP)
	require.NoError(t, err)
	require.False(t, me.HasPIN)
	require.True(t, me.HasDiscord)
}

func TestDiscordLogin_GuestMergeWithAndWithoutTargetCharacters(t *testing.T) {
	m, dc, pool, _, b := newDiscordModule(t)
	ctx := context.Background()

	t.Run("target has active character keeps target primary", func(t *testing.T) {
		targetRes, targetP := discordLoginAs(t, m, dc, principal.Principal{}, "dc-merge-target-1")
		targetChar, err := m.CreateCharacter(ctx, targetP, identity.CreateCharacterInput{
			Code: "TGTM1", Name: "目標主角", JobClassID: 112, Level: 120,
		})
		require.NoError(t, err)
		_, err = m.SwitchSessionCharacter(ctx, targetP, targetChar.ID)
		require.NoError(t, err)

		g, err := m.CreateGuest(ctx, principal.Principal{}, identity.CreateGuestInput{
			Name: "訪客甲", JobClassID: 0, Level: 10, IP: netip.MustParseAddr("203.0.113.31"),
		})
		require.NoError(t, err)
		guestP, err := m.Resolve(ctx, g.Token)
		require.NoError(t, err)

		merged, _ := discordLoginAs(t, m, dc, guestP, "dc-merge-target-1")
		require.Equal(t, targetRes.AccountID, merged.AccountID)
		require.NotNil(t, merged.GuestMerge)
		require.Empty(t, merged.GuestMerge.Claimed)
		require.NotNil(t, merged.Character)
		require.Equal(t, targetChar.ID, merged.Character.ID)
		require.Contains(t, b.sessions(), guestP.SessionID)

		var guestCount int
		require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM identity.accounts WHERE id = $1`, g.AccountID).Scan(&guestCount))
		require.Zero(t, guestCount)
	})

	t.Run("target has no active character adopts guest character", func(t *testing.T) {
		targetRes, _ := discordLoginAs(t, m, dc, principal.Principal{}, "dc-merge-target-2")
		g, err := m.CreateGuest(ctx, principal.Principal{}, identity.CreateGuestInput{
			Name: "被收養訪客", JobClassID: 200, Level: 75, IP: netip.MustParseAddr("203.0.113.32"),
		})
		require.NoError(t, err)
		guestP, err := m.Resolve(ctx, g.Token)
		require.NoError(t, err)

		merged, mergedP := discordLoginAs(t, m, dc, guestP, "dc-merge-target-2")
		require.Equal(t, targetRes.AccountID, merged.AccountID)
		require.NotNil(t, merged.GuestMerge)
		require.NotNil(t, merged.Character)
		require.Equal(t, g.CharacterID, merged.Character.ID)
		require.Nil(t, merged.Character.Code)
		require.Equal(t, "被收養訪客", merged.Character.Name)

		chars, err := m.ListMyCharacters(ctx, mergedP)
		require.NoError(t, err)
		require.Len(t, chars, 1)
		require.Equal(t, g.CharacterID, chars[0].ID)
		require.True(t, chars[0].IsPrimary)
		require.Nil(t, chars[0].Code)
	})
}

func TestDiscordLogin_BanChecksAndSessionRevocation(t *testing.T) {
	m, dc, pool, clk, b := newDiscordModule(t)
	ctx := context.Background()

	// 未綁定帳號前即針對 Discord 識別封禁
	banID, err := uuid.NewV7()
	require.NoError(t, err)
	now := clk.Now()
	_, err = pool.Exec(ctx, `
		INSERT INTO identity.bans (id, provider, subject, reason, created_at)
		VALUES ($1, 'DISCORD', 'dc-banned-unbound', '濫用', $2)`,
		banID, now,
	)
	require.NoError(t, err)

	authRes, err := m.AuthorizeDiscord(ctx, principal.Principal{}, identity.DiscordIntentLogin)
	require.NoError(t, err)
	state := extractStateFromAuthURL(t, authRes.AuthorizeURL)
	dc.SetUser("code-ban-1", discord.User{ID: "dc-banned-unbound"})
	_, err = m.CompleteDiscordLogin(ctx, principal.Principal{}, identity.DiscordCallbackInput{
		Code: "code-ban-1", State: state, StateCookie: authRes.StateCookie,
	})
	testkit.RequireCode(t, err, identity.ErrAccountBanned.Code)

	// 訪客嘗試升級至被封禁的未綁定 Discord：拒絕升級並撤銷訪客 session
	g, err := m.CreateGuest(ctx, principal.Principal{}, identity.CreateGuestInput{
		Name: "封禁訪客", JobClassID: 0, Level: 10, IP: netip.MustParseAddr("203.0.113.35"),
	})
	require.NoError(t, err)
	guestP, err := m.Resolve(ctx, g.Token)
	require.NoError(t, err)
	authGuest, err := m.AuthorizeDiscord(ctx, guestP, identity.DiscordIntentLogin)
	require.NoError(t, err)
	dc.SetUser("code-ban-guest", discord.User{ID: "dc-banned-unbound"})
	_, err = m.CompleteDiscordLogin(ctx, guestP, identity.DiscordCallbackInput{
		Code: "code-ban-guest", State: extractStateFromAuthURL(t, authGuest.AuthorizeURL), StateCookie: authGuest.StateCookie,
	})
	testkit.RequireCode(t, err, identity.ErrAccountBanned.Code)
	require.Contains(t, b.sessions(), guestP.SessionID)
	afterGuestBan, err := m.Resolve(ctx, g.Token)
	require.NoError(t, err)
	require.False(t, afterGuestBan.HasSession())

	// 已綁定帳號且持有既有 session 時被封禁：拒絕登入並撤銷該帳號所有 session
	loginRes, memberP := discordLoginAs(t, m, dc, principal.Principal{}, "dc-banned-bound")
	banID2, err := uuid.NewV7()
	require.NoError(t, err)
	until := clk.Now().Add(time.Hour)
	_, err = pool.Exec(ctx, `
		INSERT INTO identity.bans (id, provider, subject, reason, banned_until, created_at)
		VALUES ($1, 'DISCORD', 'dc-banned-bound', '違規', $2, $3)`,
		banID2, until, now,
	)
	require.NoError(t, err)

	authRes2, err := m.AuthorizeDiscord(ctx, principal.Principal{}, identity.DiscordIntentLogin)
	require.NoError(t, err)
	state2 := extractStateFromAuthURL(t, authRes2.AuthorizeURL)
	dc.SetUser("code-ban-2", discord.User{ID: "dc-banned-bound"})
	_, err = m.CompleteDiscordLogin(ctx, principal.Principal{}, identity.DiscordCallbackInput{
		Code: "code-ban-2", State: state2, StateCookie: authRes2.StateCookie,
	})
	testkit.RequireCode(t, err, identity.ErrAccountBanned.Code)
	require.Contains(t, b.sessions(), memberP.SessionID)

	_, err = m.GetMe(ctx, memberP)
	testkit.RequireCode(t, err, apperr.CodeAccessSessionRequired)

	// 封禁到期後可再次登入
	clk.Advance(time.Hour + time.Second)
	resAfterExpiry, _ := discordLoginAs(t, m, dc, principal.Principal{}, "dc-banned-bound")
	require.Equal(t, loginRes.AccountID, resAfterExpiry.AccountID)
}

func TestDiscordOAuth_StateAndExternalErrors(t *testing.T) {
	m, dc, _, clk, _ := newDiscordModule(t)
	ctx := context.Background()
	_, memberP := registerMemberPrincipal(t, m, "OAUTH1", "1234", "成員")
	_, otherP := registerMemberPrincipal(t, m, "OAUTH2", "1234", "他人")

	// link state 不能拿來登入
	linkAuth, err := m.AuthorizeDiscord(ctx, memberP, identity.DiscordIntentLink)
	require.NoError(t, err)
	linkState := extractStateFromAuthURL(t, linkAuth.AuthorizeURL)
	_, err = m.CompleteDiscordLogin(ctx, principal.Principal{}, identity.DiscordCallbackInput{
		Code: "any", State: linkState, StateCookie: linkAuth.StateCookie,
	})
	testkit.RequireCode(t, err, identity.ErrOAuthStateInvalid.Code)

	// login state 不能拿來綁定
	loginAuth, err := m.AuthorizeDiscord(ctx, principal.Principal{}, identity.DiscordIntentLogin)
	require.NoError(t, err)
	loginState := extractStateFromAuthURL(t, loginAuth.AuthorizeURL)
	_, err = m.LinkDiscord(ctx, memberP, identity.LinkDiscordInput{
		Code: "any", State: loginState, StateCookie: loginAuth.StateCookie,
	})
	testkit.RequireCode(t, err, identity.ErrOAuthStateInvalid.Code)

	// 其他帳號不能拿別人的 link state 去綁定
	_, err = m.LinkDiscord(ctx, otherP, identity.LinkDiscordInput{
		Code: "any", State: linkState, StateCookie: linkAuth.StateCookie,
	})
	testkit.RequireCode(t, err, identity.ErrOAuthStateInvalid.Code)

	// state 重放被拒
	dc.SetUser("valid-once", discord.User{ID: "dc-replay-check"})
	_, err = m.CompleteDiscordLogin(ctx, principal.Principal{}, identity.DiscordCallbackInput{
		Code: "valid-once", State: loginState, StateCookie: loginAuth.StateCookie,
	})
	require.NoError(t, err)
	_, err = m.CompleteDiscordLogin(ctx, principal.Principal{}, identity.DiscordCallbackInput{
		Code: "valid-once", State: loginState, StateCookie: loginAuth.StateCookie,
	})
	testkit.RequireCode(t, err, identity.ErrOAuthStateInvalid.Code)

	// 外部錯誤對應
	authErr, err := m.AuthorizeDiscord(ctx, principal.Principal{}, identity.DiscordIntentLogin)
	require.NoError(t, err)
	stateErr := extractStateFromAuthURL(t, authErr.AuthorizeURL)
	dc.SetError("bad-code", discord.ErrInvalidGrant)
	_, err = m.CompleteDiscordLogin(ctx, principal.Principal{}, identity.DiscordCallbackInput{
		Code: "bad-code", State: stateErr, StateCookie: authErr.StateCookie,
	})
	testkit.RequireCode(t, err, identity.ErrOAuthFailed.Code)

	authDown, err := m.AuthorizeDiscord(ctx, principal.Principal{}, identity.DiscordIntentLogin)
	require.NoError(t, err)
	stateDown := extractStateFromAuthURL(t, authDown.AuthorizeURL)
	dc.SetError("down-code", discord.ErrUnavailable)
	_, err = m.CompleteDiscordLogin(ctx, principal.Principal{}, identity.DiscordCallbackInput{
		Code: "down-code", State: stateDown, StateCookie: authDown.StateCookie,
	})
	testkit.RequireCode(t, err, identity.ErrDiscordUnavailable.Code)

	// state cookie 過期
	authExp, err := m.AuthorizeDiscord(ctx, principal.Principal{}, identity.DiscordIntentLogin)
	require.NoError(t, err)
	stateExp := extractStateFromAuthURL(t, authExp.AuthorizeURL)
	clk.Advance(6 * time.Minute)
	_, err = m.CompleteDiscordLogin(ctx, principal.Principal{}, identity.DiscordCallbackInput{
		Code: "any", State: stateExp, StateCookie: authExp.StateCookie,
	})
	testkit.RequireCode(t, err, identity.ErrOAuthStateInvalid.Code)
}

func TestLinkAndUnlinkDiscord_RulesAndIdempotency(t *testing.T) {
	m, dc, _, _, _ := newDiscordModule(t)
	ctx := context.Background()

	// 只有快速登入的會員綁定 Discord
	_, p := registerMemberPrincipal(t, m, "LINK1", "1234", "綁定測試")
	linkAuth, err := m.AuthorizeDiscord(ctx, p, identity.DiscordIntentLink)
	require.NoError(t, err)
	dc.SetUser("link-c1", discord.User{ID: "dc-link-1"})
	res, err := m.LinkDiscord(ctx, p, identity.LinkDiscordInput{
		Code: "link-c1", State: extractStateFromAuthURL(t, linkAuth.AuthorizeURL), StateCookie: linkAuth.StateCookie,
	})
	require.NoError(t, err)
	require.True(t, res.Linked)
	require.True(t, res.HasPIN)

	// 重複綁定同一個 Discord 具有冪等性
	linkAuth2, err := m.AuthorizeDiscord(ctx, p, identity.DiscordIntentLink)
	require.NoError(t, err)
	dc.SetUser("link-c2", discord.User{ID: "dc-link-1"})
	res2, err := m.LinkDiscord(ctx, p, identity.LinkDiscordInput{
		Code: "link-c2", State: extractStateFromAuthURL(t, linkAuth2.AuthorizeURL), StateCookie: linkAuth2.StateCookie,
	})
	require.NoError(t, err)
	require.True(t, res2.Linked)

	// 綁定另一個 Discord 帳號被拒（本帳號已有 Discord）
	linkAuth3, err := m.AuthorizeDiscord(ctx, p, identity.DiscordIntentLink)
	require.NoError(t, err)
	dc.SetUser("link-c3", discord.User{ID: "dc-link-other"})
	_, err = m.LinkDiscord(ctx, p, identity.LinkDiscordInput{
		Code: "link-c3", State: extractStateFromAuthURL(t, linkAuth3.AuthorizeURL), StateCookie: linkAuth3.StateCookie,
	})
	testkit.RequireCode(t, err, identity.ErrDiscordAlreadyLinked.Code)

	// 解除綁定成功且具冪等性
	require.NoError(t, m.UnlinkDiscord(ctx, p))
	me, err := m.GetMe(ctx, p)
	require.NoError(t, err)
	require.False(t, me.HasDiscord)
	require.NoError(t, m.UnlinkDiscord(ctx, p))

	// 純 Discord 帳號沒有 PIN 不能解除綁定
	_, dcOnlyP := discordLoginAs(t, m, dc, principal.Principal{}, "dc-only-unlink")
	err = m.UnlinkDiscord(ctx, dcOnlyP)
	testkit.RequireCode(t, err, identity.ErrLastLoginMethod.Code)

	// 設定 PIN 但沒有啟用中的有代碼角色（例如只有收養來的無代碼角色）仍不能解除綁定
	require.NoError(t, m.UpdatePIN(ctx, dcOnlyP, "5678"))
	err = m.UnlinkDiscord(ctx, dcOnlyP)
	testkit.RequireCode(t, err, identity.ErrLastLoginMethod.Code)

	// 補上角色代碼後即可解除綁定
	ch, err := m.CreateCharacter(ctx, dcOnlyP, identity.CreateCharacterInput{
		Code: "UNLK1", Name: "可登入角色", JobClassID: 100, Level: 20,
	})
	require.NoError(t, err)
	require.NoError(t, m.UnlinkDiscord(ctx, dcOnlyP))

	// 停用最後一個有代碼的角色前若沒綁 Discord 會失去所有登入方式？規則只限制解除時檢查；
	// 確認軟刪除該角色且仍已綁定 Discord 時（重新綁定後刪除角色）無法解除
	linkAgain, err := m.AuthorizeDiscord(ctx, dcOnlyP, identity.DiscordIntentLink)
	require.NoError(t, err)
	dc.SetUser("link-again", discord.User{ID: "dc-only-unlink"})
	_, err = m.LinkDiscord(ctx, dcOnlyP, identity.LinkDiscordInput{
		Code: "link-again", State: extractStateFromAuthURL(t, linkAgain.AuthorizeURL), StateCookie: linkAgain.StateCookie,
	})
	require.NoError(t, err)
	require.NoError(t, m.DeleteCharacter(ctx, dcOnlyP, ch.ID))
	err = m.UnlinkDiscord(ctx, dcOnlyP)
	testkit.RequireCode(t, err, identity.ErrLastLoginMethod.Code)
}

func TestUnlinkDiscord_InvalidatesMergeIntentsAfterRelink(t *testing.T) {
	m, dc, _, _, _ := newDiscordModule(t)
	ctx := t.Context()
	_, source := registerMemberPrincipal(t, m, "UNLINK1", "1111", "來源角色")
	_, target := registerMemberPrincipal(t, m, "UNLINK2", "2222", "目標角色")
	link := func(p principal.Principal, subject string) identity.LinkDiscordResult {
		t.Helper()
		auth, err := m.AuthorizeDiscord(ctx, p, identity.DiscordIntentLink)
		require.NoError(t, err)
		code := uuid.NewString()
		dc.SetUser(code, discord.User{ID: subject})
		result, err := m.LinkDiscord(ctx, p, identity.LinkDiscordInput{
			Code: code, State: extractStateFromAuthURL(t, auth.AuthorizeURL), StateCookie: auth.StateCookie,
		})
		require.NoError(t, err)
		return result
	}
	require.True(t, link(source, "old-discord").Linked)
	conflict := link(target, "old-discord")
	require.NotNil(t, conflict.MergePreview)
	require.NotNil(t, conflict.MergePreview.MergeToken)

	require.NoError(t, m.UnlinkDiscord(ctx, source))
	require.True(t, link(source, "new-discord").Linked)
	_, err := m.ConfirmAccountMerge(ctx, target, identity.ConfirmAccountMergeInput{
		MergeToken: *conflict.MergePreview.MergeToken,
	})
	testkit.RequireCode(t, err, identity.ErrMergeTokenInvalid.Code)

	sourceMe, err := m.GetMe(ctx, source)
	require.NoError(t, err)
	require.True(t, sourceMe.HasDiscord)
	sourceChars, err := m.ListMyCharacters(ctx, source)
	require.NoError(t, err)
	require.Len(t, sourceChars, 1)
	targetChars, err := m.ListMyCharacters(ctx, target)
	require.NoError(t, err)
	require.Len(t, targetChars, 1)
}

func TestLinkConflictAndConfirmAccountMerge(t *testing.T) {
	m, dc, pool, clk, b := newDiscordModule(t)
	ctx := context.Background()

	// 來源帳號：快速登入註冊 + PIN + 兩個角色 + Discord
	srcLogin, srcP := registerMemberPrincipal(t, m, "SRC1", "1111", "來源主角")
	srcSecond, err := m.CreateCharacter(ctx, srcP, identity.CreateCharacterInput{
		Code: "SRC2", Name: "來源分身", JobClassID: 0, Level: 15,
	})
	require.NoError(t, err)
	srcAuth, err := m.AuthorizeDiscord(ctx, srcP, identity.DiscordIntentLink)
	require.NoError(t, err)
	dc.SetUser("src-link", discord.User{ID: "dc-merge-src"})
	_, err = m.LinkDiscord(ctx, srcP, identity.LinkDiscordInput{
		Code: "src-link", State: extractStateFromAuthURL(t, srcAuth.AuthorizeURL), StateCookie: srcAuth.StateCookie,
	})
	require.NoError(t, err)

	// 目標帳號：快速登入註冊，並建立第二個裝置 session（驗證其他裝置保留）
	tgtLogin, tgtP := registerMemberPrincipal(t, m, "TGT1", "2222", "目標主角")
	otherDevice, err := m.QuickLogin(ctx, principal.Principal{}, identity.QuickLoginInput{
		Code: "TGT1", PIN: "2222", IP: netip.MustParseAddr("203.0.113.40"),
	})
	require.NoError(t, err)
	otherDeviceP, err := m.Resolve(ctx, otherDevice.Token)
	require.NoError(t, err)

	// 目標帳號綁定來源帳號的 Discord -> 回傳合併預覽與 5 分鐘 token
	tgtAuth, err := m.AuthorizeDiscord(ctx, tgtP, identity.DiscordIntentLink)
	require.NoError(t, err)
	dc.SetUser("tgt-conflict", discord.User{ID: "dc-merge-src"})
	linkRes, err := m.LinkDiscord(ctx, tgtP, identity.LinkDiscordInput{
		Code: "tgt-conflict", State: extractStateFromAuthURL(t, tgtAuth.AuthorizeURL), StateCookie: tgtAuth.StateCookie,
	})
	require.NoError(t, err)
	require.False(t, linkRes.Linked)
	require.NotNil(t, linkRes.MergePreview)
	require.Empty(t, linkRes.MergePreview.Blockers)
	require.NotNil(t, linkRes.MergePreview.MergeToken)
	require.NotNil(t, linkRes.MergePreview.ExpiresAt)
	require.Len(t, linkRes.MergePreview.SourceAccount.Characters, 2)
	require.Len(t, linkRes.MergePreview.TargetAccount.Characters, 1)

	mergeToken := *linkRes.MergePreview.MergeToken

	// 錯誤的帳號拿 mergeToken 確認必須失敗
	_, err = m.ConfirmAccountMerge(ctx, srcP, identity.ConfirmAccountMergeInput{MergeToken: mergeToken})
	testkit.RequireCode(t, err, identity.ErrMergeTokenInvalid.Code)

	// 確認合併
	merged, mergedP := func() (identity.ConfirmAccountMergeResult, principal.Principal) {
		res, err := m.ConfirmAccountMerge(ctx, tgtP, identity.ConfirmAccountMergeInput{
			MergeToken: mergeToken, UserAgent: "merge-ua", IP: netip.MustParseAddr("203.0.113.41"),
		})
		require.NoError(t, err)
		np, err := m.Resolve(ctx, res.Token)
		require.NoError(t, err)
		return res, np
	}()

	require.Equal(t, tgtLogin.AccountID, merged.AccountID)
	require.True(t, merged.HasPIN)
	require.True(t, merged.HasDiscord)
	require.NotNil(t, merged.Character)
	require.Equal(t, tgtLogin.Character.ID, merged.Character.ID)

	// 重複使用同一 token 必須失敗
	_, err = m.ConfirmAccountMerge(ctx, mergedP, identity.ConfirmAccountMergeInput{MergeToken: mergeToken})
	testkit.RequireCode(t, err, identity.ErrMergeTokenInvalid.Code)

	// 角色全部搬到目標帳號，來源角色皆非主角色
	chars, err := m.ListMyCharacters(ctx, mergedP)
	require.NoError(t, err)
	require.Len(t, chars, 3)
	var sawPrimary, sawSrc1, sawSrc2 bool
	for _, c := range chars {
		switch c.ID {
		case tgtLogin.Character.ID:
			sawPrimary = c.IsPrimary
		case srcLogin.Character.ID:
			sawSrc1 = !c.IsPrimary
		case srcSecond.ID:
			sawSrc2 = !c.IsPrimary
		}
	}
	require.True(t, sawPrimary && sawSrc1 && sawSrc2)

	// 來源帳號標記 merged_into 且無法再用快速登入
	var mergedInto *uuid.UUID
	var pinHash *string
	require.NoError(t, pool.QueryRow(ctx, `SELECT merged_into, pin_hash FROM identity.accounts WHERE id = $1`, srcLogin.AccountID).Scan(&mergedInto, &pinHash))
	require.NotNil(t, mergedInto)
	require.Equal(t, tgtLogin.AccountID, *mergedInto)
	require.Nil(t, pinHash)

	// 來源帳號 session 與目標帳號舊 session 已撤銷；目標帳號另一裝置 session 仍有效
	require.Contains(t, b.sessions(), srcP.SessionID)
	require.Contains(t, b.sessions(), tgtP.SessionID)
	require.NotContains(t, b.sessions(), otherDeviceP.SessionID)
	_, err = m.GetMe(ctx, otherDeviceP)
	require.NoError(t, err)

	// 搬移後的 Discord 可直接登入目標帳號
	relogin, _ := discordLoginAs(t, m, dc, principal.Principal{}, "dc-merge-src")
	require.Equal(t, tgtLogin.AccountID, relogin.AccountID)

	_ = clk
}

func TestAccountMerge_PromotesPrimaryWhenTargetHasNoActiveChars(t *testing.T) {
	m, dc, _, _, _ := newDiscordModule(t)
	ctx := context.Background()

	// 來源：有 Discord 與角色
	srcRes, srcP := registerMemberPrincipal(t, m, "PROM1", "1111", "來源主角")
	srcAuth, err := m.AuthorizeDiscord(ctx, srcP, identity.DiscordIntentLink)
	require.NoError(t, err)
	dc.SetUser("prom-src", discord.User{ID: "dc-prom-src"})
	_, err = m.LinkDiscord(ctx, srcP, identity.LinkDiscordInput{
		Code: "prom-src", State: extractStateFromAuthURL(t, srcAuth.AuthorizeURL), StateCookie: srcAuth.StateCookie,
	})
	require.NoError(t, err)

	// 目標：註冊後刪除唯一角色，使目標沒有任何啟用角色
	tgtRes, tgtP := registerMemberPrincipal(t, m, "PROM2", "2222", "目標已刪")
	require.NoError(t, m.DeleteCharacter(ctx, tgtP, tgtRes.Character.ID))

	tgtAuth, err := m.AuthorizeDiscord(ctx, tgtP, identity.DiscordIntentLink)
	require.NoError(t, err)
	dc.SetUser("prom-tgt", discord.User{ID: "dc-prom-src"})
	linkRes, err := m.LinkDiscord(ctx, tgtP, identity.LinkDiscordInput{
		Code: "prom-tgt", State: extractStateFromAuthURL(t, tgtAuth.AuthorizeURL), StateCookie: tgtAuth.StateCookie,
	})
	require.NoError(t, err)
	require.NotNil(t, linkRes.MergePreview.MergeToken)

	merged, err := m.ConfirmAccountMerge(ctx, tgtP, identity.ConfirmAccountMergeInput{
		MergeToken: *linkRes.MergePreview.MergeToken,
	})
	require.NoError(t, err)
	require.NotNil(t, merged.Character)
	require.Equal(t, srcRes.Character.ID, merged.Character.ID)

	mergedP, err := m.Resolve(ctx, merged.Token)
	require.NoError(t, err)
	chars, err := m.ListMyCharacters(ctx, mergedP)
	require.NoError(t, err)
	var promotedPrimary bool
	for _, c := range chars {
		if c.ID == srcRes.Character.ID {
			promotedPrimary = c.IsPrimary
		}
	}
	require.True(t, promotedPrimary)
}

func TestAccountMerge_BanChecksExpiryAndConcurrency(t *testing.T) {
	m, dc, pool, clk, b := newDiscordModule(t)
	ctx := context.Background()

	// 來源帳號封禁時，預覽回 BLOCKED、不發 token、撤銷來源 session
	_, srcBannedP := discordLoginAs(t, m, dc, principal.Principal{}, "dc-src-banned")
	banID, err := uuid.NewV7()
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO identity.bans (id, provider, subject, reason, created_at) VALUES ($1, 'DISCORD', 'dc-src-banned', '封禁', $2)`,
		banID, clk.Now())
	require.NoError(t, err)

	_, tgtP := registerMemberPrincipal(t, m, "BLKT1", "1234", "目標一")
	auth1, err := m.AuthorizeDiscord(ctx, tgtP, identity.DiscordIntentLink)
	require.NoError(t, err)
	dc.SetUser("blk-1", discord.User{ID: "dc-src-banned"})
	blkRes, err := m.LinkDiscord(ctx, tgtP, identity.LinkDiscordInput{
		Code: "blk-1", State: extractStateFromAuthURL(t, auth1.AuthorizeURL), StateCookie: auth1.StateCookie,
	})
	require.NoError(t, err)
	require.False(t, blkRes.Linked)
	require.NotNil(t, blkRes.MergePreview)
	require.Nil(t, blkRes.MergePreview.MergeToken)
	require.Nil(t, blkRes.MergePreview.ExpiresAt)
	require.NotEmpty(t, blkRes.MergePreview.Blockers)
	require.Equal(t, "SOURCE_ACCOUNT_BANNED", blkRes.MergePreview.Blockers[0].Code)
	require.Contains(t, b.sessions(), srcBannedP.SessionID)

	// 合併憑證過期後無法確認
	_, src2P := discordLoginAs(t, m, dc, principal.Principal{}, "dc-exp-merge")
	_ = src2P
	_, tgt2P := registerMemberPrincipal(t, m, "EXPM1", "1234", "過期目標")
	auth2, err := m.AuthorizeDiscord(ctx, tgt2P, identity.DiscordIntentLink)
	require.NoError(t, err)
	dc.SetUser("exp-2", discord.User{ID: "dc-exp-merge"})
	expRes, err := m.LinkDiscord(ctx, tgt2P, identity.LinkDiscordInput{
		Code: "exp-2", State: extractStateFromAuthURL(t, auth2.AuthorizeURL), StateCookie: auth2.StateCookie,
	})
	require.NoError(t, err)
	require.NotNil(t, expRes.MergePreview.MergeToken)

	clk.Advance(6 * time.Minute)
	_, err = m.ConfirmAccountMerge(ctx, tgt2P, identity.ConfirmAccountMergeInput{
		MergeToken: *expRes.MergePreview.MergeToken,
	})
	testkit.RequireCode(t, err, identity.ErrMergeTokenInvalid.Code)

	// 發起預覽後、確認合併前才被封禁：確認時交易內重驗封禁，撤銷 session 並回報封禁錯誤
	_, src3P := discordLoginAs(t, m, dc, principal.Principal{}, "dc-late-ban")
	_, tgt3P := registerMemberPrincipal(t, m, "LATE1", "1234", "晚封禁目標")
	auth3, err := m.AuthorizeDiscord(ctx, tgt3P, identity.DiscordIntentLink)
	require.NoError(t, err)
	dc.SetUser("late-3", discord.User{ID: "dc-late-ban"})
	lateRes, err := m.LinkDiscord(ctx, tgt3P, identity.LinkDiscordInput{
		Code: "late-3", State: extractStateFromAuthURL(t, auth3.AuthorizeURL), StateCookie: auth3.StateCookie,
	})
	require.NoError(t, err)
	require.NotNil(t, lateRes.MergePreview.MergeToken)

	banID2, err := uuid.NewV7()
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO identity.bans (id, provider, subject, reason, created_at) VALUES ($1, 'DISCORD', 'dc-late-ban', '事後封禁', $2)`,
		banID2, clk.Now())
	require.NoError(t, err)

	_, err = m.ConfirmAccountMerge(ctx, tgt3P, identity.ConfirmAccountMergeInput{
		MergeToken: *lateRes.MergePreview.MergeToken,
	})
	testkit.RequireCode(t, err, identity.ErrAccountBanned.Code)
	require.Contains(t, b.sessions(), src3P.SessionID)

	// 並發確認同一個 mergeToken：只能有一個成功，其餘皆回憑證無效
	_, _ = discordLoginAs(t, m, dc, principal.Principal{}, "dc-race-src")
	_, tgtRaceP := registerMemberPrincipal(t, m, "RACE1", "1234", "並發目標")
	authRace, err := m.AuthorizeDiscord(ctx, tgtRaceP, identity.DiscordIntentLink)
	require.NoError(t, err)
	dc.SetUser("race-4", discord.User{ID: "dc-race-src"})
	raceRes, err := m.LinkDiscord(ctx, tgtRaceP, identity.LinkDiscordInput{
		Code: "race-4", State: extractStateFromAuthURL(t, authRace.AuthorizeURL), StateCookie: authRace.StateCookie,
	})
	require.NoError(t, err)
	raceToken := *raceRes.MergePreview.MergeToken

	var succeeded atomic.Int32
	var invalid atomic.Int32
	errs := testkit.RunConcurrently(4, func(_ int) error {
		_, cerr := m.ConfirmAccountMerge(ctx, tgtRaceP, identity.ConfirmAccountMergeInput{
			MergeToken: raceToken,
		})
		switch {
		case cerr == nil:
			succeeded.Add(1)
			return nil
		case apperr.CodeOf(cerr) == identity.ErrMergeTokenInvalid.Code, apperr.CodeOf(cerr) == apperr.CodeAccessSessionRequired:
			invalid.Add(1)
			return nil
		default:
			return cerr
		}
	})
	for _, cerr := range errs {
		require.NoError(t, cerr)
	}
	require.EqualValues(t, 1, succeeded.Load())
	require.EqualValues(t, 3, invalid.Load())
}

func TestUnlinkDiscord_RejectsBannedAccountAndRevokesSessions(t *testing.T) {
	ctx := context.Background()
	m, dc, pool, clk, b := newDiscordModule(t)

	// 建立有 PIN + 有代碼角色 + 已綁定 Discord 的會員帳號（原本符合解除綁定條件）
	_, p := registerMemberPrincipal(t, m, "BANUNL", "1234", "遭封禁解綁測試")
	auth, err := m.AuthorizeDiscord(ctx, p, identity.DiscordIntentLink)
	require.NoError(t, err)
	dc.SetUser("link-ban-unlink", discord.User{ID: "dc-ban-unlink"})
	res, err := m.LinkDiscord(ctx, p, identity.LinkDiscordInput{
		Code:        "link-ban-unlink",
		State:       extractStateFromAuthURL(t, auth.AuthorizeURL),
		StateCookie: auth.StateCookie,
	})
	require.NoError(t, err)
	require.True(t, res.Linked)

	// 在持有有效 session 期間寫入 Discord 封禁
	banID, err := uuid.NewV7()
	require.NoError(t, err)
	_, err = pool.Exec(ctx,
		`INSERT INTO identity.bans (id, provider, subject, reason, created_at) VALUES ($1, 'DISCORD', 'dc-ban-unlink', '封禁測試', $2)`,
		banID, clk.Now(),
	)
	require.NoError(t, err)

	// 嘗試解除綁定以繞過封禁：必須被拒絕、撤銷所有 session 且保留 Discord 綁定
	err = m.UnlinkDiscord(ctx, p)
	testkit.RequireCode(t, err, identity.ErrAccountBanned.Code)
	require.Contains(t, b.sessions(), p.SessionID)

	var identCount int
	err = pool.QueryRow(ctx,
		`SELECT count(*) FROM identity.auth_identities WHERE account_id = $1 AND provider = 'DISCORD'`,
		p.AccountID,
	).Scan(&identCount)
	require.NoError(t, err)
	require.Equal(t, 1, identCount, "封禁帳號不得解除 Discord 綁定")
}
