//go:build integration

// 用途：以真實 Redis 驗證 WebSocket 存活連線在租約遺失或降級恢復後仍受連線上限約束。

package realtime_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/platform/ratelimit"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func TestGateway_ConnLimitRestoresLocalLeasesBeforeUpgrade(t *testing.T) {
	rdb := testkit.NewRedis(t)
	clk := testkit.NewClock()
	p := principal.Principal{AccountID: uuid.New(), Kind: principal.KindMember, SessionID: uuid.New()}
	prefix := "test:ws:restore:" + uuid.NewString() + ":"
	key := prefix + "acct:" + p.AccountID.String()
	t.Cleanup(func() { _ = rdb.Del(context.Background(), key).Err() })

	gw := connLimitGateway(t, rdb, clk, p, prefix, time.Hour)
	srv := httptest.NewServer(gw)
	t.Cleanup(srv.Close)
	for range 2 {
		c, status, err := connLimitDial(t, srv.URL)
		require.NoError(t, err)
		require.Equal(t, http.StatusSwitchingProtocols, status)
		t.Cleanup(func() { _ = c.CloseNow() })
	}
	require.NoError(t, rdb.Del(t.Context(), key).Err())

	c, status, err := connLimitDial(t, srv.URL)
	if c != nil {
		t.Cleanup(func() { _ = c.CloseNow() })
	}
	require.Error(t, err)
	require.Equal(t, http.StatusTooManyRequests, status)
	require.Equal(t, int64(2), rdb.ZCard(t.Context(), key).Val())
	require.Positive(t, rdb.PTTL(t.Context(), key).Val())
}

func TestGateway_ConnLimitRestoresExpiredLeasesOnHeartbeat(t *testing.T) {
	rdb := testkit.NewRedis(t)
	clk := testkit.NewClock()
	p := principal.Principal{AccountID: uuid.New(), Kind: principal.KindMember, SessionID: uuid.New()}
	prefix := "test:ws:heartbeat:" + uuid.NewString() + ":"
	key := prefix + "acct:" + p.AccountID.String()
	t.Cleanup(func() { _ = rdb.Del(context.Background(), key).Err() })

	gw := connLimitGateway(t, rdb, clk, p, prefix, 20*time.Millisecond)
	srv := httptest.NewServer(gw)
	t.Cleanup(srv.Close)
	for range 2 {
		c, _, err := connLimitDial(t, srv.URL)
		require.NoError(t, err)
		t.Cleanup(func() { _ = c.CloseNow() })
		c.CloseRead(t.Context())
	}
	clk.Advance(2 * realtime.DefaultConnLeaseTTL)
	require.NoError(t, rdb.Del(t.Context(), key).Err())
	require.Eventually(t, func() bool {
		return rdb.ZCard(t.Context(), key).Val() == 2
	}, 3*time.Second, 10*time.Millisecond)

	c, status, err := connLimitDial(t, srv.URL)
	if c != nil {
		t.Cleanup(func() { _ = c.CloseNow() })
	}
	require.Error(t, err)
	require.Equal(t, http.StatusTooManyRequests, status)
}

func TestGateway_ConnLimitRestoresFallbackLeasesBeforeUpgrade(t *testing.T) {
	rdb := testkit.NewRedis(t)
	clk := testkit.NewClock()
	p := principal.Principal{AccountID: uuid.New(), Kind: principal.KindMember, SessionID: uuid.New()}
	prefix := "test:ws:fallback:" + uuid.NewString() + ":"
	key := prefix + "acct:" + p.AccountID.String()
	t.Cleanup(func() { _ = rdb.Del(context.Background(), key).Err() })

	var available atomic.Bool
	opts := *rdb.Options()
	opts.MaxRetries = -1
	opts.Dialer = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if !available.Load() {
			return nil, errors.New("測試 Redis 連線暫時中斷")
		}
		return (&net.Dialer{Timeout: time.Second}).DialContext(ctx, network, addr)
	}
	recovering := redis.NewClient(&opts)
	t.Cleanup(func() { _ = recovering.Close() })
	gw := connLimitGateway(t, recovering, clk, p, prefix, time.Hour)
	srv := httptest.NewServer(gw)
	t.Cleanup(srv.Close)
	for range 2 {
		c, _, err := connLimitDial(t, srv.URL)
		require.NoError(t, err)
		t.Cleanup(func() { _ = c.CloseNow() })
	}
	available.Store(true)
	clk.Advance(6 * time.Second)
	c, status, err := connLimitDial(t, srv.URL)
	if c != nil {
		t.Cleanup(func() { _ = c.CloseNow() })
	}
	require.Error(t, err)
	require.Equal(t, http.StatusTooManyRequests, status)
	require.Equal(t, int64(2), rdb.ZCard(t.Context(), key).Val())
	require.Positive(t, rdb.PTTL(t.Context(), key).Val())
}

