// 用途：httpx 的單元測試，驗證路由比對、請求驗證、權限等級、錯誤隱藏、panic 復原、健康檢查與安全性標頭。

package httpx_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"

	"github.com/tian841224/oneshort-backend/internal/kernel/opt"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/clock"
	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/platform/ratelimit"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

// quiet 是丟掉所有輸出的 logger，避免測試輸出雜訊。
var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

// mountOpts 回傳只用記憶體計算限流、不認得任何 cookie 的 MountOptions；額度足夠一般測試使用。
func mountOpts(ew httpx.ErrorWriter) httpx.MountOptions {
	return httpx.MountOptions{Errors: ew, Resolver: &fakeResolver{}, Limiter: ratelimit.New(nil, clock.System{}, quiet, ratelimit.Hooks{})}
}

// createThing 與 listThings 是測試用的 request struct。
type createThing struct {
	Name string               `json:"name" binding:"required,max=3"`
	Note opt.Optional[string] `json:"note"`
}

type listThings struct {
	Limit *int `form:"limit" binding:"omitempty,min=1,max=100"`
}

// newServer 用和 internal/app 相同的方式掛上三個測試路由，並以 p 當作呼叫者。
func newServer(t *testing.T, p principal.Principal) http.Handler {
	t.Helper()
	ew := httpx.ErrorWriter{Logger: quiet}
	e := httpx.NewEngine(ew)
	e.Use(httpx.RequestID(), httpx.Recover(ew), func(c *gin.Context) {
		c.Request = c.Request.WithContext(principal.With(c.Request.Context(), p))
	})
	route := func(c *gin.Context) error {
		c.String(http.StatusOK, httpx.RouteFrom(c.Request.Context()))
		return nil
	}
	require.NoError(t, httpx.Mount(e.Group("/api/v3"), mountOpts(ew), []httpx.Route{
		{Method: http.MethodGet, Path: "/things", Access: httpx.AccessPublic, Handler: func(c *gin.Context) error {
			var q listThings
			if err := httpx.BindQuery(c, &q); err != nil {
				return err
			}
			return route(c)
		}},
		{Method: http.MethodPost, Path: "/things", Access: httpx.AccessMember, Handler: func(c *gin.Context) error {
			var body createThing
			if err := httpx.BindJSON(c, &body); err != nil {
				return err
			}
			if body.Note.IsNull() {
				c.String(http.StatusOK, "note cleared")
				return nil
			}
			return route(c)
		}},
		{Method: http.MethodGet, Path: "/admin/things", Access: httpx.AccessAdmin, Handler: route},
	}))
	return e
}

// decodeProblem 解析 problem+json 錯誤回應。
func decodeProblem(t *testing.T, rec *httptest.ResponseRecorder) httpx.Problem {
	t.Helper()
	require.Equal(t, "application/problem+json", rec.Header().Get("Content-Type"))
	var p httpx.Problem
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &p))
	return p
}

// postJSON 建立 POST /api/v3/things 的 JSON 請求。
func postJSON(t *testing.T, body string) *http.Request {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v3/things", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	return req
}

var member = principal.Principal{AccountID: uuid.New(), Kind: principal.KindMember}

func TestRouter_MatchesRouteAndRecordsTemplate(t *testing.T) {
	rec := httptest.NewRecorder()
	newServer(t, principal.Principal{}).ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v3/things?limit=5", nil))

	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "GET /api/v3/things", rec.Body.String())
	require.NotEmpty(t, rec.Header().Get("X-Request-ID"))
}

