//go:build integration

// 用途：identity API 的 HTTP 測試（需要真的 PostgreSQL 與 Redis）。用完整組裝根啟動伺服器，
// 驗證建立訪客、GET /me、登出與滑動延展的狀態碼、session cookie 屬性、X-Oneshort-Session 標頭、
// 回應 JSON 與錯誤碼。

package app_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	catalogdata "github.com/tian841224/oneshort-backend/db/catalog"
	"github.com/tian841224/oneshort-backend/internal/app"
	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/identity/discord"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/config"
	"github.com/tian841224/oneshort-backend/internal/platform/crypto"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

// randomIP 回傳每次不同的 IPv6 文件用位址（前 64 位元不同），讓 guest_create 的 IP 限流不會互相影響；
// 測試共用同一個 Redis，固定位址會被上一次執行留下的計數擋下。
func randomIP() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return fmt.Sprintf("2001:db8:%x:%x:%x::1", b[0:2], b[2:4], b[4:6])
}

// identityServer 是完整組裝（含參照資料）的測試伺服器與它使用的假時鐘。
type identityServer struct {
	srv       *httptest.Server
	clk       *testkit.Clock
	pool      *db.Pool
	container *app.Container
}

func newIdentityServer(t *testing.T) identityServer {
	t.Helper()
	s, _ := newIdentityServerWithDiscord(t)
	return s
}

func newIdentityServerWithDiscord(t *testing.T) (identityServer, *discord.Fake) {
	t.Helper()
	dc := discord.NewFake(frontend + "/auth/discord/callback")
	c := newContainerWithDiscord(t, dc)
	h, _, err := c.HTTPHandler()
	require.NoError(t, err)
	return startIdentityServer(t, c, h), dc
}

func startIdentityServer(t *testing.T, c *app.Container, h http.Handler) identityServer {
	t.Helper()
	seed, err := catalogdata.Load()
	require.NoError(t, err)
	_, err = c.Catalog.SeedCatalog(context.Background(), seed)
	require.NoError(t, err)
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	clk, ok := c.Clock.(*testkit.Clock)
	require.True(t, ok)
	return identityServer{srv: srv, clk: clk, pool: c.Pool, container: c}
}

// send 以指定來源 IP 送出請求；token 不是空字串時帶上 session cookie，body 不是空字串時以 JSON 送出。
func (s identityServer) send(t *testing.T, method, path, ip, token, body string) (result, []*http.Cookie) {
	t.Helper()
	r, cookies, err := s.sendRequest(t.Context(), method, path, ip, token, body)
	require.NoError(t, err)
	return r, cookies
}

// sendRequest 供並行的請求回傳錯誤，交由主測試在所有請求都結束後斷言。
func (s identityServer) sendRequest(ctx context.Context, method, path, ip, token, body string) (result, []*http.Cookie, error) {
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, s.srv.URL+"/api/v3"+path, rd)
	if err != nil {
		return result{}, nil, err
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Origin", frontend)
	req.Header.Set("X-Forwarded-For", ip) // 測試環境 TrustedProxyHops=1，限流以這個位址為 key
	if token != "" {
		req.AddCookie(&http.Cookie{Name: httpx.SessionCookieName, Value: token})
	}
	resp, err := s.srv.Client().Do(req)
	if err != nil {
		return result{}, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return result{}, nil, err
	}
	return result{req: req, status: resp.StatusCode, header: resp.Header, body: b}, resp.Cookies(), nil
}

// guest 建立一個訪客並回傳 session token。
func (s identityServer) guest(t *testing.T) string {
	t.Helper()
	r, cookies := s.send(t, http.MethodPost, "/guest-sessions", randomIP(), "", `{"name":"阿明","job_class_id":0,"level":1}`)
	require.Equal(t, http.StatusCreated, r.status, string(r.body))
	require.Len(t, cookies, 1)
	return cookies[0].Value
}

// postGuest 啟動伺服器（含參照資料），回傳以指定來源 IP 送出 POST /guest-sessions 的函式。
func postGuest(t *testing.T) func(ip, body string) (result, []*http.Cookie) {
	t.Helper()
	s := newIdentityServer(t)
	return func(ip, body string) (result, []*http.Cookie) {
		return s.send(t, http.MethodPost, "/guest-sessions", ip, "", body)
	}
}

func TestGuestSessionsAPI_CreatesGuestAndSetsCookie(t *testing.T) {
	post := postGuest(t)

	r, cookies := post(randomIP(), `{"name":"阿明","job_class_id":0,"level":1}`)

	require.Equal(t, http.StatusCreated, r.status, string(r.body))
	require.Equal(t, "changed", r.header.Get("X-Oneshort-Session"))
	require.Len(t, cookies, 1)
	ck := cookies[0]
	require.Equal(t, httpx.SessionCookieName, ck.Name)
	require.NotEmpty(t, ck.Value)
	require.True(t, ck.HttpOnly)
	require.True(t, ck.Secure)
	require.Equal(t, http.SameSiteLaxMode, ck.SameSite)
	require.Equal(t, "/", ck.Path)
	require.Equal(t, 30*24*60*60, ck.MaxAge)

	var body map[string]map[string]any
	r.decode(t, &body)
	require.Equal(t, "GUEST", body["account"]["kind"])
	require.NotEmpty(t, body["account"]["id"])
	require.Equal(t, "阿明", body["character"]["name"])
	require.NotContains(t, body["character"], "player_code")
	require.Equal(t, 0.0, body["character"]["job_class_id"], "初心者（0）是合法職業")
	require.Equal(t, 1.0, body["character"]["level"])
	require.NotContains(t, string(r.body), ck.Value, "token 只能放在 cookie")
}

