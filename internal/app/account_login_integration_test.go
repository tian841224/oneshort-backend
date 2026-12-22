//go:build integration

// 用途：驗證會員先註冊帳號、之後才建立遊戲角色，登入一律使用註冊帳號與主角色，
// 並確認公開資料只提供玩家代碼，註冊帳號只有本人看得到。

package app_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

type accountLoginBody struct {
	Account struct {
		ID   uuid.UUID `json:"id"`
		Kind string    `json:"kind"`
	} `json:"account"`
	Character *struct {
		ID         uuid.UUID `json:"id"`
		Name       string    `json:"name"`
		PlayerCode *string   `json:"player_code"`
	} `json:"character"`
}

func (s identityServer) quickLogin(t *testing.T, token, body string) (result, string) {
	t.Helper()
	r, cookies := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), token, body)
	if ck := findCookie(cookies, httpx.SessionCookieName); ck != nil {
		return r, ck.Value
	}
	return r, ""
}

func (s identityServer) registerAccount(t *testing.T, accountName string) string {
	t.Helper()
	r, token := s.quickLogin(t, "", fmt.Sprintf(`{"intent":"register","account_name":%q,"pin":"1234"}`, accountName))
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	require.NotEmpty(t, token)
	return token
}

func TestAccountLogin_RegisterWithoutCharacterThenLogin(t *testing.T) {
	s := newIdentityServer(t)

	registered, token := s.quickLogin(t, "", `{"intent":"register","account_name":" Maple7 ","pin":"1234"}`)
	require.Equal(t, http.StatusOK, registered.status, string(registered.body))
	require.Equal(t, "changed", registered.header.Get("X-Oneshort-Session"))
	require.NotContains(t, string(registered.body), "MAPLE7", "註冊帳號只在 GET /me 提供")
	var first accountLoginBody
	registered.decode(t, &first)
	require.Equal(t, "MEMBER", first.Account.Kind)
	require.Nil(t, first.Character)

	list, _ := s.send(t, http.MethodGet, "/me/characters", randomIP(), token, "")
	require.JSONEq(t, `{"items":[],"next_cursor":null}`, string(list.body))
	me, _ := s.send(t, http.MethodGet, "/me", randomIP(), token, "")
	require.Contains(t, string(me.body), `"account_name":"MAPLE7"`)
	require.Contains(t, string(me.body), `"character":null`)

	loggedIn, _ := s.quickLogin(t, "", `{"intent":"login","account_name":"maple7","pin":"1234"}`)
	require.Equal(t, http.StatusOK, loggedIn.status, string(loggedIn.body))
	var second accountLoginBody
	loggedIn.decode(t, &second)
	require.Equal(t, first.Account.ID, second.Account.ID)
	require.Nil(t, second.Character)

	// PIN 相同也只能回報已占用，不能改為登入。
	taken, takenToken := s.quickLogin(t, "", `{"intent":"register","account_name":"MAPLE7","pin":"1234"}`)
	require.Equal(t, http.StatusConflict, taken.status)
	require.Equal(t, "IDENTITY_ACCOUNT_NAME_TAKEN", problem(t, taken).Code)
	require.Empty(t, takenToken)
	unknown, _ := s.quickLogin(t, "", `{"intent":"login","account_name":"NOBODY1","pin":"1234"}`)
	require.Equal(t, http.StatusUnauthorized, unknown.status)
	require.Equal(t, "IDENTITY_INVALID_CREDENTIALS", problem(t, unknown).Code)
	require.Equal(t, 1, s.countRows(t, `SELECT count(*) FROM identity.accounts WHERE account_name IS NOT NULL`))
}

func (s identityServer) countRows(t *testing.T, query string, args ...any) int {
	t.Helper()
	var n int
	require.NoError(t, s.pool.QueryRow(t.Context(), query, args...).Scan(&n))
	return n
}