func TestTrace_RecordsOnlyRequestMetadata(t *testing.T) {
	tracer, spans := testkit.NewTraceRecorder(t)
	ctx, incoming := tracer.Start(t.Context(), "incoming")
	defer incoming.End()
	var observed trace.SpanContext
	ew := httpx.ErrorWriter{Logger: quiet}
	e := httpx.NewEngine(ew)
	e.Use(httpx.RequestID(), httpx.Trace(tracer), httpx.Observe(func(r *http.Request, _ string, _ int, _ time.Duration) {
		observed = trace.SpanContextFromContext(r.Context())
	}), httpx.Recover(ew))
	e.GET("/api/v3/things/:id", func(c *gin.Context) { c.Status(http.StatusOK) })
	e.POST("/api/v3/things/:id", func(*gin.Context) { panic("private error") })

	for _, tc := range []struct {
		method, wantMethod, name, route string
		status                          int
		code                            codes.Code
	}{
		{"GET", "GET", "GET /api/v3/things/:id", "/api/v3/things/:id", 200, codes.Unset},
		{"POST", "POST", "POST /api/v3/things/:id", "/api/v3/things/:id", 500, codes.Error},
		{"PRIVATE", "_OTHER", "unmatched", "unmatched", 405, codes.Unset},
	} {
		t.Run(tc.method, func(t *testing.T) {
			spans.Reset()
			req := httptest.NewRequestWithContext(ctx, tc.method, "/api/v3/things/private-id?name=private", nil)
			req.Header.Set("X-Request-ID", "request-1234")
			req.Header.Set("Cookie", "session=private")
			rec := httptest.NewRecorder()
			e.ServeHTTP(rec, req)
			require.Equal(t, tc.status, rec.Code)
			ended := spans.Ended()
			require.Len(t, ended, 1)
			s := ended[0]
			require.Equal(t, trace.SpanKindServer, s.SpanKind())
			require.False(t, s.Parent().IsValid())
			require.NotEqual(t, incoming.SpanContext().TraceID(), s.SpanContext().TraceID())
			require.True(t, observed.Equal(s.SpanContext()))
			require.Equal(t, tc.name, s.Name())
			require.Equal(t, sdktrace.Status{Code: tc.code}, s.Status())
			require.Empty(t, s.Events())
			require.ElementsMatch(t, []attribute.KeyValue{
				attribute.String("http.request.method", tc.wantMethod),
				attribute.String("http.route", tc.route),
				attribute.String("request_id", "request-1234"),
				attribute.Int("http.response.status_code", tc.status),
			}, s.Attributes())
		})
	}

	spans.Reset()
	for _, path := range []string{"/livez", "/readyz", "/metrics", "/ws"} {
		e.GET(path, func(c *gin.Context) { c.Status(http.StatusNoContent) })
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil))
		require.Equal(t, http.StatusNoContent, rec.Code)
	}
	require.Empty(t, spans.Ended())
}

func TestRouter_UnknownRouteAndMethod(t *testing.T) {
	srv := newServer(t, principal.Principal{})

	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v3/nope", nil))
	require.Equal(t, http.StatusNotFound, rec.Code)
	require.Equal(t, apperr.CodeRequestNotFound, decodeProblem(t, rec).Code)

	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodDelete, "/api/v3/things", nil))
	require.Equal(t, http.StatusMethodNotAllowed, rec.Code)
	require.Equal(t, apperr.CodeRequestMethodNotAllowed, decodeProblem(t, rec).Code)
}

func TestBind_ValidatesQueryAndBody(t *testing.T) {
	srv := newServer(t, member)

	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v3/things?limit=0", nil))
	p := decodeProblem(t, rec)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Equal(t, apperr.CodeRequestValidationFailed, p.Code)
	require.Equal(t, "limit", p.Errors[0].Field)
	require.Equal(t, "數值不能小於 1", p.Errors[0].Message)

	cases := []struct{ name, body, field, wantMsg string }{
		{"too long (characters, not bytes)", `{"name":"四個字元"}`, "name", "長度不能超過 3 個字元"},
		{"missing", `{}`, "name", "此欄位為必填"},
		{"wrong type", `{"name":1}`, "name", "欄位型別必須為字串"},
		{"malformed", `{"name":`, "body", "請求內容不完整"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			srv.ServeHTTP(rec, postJSON(t, tc.body))
			p := decodeProblem(t, rec)
			require.Equal(t, http.StatusBadRequest, rec.Code)
			require.Equal(t, tc.field, p.Errors[0].Field)
			require.Equal(t, tc.wantMsg, p.Errors[0].Message)
		})
	}

	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, postJSON(t, `{"name":"三個字"}`))
	require.Equal(t, http.StatusOK, rec.Code)

	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, postJSON(t, `{"name":"ok","note":null}`))
	require.Equal(t, "note cleared", rec.Body.String())
}

