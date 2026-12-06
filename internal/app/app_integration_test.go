//go:build integration

// 用途：internal/app 的整合測試（需要真的 PostgreSQL，執行 `make test-integration`）。
// 把整個應用程式組起來啟動 HTTP 伺服器，驗證找不到路由的錯誤格式、
// 安全性標頭、CORS（含每個寫入路由都要求白名單 Origin）、健康檢查與 /metrics 權限。

package app_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/app"
	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/identity/discord"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/config"
	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
	"github.com/tian841224/oneshort-backend/internal/platform/observability"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

const frontend = "https://app.example"

const metricsToken = "test-metrics-token"

// newContainer 在全新的測試資料庫上組出真正的應用程式，設定比照 demo 環境
// （HTTPS 標頭、metrics token），但允許測試用的前端來源。
func newContainer(t *testing.T) *app.Container {
	t.Helper()
	return newContainerWithDiscord(t, discord.NewFake(frontend+"/auth/discord/callback"))
}

func newContainerWithDiscord(t *testing.T, dc identity.DiscordClient) *app.Container {
	t.Helper()
	cfg := config.Config{
		DBConfig: config.DBConfig{
			AppEnv: config.EnvDemo,
			DBURL:  "postgres://unused@localhost/x",
			Environment: config.Environment{
				DB:      config.DBSettings{MaxConns: 4},
				HTTP:    config.HTTPSettings{AllowedOrigins: []string{frontend}, TrustedProxyHops: 1},
				Discord: config.DiscordSettings{RedirectURL: frontend + "/auth/discord/callback"},
			},
		},
		RedisURL:            "redis://unused@localhost/0",
		PINPepper:           "test-pin-pepper",
		DiscordClientID:     "test-discord-client-id",
		DiscordClientSecret: "test-discord-client-secret",
		MetricsBearerToken:  metricsToken,
	}
	require.NoError(t, cfg.Validate())
	c, err := app.Build(context.Background(), app.Platform{
		Config:  cfg,
		Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
		Clock:   testkit.NewClock(),
		Pool:    testkit.NewDB(t),
		Redis:   testkit.NewRedis(t),
		Metrics: observability.NewMetrics(string(cfg.AppEnv)),
		Discord: dc,
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// newServer 用 newContainer 的 HTTP handler 啟動測試伺服器。
func newServer(t *testing.T) *httptest.Server {
	t.Helper()
	h, _, err := newContainer(t).HTTPHandler()
	require.NoError(t, err)
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv
}

// result 是已完整讀取的回應；測試不會留著沒關的 body。
type result struct {
	req    *http.Request
	status int
	header http.Header
	body   []byte
}

func do(t *testing.T, srv *httptest.Server, method, path string, header http.Header) result {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, srv.URL+path, nil)
	require.NoError(t, err)
	for k, v := range header {
		req.Header[k] = v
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

func problem(t *testing.T, r result) httpx.Problem {
	t.Helper()
	require.Equal(t, "application/problem+json", r.header.Get("Content-Type"))
	var p httpx.Problem
	r.decode(t, &p)
	return p
}

func origin(o string) http.Header { return http.Header{"Origin": []string{o}} }

func TestUnknownRoutesReturnContractProblems(t *testing.T) {
	srv := newServer(t)

	r := do(t, srv, http.MethodGet, "/api/v3/nope", nil)

	require.Equal(t, http.StatusNotFound, r.status)
	p := problem(t, r)
	require.Equal(t, apperr.CodeRequestNotFound, p.Code)
	require.Equal(t, r.header.Get("X-Request-ID"), p.RequestID)
}

func TestSecurityHeadersOnEveryResponse(t *testing.T) {
	srv := newServer(t)

	for _, path := range []string{"/api/v3/nope", "/livez", "/readyz"} {
		r := do(t, srv, http.MethodGet, path, nil)

		require.Equal(t, "default-src 'none'; frame-ancestors 'none'", r.header.Get("Content-Security-Policy"), path)
		require.Equal(t, "nosniff", r.header.Get("X-Content-Type-Options"), path)
		require.Equal(t, "max-age=31536000", r.header.Get("Strict-Transport-Security"), path)
	}
}

func TestCORS_AllowsFrontendAndRejectsForeignUnsafeRequests(t *testing.T) {
	srv := newServer(t)

	r := do(t, srv, http.MethodGet, "/api/v3/nope", origin(frontend))
	require.Equal(t, frontend, r.header.Get("Access-Control-Allow-Origin"))
	require.Equal(t, "true", r.header.Get("Access-Control-Allow-Credentials"))

	r = do(t, srv, http.MethodPost, "/api/v3/nope", origin("https://evil.example"))
	require.Equal(t, http.StatusForbidden, r.status)
	require.Equal(t, apperr.CodeAccessOriginRejected, problem(t, r).Code)
	require.Empty(t, r.header.Get("Access-Control-Allow-Origin"))
}

func TestUnsafeMethodsRequireOrigin(t *testing.T) {
	c := newContainer(t)
	h, _, err := c.HTTPHandler()
	require.NoError(t, err)
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	var before int
	require.NoError(t, c.Pool.QueryRow(context.Background(), `SELECT count(*) FROM identity.accounts`).Scan(&before))

	checked := 0
	for _, rt := range c.APIRoutes() {
		if rt.Method == http.MethodGet || rt.Method == http.MethodHead {
			continue
		}
		path := app.APIPrefix + pathParam.ReplaceAllString(rt.Path, "/"+uuid.NewString())
		for name, header := range map[string]http.Header{"no origin": nil, "foreign origin": origin("https://evil.example")} {
			t.Run(rt.Method+" "+rt.Path+" "+name, func(t *testing.T) {
				r := do(t, srv, rt.Method, path, header)

				require.Equal(t, http.StatusForbidden, r.status)
				require.Equal(t, apperr.CodeAccessOriginRejected, problem(t, r).Code)
			})
		}
		checked++
	}

	require.Positive(t, checked, "至少要有一個寫入路由")
	var after int
	require.NoError(t, c.Pool.QueryRow(context.Background(), `SELECT count(*) FROM identity.accounts`).Scan(&after))
	require.Equal(t, before, after, "被拒絕的請求不能寫入任何資料")
}

// pathParam 比對 Gin 路由的路徑參數（例如 /:partyId）。
var pathParam = regexp.MustCompile(`/:[A-Za-z]+`)

func TestHealth_LivezAndReadyz(t *testing.T) {
	srv := newServer(t)

	r := do(t, srv, http.MethodGet, "/livez", nil)
	require.Equal(t, http.StatusOK, r.status)

	r = do(t, srv, http.MethodGet, "/readyz", nil)
	require.Equal(t, http.StatusOK, r.status)
	require.Contains(t, string(r.body), `"status":"ok"`)
}

func TestMetrics_RequiresBearerTokenAndCarriesLabels(t *testing.T) {
	srv := newServer(t)
	do(t, srv, http.MethodGet, "/api/v3/nope", nil)

	r := do(t, srv, http.MethodGet, "/metrics", nil)
	require.Equal(t, http.StatusUnauthorized, r.status)

	r = do(t, srv, http.MethodGet, "/metrics", http.Header{"Authorization": []string{"Bearer wrong"}})
	require.Equal(t, http.StatusUnauthorized, r.status)

	r = do(t, srv, http.MethodGet, "/metrics", http.Header{"Authorization": []string{"Bearer " + metricsToken}})
	require.Equal(t, http.StatusOK, r.status)
	body := string(r.body)
	require.True(t, strings.Contains(body, `http_requests_total{env="demo",method="GET",route="unmatched",service="backend",status="404"} 1`), body)
	require.True(t, strings.Contains(body, `go_goroutines{env="demo",service="backend"}`))
}
