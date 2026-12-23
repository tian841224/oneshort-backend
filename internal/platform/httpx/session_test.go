// 用途：Mount 內 session 解析的單元測試：解析出的登入者放進 context、延展時以同一個 token 重設 cookie、
// 延展失敗不影響請求、解析失敗回 500、暫時無法驗證時的降級、不存在的路徑與方法不解析 session，
// 以及清除 cookie 的屬性、移除同一回應中先前寫入的 session cookie、Max-Age 無條件進位到整秒。

package httpx_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/platform/ratelimit"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

// fakeResolver 是 principal.Resolver 的手寫 fake：只認得 token "valid"，並記錄 Resolve 被呼叫的次數。
type fakeResolver struct {
	p          principal.Principal
	resolveErr error
	ext        principal.Extension
	touchErr   error
	resolved   int
	touched    []uuid.UUID
}

func (f *fakeResolver) Resolve(_ context.Context, token string) (principal.Principal, error) {
	f.resolved++
	if f.resolveErr != nil {
		return principal.Principal{}, f.resolveErr
	}
	if token != "valid" {
		return principal.Principal{}, nil
	}
	return f.p, nil
}

func (f *fakeResolver) Touch(_ context.Context, id uuid.UUID) (principal.Extension, error) {
	f.touched = append(f.touched, id)
	return f.ext, f.touchErr
}

// sessionServer 用 Mount 掛上 GET /api/v3/things（public），回傳 context 中登入者的帳號種類。
func sessionServer(t *testing.T, r *fakeResolver) http.Handler {
	t.Helper()
	ew := httpx.ErrorWriter{Logger: quiet}
	opts := mountOpts(ew)
	opts.Resolver = r
	e := httpx.NewEngine(ew)
	require.NoError(t, httpx.Mount(e.Group("/api/v3"), opts, []httpx.Route{{
		Method: http.MethodGet, Path: "/things", Access: httpx.AccessPublic,
		Handler: func(c *gin.Context) error {
			c.String(http.StatusOK, string(principal.From(c.Request.Context()).Kind))
			return nil
		},
	}}))
	return e
}

func sessionRequestTo(t *testing.T, r *fakeResolver, method, path, token string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, path, nil)
	if token != "" {
		req.AddCookie(&http.Cookie{Name: httpx.SessionCookieName, Value: token})
	}
	rec := httptest.NewRecorder()
	sessionServer(t, r).ServeHTTP(rec, req)
	return rec
}

func sessionRequest(t *testing.T, r *fakeResolver, token string) *httptest.ResponseRecorder {
	t.Helper()
	return sessionRequestTo(t, r, http.MethodGet, "/api/v3/things", token)
}

var guest = principal.Principal{AccountID: uuid.New(), Kind: principal.KindGuest, SessionID: uuid.New()}

func TestSession_ResolvesPrincipalWithoutRefreshingCookie(t *testing.T) {
	r := &fakeResolver{p: guest}

	rec := sessionRequest(t, r, "valid")

	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "GUEST", rec.Body.String())
	require.Equal(t, 1, r.resolved)
	require.Equal(t, []uuid.UUID{guest.SessionID}, r.touched)
	require.Empty(t, rec.Result().Cookies(), "沒有延展時不寫 cookie")
}

func TestSession_RefreshesCookieWhenExtended(t *testing.T) {
	r := &fakeResolver{p: guest, ext: principal.Extension{Extended: true, CookieMaxAge: 48 * time.Hour}}

	rec := sessionRequest(t, r, "valid")

	require.Equal(t, http.StatusOK, rec.Code)
	cookies := rec.Result().Cookies()
	require.Len(t, cookies, 1)
	require.Equal(t, "valid", cookies[0].Value, "沿用同一個 token")
	require.Equal(t, 48*60*60, cookies[0].MaxAge)
	require.True(t, cookies[0].HttpOnly)
	require.True(t, cookies[0].Secure)
	require.Equal(t, http.SameSiteLaxMode, cookies[0].SameSite)
	require.Equal(t, "/", cookies[0].Path)
	require.Empty(t, rec.Header().Get("X-Oneshort-Session"))
}

func TestSession_TouchFailureDoesNotFailRequest(t *testing.T) {
	r := &fakeResolver{p: guest, touchErr: errors.New("db down")}

	rec := sessionRequest(t, r, "valid")

	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "GUEST", rec.Body.String())
	require.Empty(t, rec.Result().Cookies())
}

func TestSession_AnonymousWithoutCookieOrUnknownToken(t *testing.T) {
	for name, token := range map[string]string{"no cookie": "", "unknown": "stale"} {
		t.Run(name, func(t *testing.T) {
			r := &fakeResolver{p: guest}

			rec := sessionRequest(t, r, token)

			require.Equal(t, http.StatusOK, rec.Code)
			require.Empty(t, rec.Body.String())
			require.Empty(t, r.touched, "匿名請求不延展")
		})
	}
}