func TestBind_RequiresJSONContentType(t *testing.T) {
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v3/things", strings.NewReader(`{"name":"ok"}`))
	req.Header.Set("Content-Type", "text/plain")
	rec := httptest.NewRecorder()

	newServer(t, member).ServeHTTP(rec, req)

	require.Equal(t, http.StatusBadRequest, rec.Code)
	p := decodeProblem(t, rec)
	require.Equal(t, "Content-Type", p.Errors[0].Field)
	require.Equal(t, "必須為 application/json", p.Errors[0].Message)
}

func TestBind_ReportsBodyTooLarge(t *testing.T) {
	ew := httpx.ErrorWriter{Logger: quiet}
	e := httpx.NewEngine(ew)
	e.Use(httpx.BodyLimit(16, ew))
	require.NoError(t, httpx.Mount(e.Group(""), mountOpts(ew), []httpx.Route{{
		Method: http.MethodPost, Path: "/things", Access: httpx.AccessPublic,
		Handler: func(c *gin.Context) error { return httpx.BindJSON(c, &createThing{}) },
	}}))

	req := postJSON(t, `{"name":"abc","note":"`+strings.Repeat("x", 64)+`"}`)
	req.URL.Path = "/things"
	req.ContentLength = -1 // 長度未知：讀取時才會超過上限
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)

	require.Equal(t, http.StatusRequestEntityTooLarge, rec.Code)
	require.Equal(t, apperr.CodeRequestBodyTooLarge, decodeProblem(t, rec).Code)
}

func TestBindStrictJSON_OneObjectAndBodyLimit(t *testing.T) {
	ew := httpx.ErrorWriter{Logger: quiet}
	e := httpx.NewEngine(ew)
	e.Use(httpx.BodyLimit(64, ew))
	require.NoError(t, httpx.Mount(e.Group("/api/v3"), mountOpts(ew), []httpx.Route{{
		Method: http.MethodPost, Path: "/things", Access: httpx.AccessPublic,
		Handler: func(c *gin.Context) error {
			var in createThing
			if err := httpx.BindStrictJSON(c, &in); err != nil {
				return err
			}
			c.String(http.StatusOK, "%s", in.Name)
			return nil
		},
	}}))

	for _, tc := range []struct {
		name, body, field string
		status            int
	}{
		{"valid", `{"name":"有效"}  `, "", 200},
		{"wrongMediaType", `{"name":"有效"}`, "Content-Type", 400},
		{"required", `{}`, "name", 400},
		{"type", `{"name":42}`, "name", 400},
		{"length", `{"name":"多於三字"}`, "name", 400},
		{"unknown", `{"name":"好","secret-key":1}`, "body", 400},
		{"trailing", `{"name":"好"}{}`, "body", 400},
		{"streamTooLarge", `{"name":"好"}` + strings.Repeat(" ", 64), "", 413},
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
			case 200:
				require.Equal(t, "有效", rec.Body.String())
			case 400:
				p := decodeProblem(t, rec)
				require.Equal(t, apperr.CodeRequestValidationFailed, p.Code)
				require.Equal(t, tc.field, p.Errors[0].Field)
				require.NotContains(t, rec.Body.String(), "secret-key")
			case 413:
				require.Equal(t, apperr.CodeRequestBodyTooLarge, decodeProblem(t, rec).Code)
			}
		})
	}
}

