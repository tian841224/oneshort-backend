//go:build integration

package app_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	catalogdata "github.com/tian841224/oneshort-server/db/catalog"
	"github.com/tian841224/oneshort-server/internal/app"
	"github.com/tian841224/oneshort-server/internal/platform/apperr"
	"github.com/tian841224/oneshort-server/internal/platform/config"
	"github.com/tian841224/oneshort-server/internal/platform/httpx"
	"github.com/tian841224/oneshort-server/internal/platform/observability"
	"github.com/tian841224/oneshort-server/internal/testkit"
)

const frontend = "https://app.example"

// newServer composes the real application on a fresh test database.
func newServer(t *testing.T) *httptest.Server {
	t.Helper()
	cfg := config.Config{AppEnv: config.EnvTest, HTTPAllowedOrigins: []string{frontend}}
	c, err := app.Build(context.Background(), app.Platform{
		Config:  cfg,
		Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
		Clock:   testkit.NewClock(),
		Pool:    testkit.NewDB(t),
		Metrics: observability.NewMetrics(),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	_, err = c.Catalog.SeedCatalog(context.Background(), catalogdata.FS)
	require.NoError(t, err)

	h, _, err := c.HTTPHandler()
	require.NoError(t, err)
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv
}

// result is a fully read response; tests never hold an open body.
type result struct {
	req    *http.Request
	status int
	header http.Header
	body   []byte
}

func do(t *testing.T, srv *httptest.Server, method, path, origin string) result {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, srv.URL+path, nil)
	require.NoError(t, err)
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	resp, err := srv.Client().Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return result{req: req, status: resp.StatusCode, header: resp.Header, body: body}
}

func (r result) decode(t *testing.T, v any) {
	t.Helper()
	require.NoError(t, json.Unmarshal(r.body, v))
}

func (r result) matchesContract(t *testing.T) {
	t.Helper()
	testkit.RequireMatchesContract(t, r.req, r.status, r.header, r.body)
}

func problem(t *testing.T, r result) httpx.Problem {
	t.Helper()
	require.Equal(t, "application/problem+json", r.header.Get("Content-Type"))
	var p httpx.Problem
	r.decode(t, &p)
	return p
}

func TestListMaps_ServesContractCompliantCacheableList(t *testing.T) {
	srv := newServer(t)

	r := do(t, srv, http.MethodGet, "/api/v3/catalog/maps", "")

	require.Equal(t, http.StatusOK, r.status)
	require.Equal(t, "public, max-age=300", r.header.Get("Cache-Control"))
	require.NotEmpty(t, r.header.Get("X-Request-ID"))
	r.matchesContract(t)

	var body struct {
		Items      []map[string]any `json:"items"`
		NextCursor *string          `json:"next_cursor"`
	}
	r.decode(t, &body)
	require.NotEmpty(t, body.Items)
	require.Nil(t, body.NextCursor)
}

func TestListRaidTargets_FiltersByKindAndValidatesQuery(t *testing.T) {
	srv := newServer(t)

	r := do(t, srv, http.MethodGet, "/api/v3/catalog/raid-targets?kind=BOSS", "")
	require.Equal(t, http.StatusOK, r.status)
	r.matchesContract(t)
	var body struct {
		Items []struct {
			Kind string `json:"kind"`
		} `json:"items"`
	}
	r.decode(t, &body)
	require.NotEmpty(t, body.Items)
	for _, it := range body.Items {
		require.Equal(t, "BOSS", it.Kind)
	}

	r = do(t, srv, http.MethodGet, "/api/v3/catalog/raid-targets?kind=RAID", "")
	require.Equal(t, http.StatusBadRequest, r.status)
	p := problem(t, r)
	require.Equal(t, apperr.CodeRequestValidationFailed, p.Code)
	require.Equal(t, "kind", p.Errors[0].Field)
}

func TestListJobClasses_MatchesContract(t *testing.T) {
	srv := newServer(t)

	r := do(t, srv, http.MethodGet, "/api/v3/catalog/job-classes", "")

	require.Equal(t, http.StatusOK, r.status)
	r.matchesContract(t)
}

func TestUnknownRoutesAndMethodsReturnProblems(t *testing.T) {
	srv := newServer(t)

	r := do(t, srv, http.MethodGet, "/api/v3/nope", "")
	require.Equal(t, http.StatusNotFound, r.status)
	require.Equal(t, apperr.CodeRequestNotFound, problem(t, r).Code)

	r = do(t, srv, http.MethodPost, "/api/v3/catalog/maps", "")
	require.Equal(t, http.StatusMethodNotAllowed, r.status)
	require.Equal(t, apperr.CodeRequestMethodNotAllowed, problem(t, r).Code)
}

func TestCORS_AllowsFrontendAndRejectsForeignUnsafeRequests(t *testing.T) {
	srv := newServer(t)

	r := do(t, srv, http.MethodGet, "/api/v3/catalog/maps", frontend)
	require.Equal(t, frontend, r.header.Get("Access-Control-Allow-Origin"))
	require.Equal(t, "true", r.header.Get("Access-Control-Allow-Credentials"))

	r = do(t, srv, http.MethodPost, "/api/v3/catalog/maps", "https://evil.example")
	require.Equal(t, http.StatusForbidden, r.status)
	require.Equal(t, apperr.CodeAccessOriginRejected, problem(t, r).Code)
}

func TestHealthAndMetrics(t *testing.T) {
	srv := newServer(t)

	r := do(t, srv, http.MethodGet, "/livez", "")
	require.Equal(t, http.StatusOK, r.status)

	r = do(t, srv, http.MethodGet, "/readyz", "")
	require.Equal(t, http.StatusOK, r.status)

	do(t, srv, http.MethodGet, "/api/v3/catalog/maps", "")
	r = do(t, srv, http.MethodGet, "/metrics", "")
	require.Equal(t, http.StatusOK, r.status)
	require.True(t, strings.Contains(string(r.body), `http_requests_total{route="GET /api/v3/catalog/maps",status="200"}`))
}
