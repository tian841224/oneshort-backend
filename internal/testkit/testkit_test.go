// 用途：testkit 自己的單元測試，驗證假時鐘、錯誤碼比對、同時執行、回應比對文件與路由比對文件。

package testkit_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func TestClock_StartsAtDefaultNowAndAdvances(t *testing.T) {
	c := testkit.NewClock()
	require.Equal(t, testkit.DefaultNow, c.Now())

	c.Advance(90 * time.Minute)
	require.Equal(t, testkit.DefaultNow.Add(90*time.Minute), c.Now())

	at := time.Date(2027, 1, 1, 0, 0, 0, 0, time.FixedZone("UTC+8", 8*3600))
	c.Set(at)
	require.True(t, c.Now().Equal(at))
	require.Equal(t, time.UTC, c.Now().Location())

	var zero testkit.Clock
	require.Equal(t, testkit.DefaultNow, zero.Now())
}

func TestRequireCode_ComparesCodes(t *testing.T) {
	err := apperr.ErrRouteNotFound.WithCause(errors.New("detail"))

	testkit.RequireCode(t, err, apperr.ErrRouteNotFound.Code)
}

func TestRunConcurrently_RunsEveryCallAndKeepsOrder(t *testing.T) {
	var running, peak atomic.Int32
	errs := testkit.RunConcurrently(8, func(i int) error {
		n := running.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
		running.Add(-1)
		if i%2 == 1 {
			return errors.New("odd")
		}
		return nil
	})

	require.Len(t, errs, 8)
	for i, err := range errs {
		if i%2 == 1 {
			require.Error(t, err)
		} else {
			require.NoError(t, err)
		}
	}
	require.Greater(t, peak.Load(), int32(1), "calls must overlap")
}

// spec 是測試 MatchSpec 用的最小 OpenAPI 文件。
const spec = `
openapi: 3.0.3
info: {title: t, version: "1"}
servers: [{url: /api/v3}]
paths:
  /things:
    get:
      operationId: ListThings
      responses:
        "200":
          description: ok
          content:
            application/json:
              schema:
                type: object
                required: [items]
                properties:
                  items: {type: array, items: {type: string}}
`

func TestMatchSpec_AcceptsConformingAndRejectsDriftingResponses(t *testing.T) {
	doc, err := openapi3.NewLoader().LoadFromData([]byte(spec))
	require.NoError(t, err)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v3/things", nil)
	h := http.Header{"Content-Type": []string{"application/json"}}

	testkit.RequireMatchesSpec(t, doc, req, http.StatusOK, h, []byte(`{"items":["a"]}`))
	require.Error(t, testkit.MatchSpec(doc, req, http.StatusOK, h, []byte(`{"items":[1]}`)), "wrong item type")
	require.Error(t, testkit.MatchSpec(doc, req, http.StatusOK, h, []byte(`{}`)), "missing field")
	require.Error(t, testkit.MatchSpec(doc, req, http.StatusTeapot, h, []byte(`{"items":[]}`)), "undeclared status")
	require.Error(t, testkit.MatchSpec(doc, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v3/nope", nil), http.StatusOK, h, nil), "unknown route")
}

// routesSpec 是測試 RoutesDiff 用的 OpenAPI 文件。
const routesSpec = `
openapi: 3.0.3
info: {title: t, version: "1"}
paths:
  /things/{thingId}:
    get:
      x-access: public
      responses: {"200": {description: ok}}
    delete:
      x-access: member
      responses: {"204": {description: ok}}
  /drafts:
    post:
      x-access: member
      x-status: unreleased
      responses: {"201": {description: ok}}
`

func TestRoutesDiff_ReportsEveryMismatch(t *testing.T) {
	doc, err := openapi3.NewLoader().LoadFromData([]byte(routesSpec))
	require.NoError(t, err)
	noop := func(*gin.Context) error { return nil }

	require.Empty(t, testkit.RoutesDiff(doc, []httpx.Route{
		{Method: http.MethodGet, Path: "/things/:thingId", Access: httpx.AccessPublic, Handler: noop},
		{Method: http.MethodDelete, Path: "/things/:thingId", Access: httpx.AccessMember, Handler: noop},
	}))

	diff := testkit.RoutesDiff(doc, []httpx.Route{
		{Method: http.MethodGet, Path: "/things/:thingId", Access: httpx.AccessMember, Handler: noop},
		{Method: http.MethodPost, Path: "/drafts", Access: httpx.AccessMember, Handler: noop},
		{Method: http.MethodPost, Path: "/extra", Access: httpx.AccessPublic, Handler: noop},
	})
	require.Equal(t, []string{
		`DELETE /things/{thingId}: documented in api/openapi.yaml but not mounted`,
		`GET /things/{thingId}: access "member" in code, x-access "public" in api/openapi.yaml`,
		`POST /drafts: marked x-status: unreleased but mounted`,
		`POST /extra: mounted but missing from api/openapi.yaml`,
	}, diff)
}

func TestAPIDocAndEventsDocLoad(t *testing.T) {
	require.NotNil(t, testkit.APIDoc(t))
	require.NotNil(t, testkit.EventsDoc(t))
}