func TestRouter_AccessLevels(t *testing.T) {
	cases := []struct {
		name   string
		p      principal.Principal
		method string
		path   string
		want   string
	}{
		{"anonymous on member route", principal.Principal{}, http.MethodPost, "/api/v3/things", apperr.CodeAccessSessionRequired},
		{"guest on member route", principal.Principal{AccountID: uuid.New(), Kind: principal.KindGuest}, http.MethodPost, "/api/v3/things", apperr.CodeAccessMemberRequired},
		{"member on admin route", member, http.MethodGet, "/api/v3/admin/things", apperr.CodeAccessAdminRequired},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := postJSON(t, `{"name":"ok"}`)
			req.Method, req.URL.Path = tc.method, tc.path
			rec := httptest.NewRecorder()
			newServer(t, tc.p).ServeHTTP(rec, req)
			require.Equal(t, tc.want, decodeProblem(t, rec).Code)
		})
	}
}

func TestMount_RejectsInvalidAccess(t *testing.T) {
	err := httpx.Mount(httpx.NewEngine(httpx.ErrorWriter{}), mountOpts(httpx.ErrorWriter{}), []httpx.Route{
		{Method: http.MethodGet, Path: "/x", Handler: func(*gin.Context) error { return nil }},
	})

	require.ErrorContains(t, err, "無效的存取等級")
}

func TestMount_IdempotentWithSessionRequiresPublicWriteByIP(t *testing.T) {
	ew := httpx.ErrorWriter{Logger: quiet}
	mount := func(rt httpx.Route) error {
		return httpx.Mount(httpx.NewEngine(ew), mountOpts(ew), []httpx.Route{rt})
	}
	report := httpx.Route{
		Method: http.MethodPost, Path: "/bug-reports", Access: httpx.AccessPublic, RateLimit: ratelimit.BugReport,
		IdempotentWithSession: true, Handler: func(*gin.Context) error { return nil },
	}
	require.NoError(t, mount(report))
	for name, change := range map[string]func(*httpx.Route){
		"session":      func(rt *httpx.Route) { rt.Access = httpx.AccessSession },
		"read":         func(rt *httpx.Route) { rt.Method = http.MethodGet },
		"defaultLimit": func(rt *httpx.Route) { rt.RateLimit = "" },
	} {
		t.Run(name, func(t *testing.T) {
			rt := report
			change(&rt)
			err := mount(rt)
			require.ErrorContains(t, err, "IdempotentWithSession")
			require.ErrorContains(t, err, rt.Method+" "+rt.Path)
		})
	}
}

func TestRoute_AcceptsIdempotencyKey(t *testing.T) {
	cases := []struct {
		name string
		rt   httpx.Route
		want bool
	}{
		{"session POST", httpx.Route{Method: http.MethodPost, Access: httpx.AccessSession}, true},
		{"member PUT", httpx.Route{Method: http.MethodPut, Access: httpx.AccessMember}, true},
		{"admin PATCH", httpx.Route{Method: http.MethodPatch, Access: httpx.AccessAdmin}, true},
		{"session DELETE", httpx.Route{Method: http.MethodDelete, Access: httpx.AccessSession}, true},
		{"公開寫入、一般限流", httpx.Route{Method: http.MethodPost, Access: httpx.AccessPublic}, true},
		{"公開寫入、依 IP 限流", httpx.Route{Method: http.MethodPost, Access: httpx.AccessPublic, RateLimit: ratelimit.Login}, false},
		{"公開寫入、依 IP 限流並啟用", httpx.Route{Method: http.MethodPost, Access: httpx.AccessPublic, RateLimit: ratelimit.BugReport, IdempotentWithSession: true}, true},
		{"session GET", httpx.Route{Method: http.MethodGet, Access: httpx.AccessSession}, false},
		{"member POST、換發 session", httpx.Route{Method: http.MethodPost, Access: httpx.AccessMember, SessionChanged: true}, false},
		{"公開寫入、一般限流、清除 session", httpx.Route{Method: http.MethodPost, Access: httpx.AccessPublic, SessionChanged: true}, false},
		{"公開寫入、依 IP 限流並啟用、換發 session", httpx.Route{Method: http.MethodPost, Access: httpx.AccessPublic, RateLimit: ratelimit.BugReport, IdempotentWithSession: true, SessionChanged: true}, false},
		{"webhook", httpx.Route{Method: http.MethodPost, Access: httpx.AccessPublic, VerifyWebhook: func(*gin.Context) error { return nil }}, false},
	}
	for _, tc := range cases {
		require.Equal(t, tc.want, tc.rt.AcceptsIdempotencyKey(), tc.name)
	}
}

