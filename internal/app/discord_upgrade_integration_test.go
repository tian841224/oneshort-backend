//go:build integration

// 用途：驗證訪客經 Discord 確認後補齊角色資料與玩家代碼，並測試短效授權的隔離、重試與失效。

package app_test

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/identity/discord"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

const (
	upgradePath   = "/auth/discord/upgrade"
	upgradeCookie = "oneshort_discord_upgrade"
	upgradeBody   = `{"name":"確認角色","job_class_id":100,"level":88,"player_code":" new123 "}`
)

type pendingDiscordUpgrade struct {
	id     uuid.UUID
	cookie *http.Cookie
}

func (s identityServer) pendingUpgrade(t *testing.T, dc *discord.Fake, token, subject string) pendingDiscordUpgrade {
	t.Helper()
	return s.pendingUpgradeForJob(t, dc, token, subject, 0, 0)
}

func (s identityServer) pendingUpgradeForJob(t *testing.T, dc *discord.Fake, token, subject string, originalJob int, callbackDelay time.Duration) pendingDiscordUpgrade {
	t.Helper()
	auth, cookies := s.send(t, http.MethodGet, "/auth/discord/authorize?intent=login", randomIP(), token, "")
	require.Equal(t, http.StatusOK, auth.status)
	var data struct {
		URL string `json:"authorize_url"`
	}
	auth.decode(t, &data)
	u, err := url.Parse(data.URL)
	require.NoError(t, err)
	code := uuid.NewString()
	dc.SetUser(code, discord.User{ID: subject})
	cookies = append(cookies, &http.Cookie{Name: httpx.SessionCookieName, Value: token})
	s.clk.Advance(callbackDelay)
	callback, returned := s.sendWithCookies(t, http.MethodGet, "/auth/discord/callback?code="+code+"&state="+url.QueryEscape(u.Query().Get("state")), randomIP(), cookies, "")
	require.Equal(t, http.StatusAccepted, callback.status, string(callback.body))
	require.Empty(t, callback.header.Get("X-Oneshort-Session"))
	require.True(t, findCookie(returned, httpx.SessionCookieName) == nil, "等待確認時不得回寫舊訪客 cookie")
	grant := findCookie(returned, upgradeCookie)
	require.NotNil(t, grant)
	require.True(t, grant.HttpOnly)
	require.True(t, grant.Secure)
	require.Equal(t, http.SameSiteLaxMode, grant.SameSite)
	require.Equal(t, "/api/v3"+upgradePath, grant.Path)
	require.Equal(t, 300, grant.MaxAge)
	require.NotContains(t, string(callback.body), grant.Value)
	require.NotContains(t, string(callback.body), subject)
	require.Contains(t, string(callback.body), `"player_code":null`)
	var response struct {
		ID        uuid.UUID `json:"upgrade_id"`
		ExpiresAt time.Time `json:"upgrade_expires_at"`
		Character struct {
			ID    uuid.UUID
			Name  string
			Level int
			Job   int `json:"job_class_id"`
		}
	}
	callback.decode(t, &response)
	require.NotEqual(t, uuid.Nil, response.ID)
	require.Equal(t, s.clk.Now().Add(5*time.Minute), response.ExpiresAt)
	require.Equal(t, "阿明", response.Character.Name)
	require.Equal(t, 1, response.Character.Level)
	require.Equal(t, originalJob, response.Character.Job)
	guest, err := s.container.Identity.Resolve(t.Context(), token)
	require.NoError(t, err)
	require.True(t, guest.IsGuest())
	require.Equal(t, guest.CharacterID, response.Character.ID)
	var storedHash []byte
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT token_hash FROM identity.pending_discord_upgrades WHERE session_id = $1`, guest.SessionID).Scan(&storedHash))
	expected := sha256.Sum256([]byte(grant.Value))
	require.Equal(t, expected[:], storedHash)
	return pendingDiscordUpgrade{response.ID, grant}
}

func (s identityServer) confirmUpgrade(t *testing.T, token string, grant pendingDiscordUpgrade, body string) (result, []*http.Cookie) {
	t.Helper()
	return s.confirmUpgradeFromIP(t, randomIP(), token, grant, body)
}

func (s identityServer) confirmUpgradeFromIP(t *testing.T, ip, token string, grant pendingDiscordUpgrade, body string) (result, []*http.Cookie) {
	t.Helper()
	cookies := []*http.Cookie{{Name: httpx.SessionCookieName, Value: token}}
	if grant.cookie != nil {
		cookies = append(cookies, grant.cookie)
	}
	body = strings.Replace(body, "{", fmt.Sprintf(`{"upgrade_id":%q,`, grant.id.String()), 1)
	return s.sendWithCookies(t, http.MethodPost, upgradePath, ip, cookies, body)
}

func TestDiscordUpgradeAPI_RateLimitedAfterExtension(t *testing.T) {
	s, dc := newIdentityServerWithDiscord(t)
	guest := s.guest(t)
	p, err := s.container.Identity.Resolve(t.Context(), guest)
	require.NoError(t, err)
	s.clk.Advance(9 * time.Minute)
	grant := s.pendingUpgrade(t, dc, guest, "dc-limited")
	s.clk.Advance(2 * time.Minute)

	// 先用完同一來源的登入額度。升級必須先驗證 session 與記錄活動，才會因限流拒絕。
	ip := randomIP()
	for range 5 {
		r, _ := s.send(t, http.MethodGet, "/auth/discord/callback?code=x&state=y", ip, "", "")
		require.Equal(t, http.StatusBadRequest, r.status)
	}
	denied, cookies := s.confirmUpgradeFromIP(t, ip, guest, grant, upgradeBody)
	require.Equal(t, http.StatusTooManyRequests, denied.status)
	require.Equal(t, apperr.CodeRequestRateLimited, problem(t, denied).Code)
	require.NotEmpty(t, denied.header.Get("Retry-After"))
	require.Empty(t, denied.header.Get(httpx.SessionChangedHeader))
	var extended bool
	require.NoError(t, s.pool.QueryRow(t.Context(), "SELECT last_seen_at=$1 FROM identity.sessions WHERE id=$2", s.clk.Now(), p.SessionID).Scan(&extended))
	require.True(t, extended)
	require.Zero(t, len(cookies), "429 不得用舊訪客 cookie 覆蓋其他分頁換發的會員憑證")

	// 限流沒有消耗授權，額度恢復後仍能用同一組授權完成升級。
	s.clk.Advance(time.Minute)
	confirmed, _ := s.confirmUpgradeFromIP(t, ip, guest, grant, upgradeBody)
	require.Equal(t, http.StatusOK, confirmed.status, string(confirmed.body))
	require.Equal(t, "changed", confirmed.header.Get(httpx.SessionChangedHeader))
}

func TestDiscordUpgradeAPI_PlayerCodeRetryAndReplay(t *testing.T) {
	s, dc := newIdentityServerWithDiscord(t)
	created, guestCookies := s.send(t, http.MethodPost, "/guest-sessions", randomIP(), "", `{"name":"阿明","job_class_id":200,"level":1}`)
	require.Equal(t, http.StatusCreated, created.status, string(created.body))
	guestCookie := findCookie(guestCookies, httpx.SessionCookieName)
	require.NotNil(t, guestCookie)
	guest := guestCookie.Value
	before, err := s.container.Identity.Resolve(t.Context(), guest)
	require.NoError(t, err)
	icon := iconPNG(t, 1)
	iconSaved, _ := s.send(t, http.MethodPatch, "/me/characters/"+before.CharacterID.String(), randomIP(), guest, `{"icon_base64":"`+icon+`"}`)
	require.Equal(t, http.StatusOK, iconSaved.status, string(iconSaved.body))
	other := s.member(t, "OWNER", 30)
	taken, _ := s.send(t, http.MethodPatch, "/me/characters/"+other.characterID.String(), randomIP(), other.token, `{"player_code":"TAKEN1"}`)
	require.Equal(t, http.StatusOK, taken.status)
	// 授權開始後跨過延展門檻，回呼仍只能設定短效授權和清除 OAuth cookie。
	s.clk.Advance(9 * time.Minute)
	grant := s.pendingUpgradeForJob(t, dc, guest, "dc-pending", 200, 2*time.Minute)
	for _, bad := range []struct {
		token string
		ck    pendingDiscordUpgrade
	}{
		{s.guest(t), grant},
		{guest, pendingDiscordUpgrade{id: grant.id}},
		{guest, pendingDiscordUpgrade{grant.id, &http.Cookie{Name: upgradeCookie, Value: "invalid"}}},
	} {
		r, _ := s.confirmUpgrade(t, bad.token, bad.ck, upgradeBody)
		require.Equal(t, http.StatusBadRequest, r.status)
		require.Equal(t, "IDENTITY_OAUTH_STATE_INVALID", problem(t, r).Code)
	}
	for _, tc := range []struct {
		value, code string
		status      int
	}{
		{"taken1", "IDENTITY_PLAYER_CODE_TAKEN", http.StatusConflict},
		{"短碼", "IDENTITY_PLAYER_CODE_INVALID", http.StatusBadRequest},
	} {
		r, returned := s.confirmUpgrade(t, guest, grant, fmt.Sprintf(`{"name":"尚未確認","job_class_id":100,"level":80,"player_code":%q}`, tc.value))
		require.Equal(t, tc.status, r.status, string(r.body))
		require.Equal(t, tc.code, problem(t, r).Code)
		require.Nil(t, findCookie(returned, upgradeCookie))
		me, err := s.container.Identity.GetMe(t.Context(), before)
		require.NoError(t, err)
		require.False(t, me.HasDiscord)
		require.Equal(t, "阿明", me.Character.Name)
		require.Equal(t, int16(200), me.Character.JobClassID)
		require.Equal(t, int16(1), me.Character.Level)
		require.Nil(t, me.Character.PlayerCode)
	}
	res, cookies := s.confirmUpgrade(t, guest, grant, upgradeBody)
	require.Equal(t, http.StatusOK, res.status, string(res.body))
	require.Equal(t, "changed", res.header.Get("X-Oneshort-Session"))
	require.Contains(t, string(res.body), `"player_code":"NEW123"`)
	require.Negative(t, findCookie(cookies, upgradeCookie).MaxAge)
	member := findCookie(cookies, httpx.SessionCookieName)
	require.NotNil(t, member)
	require.NotEqual(t, guest, member.Value)
	after, err := s.container.Identity.Resolve(t.Context(), member.Value)
	require.NoError(t, err)
	require.True(t, after.IsMember())
	require.Equal(t, before.AccountID, after.AccountID)
	require.Equal(t, before.CharacterID, after.CharacterID)
	requirePublicIcon(t, s, "/characters/"+after.CharacterID.String()+"/avatar", "", icon)
	me, _ := s.send(t, http.MethodGet, "/me", randomIP(), member.Value, "")
	require.Equal(t, http.StatusOK, me.status)
	var confirmed struct {
		Character struct {
			JobClassID int `json:"job_class_id"`
		}
	}
	me.decode(t, &confirmed)
	require.Equal(t, 100, confirmed.Character.JobClassID)
	for _, expected := range []string{`"player_code":"NEW123"`, `"level":88`, `"name":"確認角色"`, `"discord":true`, `"account_name":null`} {
		require.Contains(t, string(me.body), expected)
	}
	replay, _ := s.confirmUpgrade(t, guest, grant, upgradeBody)
	require.Equal(t, http.StatusUnauthorized, replay.status)
	var n int
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT count(*) FROM identity.pending_discord_upgrades`).Scan(&n))
	require.Zero(t, n)
}

