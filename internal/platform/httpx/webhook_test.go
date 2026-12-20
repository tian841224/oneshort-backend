// 用途：驗證 webhook 的來源限制、驗證順序、IP 限流與外部 JSON 解析。

package httpx_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/platform/ratelimit"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func TestWebhook_OriginOnlyOptionalForMountedPost(t *testing.T) {
	const origin = "https://app.example"
	ew := httpx.ErrorWriter{Logger: quiet}
	e := httpx.NewEngine(ew)
	e.Use(httpx.RequestID())
	ok := func(c *gin.Context) error {
		c.String(http.StatusOK, httpx.RouteFrom(c.Request.Context()))
		return nil
	}
	routes := []httpx.Route{
		{
			Method: http.MethodPost, Path: "/inbox/:source", Access: httpx.AccessPublic, Handler: ok,
			VerifyWebhook: func(*gin.Context) error { return nil },
		},
		{Method: http.MethodPut, Path: "/inbox/:source", Access: httpx.AccessPublic, Handler: ok},
		{Method: http.MethodPost, Path: "/inbox/settings", Access: httpx.AccessPublic, Handler: ok},
	}
	require.NoError(t, httpx.MountWithCORS(e, "/service", mountOpts(ew), routes, []string{origin}))
	e.POST("/other/inbox/:source", func(c *gin.Context) { c.Status(http.StatusOK) })

	for _, tc := range []struct {
		name, method, path string
		origins            []string
		status             int
	}{
		{"missing", "POST", "/service/inbox/a?x=1", nil, 200},
		{"allowed", "POST", "/service/inbox/b", []string{origin}, 200},
		{"empty", "POST", "/service/inbox/a", []string{""}, 403},
		{"foreign", "POST", "/service/inbox/a", []string{"https://other.example"}, 403},
		{"repeated", "POST", "/service/inbox/a", []string{origin, origin}, 403},
		{"mixed", "POST", "/service/inbox/a", []string{origin, "https://other.example"}, 403},
		{"otherMethod", "PUT", "/service/inbox/a", nil, 403},
		{"otherGroup", "POST", "/other/inbox/a", nil, 403},
		{"staticRoute", "POST", "/service/inbox/settings", nil, 403},
		{"unmatched", "POST", "/service/inbox/a/extra", nil, 403},
		{"preflight", "OPTIONS", "/service/inbox/a", []string{origin}, 204},
		{"preflightMissing", "OPTIONS", "/service/inbox/a", nil, 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequestWithContext(t.Context(), tc.method, tc.path, nil)
			for _, v := range tc.origins {
				req.Header.Add("Origin", v)
			}
			if tc.method == http.MethodOptions {
				req.Header.Set("Access-Control-Request-Method", http.MethodPost)
			}
			rec := httptest.NewRecorder()
			e.ServeHTTP(rec, req)
			require.Equal(t, tc.status, rec.Code)
			if tc.path != "/other/inbox/a" {
				require.Equal(t, []string{"Origin"}, rec.Header().Values("Vary"))
			}
			if tc.status == http.StatusForbidden {
				require.Equal(t, apperr.CodeAccessOriginRejected, decodeProblem(t, rec).Code)
			}
			if tc.status == http.StatusOK {
				require.Equal(t, "POST /service/inbox/:source", rec.Body.String())
			}
			if tc.status != http.StatusForbidden && len(tc.origins) == 1 {
				require.Equal(t, origin, rec.Header().Get("Access-Control-Allow-Origin"))
				require.Equal(t, "true", rec.Header().Get("Access-Control-Allow-Credentials"))
			} else {
				require.Empty(t, rec.Header().Get("Access-Control-Allow-Origin"))
			}
		})
	}
}

func TestWebhook_VerifiesBeforeIPLimitAndIgnoresSession(t *testing.T) {
	clk := testkit.NewClock()
	resolver := &fakeResolver{p: guest, ext: principal.Extension{Extended: true, CookieMaxAge: time.Hour}}
	store := newMemStore()
	ew := httpx.ErrorWriter{Logger: quiet}
	e := httpx.NewEngine(ew)
	e.Use(httpx.BodyLimit(32, ew))
	opts := httpx.MountOptions{
		Errors: ew, Resolver: resolver, Clock: clk, TrustedProxyHops: 1, Idempotency: store,
		Limiter: ratelimit.New(nil, clk, quiet, ratelimit.Hooks{}),
	}
	require.NoError(t, httpx.MountWithCORS(e, "/api", opts, []httpx.Route{{
		Method: http.MethodPost, Path: "/updates", Access: httpx.AccessPublic,
		VerifyWebhook: func(c *gin.Context) error {
			if c.GetHeader("X-Verified") != "yes" {
				return apperr.ErrForbidden
			}
			return nil
		},
		Handler: func(c *gin.Context) error {
			require.True(t, principal.From(c.Request.Context()).IsAnonymous())
			c.Status(http.StatusNoContent)
			return nil
		},
	}}, nil))

	sendUpdate := func(ip, verified, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/updates", strings.NewReader(body))
		req.Header.Set("X-Forwarded-For", ip)
		req.Header.Set("X-Verified", verified)
		req.Header.Set(httpx.IdempotencyKeyHeader, "8093423e-9946-4f8d-bd67-73ea89888116")
		req.AddCookie(&http.Cookie{Name: httpx.SessionCookieName, Value: "valid"})
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, req)
		require.Empty(t, rec.Header().Values("Set-Cookie"))
		require.Empty(t, rec.Header().Get(httpx.IdempotentReplayedHeader))
		return rec
	}

	const ip = "198.51.100.1"
	rec := sendUpdate(ip, "", strings.Repeat("a", 33))
	require.Equal(t, http.StatusRequestEntityTooLarge, rec.Code)
	require.Equal(t, apperr.CodeRequestBodyTooLarge, decodeProblem(t, rec).Code)
	rec = sendUpdate(ip, "", "")
	require.Equal(t, http.StatusForbidden, rec.Code)
	require.Equal(t, apperr.CodeAccessForbidden, decodeProblem(t, rec).Code)
	for range 20 {
		require.Equal(t, http.StatusNoContent, sendUpdate(ip, "yes", "").Code)
	}
	rec = sendUpdate(ip, "yes", "")
	require.Equal(t, http.StatusTooManyRequests, rec.Code)
	require.Equal(t, apperr.CodeRequestRateLimited, decodeProblem(t, rec).Code)
	require.Equal(t, "3", rec.Header().Get("Retry-After"))
	require.Equal(t, http.StatusForbidden, sendUpdate(ip, "", "").Code)
	require.Equal(t, http.StatusNoContent, sendUpdate("198.51.100.2", "yes", "").Code)
	clk.Advance(3 * time.Second)
	require.Equal(t, http.StatusNoContent, sendUpdate(ip, "yes", "").Code)
	require.Zero(t, resolver.resolved)
	require.Empty(t, resolver.touched)
	require.Zero(t, store.finds)
	require.Zero(t, store.completes)
}

