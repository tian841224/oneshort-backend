//go:build integration

// 用途：Discord OAuth（授權、登入、訪客升級與離開、綁定與解除綁定）的整合測試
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
	"github.com/tian841224/oneshort-backend/internal/messaging"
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
	// 這組資料沒有公會或隊伍，僅使用呼叫端交易。
	m.Wire(new(party.Module), new(messaging.Module))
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
	if res.UpgradeID != nil {
		require.True(t, p.IsGuest())
		require.Empty(t, res.Token)
		require.NotEmpty(t, res.UpgradeToken)
		require.NotNil(t, res.Character)
		res, err = m.CompleteDiscordUpgrade(ctx, p, identity.DiscordUpgradeInput{
			UpgradeID: *res.UpgradeID, Grant: res.UpgradeToken, PlayerCode: "GUEST123",
			Name: res.Character.Name, JobClassID: res.Character.JobClassID, Level: int(res.Character.Level),
		})
		require.NoError(t, err)
	}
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
	require.Nil(t, first.GuestEnded)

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
	require.Nil(t, res.GuestEnded)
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

func TestDiscordLogin_EndsGuestWithoutMovingCharacters(t *testing.T) {
	m, dc, pool, _, b := newDiscordModule(t)
	ctx := t.Context()
	for _, mode := range []string{"active", "none"} {
		t.Run(mode, func(t *testing.T) {
			subject := "dc-existing-" + mode
			target, targetP := discordLoginAs(t, m, dc, principal.Principal{}, subject)
			var original uuid.UUID
			if mode == "active" {
				ch, err := m.CreateCharacter(ctx, targetP, identity.CreateCharacterInput{Code: "TGTM1", PlayerCode: "TEST0017", Name: "目標主角", JobClassID: 112, Level: 120})
				require.NoError(t, err)
				original = ch.ID
			}
			g := newGuest(t, m)
			guestP, err := m.Resolve(ctx, g.Token)
			require.NoError(t, err)
			login, current := discordLoginAs(t, m, dc, guestP, subject)
			require.Equal(t, target.AccountID, login.AccountID)
			require.NotNil(t, login.GuestEnded)
			require.False(t, login.GuestEnded.LeftParty)
			require.Zero(t, login.GuestEnded.CancelledApplications)
			require.Contains(t, b.sessions(), guestP.SessionID)
			chars, err := m.ListMyCharacters(ctx, current)
			require.NoError(t, err)
			if mode == "active" {
				require.NotNil(t, login.Character)
				require.Equal(t, original, login.Character.ID)
				require.Len(t, chars, 1)
				require.Equal(t, original, chars[0].ID)
			} else {
				require.Nil(t, login.Character)
				require.Empty(t, chars)
			}
			var kept bool
			require.NoError(t, pool.QueryRow(ctx, `SELECT EXISTS (
				SELECT 1 FROM identity.accounts a JOIN identity.characters c ON c.account_id=a.id
				WHERE a.id=$1 AND a.kind='GUEST' AND a.guest_expired_at IS NOT NULL AND c.id=$2
			)`, g.AccountID, g.CharacterID).Scan(&kept))
			require.True(t, kept)
		})
	}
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
	require.True(t, res.HasPIN)
	me, err := m.GetMe(ctx, p)
	require.NoError(t, err)
	require.True(t, me.HasDiscord)

	// 重複綁定同一個 Discord 具有冪等性
	linkAuth2, err := m.AuthorizeDiscord(ctx, p, identity.DiscordIntentLink)
	require.NoError(t, err)
	dc.SetUser("link-c2", discord.User{ID: "dc-link-1"})
	res2, err := m.LinkDiscord(ctx, p, identity.LinkDiscordInput{
		Code: "link-c2", State: extractStateFromAuthURL(t, linkAuth2.AuthorizeURL), StateCookie: linkAuth2.StateCookie,
	})
	require.NoError(t, err)
	require.True(t, res2.HasPIN)
	me, err = m.GetMe(ctx, p)
	require.NoError(t, err)
	require.True(t, me.HasDiscord)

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
	me, err = m.GetMe(ctx, p)
	require.NoError(t, err)
	require.False(t, me.HasDiscord)
	require.NoError(t, m.UnlinkDiscord(ctx, p))

	// 純 Discord 帳號沒有 PIN 不能解除綁定
	_, dcOnlyP := discordLoginAs(t, m, dc, principal.Principal{}, "dc-only-unlink")
	err = m.UnlinkDiscord(ctx, dcOnlyP)
	testkit.RequireCode(t, err, identity.ErrLastLoginMethod.Code)

	// 設定 PIN 但沒有任何有代碼的角色仍不能解除綁定；第一次設定 PIN 保留 session
	revoked, err := m.UpdatePIN(ctx, dcOnlyP, identity.UpdatePINInput{PIN: "5678", IP: netip.MustParseAddr("203.0.113.20")})
	require.NoError(t, err)
	require.False(t, revoked)
	err = m.UnlinkDiscord(ctx, dcOnlyP)
	testkit.RequireCode(t, err, identity.ErrLastLoginMethod.Code)

	// 已停用但有代碼的角色仍可用快速登入進入帳號，因此也能解除綁定
	ch, err := m.CreateCharacter(ctx, dcOnlyP, identity.CreateCharacterInput{
		Code: "UNLK1", PlayerCode: "TEST0018", Name: "可登入角色", JobClassID: 100, Level: 20,
	})
	require.NoError(t, err)
	require.NoError(t, m.DeleteCharacter(ctx, dcOnlyP, ch.ID))
	require.NoError(t, m.UnlinkDiscord(ctx, dcOnlyP))

	login, err := m.QuickLogin(ctx, principal.Principal{}, identity.QuickLoginInput{
		Code: "UNLK1", PIN: "5678", IP: netip.MustParseAddr("203.0.113.21"),
	})
	require.NoError(t, err)
	require.Nil(t, login.Character)
}

