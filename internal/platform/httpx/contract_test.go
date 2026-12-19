// 用途：驗證測試用的契約核對掛點：記錄實際綁定的型別與回應，並比對路由宣告。

package httpx_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
	"github.com/tian841224/oneshort-backend/internal/platform/idempotency"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

type thingURI struct {
	ID string `uri:"id" binding:"required,uuid"`
}

type otherThing struct {
	Name string `json:"name"`
}

type recordingChecker struct{ got []httpx.ContractExchange }

func (r *recordingChecker) CheckContract(e httpx.ContractExchange) { r.got = append(r.got, e) }

// contractServer 以 p 當作呼叫者掛上單一路由，並開啟契約核對。
func contractServer(t *testing.T, p principal.Principal, rt httpx.Route) (http.Handler, *recordingChecker) {
	t.Helper()
	ew := httpx.ErrorWriter{Logger: quiet}
	e := httpx.NewEngine(ew)
	e.Use(func(c *gin.Context) {
		c.Request = c.Request.WithContext(principal.With(c.Request.Context(), p))
	})
	checker := &recordingChecker{}
	opts := mountOpts(ew)
	opts.Contract = checker
	require.NoError(t, httpx.Mount(e.Group("/api/v3"), opts, []httpx.Route{rt}))
	return e, checker
}