func TestCORS_ExposesContractResponseHeaders(t *testing.T) {
	h := withRoute(httpx.CORS([]string{"https://app.example"}, httpx.ErrorWriter{Logger: quiet}),
		func(c *gin.Context) { c.Status(http.StatusNoContent) })
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/x", nil)
	req.Header.Set("Origin", "https://app.example")
	rec := httptest.NewRecorder()

	h.ServeHTTP(rec, req)

	var exposed []string
	for _, v := range strings.Split(rec.Header().Get("Access-Control-Expose-Headers"), ",") {
		exposed = append(exposed, http.CanonicalHeaderKey(strings.TrimSpace(v)))
	}
	require.Subset(t, exposed, []string{"X-Oneshort-Session", "Retry-After", "Idempotent-Replayed"})
}

// 回應會依 Origin 帶不同的 CORS 標頭，沒帶 Origin 的請求也要標示 Vary，避免共用快取把無 CORS 版本給跨站請求。
func TestCORS_AlwaysVariesByOrigin(t *testing.T) {
	h := withRoute(httpx.CORS([]string{"https://app.example"}, httpx.ErrorWriter{Logger: quiet}),
		func(c *gin.Context) { c.Status(http.StatusNoContent) })

	for _, origin := range []string{"", "https://app.example", "https://evil.example"} {
		t.Run("origin="+origin, func(t *testing.T) {
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/x", nil)
			if origin != "" {
				req.Header.Set("Origin", origin)
			}
			rec := httptest.NewRecorder()

			h.ServeHTTP(rec, req)

			require.Equal(t, []string{"Origin"}, rec.Header().Values("Vary"))
		})
	}
}

func TestCORS_RejectsUnsafeRequestsFromUnknownOrigins(t *testing.T) {
	h := withRoute(httpx.CORS([]string{"https://app.example"}, httpx.ErrorWriter{Logger: quiet}),
		func(c *gin.Context) { c.Status(http.StatusNoContent) })

	cases := []struct {
		name, method, origin string
		want                 int
	}{
		{"allowed origin", http.MethodPost, "https://app.example", http.StatusNoContent},
		{"unknown origin unsafe", http.MethodPost, "https://evil.example", http.StatusForbidden},
		{"unknown origin safe", http.MethodGet, "https://evil.example", http.StatusNoContent},
		{"no origin unsafe", http.MethodPost, "", http.StatusForbidden},
		{"no origin delete", http.MethodDelete, "", http.StatusForbidden},
		{"no origin safe", http.MethodGet, "", http.StatusNoContent},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequestWithContext(t.Context(), tc.method, "/api/v3/things", nil)
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			require.Equal(t, tc.want, rec.Code)
			if tc.want == http.StatusForbidden {
				require.Equal(t, apperr.CodeAccessOriginRejected, decodeProblem(t, rec).Code)
			}
		})
	}
}

func TestErrorWriter_HidesInternalErrors(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/x", nil)

	httpx.ErrorWriter{Logger: quiet}.Write(rec, req, errors.New("pq: secret table details"))

	p := decodeProblem(t, rec)
	require.Equal(t, http.StatusInternalServerError, rec.Code)
	require.Equal(t, apperr.CodeSystemInternalError, p.Code)
	require.NotContains(t, rec.Body.String(), "secret")
}