func TestDiscordUpgradeAPI_ExpiryAndReplacement(t *testing.T) {
	s, dc := newIdentityServerWithDiscord(t)
	guest := s.guest(t)
	first := s.pendingUpgrade(t, dc, guest, "first-discord")
	latest := s.pendingUpgrade(t, dc, guest, "second-discord")
	r, _ := s.confirmUpgrade(t, guest, first, upgradeBody)
	require.Equal(t, http.StatusBadRequest, r.status)
	require.Equal(t, "IDENTITY_OAUTH_STATE_INVALID", problem(t, r).Code)
	// 舊分頁點確認時，瀏覽器已換成新分頁的 cookie。兩筆授權不可交叉使用。
	r, _ = s.confirmUpgrade(t, guest, pendingDiscordUpgrade{first.id, latest.cookie}, upgradeBody)
	require.Equal(t, http.StatusBadRequest, r.status)
	require.Equal(t, "IDENTITY_OAUTH_STATE_INVALID", problem(t, r).Code)
	s.clk.Advance(5 * time.Minute)
	r, _ = s.confirmUpgrade(t, guest, latest, upgradeBody)
	require.Equal(t, http.StatusBadRequest, r.status)
	require.Equal(t, "IDENTITY_OAUTH_STATE_INVALID", problem(t, r).Code)
	_, err := s.container.Identity.ExpireInactiveGuests(t.Context())
	require.NoError(t, err)
	var n int
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT count(*) FROM identity.pending_discord_upgrades`).Scan(&n))
	require.Zero(t, n)
}

func TestDiscordUpgradeAPI_CallbackRejectsSwappedSession(t *testing.T) {
	s, dc := newIdentityServerWithDiscord(t)
	first, other := s.guest(t), s.guest(t)
	auth, cookies := s.send(t, http.MethodGet, "/auth/discord/authorize?intent=login", randomIP(), first, "")
	var data struct {
		URL string `json:"authorize_url"`
	}
	auth.decode(t, &data)
	u, err := url.Parse(data.URL)
	require.NoError(t, err)
	dc.SetUser("swap", discord.User{ID: "swapped-subject"})
	cookies = append(cookies, &http.Cookie{Name: httpx.SessionCookieName, Value: other})
	callback, returned := s.sendWithCookies(t, http.MethodGet, "/auth/discord/callback?code=swap&state="+url.QueryEscape(u.Query().Get("state")), randomIP(), cookies, "")
	require.Equal(t, http.StatusBadRequest, callback.status, string(callback.body))
	require.Equal(t, "IDENTITY_OAUTH_STATE_INVALID", problem(t, callback).Code)
	require.Nil(t, findCookie(returned, upgradeCookie))
}

func TestDiscordUpgradeAPI_RejectsAmbiguousConfirmation(t *testing.T) {
	s, dc := newIdentityServerWithDiscord(t)
	guest := s.guest(t)
	grant := s.pendingUpgrade(t, dc, guest, "only-original-subject")
	for _, body := range []string{
		`{"name":"待確認","job_class_id":0,"level":12}`,
		strings.Replace(upgradeBody, "{", `{"subject":"other",`, 1),
		strings.Replace(upgradeBody, "{", `{"player_code":"FIRST1",`, 1),
		upgradeBody + "{}",
	} {
		r, _ := s.confirmUpgrade(t, guest, grant, body)
		require.Equal(t, http.StatusBadRequest, r.status, string(r.body))
		require.Equal(t, "REQUEST_VALIDATION_FAILED", problem(t, r).Code)
	}
	confirmed, _ := s.confirmUpgrade(t, guest, grant, upgradeBody)
	require.Equal(t, http.StatusOK, confirmed.status)
}

func TestDiscordUpgradeAPI_BanBeforeConfirmation(t *testing.T) {
	s, dc := newIdentityServerWithDiscord(t)
	actor := s.guestActor(t)
	guest := actor.token
	player := s.member(t, "BNNEXT2", 70)
	// 授權有效且玩家代碼重複，仍須先處理未綁定 Discord 的封禁。
	taken, _ := s.send(t, http.MethodPatch, "/me/characters/"+player.characterID.String(), randomIP(), player.token, `{"player_code":"NEW123"}`)
	require.Equal(t, http.StatusOK, taken.status)
	room := s.approvalParty(t, actor, s.firstRaidTargetID(t))
	application, _ := s.apply(t, player, room.ID, "", http.StatusCreated)
	s.review(t, actor, room.ID, application.ID, "accept", http.StatusOK)
	grant := s.pendingUpgrade(t, dc, guest, "banned-before-confirm")
	_, err := s.pool.Exec(t.Context(), `INSERT INTO identity.bans (id, provider, subject, reason, created_at)
		VALUES ($1, 'DISCORD', 'banned-before-confirm', '封禁測試', $2)`, uuid.New(), s.clk.Now())
	require.NoError(t, err)
	r, returned := s.confirmUpgrade(t, guest, grant, upgradeBody)
	require.Equal(t, http.StatusForbidden, r.status, string(r.body))
	require.Equal(t, "IDENTITY_ACCOUNT_BANNED", problem(t, r).Code)
	p, err := s.container.Identity.Resolve(t.Context(), guest)
	require.NoError(t, err)
	require.False(t, p.HasSession())
	after := s.partyDetail(t, player, room.ID)
	require.True(t, after.Viewer.IsManager)
	require.Nil(t, after.Slots[0].Member)
	require.Equal(t, "RECRUITING", after.Status)
	n, err := s.container.Identity.ExpireInactiveGuests(t.Context())
	require.NoError(t, err)
	require.Zero(t, n)
	require.Equal(t, after.Revision, s.partyDetail(t, player, room.ID).Revision)
	var bound int
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT count(*) FROM identity.auth_identities WHERE subject='banned-before-confirm'`).Scan(&bound))
	require.Zero(t, bound)
	require.Equal(t, "changed", r.header.Get(httpx.SessionChangedHeader))
	for _, name := range []string{httpx.SessionCookieName, upgradeCookie} {
		cookie := findCookie(returned, name)
		require.NotNil(t, cookie)
		require.Empty(t, cookie.Value)
		require.Negative(t, cookie.MaxAge)
	}
	var pending int
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT count(*) FROM identity.pending_discord_upgrades WHERE upgrade_id = $1`, grant.id).Scan(&pending))
	require.Zero(t, pending)
	me, _ := s.send(t, http.MethodGet, "/me", randomIP(), guest, "")
	require.Equal(t, http.StatusUnauthorized, me.status)
	replay, _ := s.confirmUpgrade(t, guest, grant, upgradeBody)
	require.Equal(t, http.StatusUnauthorized, replay.status)
	require.Empty(t, replay.header.Get(httpx.SessionChangedHeader))
	require.Equal(t, after.Revision, s.partyDetail(t, player, room.ID).Revision)
}

func TestDiscordUpgradeAPI_BannedBoundAccountDoesNotEndGuest(t *testing.T) {
	s, dc := newIdentityServerWithDiscord(t)
	guest := s.guest(t)
	owner := s.member(t, "DCOWNER", 70)
	subject := s.bindDiscordSubject(t, owner)
	_, err := s.pool.Exec(t.Context(), `INSERT INTO identity.bans (id, provider, subject, reason, created_at)
		VALUES ($1, 'DISCORD', $2, '封禁測試', $3)`, uuid.New(), subject, s.clk.Now())
	require.NoError(t, err)
	denied, _ := guestDiscordLogin(t, s, dc, guest, subject)
	require.Equal(t, http.StatusForbidden, denied.status, string(denied.body))
	require.Equal(t, "IDENTITY_ACCOUNT_BANNED", problem(t, denied).Code)
	require.Empty(t, denied.header.Get(httpx.SessionChangedHeader))
	cookies := (&http.Response{Header: denied.header}).Cookies()
	require.Nil(t, findCookie(cookies, httpx.SessionCookieName))
	require.Nil(t, findCookie(cookies, upgradeCookie))
	state := findCookie(cookies, "oneshort_discord_oauth")
	require.NotNil(t, state)
	require.Negative(t, state.MaxAge)
	me, _ := s.send(t, http.MethodGet, "/me", randomIP(), guest, "")
	require.Equal(t, http.StatusOK, me.status)
	require.Contains(t, string(me.body), `"kind":"GUEST"`)
}

func TestDiscordUpgradeAPI_CollisionAndCancelKeepGuestSeat(t *testing.T) {
	s, dc := newIdentityServerWithDiscord(t)
	guest := s.guestActor(t)
	owner := s.member(t, "DCOTHER", 70)
	taken, _ := s.send(t, http.MethodPatch, "/me/characters/"+owner.characterID.String(), randomIP(), owner.token, `{"player_code":"NEW123"}`)
	require.Equal(t, http.StatusOK, taken.status)
	own, _ := s.createParty(t, guest, createBody(guest.characterID, s.firstRaidTargetID(t)), http.StatusCreated)
	// 確認時才延展 session，撞碼不能把舊訪客 cookie 送回瀏覽器。
	s.clk.Advance(9 * time.Minute)
	grant := s.pendingUpgrade(t, dc, guest.token, "guest-cancel")
	s.clk.Advance(2 * time.Minute)
	headers := origin("https://evil.example")
	headers.Set("Cookie", httpx.SessionCookieName+"="+guest.token+"; "+upgradeCookie+"="+grant.cookie.Value)
	denied := do(t, s.srv, http.MethodPost, "/api/v3"+upgradePath, headers)
	require.Equal(t, http.StatusForbidden, denied.status)
	require.Equal(t, apperr.CodeAccessOriginRejected, problem(t, denied).Code)
	require.Empty(t, denied.header.Get(httpx.SessionChangedHeader))
	require.Empty(t, denied.header.Values("Set-Cookie"))

	conflict, returned := s.confirmUpgrade(t, guest.token, grant, upgradeBody)
	require.Equal(t, http.StatusConflict, conflict.status)
	require.Equal(t, "IDENTITY_PLAYER_CODE_TAKEN", problem(t, conflict).Code)
	require.Empty(t, conflict.header.Get(httpx.SessionChangedHeader))
	require.Zero(t, len(returned), "撞碼時不得覆寫瀏覽器憑證")
	require.Equal(t, own, s.partyDetail(t, guest, own.ID))

	// 使用者取消時停止確認。授權逾期後清理工作不得結束仍有效的訪客。
	s.clk.Advance(5 * time.Minute)
	_, err := s.container.Identity.ExpireInactiveGuests(t.Context())
	require.NoError(t, err)
	expired, _ := s.confirmUpgrade(t, guest.token, grant, upgradeBody)
	require.Equal(t, http.StatusBadRequest, expired.status)
	require.Equal(t, "IDENTITY_OAUTH_STATE_INVALID", problem(t, expired).Code)
	require.Empty(t, expired.header.Get(httpx.SessionChangedHeader))
	me, _ := s.send(t, http.MethodGet, "/me", randomIP(), guest.token, "")
	require.Equal(t, http.StatusOK, me.status)
	require.Contains(t, string(me.body), `"kind":"GUEST"`)
	require.Contains(t, string(me.body), guest.characterID.String())
	require.True(t, s.partyDetail(t, guest, own.ID).Viewer.IsManager)
	require.Zero(t, s.outboxCount(t, "party.closed", own.ID))
}

func TestDiscordUpgradeAPI_ConcurrentConfirmation(t *testing.T) {
	for _, tc := range []struct {
		name      string
		sameGuest bool
	}{
		{"同次授權只能確認一次", true},
		{"不同訪客不能同時取得同一個 Discord", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, dc := newIdentityServerWithDiscord(t)
			first := s.guest(t)
			firstGrant := s.pendingUpgrade(t, dc, first, "dc-contest")
			second, secondGrant := first, firstGrant
			if !tc.sameGuest {
				second = s.guest(t)
				secondGrant = s.pendingUpgrade(t, dc, second, "dc-contest")
			}
			p1, err := s.container.Identity.Resolve(t.Context(), first)
			require.NoError(t, err)
			p2, err := s.container.Identity.Resolve(t.Context(), second)
			require.NoError(t, err)
			errs := testkit.RunConcurrently(2, func(i int) error {
				p, grant := p1, firstGrant
				if i == 1 {
					p, grant = p2, secondGrant
				}
				_, err := s.container.Identity.CompleteDiscordUpgrade(t.Context(), p, identity.DiscordUpgradeInput{
					UpgradeID: grant.id, Grant: grant.cookie.Value, Name: "訪客", Level: 12, JobClassID: 100, PlayerCode: fmt.Sprintf("GUEST%d", i),
				})
				return err
			})
			var success int
			for i, err := range errs {
				if err == nil {
					success++
				} else if tc.sameGuest {
					require.True(t, errors.Is(err, identity.ErrOAuthStateInvalid) || errors.Is(err, apperr.ErrSessionRequired), "%v", err)
				} else {
					testkit.RequireCode(t, err, identity.ErrDiscordTaken.Code)
					loser, resolveErr := s.container.Identity.Resolve(t.Context(), []string{first, second}[i])
					require.NoError(t, resolveErr)
					require.True(t, loser.IsGuest())
				}
			}
			require.Equal(t, 1, success)
			var n int
			require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT count(*) FROM identity.auth_identities AS i
				JOIN identity.characters AS c ON c.account_id = i.account_id
				WHERE i.subject = 'dc-contest' AND c.player_code IN ('GUEST0','GUEST1')`).Scan(&n))
			require.Equal(t, 1, n)
		})
	}
}