func doRequest(t *testing.T, h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestContract_RecordsBindingAndResponse(t *testing.T) {
	member := principal.Principal{Kind: principal.KindMember}
	h, checker := contractServer(t, member, httpx.Route{
		Method: http.MethodPost, Path: "/things/:id", Access: httpx.AccessSession,
		URI: thingURI{}, Request: createThing{}, Response: otherThing{},
		Handler: func(c *gin.Context) error {
			var uri thingURI
			if err := httpx.BindURI(c, &uri); err != nil {
				return err
			}
			// 綁定指標的指標時，仍以宣告的 struct 型別比對。
			var req *createThing
			if err := httpx.BindStrictJSON(c, &req); err != nil {
				return err
			}
			c.JSON(http.StatusOK, otherThing{Name: req.Name})
			return nil
		},
	})
	rec := doRequest(t, h, http.MethodPost, "/api/v3/things/0198a2f0-0000-7000-8000-000000000001", `{"name":"abc"}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Len(t, checker.got, 1)
	got := checker.got[0]
	require.True(t, got.HandlerRan)
	require.Equal(t, http.StatusOK, got.Status)
	require.JSONEq(t, `{"name":"abc"}`, string(got.Body))
	require.Equal(t, "/things/:id", got.Route.Path)
	require.Empty(t, got.BindingProblems())
}

func TestContract_BindingProblems(t *testing.T) {
	member := principal.Principal{Kind: principal.KindMember}
	for name, tc := range map[string]struct {
		route  httpx.Route
		path   string
		body   string
		status int
		want   string
	}{
		"綁定了沒宣告的查詢參數": {
			route: httpx.Route{
				Method: http.MethodGet, Path: "/things", Access: httpx.AccessSession, Response: otherThing{},
				Handler: func(c *gin.Context) error {
					var q listThings
					if err := httpx.BindQuery(c, &q); err != nil {
						return err
					}
					c.JSON(http.StatusOK, otherThing{})
					return nil
				},
			},
			path: "/api/v3/things", status: http.StatusOK, want: "httpx_test.listThings",
		},
		"綁定的型別與宣告不同": {
			route: httpx.Route{
				Method: http.MethodPost, Path: "/things", Access: httpx.AccessSession, Request: createThing{}, Response: otherThing{},
				Handler: func(c *gin.Context) error {
					var req otherThing
					if err := httpx.BindJSON(c, &req); err != nil {
						return err
					}
					c.JSON(http.StatusOK, req)
					return nil
				},
			},
			path: "/api/v3/things", body: `{"name":"x"}`, status: http.StatusOK, want: "httpx_test.otherThing",
		},
		"宣告了 body 卻沒綁定": {
			route: httpx.Route{
				Method: http.MethodPost, Path: "/things", Access: httpx.AccessSession, Request: createThing{}, Response: otherThing{},
				Handler: func(c *gin.Context) error {
					c.JSON(http.StatusOK, otherThing{})
					return nil
				},
			},
			path: "/api/v3/things", body: `{"name":"x"}`, status: http.StatusOK, want: "httpx_test.createThing",
		},
	} {
		t.Run(name, func(t *testing.T) {
			h, checker := contractServer(t, member, tc.route)
			rec := doRequest(t, h, tc.route.Method, tc.path, tc.body)
			require.Equal(t, tc.status, rec.Code, rec.Body.String())
			require.Len(t, checker.got, 1)
			problems := checker.got[0].BindingProblems()
			require.Len(t, problems, 1)
			require.Contains(t, problems[0], tc.want)
		})
	}
}

// 失敗回應、被中介層擋下與冪等重放都不要求宣告的型別一定被綁定。
func TestContract_SkipsUnboundCheckWhenHandlerDidNotFinish(t *testing.T) {
	route := httpx.Route{
		Method: http.MethodPost, Path: "/things/:id", Access: httpx.AccessSession,
		URI: thingURI{}, Request: createThing{}, Response: otherThing{},
		Handler: func(c *gin.Context) error {
			var uri thingURI
			if err := httpx.BindURI(c, &uri); err != nil {
				return err
			}
			var req createThing
			if err := httpx.BindJSON(c, &req); err != nil {
				return err
			}
			return apperr.ErrValidation
		},
	}
	member := principal.Principal{Kind: principal.KindMember}

	h, checker := contractServer(t, member, route)
	rec := doRequest(t, h, http.MethodPost, "/api/v3/things/not-a-uuid", `{"name":"x"}`)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Len(t, checker.got, 1)
	require.True(t, checker.got[0].HandlerRan)
	require.Empty(t, checker.got[0].BindingProblems(), "路徑參數驗證失敗時還沒走到 body 綁定")

	h, checker = contractServer(t, principal.Principal{}, route)
	rec = doRequest(t, h, http.MethodPost, "/api/v3/things/0198a2f0-0000-7000-8000-000000000001", `{"name":"x"}`)
	require.Equal(t, http.StatusUnauthorized, rec.Code)
	require.Len(t, checker.got, 1, "中介層擋下的回應也要交給核對器")
	require.False(t, checker.got[0].HandlerRan)
	require.Equal(t, http.StatusUnauthorized, checker.got[0].Status)
	require.NotEmpty(t, checker.got[0].Body)
	require.Empty(t, checker.got[0].BindingProblems())

	replayed := httpx.ContractExchange{
		Route: route, HandlerRan: true, Status: http.StatusOK,
		Header: http.Header{httpx.IdempotentReplayedHeader: []string{"true"}},
	}
	require.Empty(t, replayed.BindingProblems(), "冪等重放沒有實際綁定請求")
	require.Len(t, httpx.ContractExchange{Route: route, HandlerRan: true, Status: http.StatusOK}.BindingProblems(), 2,
		"成功卻沒綁定宣告的路徑參數與 body")
}

type replayURI struct {
	ID string `uri:"id"`
}

// 重放前的權限檢查會自行綁定參數，這不是 handler 的綁定，不列入核對。
func TestContract_IgnoresBindingsDuringReplayAuthorization(t *testing.T) {
	ew := httpx.ErrorWriter{Logger: quiet}
	e := httpx.NewEngine(ew)
	member := principal.Principal{Kind: principal.KindMember, AccountID: uuid.New(), SessionID: uuid.New()}
	e.Use(func(c *gin.Context) {
		c.Request = c.Request.WithContext(principal.With(c.Request.Context(), member))
	})
	store := newMemStore()
	checker := &recordingChecker{}
	opts := mountOpts(ew)
	opts.Idempotency = store
	opts.Contract = checker
	require.NoError(t, httpx.Mount(e.Group("/api/v3"), opts, []httpx.Route{{
		Method: http.MethodPost, Path: "/things/:id", Access: httpx.AccessSession,
		URI: thingURI{}, Request: httpx.NoBody{}, Response: otherThing{},
		AuthorizeReplay: func(c *gin.Context) error {
			var uri replayURI
			return httpx.BindURI(c, &uri)
		},
		Handler: func(c *gin.Context) error {
			var uri thingURI
			if err := httpx.BindURI(c, &uri); err != nil {
				return err
			}
			if req, ok := idempotency.RequestFromContext(c.Request.Context()); ok {
				store.register(req)
			}
			c.JSON(http.StatusOK, otherThing{})
			return nil
		},
	}}))
	send := func() *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v3/things/0198a2f0-0000-7000-8000-000000000001", nil)
		req.Header.Set("Idempotency-Key", idemKey)
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, req)
		return rec
	}
	require.Equal(t, http.StatusOK, send().Code)
	replayed := send()
	require.Equal(t, http.StatusOK, replayed.Code)
	require.Equal(t, "true", replayed.Header().Get(httpx.IdempotentReplayedHeader))
	require.Len(t, checker.got, 2)
	for _, got := range checker.got {
		require.Empty(t, got.BindingProblems())
	}
}

// 正式組裝不設定核對器時，不替換回應 writer，也不記錄綁定。
func TestContract_DisabledLeavesWriterAndContextUntouched(t *testing.T) {
	ew := httpx.ErrorWriter{Logger: quiet}
	e := httpx.NewEngine(ew)
	member := principal.Principal{Kind: principal.KindMember}
	var original gin.ResponseWriter
	e.Use(func(c *gin.Context) {
		original = c.Writer
		c.Request = c.Request.WithContext(principal.With(c.Request.Context(), member))
	})
	require.NoError(t, httpx.Mount(e.Group("/api/v3"), mountOpts(ew), []httpx.Route{{
		Method: http.MethodGet, Path: "/things", Access: httpx.AccessSession, Query: listThings{}, Response: otherThing{},
		Handler: func(c *gin.Context) error {
			var q listThings
			if err := httpx.BindQuery(c, &q); err != nil {
				return err
			}
			require.Same(t, original, c.Writer)
			_, recorded := c.Get("httpx.contract")
			require.False(t, recorded)
			c.JSON(http.StatusOK, otherThing{})
			return nil
		},
	}}))
	require.Equal(t, http.StatusOK, doRequest(t, e, http.MethodGet, "/api/v3/things", "").Code)
}
