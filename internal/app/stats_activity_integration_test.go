//go:build integration

// 用途：驗證業務請求只留下日期記號，並確認同一服務的 WebSocket、API 與排程共用隔離的統計資料。

package app_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/app"
	"github.com/tian841224/oneshort-backend/internal/identity/discord"
	"github.com/tian841224/oneshort-backend/internal/platform/config"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func TestStatsActivity_MatchedBusinessRequestsOnly(t *testing.T) {
	p := testPlatform(t, config.EnvLocal, discord.NewFake(frontend+"/auth/discord/callback"), testkit.NewRedis(t))
	c := buildTestContainer(t, p)
	ctx := t.Context()
	clk := c.Clock.(*testkit.Clock)
	key := p.PresenceKey
	day, next := key+":daily:2026-12-07", key+":daily:2026-12-08"
	h, _, err := c.HTTPHandler()
	require.NoError(t, err)
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	header := origin(frontend)
	header.Set("Access-Control-Request-Method", "GET")
	do(t, srv, http.MethodOptions, app.APIPrefix+"/stats/online", header)
	for _, path := range []string{"/livez", "/readyz", "/metrics", "/ws", app.APIPrefix + "/unknown", app.APIPrefix + "/stats/summary"} {
		do(t, srv, http.MethodGet, path, nil)
	}
	for _, path := range []string{"/dev/sessions", "/webhooks/telegram", "/stats/online"} {
		do(t, srv, http.MethodPost, app.APIPrefix+path, origin(frontend))
	}
	n, err := c.Redis.Exists(ctx, day).Result()
	require.NoError(t, err)
	require.Zero(t, n)
	clk.Set(time.Date(2026, 12, 7, 15, 59, 59, 0, time.UTC))
	r := do(t, srv, http.MethodGet, app.APIPrefix+"/me", nil)
	require.Equal(t, http.StatusUnauthorized, r.status)
	check := func(k string) {
		t.Helper()
		fields, err := c.Redis.HGetAll(ctx, k).Result()
		require.NoError(t, err)
		require.Equal(t, map[string]string{"activity": "1"}, fields)
	}
	check(day)
	clk.Advance(time.Second)
	for range 4 {
		r = do(t, srv, http.MethodGet, app.APIPrefix+"/stats/online", nil)
		require.Equal(t, http.StatusOK, r.status)
	}
	check(next)
	check(day)
}

func TestStatsActivity_IsolatesWebSocketsAndDailySnapshots(t *testing.T) {
	first, firstServer := newRealtimeAppServer(t)
	second, secondServer := newRealtimeAppServer(t)
	startGatewayAndOutbox(t, first, false)
	dialTestWS(t, firstServer, "")
	require.Eventually(t, func() bool {
		return getOnlineCountHTTP(t, firstServer, "") == 1
	}, 3*time.Second, 20*time.Millisecond)
	require.Zero(t, getOnlineCountHTTP(t, secondServer, ""))

	requireDailyPeak(t, first, 1)
	requireDailyPeak(t, second, 0)
}

func TestStatsActivity_CountsEachTabOfOneMember(t *testing.T) {
	c, srv := newRealtimeAppServer(t)
	startGatewayAndOutbox(t, c, false)
	s := identityServer{srv: srv}
	member := s.quickLoginMember(t, "STAT01", 50)
	first := dialTestWS(t, srv, member.token)
	second := dialTestWS(t, srv, member.token)
	waitForCount := func(want int64) {
		t.Helper()
		require.Eventually(t, func() bool {
			return getOnlineCountHTTP(t, srv, "") == want
		}, 3*time.Second, 20*time.Millisecond)
	}
	waitForCount(2)
	require.NoError(t, first.Close(websocket.StatusNormalClosure, ""))
	waitForCount(1)
	require.NoError(t, second.Close(websocket.StatusNormalClosure, ""))
	waitForCount(0)
	requireDailyPeak(t, c, 2)
}

func requireDailyPeak(t *testing.T, c *app.Container, want int) {
	t.Helper()
	fire := time.Date(2026, 12, 7, 16, 0, 30, 0, time.UTC)
	c.Clock.(*testkit.Clock).Set(fire)
	for _, job := range c.Jobs() {
		if job.Name == "stats.daily-snapshot" {
			require.NoError(t, job.Run(t.Context(), fire))
		}
	}
	var got int
	require.NoError(t, c.Pool.QueryRow(t.Context(), `SELECT peak_online FROM stats.daily_stats WHERE day='2026-12-07'`).Scan(&got))
	require.Equal(t, want, got)
}
