//go:build integration

// 用途：identity API 的 HTTP 測試（需要真的 PostgreSQL 與 Redis）。用完整組裝根啟動伺服器，
// 驗證建立訪客的狀態碼、session cookie 屬性、X-Oneshort-Session 標頭、回應 JSON 與錯誤碼。

package app_test

import (
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	catalogdata "github.com/tian841224/oneshort-backend/db/catalog"
	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
)

// randomIP 回傳每次不同的 IPv6 文件用位址（前 64 位元不同），讓 guest_create 的 IP 限流不會互相影響；
// 測試共用同一個 Redis，固定位址會被上一次執行留下的計數擋下。
func randomIP() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return fmt.Sprintf("2001:db8:%x:%x:%x::1", b[0:2], b[2:4], b[4:6])
}

// postGuest 啟動伺服器（含參照資料），回傳以指定來源 IP 送出 POST /guest-sessions 的函式。
func postGuest(t *testing.T) func(ip, body string) (result, []*http.Cookie) {
	t.Helper()
	c := newContainer(t)
	seed, err := catalogdata.Load()
	require.NoError(t, err)
	_, err = c.Catalog.SeedCatalog(context.Background(), seed)
	require.NoError(t, err)
	h, _, err := c.HTTPHandler()
	require.NoError(t, err)
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return func(ip, body string) (result, []*http.Cookie) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/api/v3/guest-sessions", strings.NewReader(body))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", frontend)
		req.Header.Set("X-Forwarded-For", ip) // 測試環境 TrustedProxyHops=1，限流以這個位址為 key
		resp, err := srv.Client().Do(req)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		var b strings.Builder
		_, err = io.Copy(&b, resp.Body)
		require.NoError(t, err)
		return result{req: req, status: resp.StatusCode, header: resp.Header, body: []byte(b.String())}, resp.Cookies()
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
	require.Equal(t, 0.0, body["character"]["job_class_id"], "初心者（0）是合法職業")
	require.Equal(t, 1.0, body["character"]["level"])
	require.NotContains(t, string(r.body), ck.Value, "token 只能放在 cookie")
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