func TestAccountLogin_ConcurrentRegistrationKeepsLosersUnchanged(t *testing.T) {
	s := newIdentityServer(t)
	guest := s.guest(t)
	owner := s.registerAccount(t, "OTHER01")
	tokens := []string{"", guest, owner, ""}
	bodies := []string{
		`{"intent":"register","account_name":"MAPLE7","pin":"1234"}`,
		`{"intent":"register","account_name":"maple7","pin":"1234","name":"阿明","job_class_id":0,"level":1,"player_code":"GUEST01"}`,
		`{"intent":"register","account_name":"Maple7","pin":"1234"}`,
		`{"intent":"register","account_name":"MAPLE7","pin":"9999"}`,
	}
	results := make([]result, len(tokens))
	errs := testkit.RunConcurrently(len(tokens), func(i int) error {
		var err error
		results[i], _, err = s.sendRequest(t.Context(), http.MethodPost, "/auth/quick-login", randomIP(), tokens[i], bodies[i])
		return err
	})
	winner := -1
	for i, r := range results {
		require.NoError(t, errs[i])
		if r.status == http.StatusOK {
			require.Equal(t, -1, winner)
			winner = i
			continue
		}
		require.Equal(t, http.StatusConflict, r.status, string(r.body))
		require.Equal(t, "IDENTITY_ACCOUNT_NAME_TAKEN", problem(t, r).Code)
		require.Empty(t, r.header.Get("X-Oneshort-Session"))
	}
	require.NotEqual(t, -1, winner)
	require.Equal(t, 1, s.countRows(t, `SELECT count(*) FROM identity.accounts WHERE account_name = 'MAPLE7'`))
	for i, kind := range map[int]string{1: "GUEST", 2: "MEMBER"} {
		if i == winner {
			continue
		}
		me, _ := s.send(t, http.MethodGet, "/me", randomIP(), tokens[i], "")
		require.Equal(t, http.StatusOK, me.status)
		require.Contains(t, string(me.body), `"kind":"`+kind+`"`)
	}
}

func TestAccountLogin_UpgradeDataWithoutGuestIsRejected(t *testing.T) {
	s := newIdentityServer(t)
	member := s.registerAccount(t, "MEMBER1")
	before := s.countRows(t, `SELECT count(*) FROM identity.accounts`)
	for _, token := range []string{"", member} {
		for _, field := range []string{`"name":"阿明"`, `"job_class_id":0`, `"level":1`, `"player_code":"ABC123"`} {
			r, _ := s.quickLogin(t, token, `{"intent":"register","account_name":"LATE01","pin":"1234",`+field+`}`)
			require.Equal(t, http.StatusBadRequest, r.status, field)
			require.Equal(t, apperr.CodeRequestValidationFailed, problem(t, r).Code)
		}
	}
	require.Equal(t, before, s.countRows(t, `SELECT count(*) FROM identity.accounts`))
}

func TestAccountLogin_MemberRegistersSeparateAccount(t *testing.T) {
	s := newIdentityServer(t)
	old := s.registerAccount(t, "FIRST01")
	r, token := s.quickLogin(t, old, `{"intent":"register","account_name":"SECOND1","pin":"1234"}`)
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	me, _ := s.send(t, http.MethodGet, "/me", randomIP(), token, "")
	require.Contains(t, string(me.body), `"account_name":"SECOND1"`)
	gone, _ := s.send(t, http.MethodGet, "/me", randomIP(), old, "")
	require.Equal(t, http.StatusUnauthorized, gone.status)
	again, _ := s.quickLogin(t, "", `{"intent":"login","account_name":"FIRST01","pin":"1234"}`)
	require.Equal(t, http.StatusOK, again.status)
}

