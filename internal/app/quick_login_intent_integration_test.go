//go:build integration

// 用途：從角色代碼查詢到送出註冊之間發生占用時，不得切換帳號或改動訪客身分。

package app_test

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
)

func TestQuickLoginIntent_RegistrationKeepsGuestOnCodeConflict(t *testing.T) {
	s := newIdentityServer(t)
	guest := s.guestActor(t)
	me, _ := s.send(t, http.MethodGet, "/me", randomIP(), guest.token, "")
	require.Equal(t, http.StatusOK, me.status)
	status, _ := s.send(t, http.MethodGet, "/auth/quick-login/status?code=hero1", randomIP(), guest.token, "")
	require.Equal(t, http.StatusOK, status.status)
	require.JSONEq(t, `{"code":"HERO1","status":"AVAILABLE"}`, string(status.body))

	// 別人先用同一組代碼與 PIN 註冊。另建只有 Discord 的帳號，兩者占用時回應必須相同。
	owner := s.quickLoginMember(t, "HERO1", 50)
	s.bindDiscordSubject(t, s.member(t, "ONLYDC", 50))
	sessionCount := func() int {
		t.Helper()
		var n int
		require.NoError(t, s.pool.QueryRow(t.Context(), "SELECT count(*) FROM identity.sessions").Scan(&n))
		return n
	}
	before := sessionCount()
	const profile = `,"name":"阿明","job_class_id":0,"level":1`
	const complete = profile + `,"player_code":"ABC123"`
	const attempt = `{"intent":"register","code":" hero1 ","pin":"1234"` + complete + `}`
	for _, body := range []string{
		attempt, attempt,
		`{"intent":"register","code":"HERO1","pin":"5678"` + complete + `}`,
		`{"intent":"register","code":"HERO1","pin":"1234"}`,
		`{"code":"HERO1","pin":"1234"` + complete + `}`,
		`{"code":"HERO1","pin":"1234"` + profile + `}`,
		`{"intent":"register","code":"ONLYDC","pin":"1234"` + complete + `}`,
		`{"code":"ONLYDC","pin":"1234"` + profile + `}`,
	} {
		r, cookies := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), guest.token, body)
		require.Equal(t, http.StatusConflict, r.status, string(r.body))
		require.Equal(t, "IDENTITY_CODE_TAKEN", problem(t, r).Code)
		require.Empty(t, r.header.Get("X-Oneshort-Session"))
		require.Empty(t, cookies)
	}
	anon, cookies := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), "", attempt)
	require.Equal(t, http.StatusConflict, anon.status)
	require.Equal(t, "IDENTITY_CODE_TAKEN", problem(t, anon).Code)
	require.Empty(t, cookies)
	require.Equal(t, before, sessionCount())
	after, _ := s.send(t, http.MethodGet, "/me", randomIP(), guest.token, "")
	require.Equal(t, http.StatusOK, after.status)
	require.JSONEq(t, string(me.body), string(after.body))

	retry, cookies := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), guest.token,
		`{"intent":"register","code":"HERO2","pin":"1234"`+complete+`}`)
	require.Equal(t, http.StatusOK, retry.status, string(retry.body))
	require.Equal(t, "changed", retry.header.Get("X-Oneshort-Session"))
	require.Len(t, cookies, 1)
	require.Contains(t, string(retry.body), guest.characterID.String())
	require.NotContains(t, string(retry.body), owner.characterID.String())
}

func TestQuickLoginIntent_LoginOnlyAuthenticatesExistingAccount(t *testing.T) {
	s := newIdentityServer(t)
	const request = `{"intent":"login","code":"USER1","pin":"1234","name":"不覆寫","job_class_id":0,"level":1,"player_code":"XYZ123"}`
	guest := s.guest(t)
	before, _ := s.send(t, http.MethodGet, "/me", randomIP(), guest, "")
	require.Equal(t, http.StatusOK, before.status)
	for _, caller := range []string{guest, ""} {
		notFound, cookies := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), caller, request)
		require.Equal(t, http.StatusUnauthorized, notFound.status, string(notFound.body))
		require.Equal(t, "IDENTITY_INVALID_CREDENTIALS", problem(t, notFound).Code)
		require.Empty(t, notFound.header.Get("X-Oneshort-Session"))
		require.Empty(t, cookies)
	}
	after, _ := s.send(t, http.MethodGet, "/me", randomIP(), guest, "")
	require.Equal(t, http.StatusOK, after.status)
	require.JSONEq(t, string(before.body), string(after.body))
	owner := s.quickLoginMember(t, "USER1", 50)
	for _, body := range []string{request, `{"code":"USER1","pin":"1234"}`} {
		r, cookies := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), "", body)
		require.Equal(t, http.StatusOK, r.status, string(r.body))
		require.Len(t, cookies, 1)
		require.Contains(t, string(r.body), owner.characterID.String())
		require.Contains(t, string(r.body), `"name":"玩家USER1"`)
	}
}

func TestQuickLoginIntent_RejectsAmbiguousRequest(t *testing.T) {
	s := newIdentityServer(t)
	s.quickLoginMember(t, "USER1", 50)
	for _, field := range []string{
		`"intent":null`, `"intent":""`, `"intent":"other"`, `"Intent":"login"`,
		`"intent":"register","intent":"login"`,
	} {
		r, cookies := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), "",
			`{"code":"USER1","pin":"1234",`+field+`}`)
		require.Equal(t, http.StatusBadRequest, r.status, field)
		require.Equal(t, apperr.CodeRequestValidationFailed, problem(t, r).Code)
		require.Empty(t, cookies)
	}
}