func TestSession_SkipsUnknownPathAndMethod(t *testing.T) {
	for name, tc := range map[string]struct {
		method, path string
		want         int
	}{
		"unknown path":       {http.MethodGet, "/api/v3/nope", http.StatusNotFound},
		"unsupported method": {http.MethodPut, "/api/v3/things", http.StatusMethodNotAllowed},
	} {
		t.Run(name, func(t *testing.T) {
			r := &fakeResolver{p: guest}

			rec := sessionRequestTo(t, r, tc.method, tc.path, "valid")

			require.Equal(t, tc.want, rec.Code)
			require.Zero(t, r.resolved, "沒有比對到路由就不解析 session")
			require.Empty(t, r.touched)
		})
	}
}

func TestSession_ResolveErrorIsInternal(t *testing.T) {
	r := &fakeResolver{resolveErr: errors.New("db down")}

	rec := sessionRequest(t, r, "valid")

	require.Equal(t, http.StatusInternalServerError, rec.Code)
	require.Equal(t, apperr.CodeSystemInternalError, decodeProblem(t, rec).Code)
}

// 暫時無法驗證 session 時，只有結果不綁定呼叫者的公開讀取能以匿名身分繼續。
func TestSession_UnverifiableSession(t *testing.T) {
	ok := func(c *gin.Context) error {
		c.String(http.StatusOK, "kind=%s", principal.From(c.Request.Context()).Kind)
		return nil
	}
	for name, tc := range map[string]struct {
		route httpx.Route
		want  int
	}{
		"公開讀取":            {httpx.Route{Method: http.MethodGet, Access: httpx.AccessPublic}, http.StatusOK},
		"公開寫入":            {httpx.Route{Method: http.MethodPost, Access: httpx.AccessPublic}, http.StatusServiceUnavailable},
		"會換發 session 的讀取": {httpx.Route{Method: http.MethodGet, Access: httpx.AccessPublic, SessionChanged: true}, http.StatusServiceUnavailable},
		"結果綁定呼叫者的讀取":      {httpx.Route{Method: http.MethodGet, Access: httpx.AccessPublic, RequireVerifiedSession: true}, http.StatusServiceUnavailable},
		"需要登入的讀取":         {httpx.Route{Method: http.MethodGet, Access: httpx.AccessSession}, http.StatusServiceUnavailable},
	} {
		t.Run(name, func(t *testing.T) {
			ew := httpx.ErrorWriter{Logger: quiet}
			opts := mountOpts(ew)
			opts.Resolver = &fakeResolver{resolveErr: apperr.ErrSessionVerifying.WithCause(errors.New("redis down"))}
			tc.route.Path, tc.route.Handler = "/things", ok
			e := httpx.NewEngine(ew)
			require.NoError(t, httpx.Mount(e.Group("/api/v3"), opts, []httpx.Route{tc.route}))
			req := httptest.NewRequestWithContext(t.Context(), tc.route.Method, "/api/v3/things", nil)
			req.AddCookie(&http.Cookie{Name: httpx.SessionCookieName, Value: "valid"})
			rec := httptest.NewRecorder()

			e.ServeHTTP(rec, req)

			require.Equal(t, tc.want, rec.Code, rec.Body.String())
			require.Empty(t, rec.Result().Cookies(), "恢復後仍要是登入狀態，不能清除 cookie")
			if tc.want == http.StatusOK {
				require.Equal(t, "kind=", rec.Body.String())
				return
			}
			require.Equal(t, "SYSTEM_SESSION_VERIFYING", decodeProblem(t, rec).Code)
			require.Equal(t, "1", rec.Header().Get("Retry-After"))
		})
	}
}

func TestClearSessionCookie_ExpiresCookieImmediately(t *testing.T) {
	h := withRoute(func(c *gin.Context) { c.Next() }, func(c *gin.Context) {
		httpx.SetSessionCookie(c, "old-token", time.Hour) // 例如中介層延展時重設的 cookie
		http.SetCookie(c.Writer, &http.Cookie{Name: "other", Value: "kept"})
		httpx.ClearSessionCookie(c)
		c.Status(http.StatusNoContent)
	})
	rec := httptest.NewRecorder()

	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v3/things", nil))

	cookies := rec.Result().Cookies()
	require.Len(t, cookies, 2, "先前的 session cookie 被移除，其他 cookie 保留")
	require.Equal(t, "other", cookies[0].Name)
	ck := cookies[1]
	require.Equal(t, httpx.SessionCookieName, ck.Name)
	require.Empty(t, ck.Value)
	require.Less(t, ck.MaxAge, 0)
	require.True(t, ck.HttpOnly)
	require.True(t, ck.Secure)
	require.Equal(t, "/", ck.Path)
}

func TestSetSessionCookie_ReplacesPriorSessionCookie(t *testing.T) {
	h := withRoute(func(c *gin.Context) { c.Next() }, func(c *gin.Context) {
		httpx.SetSessionCookie(c, "old-token", time.Hour)
		http.SetCookie(c.Writer, &http.Cookie{Name: "other", Value: "kept"})
		httpx.SetSessionCookie(c, "new-token", 2*time.Hour)
		c.Status(http.StatusOK)
	})
	rec := httptest.NewRecorder()

	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v3/things", nil))

	cookies := rec.Result().Cookies()
	require.Len(t, cookies, 2, "只保留新的 session cookie 與其他 cookie")
	require.Equal(t, "other", cookies[0].Name)
	require.Equal(t, httpx.SessionCookieName, cookies[1].Name)
	require.Equal(t, "new-token", cookies[1].Value)
	require.Equal(t, 2*60*60, cookies[1].MaxAge)
}