func TestAccountLogin_UsesPrimaryCharacterAfterSwitchAndDelete(t *testing.T) {
	s := newIdentityServer(t)
	token := s.registerAccount(t, "MAPLE7")
	create := func(name, code string) uuid.UUID {
		t.Helper()
		r, _ := s.send(t, http.MethodPost, "/me/characters", randomIP(), token,
			fmt.Sprintf(`{"name":%q,"player_code":%q,"job_class_id":0,"level":1}`, name, code))
		require.Equal(t, http.StatusCreated, r.status, string(r.body))
		var ch struct {
			ID uuid.UUID `json:"id"`
		}
		r.decode(t, &ch)
		return ch.ID
	}
	login := func() accountLoginBody {
		t.Helper()
		r, next := s.quickLogin(t, "", `{"intent":"login","account_name":"MAPLE7","pin":"1234"}`)
		require.Equal(t, http.StatusOK, r.status, string(r.body))
		token = next
		var body accountLoginBody
		r.decode(t, &body)
		return body
	}

	first := create("星野凜", " ab1234 ")
	me, _ := s.send(t, http.MethodGet, "/me", randomIP(), token, "")
	require.Contains(t, string(me.body), first.String(), "首隻角色立即成為目前角色")
	got := login().Character
	require.Equal(t, first, got.ID)
	require.Equal(t, "AB1234", *got.PlayerCode)

	second := create("雨音", "CD5678")
	switched, _ := s.send(t, http.MethodPatch, "/me/session", randomIP(), token, fmt.Sprintf(`{"current_character_id":%q}`, second))
	require.Equal(t, http.StatusOK, switched.status, string(switched.body))
	require.Equal(t, "雨音", login().Character.Name)

	for _, step := range []struct {
		id   uuid.UUID
		want *uuid.UUID
	}{{first, &second}, {second, nil}} {
		r, _ := s.send(t, http.MethodDelete, "/me/characters/"+step.id.String(), randomIP(), token, "")
		require.Equal(t, http.StatusNoContent, r.status)
		ch := login().Character
		if step.want == nil {
			require.Nil(t, ch, "沒有可用角色仍可登入")
			continue
		}
		require.Equal(t, *step.want, ch.ID)
	}
}

func TestAccountLogin_DiscordMemberSetsAccountBeforeUnlink(t *testing.T) {
	s, _ := newIdentityServerWithDiscord(t)
	s.registerAccount(t, "TAKEN01")
	token := s.discordMember(t)
	pin := func(body string) result {
		t.Helper()
		r, _ := s.send(t, http.MethodPut, "/me/pin", randomIP(), token, body)
		return r
	}
	unlink := func() int {
		t.Helper()
		r, _ := s.send(t, http.MethodDelete, "/me/identities/discord", randomIP(), token, "")
		return r.status
	}
	require.Equal(t, http.StatusConflict, unlink())

	missing := pin(`{"pin":"1234"}`)
	require.Equal(t, http.StatusBadRequest, missing.status)
	require.Equal(t, "IDENTITY_ACCOUNT_NAME_INVALID", problem(t, missing).Code)
	taken := pin(`{"pin":"1234","account_name":"taken01"}`)
	require.Equal(t, http.StatusConflict, taken.status)
	require.Equal(t, "IDENTITY_ACCOUNT_NAME_TAKEN", problem(t, taken).Code)
	me, _ := s.send(t, http.MethodGet, "/me", randomIP(), token, "")
	require.Contains(t, string(me.body), `"account_name":null`)
	require.Contains(t, string(me.body), `"pin":false`, "撞名時不能只寫入 PIN")

	require.Equal(t, http.StatusNoContent, pin(`{"pin":"1234","account_name":" mine01 "}`).status)
	require.Equal(t, http.StatusNoContent, unlink())

	// 帳號設定後不能改名，變更 PIN 也不更動帳號。
	rename := pin(`{"pin":"5678","current_pin":"1234","account_name":"MINE02"}`)
	require.Equal(t, http.StatusBadRequest, rename.status)
	require.Equal(t, http.StatusNoContent, pin(`{"pin":"5678","current_pin":"1234"}`).status)
	login, _ := s.quickLogin(t, "", `{"intent":"login","account_name":"mine01","pin":"5678"}`)
	require.Equal(t, http.StatusOK, login.status, string(login.body))
}

// discordMember 建立只有 Discord 登入方式、沒有角色的會員。
func (s identityServer) discordMember(t *testing.T) string {
	t.Helper()
	token := s.registerAccount(t, "DC"+uuid.NewString()[:8])
	p, err := s.container.Identity.Resolve(t.Context(), token)
	require.NoError(t, err)
	_, err = s.pool.Exec(t.Context(), `INSERT INTO identity.auth_identities (id, account_id, provider, subject, created_at)
		VALUES ($1, $2, 'DISCORD', $3, $4)`, uuid.New(), p.AccountID, uuid.NewString(), s.clk.Now())
	require.NoError(t, err)
	_, err = s.pool.Exec(t.Context(), `UPDATE identity.accounts SET pin_hash = NULL, account_name = NULL WHERE id = $1`, p.AccountID)
	require.NoError(t, err)
	return token
}
