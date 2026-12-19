//go:build integration

// 用途：驗證服務組裝、HTTP 回應與安全性標頭、CORS、健康檢查、監控及排程工作。

package app_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/trace"

	"github.com/tian841224/oneshort-backend/internal/app"
	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/identity/discord"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/config"
	"github.com/tian841224/oneshort-backend/internal/platform/crypto"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
	"github.com/tian841224/oneshort-backend/internal/platform/imagefetch"
	"github.com/tian841224/oneshort-backend/internal/platform/observability"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
	"github.com/tian841224/oneshort-backend/internal/platform/scheduler"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

const frontend = "https://app.example"

const metricsToken = "test-metrics-token"

const testPINPepper = "test-pin-pepper"

// newContainer 在全新的測試資料庫上組出真正的應用程式，設定比照 demo 環境
// （HTTPS 標頭、metrics token），但允許測試用的前端來源。
func newContainer(t *testing.T) *app.Container {
	t.Helper()
	return newContainerWithDiscord(t, discord.NewFake(frontend+"/auth/discord/callback"))
}

func newContainerWithDiscord(t *testing.T, dc identity.DiscordClient) *app.Container {
	t.Helper()
	return newContainerWithClients(t, dc, testkit.NewRedis(t))
}

func newContainerWithClients(t *testing.T, dc identity.DiscordClient, rdb *redis.Client) *app.Container {
	t.Helper()
	return buildTestContainer(t, testPlatform(t, config.EnvDemo, dc, rdb))
}

func testPlatform(t *testing.T, env config.Env, dc identity.DiscordClient, rdb *redis.Client) app.Platform {
	t.Helper()
	cfg := config.Config{
		DBConfig: config.DBConfig{
			AppEnv: env,
			DBURL:  "postgres://unused@localhost/x",
			Environment: config.Environment{
				DB:      config.DBSettings{MaxConns: 4},
				HTTP:    config.HTTPSettings{AllowedOrigins: []string{frontend}, TrustedProxyHops: 1},
				Discord: config.DiscordSettings{RedirectURL: frontend + "/auth/discord/callback"},
			},
		},
		RedisURL:            "redis://unused@localhost/0",
		PINPepper:           testPINPepper,
		PartyPasswordKeys:   "k1:YWFhYWFhYWFhYWFhYWFhYWFhYWFhYWFhYWFhYWFhYWE=",
		DiscordClientID:     "test-discord-client-id",
		DiscordClientSecret: "test-discord-client-secret",
		MetricsBearerToken:  metricsToken,
	}
	return app.Platform{
		Images:      imagefetch.NewFake(),
		Config:      cfg,
		Logger:      slog.New(slog.NewTextHandler(io.Discard, nil)),
		Clock:       testkit.NewClock(),
		Pool:        testkit.NewDB(t),
		Redis:       rdb,
		Metrics:     observability.NewMetrics(string(cfg.AppEnv)),
		Discord:     dc,
		PresenceKey: testPresenceKey(t, rdb),
	}
}

func testPresenceKey(t *testing.T, rdb *redis.Client) string {
	t.Helper()
	key := "test:app:presence:" + uuid.NewString()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		keys, err := rdb.Keys(ctx, key+":*").Result()
		require.NoError(t, err)
		require.NoError(t, rdb.Del(ctx, append(keys, key)...).Err())
	})
	return key
}