func TestDiscordUpgradeAPI_ConcurrentBindingConsumesGrant(t *testing.T) {
	s, dc := newIdentityServerWithDiscord(t)
	ctx := t.Context()
	guest := s.guest(t)
	grant := s.pendingUpgrade(t, dc, guest, "dc-racing-owner")
	p, err := s.container.Identity.Resolve(ctx, guest)
	require.NoError(t, err)
	other := s.member(t, "RACER", 22)
	owner, err := s.container.Identity.Resolve(ctx, other.token)
	require.NoError(t, err)

	// 另一個帳號已寫入相同識別但尚未提交，升級只能等唯一鍵決定歸屬。
	tx, err := s.pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = testkit.Rollback(tx) }()
	var blocker int
	require.NoError(t, tx.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&blocker))
	_, err = tx.Exec(ctx, `INSERT INTO identity.auth_identities(id, account_id, provider, subject, created_at)
		VALUES ($1, $2, 'DISCORD', 'dc-racing-owner', $3)`, uuid.New(), owner.AccountID, s.clk.Now())
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() {
		_, err := s.container.Identity.CompleteDiscordUpgrade(ctx, p, identity.DiscordUpgradeInput{
			UpgradeID: grant.id, Grant: grant.cookie.Value, Name: "訪客", Level: 12, JobClassID: 100, PlayerCode: "NEW123",
		})
		done <- err
	}()
	s.waitForPartyQueryLock(t, blocker, "identity.auth_identities")
	require.NoError(t, tx.Commit(ctx))
	testkit.RequireCode(t, <-done, identity.ErrDiscordTaken.Code)

	_, err = s.pool.Exec(ctx, `DELETE FROM identity.auth_identities WHERE account_id = $1 AND subject = 'dc-racing-owner'`, owner.AccountID)
	require.NoError(t, err)
	retry, _ := s.confirmUpgrade(t, guest, grant, upgradeBody)
	require.Equal(t, http.StatusBadRequest, retry.status, string(retry.body))
	require.Equal(t, "IDENTITY_OAUTH_STATE_INVALID", problem(t, retry).Code)
	current, err := s.container.Identity.Resolve(ctx, guest)
	require.NoError(t, err)
	require.True(t, current.IsGuest())
}