func TestGuestSessionsAPI_DoesNotClaimPlayerCode(t *testing.T) {
	s := newIdentityServer(t)
	guest, cookies := s.send(t, http.MethodPost, "/guest-sessions", randomIP(), "",
		`{"name":"訪客","job_class_id":0,"level":1,"player_code":"GUEST88"}`)
	require.Equal(t, http.StatusCreated, guest.status, string(guest.body))
	require.NotContains(t, string(guest.body), "player_code")
	guestCookie := findCookie(cookies, httpx.SessionCookieName)
	require.NotNil(t, guestCookie)
	p, err := s.container.Identity.Resolve(t.Context(), guestCookie.Value)
	require.NoError(t, err)
	require.True(t, p.IsGuest())
	var playerCode *string
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT player_code FROM identity.characters
		WHERE id=$1 AND account_id=$2`, p.CharacterID, p.AccountID).Scan(&playerCode))
	require.Nil(t, playerCode)

	registered, cookies := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), "",
		`{"code":"REGISTER","pin":"1234","name":"會員","job_class_id":0,"level":1,"player_code":"GUEST88"}`)
	require.Equal(t, http.StatusOK, registered.status, string(registered.body))
	memberCookie := findCookie(cookies, httpx.SessionCookieName)
	require.NotNil(t, memberCookie)
	me, _ := s.send(t, http.MethodGet, "/me", randomIP(), memberCookie.Value, "")
	require.Equal(t, http.StatusOK, me.status)
	require.Contains(t, string(me.body), `"player_code":"GUEST88"`)
}

func TestGuestSessionsAPI_RejectsInvalidProfile(t *testing.T) {
	post := postGuest(t)

	for body, want := range map[string]struct{ code, field string }{
		`{"name":"阿明","job_class_id":112,"level":201}`: {identity.ErrProfileInvalid.Code, "level"},
		`{"name":"阿明","job_class_id":101,"level":30}`:  {identity.ErrProfileInvalid.Code, "job_class_id"},
		`{"name":"阿明","level":30}`:                     {apperr.CodeRequestValidationFailed, "job_class_id"},
	} {
		t.Run(body, func(t *testing.T) {
			r, cookies := post(randomIP(), body)

			require.Equal(t, http.StatusBadRequest, r.status)
			require.Empty(t, cookies, "失敗時不能設定 cookie")
			require.Empty(t, r.header.Get("X-Oneshort-Session"))
			p := problem(t, r)
			require.Equal(t, want.code, p.Code)
			require.Len(t, p.Errors, 1)
			require.Equal(t, want.field, p.Errors[0].Field)
		})
	}
}

func TestGuestSessionsAPI_RateLimitedPerIP(t *testing.T) {
	post := postGuest(t)
	ip := randomIP()

	first, _ := post(ip, `{"name":"阿明","job_class_id":0,"level":1}`)
	second, cookies := post(ip, `{"name":"阿華","job_class_id":0,"level":1}`)
	other, _ := post(randomIP(), `{"name":"阿強","job_class_id":0,"level":1}`)

	require.Equal(t, http.StatusCreated, first.status)
	require.Equal(t, http.StatusTooManyRequests, second.status, "同一個 IP 每 10 秒只能建立一個訪客")
	require.Empty(t, cookies)
	require.Equal(t, http.StatusCreated, other.status, "其他 IP 不受影響")
}

func TestGuestSessionsAPI_RejectsWhenAlreadyAuthenticated(t *testing.T) {
	s := newIdentityServer(t)
	token := s.guest(t)

	r, cookies := s.send(t, http.MethodPost, "/guest-sessions", randomIP(), token, `{"name":"阿華","job_class_id":0,"level":1}`)

	require.Equal(t, http.StatusConflict, r.status)
	require.Equal(t, identity.ErrAlreadyAuthenticated.Code, problem(t, r).Code)
	require.Empty(t, cookies)
}

func TestMeAPI_ReturnsGuestProfile(t *testing.T) {
	s := newIdentityServer(t)
	token := s.guest(t)

	r, cookies := s.send(t, http.MethodGet, "/me", randomIP(), token, "")

	require.Equal(t, http.StatusOK, r.status, string(r.body))
	require.Empty(t, cookies, "10 分鐘內不延展、不重設 cookie")
	require.Equal(t, "no-store", r.header.Get("Cache-Control"))
	var body struct {
		Account struct {
			ID      string `json:"id"`
			Kind    string `json:"kind"`
			IsAdmin *bool  `json:"is_admin"`
		} `json:"account"`
		Character    map[string]any  `json:"character"`
		LoginMethods map[string]bool `json:"login_methods"`
		Session      map[string]any  `json:"session"`
	}
	r.decode(t, &body)
	require.Equal(t, "GUEST", body.Account.Kind)
	require.NotEmpty(t, body.Account.ID)
	require.NotNil(t, body.Account.IsAdmin)
	require.False(t, *body.Account.IsAdmin)
	require.Equal(t, "阿明", body.Character["name"])
	require.Contains(t, body.Character, "code")
	require.Nil(t, body.Character["code"], "訪客角色沒有代碼")
	require.Equal(t, 0.0, body.Character["job_class_id"])
	require.Equal(t, 1.0, body.Character["level"])
	require.Contains(t, body.Character, "updated_at", "前端以 updated_at 破除頭像快取")
	updatedAt, err := time.Parse(time.RFC3339Nano, body.Character["updated_at"].(string))
	require.NoError(t, err)
	require.True(t, s.clk.Now().Equal(updatedAt))
	require.Equal(t, map[string]bool{"pin": false, "discord": false}, body.LoginMethods)
	require.Equal(t, s.clk.Now().Add(24*time.Hour).Format(time.RFC3339), body.Session["expires_at"])
	require.Contains(t, body.Session, "absolute_expires_at")
	require.Nil(t, body.Session["absolute_expires_at"], "訪客沒有絕對上限")
}

func TestMeAPI_RequiresSession(t *testing.T) {
	s := newIdentityServer(t)

	for name, token := range map[string]string{"no cookie": "", "unknown token": "not-a-real-token"} {
		t.Run(name, func(t *testing.T) {
			r, _ := s.send(t, http.MethodGet, "/me", randomIP(), token, "")

			require.Equal(t, http.StatusUnauthorized, r.status)
			require.Equal(t, apperr.CodeAccessSessionRequired, problem(t, r).Code)
		})
	}
}

func TestMeAPI_RefreshesCookieWhenSessionIsExtended(t *testing.T) {
	s := newIdentityServer(t)
	token := s.guest(t)
	s.clk.Advance(11 * time.Minute)

	r, cookies := s.send(t, http.MethodGet, "/me", randomIP(), token, "")

	require.Equal(t, http.StatusOK, r.status)
	require.Empty(t, r.header.Get("X-Oneshort-Session"), "token 沒換，不要求重建連線")
	require.Len(t, cookies, 1)
	ck := cookies[0]
	require.Equal(t, httpx.SessionCookieName, ck.Name)
	require.Equal(t, token, ck.Value, "延展沿用同一個 token")
	require.Equal(t, 30*24*60*60, ck.MaxAge)
	require.True(t, ck.HttpOnly)
	require.True(t, ck.Secure)
	require.Equal(t, http.SameSiteLaxMode, ck.SameSite)
	var body struct {
		Session struct {
			ExpiresAt string `json:"expires_at"`
		} `json:"session"`
	}
	r.decode(t, &body)
	require.Equal(t, s.clk.Now().Add(24*time.Hour).Format(time.RFC3339), body.Session.ExpiresAt)
}

func TestLogoutAPI_RevokesSessionAndClearsCookie(t *testing.T) {
	s := newIdentityServer(t)
	token := s.guest(t)

	r, cookies := s.send(t, http.MethodPost, "/auth/logout", randomIP(), token, "")

	require.Equal(t, http.StatusNoContent, r.status, string(r.body))
	require.Equal(t, "changed", r.header.Get("X-Oneshort-Session"))
	require.Len(t, cookies, 1)
	require.Equal(t, httpx.SessionCookieName, cookies[0].Name)
	require.Empty(t, cookies[0].Value)
	require.Less(t, cookies[0].MaxAge, 0, "Max-Age=0：瀏覽器立即刪除")
	require.True(t, cookies[0].HttpOnly)
	require.True(t, cookies[0].Secure)

	me, _ := s.send(t, http.MethodGet, "/me", randomIP(), token, "")
	require.Equal(t, http.StatusUnauthorized, me.status)
	require.Equal(t, apperr.CodeAccessSessionRequired, problem(t, me).Code)
}

func TestLogoutAPI_SucceedsWithoutSession(t *testing.T) {
	s := newIdentityServer(t)

	for name, token := range map[string]string{"no cookie": "", "unknown token": "not-a-real-token"} {
		t.Run(name, func(t *testing.T) {
			r, cookies := s.send(t, http.MethodPost, "/auth/logout", randomIP(), token, "")

			require.Equal(t, http.StatusNoContent, r.status)
			require.Equal(t, "changed", r.header.Get("X-Oneshort-Session"))
			require.Len(t, cookies, 1)
			require.Less(t, cookies[0].MaxAge, 0)
		})
	}
}

func TestLogoutAPI_RevokesExpiredSession(t *testing.T) {
	s := newIdentityServer(t)
	token := s.guest(t)
	s.clk.Advance(25 * time.Hour)

	r, _ := s.send(t, http.MethodPost, "/auth/logout", randomIP(), token, "")

	require.Equal(t, http.StatusNoContent, r.status)
}

func TestLogoutAPI_ClearsCookieEvenWhenSessionIsExtended(t *testing.T) {
	s := newIdentityServer(t)
	token := s.guest(t)
	s.clk.Advance(11 * time.Minute) // 中介層會先延展並重設 cookie

	r, cookies := s.send(t, http.MethodPost, "/auth/logout", randomIP(), token, "")

	require.Equal(t, http.StatusNoContent, r.status)
	require.Len(t, cookies, 1, "回應只留下刪除 cookie 的指令")
	require.Empty(t, cookies[0].Value)
	require.Less(t, cookies[0].MaxAge, 0)
	me, _ := s.send(t, http.MethodGet, "/me", randomIP(), token, "")
	require.Equal(t, http.StatusUnauthorized, me.status)
}

func TestQuickLoginAPI_StatusAndFullLifecycle(t *testing.T) {
	s := newIdentityServer(t)

	// 查詢未使用代碼與驗證錯誤
	st, _ := s.send(t, http.MethodGet, "/auth/quick-login/status?code=hero1", randomIP(), "", "")
	require.Equal(t, http.StatusOK, st.status)
	var stBody map[string]string
	st.decode(t, &stBody)
	require.Equal(t, map[string]string{"code": "HERO1", "status": "AVAILABLE"}, stBody)

	badQ, _ := s.send(t, http.MethodGet, "/auth/quick-login/status", randomIP(), "", "")
	require.Equal(t, http.StatusBadRequest, badQ.status)
	require.Equal(t, apperr.CodeRequestValidationFailed, problem(t, badQ).Code)

	badCode, _ := s.send(t, http.MethodGet, "/auth/quick-login/status?code=BAD-CODE", randomIP(), "", "")
	require.Equal(t, http.StatusBadRequest, badCode.status)
	invalid := problem(t, badCode)
	require.Equal(t, "IDENTITY_CODE_INVALID", invalid.Code)
	require.Len(t, invalid.Errors, 1)
	require.Equal(t, "code", invalid.Errors[0].Field)
	require.Equal(t, "IDENTITY_CODE_INVALID", invalid.Errors[0].Code)

	// 建立訪客並推進 11 分鐘（觸發中介層延展），再走快速登入原地升級，確認只送出單一新 cookie
	guestToken := s.guest(t)
	s.clk.Advance(11 * time.Minute)
	upg, cookies := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), guestToken,
		`{"player_code":"TEST0044","code":"  hero1  ","pin":"1234","name":"小勇","job_class_id":112,"level":50}`)

	require.Equal(t, http.StatusOK, upg.status, string(upg.body))
	require.Equal(t, "changed", upg.header.Get("X-Oneshort-Session"))
	require.Len(t, cookies, 1, "中介層延展的 cookie 必須被新 cookie 取代，不能有兩個 Set-Cookie")
	ck := cookies[0]
	require.Equal(t, httpx.SessionCookieName, ck.Name)
	require.NotEqual(t, guestToken, ck.Value)
	require.Equal(t, 90*24*60*60, ck.MaxAge)
	require.True(t, ck.HttpOnly)
	require.True(t, ck.Secure)
	require.Equal(t, http.SameSiteLaxMode, ck.SameSite)
	require.NotContains(t, string(upg.body), ck.Value, "token 只能放在 cookie")

	var loginBody struct {
		Account struct {
			ID      string `json:"id"`
			Kind    string `json:"kind"`
			IsAdmin bool   `json:"is_admin"`
		} `json:"account"`
		Character struct {
			ID         string `json:"id"`
			Code       string `json:"code"`
			Name       string `json:"name"`
			JobClassID int16  `json:"job_class_id"`
			Level      int16  `json:"level"`
		} `json:"character"`
		GuestEnded any `json:"guest_ended"`
	}
	upg.decode(t, &loginBody)
	require.Equal(t, "MEMBER", loginBody.Account.Kind)
	require.Equal(t, "HERO1", loginBody.Character.Code)
	require.Equal(t, "小勇", loginBody.Character.Name)
	require.Nil(t, loginBody.GuestEnded)

	// 舊訪客 token 立即失效
	oldMe, _ := s.send(t, http.MethodGet, "/me", randomIP(), guestToken, "")
	require.Equal(t, http.StatusUnauthorized, oldMe.status)

	// 新會員 token 查 /me 與代碼狀態
	memberToken := ck.Value
	me, _ := s.send(t, http.MethodGet, "/me", randomIP(), memberToken, "")
	require.Equal(t, http.StatusOK, me.status)
	var meBody map[string]any
	me.decode(t, &meBody)
	require.Equal(t, map[string]any{"pin": true, "discord": false}, meBody["login_methods"])
	require.NotNil(t, meBody["session"].(map[string]any)["absolute_expires_at"])

	st2, _ := s.send(t, http.MethodGet, "/auth/quick-login/status?code=hero1", randomIP(), "", "")
	st2.decode(t, &stBody)
	require.Equal(t, "REQUIRES_PIN", stBody["status"])

	// 登出後以新訪客登入既有帳號，確認訪客結束提示與舊訪客 token 失效
	outResp, _ := s.send(t, http.MethodPost, "/auth/logout", randomIP(), memberToken, "")
	require.Equal(t, http.StatusNoContent, outResp.status)

	guestToken2 := s.guest(t)
	switched, switchedCookies := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), guestToken2,
		`{"code":"HERO1","pin":"1234"}`)
	require.Equal(t, http.StatusOK, switched.status, string(switched.body))
	require.Equal(t, "changed", switched.header.Get("X-Oneshort-Session"))
	require.Len(t, switchedCookies, 1)
	requireGuestExit(t, switched, false, 0)

	oldGuest2, _ := s.send(t, http.MethodGet, "/me", randomIP(), guestToken2, "")
	require.Equal(t, http.StatusUnauthorized, oldGuest2.status)
}

func TestQuickLoginAPI_LoginRateLimitedByIPDespiteGuestRotation(t *testing.T) {
	s := newIdentityServer(t)
	ip := randomIP()

	for range 5 {
		tok := s.guest(t)
		r, _ := s.send(t, http.MethodPost, "/auth/quick-login", ip, tok, `{"code":"MISS1","pin":"1234"}`)
		require.Equal(t, http.StatusBadRequest, r.status, "前 5 次通過 IP 限流進入業務驗證")
	}
	tok6 := s.guest(t)
	r6, _ := s.send(t, http.MethodPost, "/auth/quick-login", ip, tok6, `{"code":"MISS1","pin":"1234"}`)
	require.Equal(t, http.StatusTooManyRequests, r6.status)
	require.NotEmpty(t, r6.header.Get("Retry-After"))
	require.Equal(t, apperr.CodeRequestRateLimited, problem(t, r6).Code)
}

func TestQuickLoginAPI_PINThrottleReturns429AndUpdatesMetrics(t *testing.T) {
	s := newIdentityServer(t)
	// 全站失敗計數是所有執行共用的 key，前後清掉避免累積到警戒門檻
	rdb := testkit.NewRedis(t)
	clearGlobal := func() { require.NoError(t, rdb.Del(context.Background(), "pin_throttle:global").Err()) }
	clearGlobal()
	t.Cleanup(clearGlobal)
	reg, _ := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), "",
		`{"player_code":"TEST0045","code":"LOCK1","pin":"1234","name":"小鎖","job_class_id":0,"level":10}`)
	require.Equal(t, http.StatusOK, reg.status)

	ip := randomIP()
	for range 4 {
		r, _ := s.send(t, http.MethodPost, "/auth/quick-login", ip, "", `{"code":"LOCK1","pin":"0000"}`)
		require.Equal(t, http.StatusUnauthorized, r.status)
		require.Equal(t, identity.ErrInvalidCredentials.Code, problem(t, r).Code)
	}
	r5, _ := s.send(t, http.MethodPost, "/auth/quick-login", ip, "", `{"code":"LOCK1","pin":"0000"}`)
	require.Equal(t, http.StatusTooManyRequests, r5.status)
	require.Equal(t, "900", r5.header.Get("Retry-After"))
	require.Equal(t, identity.ErrTooManyAttempts.Code, problem(t, r5).Code)

	mResp := do(t, s.srv, http.MethodGet, "/metrics", http.Header{"Authorization": []string{"Bearer " + metricsToken}})
	require.Equal(t, http.StatusOK, mResp.status)
	metricsBody := string(mResp.body)
	require.Contains(t, metricsBody, `identity_pin_failures_total{env="demo",service="backend"} 5`)
	require.Contains(t, metricsBody, `identity_pin_throttled_total{env="demo",layer="source_account",service="backend"} 1`)
}

func TestQuickLoginAPI_BanReturns403WithoutSessionCookie(t *testing.T) {
	s := newIdentityServer(t)
	reg, cookies := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), "",
		`{"player_code":"TEST0046","code":"BANNED1","pin":"1234","name":"受測","job_class_id":0,"level":10}`)
	require.Equal(t, http.StatusOK, reg.status, string(reg.body))
	memberToken := cookies[0].Value
	var body struct {
		Account struct {
			ID string `json:"id"`
		} `json:"account"`
	}
	reg.decode(t, &body)
	_, err := s.pool.Exec(context.Background(), `INSERT INTO identity.auth_identities (id, account_id, provider, subject, created_at) VALUES ($1, $2, 'DISCORD', 'dc-http-ban', $3)`,
		uuid.Must(uuid.NewV7()), body.Account.ID, s.clk.Now())
	require.NoError(t, err)
	_, err = s.pool.Exec(context.Background(), `INSERT INTO identity.bans (id, provider, subject, reason, created_at) VALUES ($1, 'DISCORD', 'dc-http-ban', '違規', $2)`,
		uuid.Must(uuid.NewV7()), s.clk.Now())
	require.NoError(t, err)
	guestToken := s.guest(t)

	r, got := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), guestToken, `{"code":"BANNED1","pin":"1234"}`)

	require.Equal(t, http.StatusForbidden, r.status, string(r.body))
	require.Equal(t, identity.ErrAccountBanned.Code, problem(t, r).Code)
	require.Empty(t, got, "被拒絕時不得覆寫呼叫者的 cookie")
	banned, _ := s.send(t, http.MethodGet, "/me", randomIP(), memberToken, "")
	require.Equal(t, http.StatusUnauthorized, banned.status)
	guest, _ := s.send(t, http.MethodGet, "/me", randomIP(), guestToken, "")
	require.Equal(t, http.StatusOK, guest.status)
}

func TestCharactersAPI_LegacyMemberNeedsPlayerCodeOnUse(t *testing.T) {
	s := newIdentityServer(t)
	a := s.member(t, "LEGACY1", 80)
	_, err := s.pool.Exec(t.Context(), `UPDATE identity.characters SET player_code = NULL WHERE id = $1`, a.characterID)
	require.NoError(t, err)
	me, _ := s.send(t, http.MethodGet, "/me", randomIP(), a.token, "")
	require.Equal(t, http.StatusOK, me.status)
	var view struct {
		Character map[string]any `json:"character"`
	}
	me.decode(t, &view)
	require.Contains(t, view.Character, "player_code")
	require.Nil(t, view.Character["player_code"])
	path := "/me/characters/" + a.characterID.String()
	for _, attempt := range []struct{ path, body string }{
		{path, `{"name":"改名"}`},
		{"/me/session", fmt.Sprintf(`{"current_character_id":%q}`, a.characterID.String())},
	} {
		denied, _ := s.send(t, http.MethodPatch, attempt.path, randomIP(), a.token, attempt.body)
		require.Equal(t, http.StatusBadRequest, denied.status)
		require.Equal(t, "IDENTITY_PLAYER_CODE_INVALID", problem(t, denied).Code)
	}
	off, _ := s.send(t, http.MethodPatch, path, randomIP(), a.token, `{"is_active":false}`)
	require.Equal(t, http.StatusOK, off.status)
	on, _ := s.send(t, http.MethodPatch, path, randomIP(), a.token, `{"is_active":true,"name":"改名","player_code":"legacy12"}`)
	require.Equal(t, http.StatusOK, on.status, string(on.body))
	var ch map[string]any
	on.decode(t, &ch)
	require.Equal(t, "LEGACY12", ch["player_code"])
	require.Equal(t, "改名", ch["name"])
}

func TestQuickLoginAPI_PlayerCodeOnlyOnRegistration(t *testing.T) {
	s := newIdentityServer(t)
	guest := s.guest(t)
	registered, _ := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), "",
		`{"code":"MAIN","pin":"1234","name":"主角","job_class_id":0,"level":1,"player_code":" abc123 "}`)
	require.Equal(t, http.StatusOK, registered.status)
	require.NotContains(t, string(registered.body), "player_code")
	require.NotContains(t, string(registered.body), "ABC123")
	for _, caller := range []string{"", guest} {
		missing, _ := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), caller,
			`{"code":"NEW","pin":"1234","name":"註冊","job_class_id":0,"level":1}`)
		require.Equal(t, http.StatusBadRequest, missing.status)
		require.Equal(t, "IDENTITY_PLAYER_CODE_INVALID", problem(t, missing).Code)
		s.clk.Advance(11 * time.Minute)
		taken, returned := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), caller,
			`{"code":"NEW","pin":"1234","name":"註冊","job_class_id":0,"level":1,"player_code":"AbC123"}`)
		require.Equal(t, http.StatusConflict, taken.status)
		require.Equal(t, "IDENTITY_PLAYER_CODE_TAKEN", problem(t, taken).Code)
		require.Zero(t, len(returned), "撞碼時不得覆寫瀏覽器憑證")
	}
	stillGuest, _ := s.send(t, http.MethodGet, "/me", randomIP(), guest, "")
	require.Equal(t, http.StatusOK, stillGuest.status)
	require.Contains(t, string(stillGuest.body), `"kind":"GUEST"`)
	good, cookies := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), guest,
		`{"code":"NEW","pin":"1234","name":"註冊","job_class_id":0,"level":1,"player_code":" new123 "}`)
	require.Equal(t, http.StatusOK, good.status, string(good.body))
	me, _ := s.send(t, http.MethodGet, "/me", randomIP(), cookies[0].Value, "")
	require.Contains(t, string(me.body), `"player_code":"NEW123"`)
	original, cookies := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), "",
		`{"code":"MAIN","pin":"1234","player_code":"錯誤也不應取代"}`)
	require.Equal(t, http.StatusOK, original.status)
	me, _ = s.send(t, http.MethodGet, "/me", randomIP(), cookies[0].Value, "")
	require.Contains(t, string(me.body), `"player_code":"ABC123"`)
	lookup, _ := s.send(t, http.MethodGet, "/auth/quick-login/status?code=ABC123", randomIP(), "", "")
	require.Contains(t, string(lookup.body), `"status":"AVAILABLE"`)
}

func TestCharactersAPI_PlayerCode(t *testing.T) {
	s := newIdentityServer(t)
	reg, cookies := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), "",
		`{"code":"OWNER","pin":"1234","player_code":"MAIN01","name":"主角","job_class_id":100,"level":50}`)
	require.Equal(t, http.StatusOK, reg.status, string(reg.body))
	token := cookies[0].Value
	for _, tc := range []struct {
		name, body, code string
	}{
		{"未填", `{"code":"MISS","name":"分身","job_class_id":0,"level":1}`, apperr.CodeRequestValidationFailed},
		{"空值", `{"code":"NULL","name":"分身","job_class_id":0,"level":1,"player_code":null}`, apperr.CodeRequestValidationFailed},
		{"太短", `{"code":"SHORT","name":"分身","job_class_id":0,"level":1,"player_code":"12345"}`, "IDENTITY_PLAYER_CODE_INVALID"},
		{"全形", `{"code":"WIDE","name":"分身","job_class_id":0,"level":1,"player_code":"ＡＢＣ１２３"}`, "IDENTITY_PLAYER_CODE_INVALID"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp, _ := s.send(t, http.MethodPost, "/me/characters", randomIP(), token, tc.body)
			require.Equal(t, http.StatusBadRequest, resp.status, string(resp.body))
			require.Equal(t, tc.code, problem(t, resp).Code)
		})
	}
	created, _ := s.send(t, http.MethodPost, "/me/characters", randomIP(), token,
		`{"code":"a","name":"分身","job_class_id":0,"level":1,"player_code":"  ab12cd  "}`)
	require.Equal(t, http.StatusCreated, created.status, string(created.body))
	var ch map[string]any
	created.decode(t, &ch)
	require.Equal(t, "A", ch["code"])
	require.Equal(t, "AB12CD", ch["player_code"])

	duplicate, _ := s.send(t, http.MethodPost, "/me/characters", randomIP(), token,
		`{"code":"b","name":"重複","job_class_id":0,"level":1,"player_code":"Ab12Cd"}`)
	require.Equal(t, http.StatusConflict, duplicate.status)
	require.Equal(t, "IDENTITY_PLAYER_CODE_TAKEN", problem(t, duplicate).Code)
	require.NotContains(t, string(duplicate.body), "AB12CD")
	list, _ := s.send(t, http.MethodGet, "/me/characters", randomIP(), token, "")
	require.Equal(t, http.StatusOK, list.status)
	var body struct {
		Items []map[string]any `json:"items"`
	}
	list.decode(t, &body)
	require.Len(t, body.Items, 2)
	require.Equal(t, "AB12CD", body.Items[1]["player_code"])
}

func TestCharactersAPI_PlayerCodeLifecycle(t *testing.T) {
	s := newIdentityServer(t)
	a := s.member(t, "PCMAIN", 80)
	b := s.member(t, "PCOTHER", 80)
	newCharacter := func(token, login, player string) result {
		t.Helper()
		resp, _ := s.send(t, http.MethodPost, "/me/characters", randomIP(), token,
			fmt.Sprintf(`{"code":%q,"name":"分身","job_class_id":0,"level":10,"player_code":%q}`, login, player))
		return resp
	}
	created := newCharacter(a.token, "PCONE", "001234")
	require.Equal(t, http.StatusCreated, created.status, string(created.body))
	var ch struct {
		ID string `json:"id"`
	}
	created.decode(t, &ch)
	path := "/me/characters/" + ch.ID
	patch := func(token, body string, status int, code string) {
		t.Helper()
		r, _ := s.send(t, http.MethodPatch, path, randomIP(), token, body)
		require.Equal(t, status, r.status, string(r.body))
		if status != http.StatusOK {
			require.Equal(t, code, problem(t, r).Code)
			return
		}
		var updated map[string]any
		r.decode(t, &updated)
		require.Equal(t, code, updated["player_code"])
	}
	patch(b.token, `{"player_code":"NEW001"}`, http.StatusNotFound, "IDENTITY_CHARACTER_NOT_FOUND")
	patch(a.token, `{"player_code":null}`, http.StatusBadRequest, "IDENTITY_PLAYER_CODE_INVALID")
	patch(a.token, `{"player_code":" "}`, http.StatusBadRequest, "IDENTITY_PLAYER_CODE_INVALID")
	patch(a.token, `{"player_code":" new001 "}`, http.StatusOK, "NEW001")
	patch(a.token, `{"player_code":"NeW001"}`, http.StatusOK, "NEW001")
	require.Equal(t, http.StatusCreated, newCharacter(b.token, "PCTWO", "001234").status)
	patch(a.token, `{"player_code":"001234"}`, http.StatusConflict, "IDENTITY_PLAYER_CODE_TAKEN")

	switchTo := func(id string) {
		t.Helper()
		resp, _ := s.send(t, http.MethodPatch, "/me/session", randomIP(), a.token, fmt.Sprintf(`{"current_character_id":%q}`, id))
		require.Equal(t, http.StatusOK, resp.status, string(resp.body))
		if id == ch.ID {
			me, _ := s.send(t, http.MethodGet, "/me", randomIP(), a.token, "")
			for _, r := range []result{resp, me} {
				var body struct {
					Character map[string]any `json:"character"`
				}
				r.decode(t, &body)
				require.Equal(t, "NEW001", body.Character["player_code"])
			}
		}
	}
	switchTo(ch.ID)
	switchTo(a.characterID.String())
	require.Equal(t, http.StatusConflict, newCharacter(b.token, "PCBACK", "NEW001").status)
	patch(a.token, `{"is_active":false}`, http.StatusOK, "NEW001")
	require.Equal(t, http.StatusConflict, newCharacter(b.token, "PCBACK", "new001").status)
	for range 2 {
		deleted, _ := s.send(t, http.MethodDelete, path, randomIP(), a.token, "")
		require.Equal(t, http.StatusNoContent, deleted.status)
	}
	require.Equal(t, http.StatusCreated, newCharacter(b.token, "PCBACK", "new001").status)
	patch(a.token, `{"is_active":true}`, http.StatusBadRequest, "IDENTITY_PLAYER_CODE_INVALID")
	patch(a.token, `{"is_active":true,"player_code":"NEW001"}`, http.StatusConflict, "IDENTITY_PLAYER_CODE_TAKEN")
	patch(a.token, `{"is_active":true,"player_code":"OTHER1"}`, http.StatusOK, "OTHER1")
	deleted, _ := s.send(t, http.MethodDelete, path, randomIP(), a.token, "")
	require.Equal(t, http.StatusNoContent, deleted.status)
	require.Equal(t, http.StatusCreated, newCharacter(b.token, "PCMORE", "OTHER1").status)
}

func TestCharactersAPI_MemberLifecycleAndSessionSwitch(t *testing.T) {
	s := newIdentityServer(t)

	reg, cookies := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), "",
		`{"player_code":"TEST0047","code":"CH1","pin":"1234","name":"主角","job_class_id":100,"level":50}`)
	require.Equal(t, http.StatusOK, reg.status, string(reg.body))
	tok := cookies[0].Value

	// 列表包含剛註冊的主角與 next_cursor=null
	listResp, _ := s.send(t, http.MethodGet, "/me/characters", randomIP(), tok, "")
	require.Equal(t, http.StatusOK, listResp.status, string(listResp.body))
	var listed struct {
		Items []struct {
			ID        string  `json:"id"`
			Code      *string `json:"code"`
			Name      string  `json:"name"`
			IsPrimary bool    `json:"is_primary"`
			IsActive  bool    `json:"is_active"`
		} `json:"items"`
		NextCursor *string `json:"next_cursor"`
	}
	listResp.decode(t, &listed)
	require.Nil(t, listed.NextCursor)
	require.Len(t, listed.Items, 1)
	primaryID := listed.Items[0].ID
	require.True(t, listed.Items[0].IsPrimary)
	require.True(t, listed.Items[0].IsActive)

	// 新增第二個角色（職業 0 初心者合法）
	created, _ := s.send(t, http.MethodPost, "/me/characters", randomIP(), tok,
		`{"player_code":"TEST0048","code":" ch2 ","name":"  分身  ","job_class_id":0,"level":1}`)
	require.Equal(t, http.StatusCreated, created.status, string(created.body))
	var ch2 struct {
		ID         string  `json:"id"`
		Code       *string `json:"code"`
		Name       string  `json:"name"`
		JobClassID int16   `json:"job_class_id"`
		Level      int16   `json:"level"`
		IsPrimary  bool    `json:"is_primary"`
		IsActive   bool    `json:"is_active"`
	}
	created.decode(t, &ch2)
	require.Equal(t, "CH2", *ch2.Code)
	require.Equal(t, "分身", ch2.Name)
	require.Equal(t, int16(0), ch2.JobClassID)
	require.Equal(t, int16(1), ch2.Level)
	require.False(t, ch2.IsPrimary)
	require.True(t, ch2.IsActive)

	// 傳 null 給 code 與缺少欄位給 POST 都應回 400；空物件 PATCH 應回 200
	nullCode, _ := s.send(t, http.MethodPatch, "/me/characters/"+ch2.ID, randomIP(), tok, `{"code":null}`)
	require.Equal(t, http.StatusBadRequest, nullCode.status)
	require.Equal(t, identity.ErrCodeInvalid.Code, problem(t, nullCode).Code)

	emptyPatch, _ := s.send(t, http.MethodPatch, "/me/characters/"+ch2.ID, randomIP(), tok, `{}`)
	require.Equal(t, http.StatusOK, emptyPatch.status, string(emptyPatch.body))

	missingBody, _ := s.send(t, http.MethodPost, "/me/characters", randomIP(), tok, `{}`)
	require.Equal(t, http.StatusBadRequest, missingBody.status)
	require.Equal(t, apperr.CodeRequestValidationFailed, problem(t, missingBody).Code)

	// 修改代碼撞到自己另一個角色應回 409
	conflictCode, _ := s.send(t, http.MethodPatch, "/me/characters/"+ch2.ID, randomIP(), tok, `{"code":"CH1"}`)
	require.Equal(t, http.StatusConflict, conflictCode.status)
	require.Equal(t, identity.ErrCodeTaken.Code, problem(t, conflictCode).Code)

	// 有其他啟用角色時不能停用主角色
	protResp, _ := s.send(t, http.MethodPatch, "/me/characters/"+primaryID, randomIP(), tok, `{"is_active":false}`)
	require.Equal(t, http.StatusConflict, protResp.status)
	require.Equal(t, identity.ErrPrimaryCharacterProtected.Code, problem(t, protResp).Code)

	// 切換目前角色：不重設 cookie、不送 X-Oneshort-Session，/me 立即更新
	sw, swCookies := s.send(t, http.MethodPatch, "/me/session", randomIP(), tok,
		fmt.Sprintf(`{"current_character_id":%q}`, ch2.ID))
	require.Equal(t, http.StatusOK, sw.status, string(sw.body))
	require.Empty(t, sw.header.Get("X-Oneshort-Session"))
	require.Empty(t, swCookies)
	var swBody struct {
		Character struct {
			ID        string `json:"id"`
			IsPrimary bool   `json:"is_primary"`
		} `json:"character"`
	}
	sw.decode(t, &swBody)
	require.Equal(t, ch2.ID, swBody.Character.ID)
	require.True(t, swBody.Character.IsPrimary)

	meAfterSwitch, _ := s.send(t, http.MethodGet, "/me", randomIP(), tok, "")
	require.Equal(t, http.StatusOK, meAfterSwitch.status)
	var meBody map[string]any
	meAfterSwitch.decode(t, &meBody)
	require.Equal(t, ch2.ID, meBody["character"].(map[string]any)["id"])

	// 軟刪除原本的 primaryID（現在已非主角色）
	delResp, _ := s.send(t, http.MethodDelete, "/me/characters/"+primaryID, randomIP(), tok, "")
	require.Equal(t, http.StatusNoContent, delResp.status)

	// 停用最後一個角色後，/me 的 character 變為 null
	delLast, _ := s.send(t, http.MethodDelete, "/me/characters/"+ch2.ID, randomIP(), tok, "")
	require.Equal(t, http.StatusNoContent, delLast.status)
	meNoChar, _ := s.send(t, http.MethodGet, "/me", randomIP(), tok, "")
	require.Equal(t, http.StatusOK, meNoChar.status)
	meNoChar.decode(t, &meBody)
	require.Nil(t, meBody["character"])

	// 另一個會員操作別人的角色回 404
	_, otherCookies := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), "",
		`{"player_code":"TEST0049","code":"OTH1","pin":"1234","name":"路人","job_class_id":100,"level":10}`)
	otherTok := otherCookies[0].Value
	crossPatch, _ := s.send(t, http.MethodPatch, "/me/characters/"+ch2.ID, randomIP(), otherTok, `{"name":"偷改"}`)
	require.Equal(t, http.StatusNotFound, crossPatch.status)
	require.Equal(t, identity.ErrCharacterNotFound.Code, problem(t, crossPatch).Code)
}

func TestCharactersAPI_GuestRestrictionsAndAnonymousAuth(t *testing.T) {
	s := newIdentityServer(t)
	guestToken := s.guest(t)

	// 匿名呼叫都回 401
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodGet, "/me/characters", ""},
		{http.MethodPost, "/me/characters", `{"player_code":"TEST0050","code":"A1","name":"a","job_class_id":0,"level":1}`},
		{http.MethodPatch, "/me/characters/" + uuid.NewString(), `{"name":"a"}`},
		{http.MethodDelete, "/me/characters/" + uuid.NewString(), ""},
		{http.MethodPatch, "/me/session", fmt.Sprintf(`{"current_character_id":%q}`, uuid.NewString())},
		{http.MethodPut, "/me/pin", `{"pin":"1234"}`},
	} {
		r, _ := s.send(t, tc.method, tc.path, randomIP(), "", tc.body)
		require.Equal(t, http.StatusUnauthorized, r.status, tc.method+" "+tc.path)
		require.Equal(t, apperr.CodeAccessSessionRequired, problem(t, r).Code)
	}

	// 訪客可以列與改自己角色的顯示資料，但不能新建／刪除角色、設代碼／停用、或設 PIN
	listResp, _ := s.send(t, http.MethodGet, "/me/characters", randomIP(), guestToken, "")
	require.Equal(t, http.StatusOK, listResp.status)
	var listed struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	listResp.decode(t, &listed)
	require.Len(t, listed.Items, 1)
	guestCharID := listed.Items[0].ID

	okPatch, _ := s.send(t, http.MethodPatch, "/me/characters/"+guestCharID, randomIP(), guestToken, `{"name":"新訪客","level":33}`)
	require.Equal(t, http.StatusOK, okPatch.status, string(okPatch.body))

	okSwitch, _ := s.send(t, http.MethodPatch, "/me/session", randomIP(), guestToken,
		fmt.Sprintf(`{"current_character_id":%q}`, guestCharID))
	require.Equal(t, http.StatusOK, okSwitch.status, string(okSwitch.body))

	notFoundSwitch, _ := s.send(t, http.MethodPatch, "/me/session", randomIP(), guestToken,
		fmt.Sprintf(`{"current_character_id":%q}`, uuid.NewString()))
	require.Equal(t, http.StatusNotFound, notFoundSwitch.status)
	require.Equal(t, identity.ErrCharacterNotFound.Code, problem(t, notFoundSwitch).Code)

	for _, tc := range []struct{ method, path, body string }{
		{http.MethodPost, "/me/characters", `{"player_code":"TEST0051","code":"G1","name":"a","job_class_id":0,"level":1}`},
		{http.MethodPatch, "/me/characters/" + guestCharID, `{"code":"G1"}`},
		{http.MethodPatch, "/me/characters/" + guestCharID, `{"player_code":"GUEST1"}`},
		{http.MethodPatch, "/me/characters/" + guestCharID, `{"is_active":false}`},
		{http.MethodDelete, "/me/characters/" + guestCharID, ""},
		{http.MethodPut, "/me/pin", `{"pin":"1234"}`},
	} {
		r, _ := s.send(t, tc.method, tc.path, randomIP(), guestToken, tc.body)
		require.Equal(t, http.StatusForbidden, r.status, tc.method+" "+tc.path)
		require.Equal(t, apperr.CodeAccessMemberRequired, problem(t, r).Code)
	}
}

func TestPINAPI_RequiresCurrentPINAndForcesRelogin(t *testing.T) {
	s := newIdentityServer(t)
	reg, cookies := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), "",
		`{"player_code":"TEST0052","code":"PINHTTP","pin":"1234","name":"小改","job_class_id":100,"level":10}`)
	require.Equal(t, http.StatusOK, reg.status)
	tok := cookies[0].Value

	badFormat, _ := s.send(t, http.MethodPut, "/me/pin", randomIP(), tok, `{"pin":"12","current_pin":"1234"}`)
	require.Equal(t, http.StatusBadRequest, badFormat.status)
	require.Equal(t, identity.ErrPINInvalid.Code, problem(t, badFormat).Code)

	missing, _ := s.send(t, http.MethodPut, "/me/pin", randomIP(), tok, `{"pin":"5678"}`)
	require.Equal(t, http.StatusBadRequest, missing.status, string(missing.body))
	missingProblem := problem(t, missing)
	require.Equal(t, identity.ErrPINInvalid.Code, missingProblem.Code)
	require.Len(t, missingProblem.Errors, 1)
	require.Equal(t, "current_pin", missingProblem.Errors[0].Field)

	wrong, wrongCookies := s.send(t, http.MethodPut, "/me/pin", randomIP(), tok, `{"pin":"5678","current_pin":"0000"}`)
	require.Equal(t, http.StatusUnauthorized, wrong.status)
	require.Equal(t, identity.ErrInvalidCredentials.Code, problem(t, wrong).Code)
	require.Nil(t, findCookie(wrongCookies, httpx.SessionCookieName), "舊 PIN 錯誤不清除 cookie")
	stillMe, _ := s.send(t, http.MethodGet, "/me", randomIP(), tok, "")
	require.Equal(t, http.StatusOK, stillMe.status, "舊 PIN 錯誤時 session 仍有效")

	okResp, okCookies := s.send(t, http.MethodPut, "/me/pin", randomIP(), tok, `{"pin":"5678","current_pin":"1234"}`)
	require.Equal(t, http.StatusNoContent, okResp.status, string(okResp.body))
	require.Equal(t, "changed", okResp.header.Get("X-Oneshort-Session"))
	cleared := findCookie(okCookies, httpx.SessionCookieName)
	require.NotNil(t, cleared)
	require.Empty(t, cleared.Value)
	require.Less(t, cleared.MaxAge, 0)

	me, _ := s.send(t, http.MethodGet, "/me", randomIP(), tok, "")
	require.Equal(t, http.StatusUnauthorized, me.status)
	require.Equal(t, apperr.CodeAccessSessionRequired, problem(t, me).Code)

	oldLogin, _ := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), "", `{"code":"PINHTTP","pin":"1234"}`)
	require.Equal(t, http.StatusUnauthorized, oldLogin.status)

	newLogin, _ := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), "", `{"code":"PINHTTP","pin":"5678"}`)
	require.Equal(t, http.StatusOK, newLogin.status)
}

// 第一次設定 PIN（例如只用 Discord 註冊的會員）不撤銷 session，也不清除 cookie。
func TestPINAPI_FirstPINKeepsSession(t *testing.T) {
	s := newIdentityServer(t)
	now := s.clk.Now()
	accID, sessID := uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7())
	tok, hash, err := crypto.NewToken()
	require.NoError(t, err)
	_, err = s.pool.Exec(t.Context(), `INSERT INTO identity.accounts (id, kind, created_at) VALUES ($1, 'MEMBER', $2)`, accID, now)
	require.NoError(t, err)
	_, err = s.pool.Exec(t.Context(), `INSERT INTO identity.sessions (id, token_hash, account_id, created_at, last_seen_at, expires_at, absolute_expires_at)
		VALUES ($1, $2, $3, $4, $4, $5, $6)`, sessID, hash, accID, now, now.Add(time.Hour), now.Add(90*24*time.Hour))
	require.NoError(t, err)

	r, cookies := s.send(t, http.MethodPut, "/me/pin", randomIP(), tok, `{"pin":"9012"}`)
	require.Equal(t, http.StatusNoContent, r.status, string(r.body))
	require.Empty(t, r.header.Get("X-Oneshort-Session"))
	require.Nil(t, findCookie(cookies, httpx.SessionCookieName))
	me, _ := s.send(t, http.MethodGet, "/me", randomIP(), tok, "")
	require.Equal(t, http.StatusOK, me.status, string(me.body))
}

func TestQuickLoginAPI_DeactivatedCharacterLogsInWithoutCurrentCharacter(t *testing.T) {
	s := newIdentityServer(t)
	reg, cookies := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), "",
		`{"player_code":"TEST0053","code":"OFF1","pin":"1234","name":"唯一角色","job_class_id":100,"level":10}`)
	require.Equal(t, http.StatusOK, reg.status, string(reg.body))
	var regBody struct {
		Character struct {
			ID string `json:"id"`
		} `json:"character"`
	}
	reg.decode(t, &regBody)
	charID := regBody.Character.ID
	del, _ := s.send(t, http.MethodDelete, "/me/characters/"+charID, randomIP(), cookies[0].Value, "")
	require.Equal(t, http.StatusNoContent, del.status, string(del.body))

	login, loginCookies := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), "", `{"code":"OFF1","pin":"1234"}`)
	require.Equal(t, http.StatusOK, login.status, string(login.body))
	var loginBody map[string]any
	login.decode(t, &loginBody)
	require.Contains(t, loginBody, "character")
	require.Nil(t, loginBody["character"])
	tok := findCookie(loginCookies, httpx.SessionCookieName).Value

	me, _ := s.send(t, http.MethodGet, "/me", randomIP(), tok, "")
	require.Equal(t, http.StatusOK, me.status)
	var meBody map[string]any
	me.decode(t, &meBody)
	require.Nil(t, meBody["character"])

	reactivate, _ := s.send(t, http.MethodPatch, "/me/characters/"+charID, randomIP(), tok, `{"is_active":true,"player_code":"OFFNEW"}`)
	require.Equal(t, http.StatusOK, reactivate.status, string(reactivate.body))
	switched, _ := s.send(t, http.MethodPatch, "/me/session", randomIP(), tok, fmt.Sprintf(`{"current_character_id":%q}`, charID))
	require.Equal(t, http.StatusOK, switched.status, string(switched.body))
	me, _ = s.send(t, http.MethodGet, "/me", randomIP(), tok, "")
	me.decode(t, &meBody)
	require.Equal(t, charID, meBody["character"].(map[string]any)["id"])
}

func TestCharactersAPI_FirstActiveCharacterBecomesCurrent(t *testing.T) {
	s := newIdentityServer(t)
	reg, cookies := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), "",
		`{"player_code":"TEST0054","code":"FST0","pin":"1234","name":"舊角色","job_class_id":100,"level":10}`)
	require.Equal(t, http.StatusOK, reg.status, string(reg.body))
	tok := cookies[0].Value
	var regBody struct {
		Character struct {
			ID string `json:"id"`
		} `json:"character"`
	}
	reg.decode(t, &regBody)
	del, _ := s.send(t, http.MethodDelete, "/me/characters/"+regBody.Character.ID, randomIP(), tok, "")
	require.Equal(t, http.StatusNoContent, del.status)

	type created struct {
		ID        string `json:"id"`
		IsPrimary bool   `json:"is_primary"`
	}
	first, _ := s.send(t, http.MethodPost, "/me/characters", randomIP(), tok, `{"player_code":"TEST0055","code":"FST1","name":"新角色","job_class_id":0,"level":1}`)
	require.Equal(t, http.StatusCreated, first.status, string(first.body))
	var firstBody created
	first.decode(t, &firstBody)
	require.True(t, firstBody.IsPrimary, "沒有啟用角色時，新角色成為主角色")
	me, _ := s.send(t, http.MethodGet, "/me", randomIP(), tok, "")
	var meBody map[string]any
	me.decode(t, &meBody)
	require.Equal(t, firstBody.ID, meBody["character"].(map[string]any)["id"], "並成為目前角色")

	second, _ := s.send(t, http.MethodPost, "/me/characters", randomIP(), tok, `{"player_code":"TEST0056","code":"FST2","name":"分身","job_class_id":0,"level":1}`)
	require.Equal(t, http.StatusCreated, second.status, string(second.body))
	var secondBody created
	second.decode(t, &secondBody)
	require.False(t, secondBody.IsPrimary)
	me, _ = s.send(t, http.MethodGet, "/me", randomIP(), tok, "")
	me.decode(t, &meBody)
	require.Equal(t, firstBody.ID, meBody["character"].(map[string]any)["id"], "已有啟用角色時不改目前角色")
}

func (s identityServer) sendWithCookies(t *testing.T, method, path, ip string, cookies []*http.Cookie, body string) (result, []*http.Cookie) {
	t.Helper()
	return s.sendWithHeaders(t, method, path, ip, cookies, nil, body)
}

// sendWithHeaders 與 sendWithCookies 相同，另外加上 header 的每個標頭。
func (s identityServer) sendWithHeaders(t *testing.T, method, path, ip string, cookies []*http.Cookie, header http.Header, body string) (result, []*http.Cookie) {
	t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req, err := http.NewRequestWithContext(t.Context(), method, s.srv.URL+"/api/v3"+path, rd)
	require.NoError(t, err)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Origin", frontend)
	req.Header.Set("X-Forwarded-For", ip)
	for k, v := range header {
		req.Header[k] = v
	}
	for _, ck := range cookies {
		req.AddCookie(ck)
	}
	resp, err := s.srv.Client().Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return result{req: req, status: resp.StatusCode, header: resp.Header, body: b}, resp.Cookies()
}

func findCookie(cookies []*http.Cookie, name string) *http.Cookie {
	for _, c := range cookies {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func TestDiscordAPI_AuthorizeCallbackAndRateLimit(t *testing.T) {
	s, dc := newIdentityServerWithDiscord(t)

	// 錯誤 intent
	badIntent, _ := s.send(t, http.MethodGet, "/auth/discord/authorize?intent=bad", randomIP(), "", "")
	require.Equal(t, http.StatusBadRequest, badIntent.status)
	require.Equal(t, identity.ErrOAuthIntentInvalid.Code, problem(t, badIntent).Code)

	// link 存取權限：匿名 401、訪客 403
	anonLink, _ := s.send(t, http.MethodGet, "/auth/discord/authorize?intent=link", randomIP(), "", "")
	require.Equal(t, http.StatusUnauthorized, anonLink.status)
	require.Equal(t, apperr.CodeAccessSessionRequired, problem(t, anonLink).Code)

	guestTok := s.guest(t)
	guestLink, _ := s.send(t, http.MethodGet, "/auth/discord/authorize?intent=link", randomIP(), guestTok, "")
	require.Equal(t, http.StatusForbidden, guestLink.status)
	require.Equal(t, apperr.CodeAccessMemberRequired, problem(t, guestLink).Code)

	// 匿名 login authorize + callback 完整流程
	ip := randomIP()
	authResp, authCookies := s.sendWithCookies(t, http.MethodGet, "/auth/discord/authorize?intent=login", ip, nil, "")
	require.Equal(t, http.StatusOK, authResp.status, string(authResp.body))
	var authBody struct {
		AuthorizeURL string `json:"authorize_url"`
	}
	authResp.decode(t, &authBody)
	u, err := url.Parse(authBody.AuthorizeURL)
	require.NoError(t, err)
	state := u.Query().Get("state")
	require.NotEmpty(t, state)

	oauthCK := findCookie(authCookies, "oneshort_discord_oauth")
	require.NotNil(t, oauthCK)
	require.True(t, oauthCK.HttpOnly)
	require.True(t, oauthCK.Secure)
	require.Equal(t, http.SameSiteLaxMode, oauthCK.SameSite)
	require.Equal(t, "/api/v3", oauthCK.Path)

	dc.SetUser("http-cb-1", discord.User{ID: "dc-http-1"})
	cbResp, cbCookies := s.sendWithCookies(t, http.MethodGet,
		"/auth/discord/callback?code=http-cb-1&state="+url.QueryEscape(state), ip, []*http.Cookie{oauthCK}, "")
	require.Equal(t, http.StatusOK, cbResp.status, string(cbResp.body))
	require.Equal(t, "changed", cbResp.header.Get("X-Oneshort-Session"))

	clearedOAuth := findCookie(cbCookies, "oneshort_discord_oauth")
	require.NotNil(t, clearedOAuth)
	require.Less(t, clearedOAuth.MaxAge, 0)
	sessCK := findCookie(cbCookies, httpx.SessionCookieName)
	require.NotNil(t, sessCK)
	require.NotEmpty(t, sessCK.Value)

	var cbBody struct {
		Account struct {
			ID   string `json:"id"`
			Kind string `json:"kind"`
		} `json:"account"`
		Character  any `json:"character"`
		GuestEnded any `json:"guest_ended"`
	}
	cbResp.decode(t, &cbBody)
	require.Equal(t, "MEMBER", cbBody.Account.Kind)
	require.Nil(t, cbBody.Character)
	require.Nil(t, cbBody.GuestEnded)

	// 重放同一個 state 與 cookie 必須拒絕
	replayResp, _ := s.sendWithCookies(t, http.MethodGet,
		"/auth/discord/callback?code=http-cb-1&state="+url.QueryEscape(state), randomIP(), []*http.Cookie{oauthCK}, "")
	require.Equal(t, http.StatusBadRequest, replayResp.status)
	require.Equal(t, identity.ErrOAuthStateInvalid.Code, problem(t, replayResp).Code)

	// 同 IP 呼叫 callback 觸發 login 限流（每分鐘 5 次，第 6 次回 429）
	rlIP := randomIP()
	for range 5 {
		r, _ := s.sendWithCookies(t, http.MethodGet, "/auth/discord/callback?code=x&state=y", rlIP, nil, "")
		require.Equal(t, http.StatusBadRequest, r.status)
	}
	r6, _ := s.sendWithCookies(t, http.MethodGet, "/auth/discord/callback?code=x&state=y", rlIP, nil, "")
	require.Equal(t, http.StatusTooManyRequests, r6.status)
	require.Equal(t, apperr.CodeRequestRateLimited, problem(t, r6).Code)
	require.NotEmpty(t, r6.header.Get("Retry-After"))
}

// bindDiscordSubject 直接為角色所屬帳號寫入一個 Discord 登入身分，回傳 Discord subject。
func (s identityServer) bindDiscordSubject(t *testing.T, owner partyActor) string {
	t.Helper()
	subject := uuid.NewString()
	_, err := s.pool.Exec(t.Context(), `INSERT INTO identity.auth_identities (id, account_id, provider, subject, created_at)
        SELECT $1, account_id, 'DISCORD', $2, $3 FROM identity.characters WHERE id=$4`,
		uuid.New(), subject, s.clk.Now(), owner.characterID)
	require.NoError(t, err)
	return subject
}

func TestPhase1Flow_GuestUpgradeLogoutLoginLinkConflictAndRelink(t *testing.T) {
	s, dc := newIdentityServerWithDiscord(t)

	// 建立訪客
	guestTok := s.guest(t)

	// 訪客原地升級為快速登入會員
	upgResp, upgCookies := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), guestTok,
		`{"player_code":"TEST0057","code":"FLOW1","pin":"1234","name":"流程勇者","job_class_id":100,"level":50}`)
	require.Equal(t, http.StatusOK, upgResp.status, string(upgResp.body))
	require.Equal(t, "changed", upgResp.header.Get("X-Oneshort-Session"))
	upgTok := upgCookies[0].Value

	// 登出
	outResp, _ := s.send(t, http.MethodPost, "/auth/logout", randomIP(), upgTok, "")
	require.Equal(t, http.StatusNoContent, outResp.status)

	// 快速登入回到該會員
	loginResp, loginCookies := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), "",
		`{"code":"FLOW1","pin":"1234"}`)
	require.Equal(t, http.StatusOK, loginResp.status, string(loginResp.body))
	targetTok := loginCookies[0].Value

	// 另一個會員透過 Discord 建立、新增有代碼的角色並設定 PIN（作為已綁定該 Discord 的原帳號）
	srcAuth, srcAuthCookies := s.sendWithCookies(t, http.MethodGet, "/auth/discord/authorize?intent=login", randomIP(), nil, "")
	require.Equal(t, http.StatusOK, srcAuth.status)
	var srcAuthBody struct {
		AuthorizeURL string `json:"authorize_url"`
	}
	srcAuth.decode(t, &srcAuthBody)
	srcU, err := url.Parse(srcAuthBody.AuthorizeURL)
	require.NoError(t, err)
	dc.SetUser("src-flow-cb", discord.User{ID: "dc-flow-src"})
	srcCB, srcCBCookies := s.sendWithCookies(t, http.MethodGet,
		"/auth/discord/callback?code=src-flow-cb&state="+url.QueryEscape(srcU.Query().Get("state")),
		randomIP(), []*http.Cookie{findCookie(srcAuthCookies, "oneshort_discord_oauth")}, "")
	require.Equal(t, http.StatusOK, srcCB.status, string(srcCB.body))
	srcTok := findCookie(srcCBCookies, httpx.SessionCookieName).Value

	srcCharResp, _ := s.send(t, http.MethodPost, "/me/characters", randomIP(), srcTok,
		`{"player_code":"TEST0058","code":"FLOWS","name":"來源小號","job_class_id":0,"level":20}`)
	require.Equal(t, http.StatusCreated, srcCharResp.status, string(srcCharResp.body))
	srcPinResp, _ := s.send(t, http.MethodPut, "/me/pin", randomIP(), srcTok, `{"pin":"5678"}`)
	require.Equal(t, http.StatusNoContent, srcPinResp.status, string(srcPinResp.body))

	// 目標帳號發起綁定同一個 Discord：回傳可呼叫者辨識的 409，雙方帳號都維持原狀。
	link := func(tok, code string) (result, []*http.Cookie) {
		t.Helper()
		linkAuth, linkAuthCookies := s.sendWithCookies(t, http.MethodGet, "/auth/discord/authorize?intent=link", randomIP(),
			[]*http.Cookie{{Name: httpx.SessionCookieName, Value: tok}}, "")
		require.Equal(t, http.StatusOK, linkAuth.status, string(linkAuth.body))
		var linkAuthBody struct {
			AuthorizeURL string `json:"authorize_url"`
		}
		linkAuth.decode(t, &linkAuthBody)
		linkU, err := url.Parse(linkAuthBody.AuthorizeURL)
		require.NoError(t, err)
		dc.SetUser(code, discord.User{ID: "dc-flow-src"})
		reqBody, err := json.Marshal(map[string]string{"code": code, "state": linkU.Query().Get("state")})
		require.NoError(t, err)
		return s.sendWithCookies(t, http.MethodPost, "/me/identities/discord", randomIP(), []*http.Cookie{
			{Name: httpx.SessionCookieName, Value: tok},
			findCookie(linkAuthCookies, "oneshort_discord_oauth"),
		}, string(reqBody))
	}
	conflictResp, conflictCookies := link(targetTok, "link-flow-code-1")
	require.Equal(t, http.StatusConflict, conflictResp.status, string(conflictResp.body))
	require.Equal(t, "application/problem+json", conflictResp.header.Get("Content-Type"))
	require.Equal(t, "IDENTITY_DISCORD_TAKEN", problem(t, conflictResp).Code)
	require.NotNil(t, findCookie(conflictCookies, "oneshort_discord_oauth"))
	require.Less(t, findCookie(conflictCookies, "oneshort_discord_oauth").MaxAge, 0)

	var meBody struct {
		LoginMethods struct {
			PIN     bool `json:"pin"`
			Discord bool `json:"discord"`
		} `json:"login_methods"`
	}
	targetMe, _ := s.send(t, http.MethodGet, "/me", randomIP(), targetTok, "")
	require.Equal(t, http.StatusOK, targetMe.status)
	targetMe.decode(t, &meBody)
	require.True(t, meBody.LoginMethods.PIN)
	require.False(t, meBody.LoginMethods.Discord)
	srcMe, _ := s.send(t, http.MethodGet, "/me", randomIP(), srcTok, "")
	require.Equal(t, http.StatusOK, srcMe.status)
	srcMe.decode(t, &meBody)
	require.True(t, meBody.LoginMethods.Discord)

	// 合併端點已不存在。
	gone, _ := s.send(t, http.MethodPost, "/me/account-merges", randomIP(), targetTok, `{"merge_token":"any"}`)
	require.Equal(t, http.StatusNotFound, gone.status, string(gone.body))

	// 原帳號解除綁定後，目標帳號可以綁定同一個 Discord。
	unlinkSrc, _ := s.send(t, http.MethodDelete, "/me/identities/discord", randomIP(), srcTok, "")
	require.Equal(t, http.StatusNoContent, unlinkSrc.status)
	relinked, _ := link(targetTok, "link-flow-code-2")
	require.Equal(t, http.StatusOK, relinked.status, string(relinked.body))
	var linkBody struct {
		LoginMethods struct {
			PIN     bool `json:"pin"`
			Discord bool `json:"discord"`
		} `json:"login_methods"`
	}
	relinked.decode(t, &linkBody)
	require.True(t, linkBody.LoginMethods.PIN)
	require.True(t, linkBody.LoginMethods.Discord)

	// 以該 Discord 登入會切到目標帳號，且不搬動任何角色。
	dcAuth, dcAuthCookies := s.sendWithCookies(t, http.MethodGet, "/auth/discord/authorize?intent=login", randomIP(), nil, "")
	require.Equal(t, http.StatusOK, dcAuth.status)
	var dcAuthBody struct {
		AuthorizeURL string `json:"authorize_url"`
	}
	dcAuth.decode(t, &dcAuthBody)
	dcU, err := url.Parse(dcAuthBody.AuthorizeURL)
	require.NoError(t, err)
	dc.SetUser("login-flow-cb", discord.User{ID: "dc-flow-src"})
	dcCB, dcCBCookies := s.sendWithCookies(t, http.MethodGet,
		"/auth/discord/callback?code=login-flow-cb&state="+url.QueryEscape(dcU.Query().Get("state")),
		randomIP(), []*http.Cookie{findCookie(dcAuthCookies, "oneshort_discord_oauth")}, "")
	require.Equal(t, http.StatusOK, dcCB.status, string(dcCB.body))
	dcTok := findCookie(dcCBCookies, httpx.SessionCookieName).Value
	charsResp, _ := s.send(t, http.MethodGet, "/me/characters", randomIP(), dcTok, "")
	require.Equal(t, http.StatusOK, charsResp.status)
	var charsBody struct {
		Items []any `json:"items"`
	}
	charsResp.decode(t, &charsBody)
	require.Len(t, charsBody.Items, 1)

	// 目標帳號解除 Discord 綁定
	unlinkResp, _ := s.send(t, http.MethodDelete, "/me/identities/discord", randomIP(), targetTok, "")
	require.Equal(t, http.StatusNoContent, unlinkResp.status)

	afterUnlinkMe, _ := s.send(t, http.MethodGet, "/me", randomIP(), targetTok, "")
	require.Equal(t, http.StatusOK, afterUnlinkMe.status)
	afterUnlinkMe.decode(t, &meBody)
	require.True(t, meBody.LoginMethods.PIN)
	require.False(t, meBody.LoginMethods.Discord)
}

func newIdentityServerForEnv(t *testing.T, env config.Env) identityServer {
	t.Helper()
	p := testPlatform(t, env, discord.NewFake(frontend+"/auth/discord/callback"), testkit.NewRedis(t))
	c := buildTestContainer(t, p)
	h, _, err := c.HTTPHandler()
	require.NoError(t, err)
	return startIdentityServer(t, c, h)
}

func TestDevSessionsAPI_OnlyMountedInLocal(t *testing.T) {
	for _, env := range []config.Env{config.EnvDemo, config.EnvProduction} {
		t.Run(string(env), func(t *testing.T) {
			s := newIdentityServerForEnv(t, env)

			r, cookies := s.send(t, http.MethodPost, "/dev/sessions", randomIP(), "", `{"code":"DEV1"}`)
			require.Equal(t, http.StatusNotFound, r.status)
			require.Equal(t, apperr.CodeRequestNotFound, problem(t, r).Code)
			require.Empty(t, cookies)
		})
	}
}

func TestDevSessionsAPI_LocalEndToEndAndOriginCheck(t *testing.T) {
	s := newIdentityServerForEnv(t, config.EnvLocal)

	// 未帶 Origin 與跨站 Origin 皆由 CORS 防護擋下。
	for name, header := range map[string]http.Header{
		"no origin":      {"Content-Type": []string{"application/json"}},
		"foreign origin": {"Content-Type": []string{"application/json"}, "Origin": []string{"https://evil.example"}},
	} {
		t.Run(name, func(t *testing.T) {
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, s.srv.URL+"/api/v3/dev/sessions", strings.NewReader(`{"code":"DEV1"}`))
			require.NoError(t, err)
			req.Header = header
			resp, err := s.srv.Client().Do(req)
			require.NoError(t, err)
			defer func() { _ = resp.Body.Close() }()
			require.Equal(t, http.StatusForbidden, resp.StatusCode)
		})
	}

	// 建立管理員測試帳號與 session cookie，並可透過 GET /me 驗證狀態。
	r, cookies := s.send(t, http.MethodPost, "/dev/sessions", randomIP(), "",
		`{"code":"DEVHTTP","name":"本機測試員","job_class_id":112,"level":180,"is_admin":true}`)
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	require.Equal(t, "changed", r.header.Get("X-Oneshort-Session"))
	sessCookie := findCookie(cookies, httpx.SessionCookieName)
	require.NotNil(t, sessCookie)
	require.True(t, sessCookie.HttpOnly)
	require.Equal(t, http.SameSiteLaxMode, sessCookie.SameSite)

	var devBody struct {
		Account struct {
			ID      uuid.UUID `json:"id"`
			Kind    string    `json:"kind"`
			IsAdmin bool      `json:"is_admin"`
		} `json:"account"`
		Character struct {
			ID         uuid.UUID `json:"id"`
			Code       string    `json:"code"`
			Name       string    `json:"name"`
			JobClassID int16     `json:"job_class_id"`
			Level      int16     `json:"level"`
		} `json:"character"`
	}
	r.decode(t, &devBody)
	require.Equal(t, "MEMBER", devBody.Account.Kind)
	require.True(t, devBody.Account.IsAdmin)
	require.Equal(t, "DEVHTTP", devBody.Character.Code)
	require.Equal(t, "本機測試員", devBody.Character.Name)

	meResp, _ := s.send(t, http.MethodGet, "/me", randomIP(), sessCookie.Value, "")
	require.Equal(t, http.StatusOK, meResp.status)
	var meBody struct {
		Account struct {
			ID      uuid.UUID `json:"id"`
			IsAdmin bool      `json:"is_admin"`
		} `json:"account"`
		Character struct {
			Code string `json:"code"`
		} `json:"character"`
	}
	meResp.decode(t, &meBody)
	require.Equal(t, devBody.Account.ID, meBody.Account.ID)
	require.True(t, meBody.Account.IsAdmin)
	require.Equal(t, "DEVHTTP", meBody.Character.Code)

	// 驗證格式與代碼檢核失敗時回傳對應 400 錯誤碼。
	missingCode, _ := s.send(t, http.MethodPost, "/dev/sessions", randomIP(), "", `{}`)
	require.Equal(t, http.StatusBadRequest, missingCode.status)
	require.Equal(t, apperr.CodeRequestValidationFailed, problem(t, missingCode).Code)

	badCode, _ := s.send(t, http.MethodPost, "/dev/sessions", randomIP(), "", `{"code":"BAD-1"}`)
	require.Equal(t, http.StatusBadRequest, badCode.status)
	require.Equal(t, identity.ErrCodeInvalid.Code, problem(t, badCode).Code)

	// 帶既有 session cookie 切換到另一個帳號：原 cookie 失效、新 cookie 生效。
	switchResp, switchCookies := s.send(t, http.MethodPost, "/dev/sessions", randomIP(), sessCookie.Value, `{"code":"DEVHTTP2"}`)
	require.Equal(t, http.StatusOK, switchResp.status, string(switchResp.body))
	newCookie := findCookie(switchCookies, httpx.SessionCookieName)
	require.NotNil(t, newCookie)

	oldMe, _ := s.send(t, http.MethodGet, "/me", randomIP(), sessCookie.Value, "")
	require.Equal(t, http.StatusUnauthorized, oldMe.status)

	newMe, _ := s.send(t, http.MethodGet, "/me", randomIP(), newCookie.Value, "")
	require.Equal(t, http.StatusOK, newMe.status)
	newMe.decode(t, &meBody)
	require.Equal(t, "DEVHTTP2", meBody.Character.Code)
	require.False(t, meBody.Account.IsAdmin)
}

func TestSeedCLI_AllowsLocalAndDemoAndRejectsProduction(t *testing.T) {
	for _, envName := range []string{"local", "demo"} {
		t.Run(envName, func(t *testing.T) {
			pool := testkit.NewDB(t)
			t.Setenv("APP_ENV", envName)
			t.Setenv("DB_URL", pool.Config().ConnString())
			t.Setenv("PIN_PEPPER", "cli-seed-pepper")
			t.Setenv("REDIS_URL", "")
			t.Setenv("DISCORD_CLIENT_ID", "")
			t.Setenv("DISCORD_CLIENT_SECRET", "")
			t.Setenv("METRICS_BEARER_TOKEN", "")

			var catOut, catErr bytes.Buffer
			require.Equal(t, 0, app.Main([]string{"seed-catalog"}, &catOut, &catErr), catErr.String())

			var out1, err1 bytes.Buffer
			require.Equal(t, 0, app.Main([]string{"seed"}, &out1, &err1), err1.String())
			require.Contains(t, out1.String(), "seed: created accounts=3 characters=4")

			var out2, err2 bytes.Buffer
			require.Equal(t, 0, app.Main([]string{"seed"}, &out2, &err2), err2.String())
			require.Contains(t, out2.String(), "seed: created accounts=0 characters=0")
		})
	}

	t.Run("production rejected", func(t *testing.T) {
		pool := testkit.NewDB(t)
		t.Setenv("APP_ENV", "production")
		t.Setenv("DB_URL", pool.Config().ConnString())
		t.Setenv("PIN_PEPPER", "cli-seed-pepper")

		var out, errBuf bytes.Buffer
		require.Equal(t, 1, app.Main([]string{"seed"}, &out, &errBuf))

		requireSeedAccounts(t, pool, 0)
	})
}
