package testkit_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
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