// linkDiscord 走完整的授權與綁定流程，回傳綁定結果與錯誤。
func linkDiscord(t *testing.T, m *identity.Module, dc *discord.Fake, p principal.Principal, subject string) (identity.LinkDiscordResult, error) {
	t.Helper()
	ctx := t.Context()
	auth, err := m.AuthorizeDiscord(ctx, p, identity.DiscordIntentLink)
	require.NoError(t, err)
	code := "link-" + uuid.NewString()
	dc.SetUser(code, discord.User{ID: subject})
	return m.LinkDiscord(ctx, p, identity.LinkDiscordInput{
		Code: code, State: extractStateFromAuthURL(t, auth.AuthorizeURL), StateCookie: auth.StateCookie,
	})
}

func TestLinkDiscord_RejectsDiscordBoundToAnotherAccount(t *testing.T) {
	m, dc, pool, _, b := newDiscordModule(t)
	ctx := t.Context()
	_, a := registerMemberPrincipal(t, m, "TAKEN1", "1111", "原帳號角色")
	_, bP := registerMemberPrincipal(t, m, "TAKEN2", "2222", "另一帳號角色")
	_, err := linkDiscord(t, m, dc, a, "dc-taken")
	require.NoError(t, err)

	_, err = linkDiscord(t, m, dc, bP, "dc-taken")
	testkit.RequireCode(t, err, "IDENTITY_DISCORD_TAKEN")

	// Discord 仍只綁在 A；B 沒有新增任何登入身分。
	var owner uuid.UUID
	var total int
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*), min(account_id::text)::uuid FROM identity.auth_identities WHERE provider = 'DISCORD' AND subject = 'dc-taken'`,
	).Scan(&total, &owner))
	require.Equal(t, 1, total)
	require.Equal(t, a.AccountID, owner)
	bMe, err := m.GetMe(ctx, bP)
	require.NoError(t, err)
	require.False(t, bMe.HasDiscord)
	aMe, err := m.GetMe(ctx, a)
	require.NoError(t, err)
	require.True(t, aMe.HasDiscord)

	// 雙方 session 都沒有被撤銷。
	require.Empty(t, b.sessions())
}

func TestLinkDiscord_RelinkAfterOriginalAccountUnlinks(t *testing.T) {
	m, dc, _, _, _ := newDiscordModule(t)
	ctx := t.Context()
	_, a := registerMemberPrincipal(t, m, "RELINK1", "1111", "原帳號角色")
	_, bP := registerMemberPrincipal(t, m, "RELINK2", "2222", "另一帳號角色")
	_, err := linkDiscord(t, m, dc, a, "dc-relink")
	require.NoError(t, err)
	_, err = linkDiscord(t, m, dc, bP, "dc-relink")
	testkit.RequireCode(t, err, "IDENTITY_DISCORD_TAKEN")

	require.NoError(t, m.UnlinkDiscord(ctx, a))
	res, err := linkDiscord(t, m, dc, bP, "dc-relink")
	require.NoError(t, err)
	require.True(t, res.HasPIN)

	bMe, err := m.GetMe(ctx, bP)
	require.NoError(t, err)
	require.True(t, bMe.HasDiscord)
	aMe, err := m.GetMe(ctx, a)
	require.NoError(t, err)
	require.False(t, aMe.HasDiscord)
}

func TestLinkDiscord_BanTakesPrecedenceOverTaken(t *testing.T) {
	m, dc, pool, clk, b := newDiscordModule(t)
	ctx := t.Context()
	_, a := registerMemberPrincipal(t, m, "BANTK1", "1111", "原帳號角色")
	_, bP := registerMemberPrincipal(t, m, "BANTK2", "2222", "另一帳號角色")
	_, err := linkDiscord(t, m, dc, a, "dc-ban-taken")
	require.NoError(t, err)

	banID, err := uuid.NewV7()
	require.NoError(t, err)
	_, err = pool.Exec(ctx,
		`INSERT INTO identity.bans (id, provider, subject, reason, created_at) VALUES ($1, 'DISCORD', 'dc-ban-taken', '封禁', $2)`,
		banID, clk.Now())
	require.NoError(t, err)

	_, err = linkDiscord(t, m, dc, bP, "dc-ban-taken")
	testkit.RequireCode(t, err, identity.ErrAccountBanned.Code)
	// 只撤銷提出綁定的帳號，原帳號 A 的 session 不受影響。
	require.Contains(t, b.sessions(), bP.SessionID)
	require.NotContains(t, b.sessions(), a.SessionID)
}

func TestLinkDiscord_ConcurrentLinksOfSameDiscordAllowOnlyOne(t *testing.T) {
	m, dc, pool, _, _ := newDiscordModule(t)
	ctx := t.Context()
	principals := make([]principal.Principal, 4)
	for i := range principals {
		_, principals[i] = registerMemberPrincipal(t, m, "RACEDC"+string(rune('1'+i)), "1111", "並發角色")
	}
	auths := make([]identity.LinkDiscordInput, len(principals))
	for i, p := range principals {
		auth, err := m.AuthorizeDiscord(ctx, p, identity.DiscordIntentLink)
		require.NoError(t, err)
		code := "race-" + uuid.NewString()
		dc.SetUser(code, discord.User{ID: "dc-race-link"})
		auths[i] = identity.LinkDiscordInput{Code: code, State: extractStateFromAuthURL(t, auth.AuthorizeURL), StateCookie: auth.StateCookie}
	}

	var linked, taken atomic.Int32
	errs := testkit.RunConcurrently(len(principals), func(i int) error {
		_, err := m.LinkDiscord(ctx, principals[i], auths[i])
		switch {
		case err == nil:
			linked.Add(1)
			return nil
		case apperr.CodeOf(err) == "IDENTITY_DISCORD_TAKEN":
			taken.Add(1)
			return nil
		default:
			return err
		}
	})
	for _, err := range errs {
		require.NoError(t, err)
	}
	require.EqualValues(t, 1, linked.Load())
	require.EqualValues(t, 3, taken.Load())

	var total int
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*) FROM identity.auth_identities WHERE provider = 'DISCORD' AND subject = 'dc-race-link'`).Scan(&total))
	require.Equal(t, 1, total)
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
	require.True(t, res.HasPIN)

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