func buildTestContainer(t *testing.T, p app.Platform) *app.Container {
	t.Helper()
	require.NoError(t, p.Config.Validate())
	if p.Contract == nil {
		p.Contract = testkit.NewContractChecker(t)
	}
	c, err := app.Build(context.Background(), p)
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

func TestBuild_RejectsIncompleteIdentityDependencies(t *testing.T) {
	base := newContainer(t)
	for name, remove := range map[string]func(*config.Config){
		"pin-pepper":      func(c *config.Config) { c.PINPepper = "" },
		"oauth-signature": func(c *config.Config) { c.DiscordClientSecret = "" },
	} {
		t.Run(name, func(t *testing.T) {
			cfg := base.Config
			remove(&cfg)
			c, err := app.Build(t.Context(), app.Platform{
				Config:      cfg,
				Logger:      base.Logger,
				Clock:       base.Clock,
				Pool:        base.Pool,
				Redis:       base.Redis,
				Metrics:     observability.NewMetrics(string(cfg.AppEnv)),
				Discord:     discord.NewFake(frontend + "/auth/discord/callback"),
				PresenceKey: testPresenceKey(t, base.Redis),
			})
			if c != nil {
				t.Cleanup(func() { _ = c.Close() })
			}
			require.Error(t, err)
			require.Nil(t, c)
		})
	}
}

func TestSecurityHeadersOnEveryResponse(t *testing.T) {
	srv := newServer(t)
	for _, tc := range []struct {
		path   string
		status int
	}{
		{"/api/v3/nope", http.StatusNotFound},
		{"/livez", http.StatusOK},
		{"/readyz", http.StatusOK},
	} {
		t.Run(tc.path, func(t *testing.T) {
			r := do(t, srv, http.MethodGet, tc.path, nil)
			require.Equal(t, tc.status, r.status)
			require.Equal(t, "default-src 'none'; frame-ancestors 'none'", r.header.Get("Content-Security-Policy"))
			require.Equal(t, "nosniff", r.header.Get("X-Content-Type-Options"))
			require.Equal(t, "max-age=31536000", r.header.Get("Strict-Transport-Security"))

			switch tc.path {
			case "/api/v3/nope":
				p := problem(t, r)
				require.Equal(t, apperr.CodeRequestNotFound, p.Code)
				require.Equal(t, r.header.Get("X-Request-ID"), p.RequestID)
			case "/readyz":
				require.Contains(t, string(r.body), `"status":"ok"`)
			}
		})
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

				if rt.Method == http.MethodPost && rt.Path == "/webhooks/telegram" && header == nil {
					require.Equal(t, http.StatusNotFound, r.status)
					require.Equal(t, "MODERATION_TELEGRAM_DISABLED", problem(t, r).Code)
					return
				}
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

func TestHTTPHandler_TracksDatabaseTimeOnlyForAPIRequests(t *testing.T) {
	p := testPlatform(t, config.EnvDemo, discord.NewFake(frontend+"/auth/discord/callback"), testkit.NewRedis(t))
	tracer, record := testkit.NewTraceRecorder(t)
	p.Tracer = tracer
	h, _, err := buildTestContainer(t, p).HTTPHandler()
	require.NoError(t, err)
	srv := httptest.NewServer(h)
	defer srv.Close()
	require.Equal(t, http.StatusOK, do(t, srv, http.MethodGet, "/readyz", nil).status)
	require.Empty(t, record.Ended())

	require.Equal(t, http.StatusOK, do(t, srv, http.MethodGet, "/api/v3/catalog/maps", nil).status)
	spans := record.Ended()
	require.GreaterOrEqual(t, len(spans), 2)
	root := spans[len(spans)-1]
	require.Equal(t, trace.SpanKindServer, root.SpanKind())
	require.Equal(t, "GET /api/v3/catalog/maps", root.Name())
	for _, s := range spans[:len(spans)-1] {
		require.Equal(t, trace.SpanKindClient, s.SpanKind())
		require.Equal(t, "PostgreSQL", s.Name())
		require.Equal(t, root.SpanContext().SpanID(), s.Parent().SpanID())
	}
}

func TestContainer_JobsRegisterAndExecuteInScheduler(t *testing.T) {
	c := newContainer(t)
	jobs := c.Jobs()
	names := make([]string, 0, len(jobs))
	for _, j := range jobs {
		names = append(names, j.Name)
	}
	require.ElementsMatch(t, []string{
		"platform.outbox-dispatch",
		"platform.outbox-retention",
		"platform.idempotency-retention",
		"identity.guest-expiry",
		"identity.guest-purge",
		"identity.session-purge",
		"identity.auth-cleanup",
		"messaging.notification-retention",
		"messaging.chat-retention",
		"party.password-grant-retention",
		"party.lifecycle-sweep",
		"guild.weekly-match",
		"moderation.telegram-update-retention",
		"stats.online-broadcast",
		"stats.daily-snapshot",
	}, names)

	ctx := context.Background()
	clk := c.Clock.(*testkit.Clock)
	now := clk.Now()

	guestID := uuid.Must(uuid.NewV7())
	_, err := c.Pool.Exec(ctx, `INSERT INTO identity.accounts (id, kind, created_at) VALUES ($1, 'GUEST', $2)`, guestID, now)
	require.NoError(t, err)

	alreadyExpiredGuestID := uuid.Must(uuid.NewV7())
	_, err = c.Pool.Exec(ctx, `INSERT INTO identity.accounts (id, kind, created_at, guest_expired_at) VALUES ($1, 'GUEST', $2, $3)`,
		alreadyExpiredGuestID, now.Add(-2*time.Hour), now.Add(-time.Minute))
	require.NoError(t, err)

	srcID, dstID := uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7())
	for _, id := range []uuid.UUID{srcID, dstID} {
		_, err := c.Pool.Exec(ctx, `INSERT INTO identity.accounts (id, kind, created_at) VALUES ($1, 'MEMBER', $2)`, id, now)
		require.NoError(t, err)
	}
	oldSessionID := uuid.Must(uuid.NewV7())
	_, oldSessHash, err := crypto.NewToken()
	require.NoError(t, err)
	_, err = c.Pool.Exec(ctx, `
		INSERT INTO identity.sessions (id, token_hash, account_id, created_at, last_seen_at, expires_at, absolute_expires_at)
		VALUES ($1, $2, $3, $4, $4, $5, $6)`,
		oldSessionID, oldSessHash, srcID, now.Add(-40*24*time.Hour), now.Add(-8*24*time.Hour), now.Add(50*24*time.Hour),
	)
	require.NoError(t, err)

	_, tokenHash, err := crypto.NewToken()
	require.NoError(t, err)
	_, err = c.Pool.Exec(ctx, `
		INSERT INTO identity.merge_intents (token_hash, source_account_id, target_account_id, expires_at)
		VALUES ($1, $2, $3, $4)`,
		tokenHash, srcID, dstID, now.Add(-time.Minute),
	)
	require.NoError(t, err)

	// 準備一筆待派送 outbox 事件與一筆超過 3 天保留期的歷史事件。
	require.NoError(t, c.Tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		return c.Outbox.Enqueue(ctx, tx, realtime.Event{
			Room: "lobby",
			Type: "system.notice",
			Data: map[string]string{"text": "hello"},
		})
	}))
	_, err = c.Pool.Exec(ctx, `
		INSERT INTO platform.outbox_events (room, type, data, created_at, published_at)
		VALUES ('lobby', 'system.old', '{}', $1, $1)`,
		now.Add(-4*24*time.Hour),
	)
	require.NoError(t, err)

	s, err := scheduler.New(
		c.Pool, c.Clock, c.Logger, c.Metrics, jobs,
		scheduler.WithLockKey(time.Now().UnixNano()),
		scheduler.WithRetryInterval(20*time.Millisecond),
	)
	require.NoError(t, err)

	runCtx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- s.Run(runCtx) }()

	require.Eventually(t, func() bool {
		var expiredAt *time.Time
		err := c.Pool.QueryRow(ctx, `SELECT guest_expired_at FROM identity.accounts WHERE id = $1`, guestID).Scan(&expiredAt)
		if err != nil {
			if !errors.Is(err, pgx.ErrNoRows) {
				return false
			}
			// guest-expiry 標記過期後，guest-purge 可能在同一次啟動週期內緊接著將它刪除。
		} else if expiredAt == nil {
			return false
		}
		var alreadyExpiredExists bool
		if err := c.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM identity.accounts WHERE id = $1)`, alreadyExpiredGuestID).Scan(&alreadyExpiredExists); err != nil || alreadyExpiredExists {
			return false
		}
		var oldSessExists bool
		if err := c.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM identity.sessions WHERE id = $1)`, oldSessionID).Scan(&oldSessExists); err != nil || oldSessExists {
			return false
		}
		var jobSucceeded bool
		if err := c.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM platform.job_runs WHERE job = 'identity.session-purge' AND status = 'SUCCEEDED')`).Scan(&jobSucceeded); err != nil || !jobSucceeded {
			return false
		}
		var intentExists bool
		if err := c.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM identity.merge_intents WHERE token_hash = $1)`, tokenHash).Scan(&intentExists); err != nil || intentExists {
			return false
		}
		var pendingOutbox int64
		if err := c.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM platform.outbox_events WHERE published_at IS NULL`).Scan(&pendingOutbox); err != nil || pendingOutbox > 0 {
			return false
		}
		var oldOutboxExists bool
		if err := c.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM platform.outbox_events WHERE type = 'system.old')`).Scan(&oldOutboxExists); err != nil || oldOutboxExists {
			return false
		}
		var outboxRetentionOK bool
		if err := c.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM platform.job_runs WHERE job = 'platform.outbox-retention' AND status = 'SUCCEEDED')`).Scan(&outboxRetentionOK); err != nil || !outboxRetentionOK {
			return false
		}
		return true
	}, 5*time.Second, 20*time.Millisecond)

	stop()
	require.NoError(t, <-done)
}