func TestErrorWriter_WritesRetryAfterHeader(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/x", nil)

	httpx.ErrorWriter{Logger: quiet}.Write(rec, req, apperr.RateLimited("IDENTITY_TOO_MANY_ATTEMPTS", "嘗試次數過多").WithRetryAfter(1250*time.Millisecond))

	require.Equal(t, http.StatusTooManyRequests, rec.Code)
	require.Equal(t, "2", rec.Header().Get("Retry-After"))
	require.Equal(t, "IDENTITY_TOO_MANY_ATTEMPTS", decodeProblem(t, rec).Code)
}

func TestRecover_ReturnsProblemOnPanic(t *testing.T) {
	ew := httpx.ErrorWriter{Logger: quiet}
	h := withRoute(httpx.Recover(ew), func(*gin.Context) { panic("boom") })
	rec := httptest.NewRecorder()

	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v3/things", nil))

	require.Equal(t, http.StatusInternalServerError, rec.Code)
	require.Equal(t, apperr.CodeSystemInternalError, decodeProblem(t, rec).Code)
}

func TestHealth_ReadyzReportsFailingChecks(t *testing.T) {
	health := httpx.NewHealth(httpx.Check{Name: "db", Run: func(context.Context) error { return errors.New("down") }})
	e := httpx.NewEngine(httpx.ErrorWriter{Logger: quiet})
	e.GET("/readyz", health.Readyz)
	rec := httptest.NewRecorder()

	e.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/readyz", nil))

	require.Equal(t, http.StatusServiceUnavailable, rec.Code)
	require.Contains(t, rec.Body.String(), `"db":"fail"`)
}

func TestSecurityHeaders_SetOnEveryResponse(t *testing.T) {
	for _, hsts := range []bool{false, true} {
		e := httpx.NewEngine(httpx.ErrorWriter{Logger: quiet})
		e.Use(httpx.SecurityHeaders(hsts))
		h := e
		rec := httptest.NewRecorder()

		h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/anything", nil))

		require.Equal(t, "default-src 'none'; frame-ancestors 'none'", rec.Header().Get("Content-Security-Policy"))
		require.Equal(t, "nosniff", rec.Header().Get("X-Content-Type-Options"))
		require.Equal(t, "no-referrer", rec.Header().Get("Referrer-Policy"))
		require.Equal(t, "same-site", rec.Header().Get("Cross-Origin-Resource-Policy"))
		if hsts {
			require.Equal(t, "max-age=31536000", rec.Header().Get("Strict-Transport-Security"))
		} else {
			require.Empty(t, rec.Header().Get("Strict-Transport-Security"))
		}
	}
}

// withRoute 讓 GET 與 POST /api/v3/things 先經過 mw 再交給 h。
func withRoute(mw, h gin.HandlerFunc) http.Handler {
	e := httpx.NewEngine(httpx.ErrorWriter{Logger: quiet})
	e.Use(mw)
	e.GET("/api/v3/things", h)
	e.POST("/api/v3/things", h)
	return e
}

func TestCORS_AnswersPreflightBeforeRouting(t *testing.T) {
	ew := httpx.ErrorWriter{Logger: quiet}
	e := httpx.NewEngine(ew)
	e.Use(httpx.CORS([]string{"https://app.example"}, ew))
	require.NoError(t, httpx.Mount(e.Group("/api/v3"), mountOpts(ew), []httpx.Route{{
		Method: http.MethodPost, Path: "/things", Access: httpx.AccessMember,
		Handler: func(*gin.Context) error { return nil },
	}}))

	for origin, want := range map[string]int{"https://app.example": http.StatusNoContent, "https://evil.example": http.StatusForbidden} {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodOptions, "/api/v3/things", nil)
		req.Header.Set("Origin", origin)
		req.Header.Set("Access-Control-Request-Method", http.MethodPost)
		rec := httptest.NewRecorder()

		e.ServeHTTP(rec, req)

		require.Equal(t, want, rec.Code, origin)
	}
}