func TestWebhook_RejectsConflictingRouteOptions(t *testing.T) {
	ok := func(*gin.Context) error { return nil }
	for name, change := range map[string]func(*httpx.Route){
		"method":      func(rt *httpx.Route) { rt.Method = http.MethodGet },
		"session":     func(rt *httpx.Route) { rt.Access = httpx.AccessSession },
		"otherLimit":  func(rt *httpx.Route) { rt.RateLimit = ratelimit.Login },
		"idempotency": func(rt *httpx.Route) { rt.IdempotentWithSession = true },
		"replay":      func(rt *httpx.Route) { rt.AuthorizeReplay = ok },
	} {
		t.Run(name, func(t *testing.T) {
			rt := httpx.Route{Method: http.MethodPost, Path: "/updates", Access: httpx.AccessPublic, VerifyWebhook: ok, Handler: ok}
			change(&rt)
			ew := httpx.ErrorWriter{Logger: quiet}
			err := httpx.Mount(httpx.NewEngine(ew), mountOpts(ew), []httpx.Route{rt})
			require.ErrorContains(t, err, "/updates")
		})
	}
}

func TestBindWebhookJSON_AllowsUnknownMembersAndValidatesEntireBody(t *testing.T) {
	ew := httpx.ErrorWriter{Logger: quiet}
	e := httpx.NewEngine(ew)
	e.Use(httpx.BodyLimit(96, ew))
	require.NoError(t, httpx.Mount(e.Group("/api/v3"), mountOpts(ew), []httpx.Route{{
		Method: http.MethodPost, Path: "/things", Access: httpx.AccessPublic,
		Handler: func(c *gin.Context) error {
			var in createThing
			if err := httpx.BindWebhookJSON(c, &in); err != nil {
				return err
			}
			c.String(http.StatusOK, "%s", in.Name)
			return nil
		},
	}}))

	for _, tc := range []struct {
		name, body string
		status     int
	}{
		{"extensions", `{"name":"有效","private-key":{"nested":[1,2]},"NAME":"ignored"}  `, 200},
		{"wrongMediaType", `{"name":"有效"}`, 400},
		{"missing", `{"private-key":"private-value"}`, 400},
		{"wrongType", `{"name":{"private-key":1}}`, 400},
		{"tooLong", `{"name":"private-value"}`, 400},
		{"duplicate", `{"name":"好","na\u006de":"壞"}`, 400},
		{"duplicateInExtension", `{"name":"好","extra":{"private-key":1,"private-key":2}}`, 400},
		{"invalidUnicode", `{"name":"好","private-key":"\ud800"}`, 400},
		{"invalidUTF8", "{\"name\":\"\xff\"}", 400},
		{"secondObject", `{"name":"好"}{"private-key":1}`, 400},
		{"tooLarge", `{"name":"好"}` + strings.Repeat(" ", 96), 413},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := postJSON(t, tc.body)
			req.ContentLength = -1
			if tc.name == "wrongMediaType" {
				req.Header.Set("Content-Type", "text/plain")
			}
			rec := httptest.NewRecorder()
			e.ServeHTTP(rec, req)
			require.Equal(t, tc.status, rec.Code)
			switch tc.status {
			case http.StatusOK:
				require.Equal(t, "有效", rec.Body.String())
			case http.StatusBadRequest:
				require.Equal(t, apperr.CodeRequestValidationFailed, decodeProblem(t, rec).Code)
				require.NotContains(t, rec.Body.String(), "private-key")
				require.NotContains(t, rec.Body.String(), "private-value")
			case http.StatusRequestEntityTooLarge:
				require.Equal(t, apperr.CodeRequestBodyTooLarge, decodeProblem(t, rec).Code)
			}
		})
	}
}