func TestSetSessionCookie_RoundsMaxAgeUpToWholeSeconds(t *testing.T) {
	cases := []struct {
		maxAge time.Duration
		want   int
	}{
		{500 * time.Millisecond, 1},
		{time.Millisecond, 1},
		{0, 1},
		{time.Second, 1},
		{1500 * time.Millisecond, 2},
		{2 * time.Hour, 2 * 60 * 60},
	}
	for _, tc := range cases {
		h := withRoute(func(c *gin.Context) { c.Next() }, func(c *gin.Context) {
			httpx.SetSessionCookie(c, "token", tc.maxAge)
			c.Status(http.StatusOK)
		})
		rec := httptest.NewRecorder()

		h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v3/things", nil))

		cookies := rec.Result().Cookies()
		require.Len(t, cookies, 1, tc.maxAge.String())
		require.Equal(t, tc.want, cookies[0].MaxAge, "剩餘 %s 時 Max-Age 應無條件進位，不得變成瀏覽器 session cookie", tc.maxAge)
	}
}

func TestSession_InvalidCookieFloodThrottledBeforeResolve(t *testing.T) {
	clk := testkit.NewClock()
	r := &fakeResolver{p: principal.Principal{}}
	ew := httpx.ErrorWriter{Logger: quiet}
	e := httpx.NewEngine(ew)
	e.Use(httpx.RequestID())
	require.NoError(t, httpx.Mount(e.Group("/api/v3"), httpx.MountOptions{
		Errors:   ew,
		Resolver: r,
		Limiter:  &recordingLimiter{},
		Clock:    clk,
	}, []httpx.Route{{
		Method:  http.MethodGet,
		Path:    "/me",
		Access:  httpx.AccessSession,
		Handler: func(c *gin.Context) error { c.Status(http.StatusOK); return nil },
	}}))

	// 每次送不同的無效 token；同一個無效 token 重複出現只計一次，不會耗盡額度。
	sent := 0
	sendBad := func(remoteAddr string) *httptest.ResponseRecorder {
		sent++
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v3/me", nil)
		req.RemoteAddr = remoteAddr
		req.AddCookie(&http.Cookie{Name: httpx.SessionCookieName, Value: "invalid-token-" + strconv.Itoa(sent)})
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, req)
		return rec
	}

	// 前 20 次查到無效 session 後回 401
	for range 20 {
		rec := sendBad("198.51.100.10:1234")
		require.Equal(t, http.StatusUnauthorized, rec.Code)
	}
	require.Equal(t, 20, r.resolved)

	// 第 21 次起必須在呼叫 Resolve 之前就被 429 擋下，不再打資料庫
	rec := sendBad("198.51.100.10:1234")
	require.Equal(t, http.StatusTooManyRequests, rec.Code)
	require.Equal(t, apperr.CodeRequestRateLimited, decodeProblem(t, rec).Code)
	require.NotEmpty(t, rec.Header().Get("Retry-After"))
	require.Equal(t, 20, r.resolved, "超過無效 cookie 上限後不得再呼叫 Resolve")

	// 其他來源 IP 不受影響
	other := sendBad("198.51.100.11:1234")
	require.Equal(t, http.StatusUnauthorized, other.Code)
	require.Equal(t, 21, r.resolved)

	// 經過 1 分鐘視窗重置後恢復
	clk.Advance(time.Minute)
	recovered := sendBad("198.51.100.10:1234")
	require.Equal(t, http.StatusUnauthorized, recovered.Code)
	require.Equal(t, 22, r.resolved)
}

func TestMount_PublicByIPRateLimitRunsBeforeSessionResolve(t *testing.T) {
	r := &fakeResolver{p: guest}
	l := &recordingLimiter{deny: true, wait: 10 * time.Second}
	ew := httpx.ErrorWriter{Logger: quiet}
	e := httpx.NewEngine(ew)
	e.Use(httpx.RequestID())
	require.NoError(t, httpx.Mount(e.Group("/api/v3"), httpx.MountOptions{
		Errors:   ew,
		Resolver: r,
		Limiter:  l,
	}, []httpx.Route{{
		Method:    http.MethodPost,
		Path:      "/login",
		Access:    httpx.AccessPublic,
		RateLimit: ratelimit.Login,
		Handler:   func(c *gin.Context) error { c.Status(http.StatusNoContent); return nil },
	}}))

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v3/login", nil)
	req.AddCookie(&http.Cookie{Name: httpx.SessionCookieName, Value: "some-token"})
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)

	require.Equal(t, http.StatusTooManyRequests, rec.Code)
	require.Zero(t, r.resolved, "被 IP 限流擋下時不應解析 session")
}
