// 用途：HTTP 限流中介層的單元測試：預設類別、超過時回 429 與 Retry-After、
// 有 session 以帳號計算、依 IP 的類別不論有沒有 session 都以 IP 計算，以及不合法設定在啟動時失敗。

package httpx_test

import (
	"context"
	"net/http"
	"net/http/httptest"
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

// recordingLimiter 記下每次呼叫的類別與對象，並依 deny 決定是否擋下。
type recordingLimiter struct {
	calls []string
	deny  bool
	wait  time.Duration
}

func (l *recordingLimiter) Allow(_ context.Context, class ratelimit.Class, subject string) (ratelimit.Decision, error) {
	l.calls = append(l.calls, string(class)+" "+subject)
	if l.deny {
		return ratelimit.Decision{Allowed: false, RetryAfter: l.wait}, nil
	}
	return ratelimit.Decision{Allowed: true}, nil
}

// limitedServer 掛上三個路由（GET 預設、POST 預設、宣告 login 類別），以 p 當作呼叫者。
func limitedServer(t *testing.T, l httpx.RateLimiter, p principal.Principal, hops int) http.Handler {
	t.Helper()
	ew := httpx.ErrorWriter{Logger: quiet}
	e := httpx.NewEngine(ew)
	e.Use(httpx.RequestID(), func(c *gin.Context) {
		c.Request = c.Request.WithContext(principal.With(c.Request.Context(), p))
	})
	ok := func(c *gin.Context) error { c.Status(http.StatusNoContent); return nil }
	require.NoError(t, httpx.Mount(e.Group("/api/v3"), httpx.MountOptions{Errors: ew, Resolver: &fakeResolver{}, Limiter: l, TrustedProxyHops: hops}, []httpx.Route{
		{Method: http.MethodGet, Path: "/things", Access: httpx.AccessPublic, Handler: ok},
		{Method: http.MethodPost, Path: "/things", Access: httpx.AccessPublic, Handler: ok},
		{Method: http.MethodPost, Path: "/login", Access: httpx.AccessPublic, RateLimit: ratelimit.Login, Handler: ok},
		{Method: http.MethodGet, Path: "/members", Access: httpx.AccessMember, Handler: ok},
	}))
	return e
}

func send(t *testing.T, h http.Handler, method, path, xff string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, path, nil)
	req.RemoteAddr = "10.0.0.1:5555"
	if xff != "" {
		req.Header.Set("X-Forwarded-For", xff)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestRateLimit_DefaultClassesAndAnonymousKeyIsClientIP(t *testing.T) {
	l := &recordingLimiter{}
	h := limitedServer(t, l, principal.Principal{}, 1)

	send(t, h, http.MethodGet, "/api/v3/things", "198.51.100.7")
	send(t, h, http.MethodPost, "/api/v3/things", "spoofed, 2001:db8:1:2:3::9")

	require.Equal(t, []string{"query ip:198.51.100.7", "write ip:2001:db8:1:2::/64"}, l.calls)
}

func TestRateLimit_SessionUsesAccountExceptIPClasses(t *testing.T) {
	l := &recordingLimiter{}
	acct := uuid.Must(uuid.NewV7())
	h := limitedServer(t, l, principal.Principal{AccountID: acct, Kind: principal.KindGuest}, 0)

	send(t, h, http.MethodPost, "/api/v3/things", "")
	send(t, h, http.MethodPost, "/api/v3/login", "")

	require.Equal(t, []string{"write a:" + acct.String(), "login ip:10.0.0.1"}, l.calls)
}

func TestRateLimit_RunsAfterAccessCheck(t *testing.T) {
	l := &recordingLimiter{}
	h := limitedServer(t, l, principal.Principal{}, 0)

	rec := send(t, h, http.MethodGet, "/api/v3/members", "")

	require.Equal(t, http.StatusUnauthorized, rec.Code)
	require.Empty(t, l.calls)
}

func TestRateLimit_RejectsWith429AndRetryAfter(t *testing.T) {
	for wait, want := range map[time.Duration]string{
		600 * time.Millisecond: "1",
		10 * time.Second:       "10",
		150*time.Second + 1:    "151",
	} {
		l := &recordingLimiter{deny: true, wait: wait}
		rec := send(t, limitedServer(t, l, principal.Principal{}, 0), http.MethodPost, "/api/v3/things", "")

		require.Equal(t, http.StatusTooManyRequests, rec.Code)
		require.Equal(t, want, rec.Header().Get("Retry-After"))
		require.Equal(t, apperr.CodeRequestRateLimited, decodeProblem(t, rec).Code)
	}
}

func TestRateLimit_EnforcedEndToEnd(t *testing.T) {
	l := ratelimit.New(nil, testkit.NewClock(), quiet, ratelimit.Hooks{})
	h := limitedServer(t, l, principal.Principal{}, 0)

	codes := map[int]int{}
	for range 7 {
		codes[send(t, h, http.MethodPost, "/api/v3/login", "").Code]++
	}

	require.Equal(t, map[int]int{http.StatusNoContent: 5, http.StatusTooManyRequests: 2}, codes)
}

func TestMount_RejectsUnknownRateLimitClassAndMissingDependencies(t *testing.T) {
	route := []httpx.Route{{
		Method: http.MethodGet, Path: "/x", Access: httpx.AccessPublic, RateLimit: "nope",
		Handler: func(*gin.Context) error { return nil },
	}}

	err := httpx.Mount(httpx.NewEngine(httpx.ErrorWriter{}), mountOpts(httpx.ErrorWriter{}), route)
	require.ErrorContains(t, err, "unknown rate limit class")

	route[0].RateLimit = ""
	err = httpx.Mount(httpx.NewEngine(httpx.ErrorWriter{}), httpx.MountOptions{Resolver: &fakeResolver{}}, route)
	require.ErrorContains(t, err, "rate limiter")

	opts := mountOpts(httpx.ErrorWriter{})
	opts.Resolver = nil
	err = httpx.Mount(httpx.NewEngine(httpx.ErrorWriter{}), opts, route)
	require.ErrorContains(t, err, "session resolver", "沒有解析器時不能靜默把所有請求當成匿名")
}