func TestDiscordUpgradeAPI_BannedAfterAnotherAccountLinked(t *testing.T) {
	s, dc := newIdentityServerWithDiscord(t)
	guest := s.guestActor(t)
	room, _ := s.createParty(t, guest, createBody(guest.characterID, s.firstRaidTargetID(t)), http.StatusCreated)
	grant := s.pendingUpgrade(t, dc, guest.token, "other-banned-owner")
	registered, _ := guestDiscordLogin(t, s, dc, "", "other-banned-owner")
	require.Equal(t, http.StatusOK, registered.status)
	_, err := s.pool.Exec(t.Context(), `INSERT INTO identity.bans (id, provider, subject, reason, created_at)
		VALUES ($1, 'DISCORD', 'other-banned-owner', '封禁測試', $2)`, uuid.New(), s.clk.Now())
	require.NoError(t, err)

	conflict, returned := s.confirmUpgrade(t, guest.token, grant, upgradeBody)
	require.Equal(t, http.StatusConflict, conflict.status)
	require.Equal(t, "IDENTITY_DISCORD_TAKEN", problem(t, conflict).Code)
	require.Empty(t, conflict.header.Get(httpx.SessionChangedHeader))
	require.Empty(t, returned)
	replay, _ := s.confirmUpgrade(t, guest.token, grant, upgradeBody)
	require.Equal(t, http.StatusBadRequest, replay.status)
	require.Equal(t, "IDENTITY_OAUTH_STATE_INVALID", problem(t, replay).Code)
	curr, err := s.container.Identity.Resolve(t.Context(), guest.token)
	require.NoError(t, err)
	require.True(t, curr.IsGuest())
	require.Equal(t, room, s.partyDetail(t, guest, room.ID))
}

func TestDiscordUpgradeAPI_DiscordAlreadyLinked(t *testing.T) {
	s, dc := newIdentityServerWithDiscord(t)
	guest := s.guest(t)
	grant := s.pendingUpgrade(t, dc, guest, "other-owner")
	registered, _ := guestDiscordLogin(t, s, dc, "", "other-owner")
	require.Equal(t, http.StatusOK, registered.status)
	conflict, _ := s.confirmUpgrade(t, guest, grant, upgradeBody)
	require.Equal(t, http.StatusConflict, conflict.status)
	require.Equal(t, "IDENTITY_DISCORD_TAKEN", problem(t, conflict).Code)
	curr, err := s.container.Identity.Resolve(t.Context(), guest)
	require.NoError(t, err)
	require.True(t, curr.IsGuest())
}