func TestGateway_ConnLimitClosesExcessFallbackConnectionsAfterRecovery(t *testing.T) {
	rdb := testkit.NewRedis(t)
	clk := testkit.NewClock()
	p := principal.Principal{AccountID: uuid.New(), Kind: principal.KindMember, SessionID: uuid.New()}
	prefix := "test:ws:excess:" + uuid.NewString() + ":"
	key := prefix + "acct:" + p.AccountID.String()
	t.Cleanup(func() { _ = rdb.Del(context.Background(), key).Err() })

	var available atomic.Bool
	var closed atomic.Int32
	var wrongCode atomic.Int32
	var servers []*httptest.Server
	for range 2 {
		opts := *rdb.Options()
		opts.MaxRetries = -1
		opts.Dialer = func(ctx context.Context, network, addr string) (net.Conn, error) {
			if !available.Load() {
				return nil, errors.New("測試 Redis 連線暫時中斷")
			}
			return (&net.Dialer{Timeout: time.Second}).DialContext(ctx, network, addr)
		}
		recovering := redis.NewClient(&opts)
		t.Cleanup(func() { _ = recovering.Close() })
		gw := connLimitGateway(t, recovering, clk, p, prefix, 20*time.Millisecond)
		srv := httptest.NewServer(gw)
		t.Cleanup(srv.Close)
		servers = append(servers, srv)
		for range 2 {
			c, _, err := connLimitDial(t, srv.URL)
			require.NoError(t, err)
			t.Cleanup(func() { _ = c.CloseNow() })
			go func() {
				_, _, err := c.Read(t.Context())
				if websocket.CloseStatus(err) != realtime.CloseSendBufferFull {
					wrongCode.Add(1)
				}
				closed.Add(1)
			}()
		}
	}

	available.Store(true)
	clk.Advance(6 * time.Second)
	require.Eventually(t, func() bool {
		return closed.Load() == 2 && rdb.ZCard(t.Context(), key).Val() == 2
	}, 5*time.Second, 10*time.Millisecond)
	require.Zero(t, wrongCode.Load())
	for _, srv := range servers {
		c, status, err := connLimitDial(t, srv.URL)
		if c != nil {
			t.Cleanup(func() { _ = c.CloseNow() })
		}
		require.Error(t, err)
		require.Equal(t, http.StatusTooManyRequests, status)
	}
}

func connLimitGateway(t *testing.T, rdb *redis.Client, clk *testkit.Clock, p principal.Principal, prefix string, ping time.Duration) *realtime.Gateway {
	t.Helper()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	gw, err := realtime.NewGateway(realtime.GatewayConfig{
		Redis:              rdb,
		Clock:              clk,
		Logger:             logger,
		Resolver:           staticResolver{tokens: map[string]principal.Principal{"tok-limit": p}},
		Limiter:            ratelimit.New(rdb, clk, logger, ratelimit.Hooks{}),
		AllowedOrigins:     []string{"http://localhost:3000"},
		ConnLimitPrefix:    prefix,
		MaxConnsPerAccount: 2,
		PingInterval:       ping,
		PongTimeout:        time.Second,
	})
	require.NoError(t, err)
	return gw
}

func connLimitDial(t *testing.T, baseURL string) (*websocket.Conn, int, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	c, resp, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(baseURL, "http")+"/ws", &websocket.DialOptions{
		HTTPHeader: http.Header{"Origin": {"http://localhost:3000"}, "Cookie": {"oneshort_session=tok-limit"}},
	})
	status := 0
	if resp != nil {
		status = resp.StatusCode
		if resp.Body != nil {
			_ = resp.Body.Close()
		}
	}
	return c, status, err
}
