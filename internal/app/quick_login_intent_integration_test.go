//go:build integration

// 用途：從角色代碼查詢到送出註冊之間發生占用時，不得切換帳號或改動訪客身分。

package app_test

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/testkit"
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

func TestQuickLoginIntent_ConcurrentGuestRegistrationWithSameCode(t *testing.T) {
	for _, tc := range []struct{ name, intent string }{
		{"明示註冊", `"intent":"register",`},
		{"舊版完整角色資料", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newIdentityServer(t)
			guest := s.guestActor(t)
			account := s.membershipAccount(t, guest)
			ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
			defer cancel()
			tx, err := s.pool.Begin(ctx)
			require.NoError(t, err)
			var wg sync.WaitGroup
			defer func() {
				_ = testkit.Rollback(tx)
				wg.Wait()
			}()
			// 阻擋帳號寫入，讓兩筆註冊都先查到角色代碼可用。後到者會先延展舊訪客的 session。
			_, err = tx.Exec(ctx, "SELECT id FROM identity.accounts WHERE id = $1 FOR UPDATE", account)
			require.NoError(t, err)
			body := "{" + tc.intent + `"code":"TWICE1","pin":"1234","name":"升級","job_class_id":0,"level":1,"player_code":"TWICE2"}`
			var responses [2]result
			var errs [2]error
			for i := range responses {
				if i == 1 {
					s.clk.Advance(11 * time.Minute)
				}
				wg.Go(func() {
					responses[i], _, errs[i] = s.sendRequest(ctx, http.MethodPost, "/auth/quick-login", randomIP(), guest.token, body)
				})
				require.Eventually(t, func() bool {
					var n int
					err := s.pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity
						WHERE datname=current_database() AND wait_event_type='Lock' AND query LIKE '%identity.accounts%'`).Scan(&n)
					return err == nil && n == i+1
				}, 15*time.Second, 20*time.Millisecond)
			}
			var extended bool
			require.NoError(t, s.pool.QueryRow(ctx, "SELECT last_seen_at=$1 FROM identity.sessions WHERE account_id=$2", s.clk.Now(), account).Scan(&extended))
			require.True(t, extended, "後到者已先延展訪客 session，尚未取得帳號鎖")
			require.NoError(t, tx.Commit(ctx))
			wg.Wait()
			require.NoError(t, errs[0])
			require.NoError(t, errs[1])
			first, second := responses[0], responses[1]
			require.Equal(t, http.StatusOK, first.status, string(first.body))
			require.Equal(t, "changed", first.header.Get("X-Oneshort-Session"))
			require.Len(t, first.header.Values("Set-Cookie"), 1)
			require.Contains(t, string(first.body), guest.characterID.String())
			require.Equal(t, http.StatusConflict, second.status, string(second.body))
			require.Equal(t, "IDENTITY_CODE_TAKEN", problem(t, second).Code)
			require.Empty(t, second.header.Get("X-Oneshort-Session"))
			require.Zero(t, len(second.header.Values("Set-Cookie")), "409 不得用延展的舊訪客 cookie 覆蓋會員憑證")
			var active int
			require.NoError(t, s.pool.QueryRow(ctx, "SELECT count(*) FROM identity.sessions WHERE account_id=$1 AND revoked_at IS NULL", account).Scan(&active))
			require.Equal(t, 1, active)
		})
	}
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
