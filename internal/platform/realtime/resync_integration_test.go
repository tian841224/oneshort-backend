//go:build integration

// 用途：以真 Redis 驗證恢復期間 events 與 control 接收仍可繼續。

package realtime_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/platform/ratelimit"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

type blockingResyncResolver struct {
	staticResolver
	blocked atomic.Bool
	started chan struct{}
	release chan struct{}
}

func (r *blockingResyncResolver) Resolve(ctx context.Context, token string) (principal.Principal, error) {
	if !r.blocked.Load() {
		return r.staticResolver.Resolve(ctx, token)
	}
	select {
	case r.started <- struct{}{}:
	default:
	}
	select {
	case <-ctx.Done():
		return principal.Principal{}, ctx.Err()
	case <-r.release:
		return principal.Principal{}, errors.New("session 查詢已停止")
	}
}

func TestGateway_ResyncDoesNotBlockRedisReceivers(t *testing.T) {
	const origin = "http://localhost:3000"
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	readEvent := func(t *testing.T, client *websocket.Conn) realtime.WireEvent {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		_, raw, err := client.Read(ctx)
		require.NoError(t, err)
		var event realtime.WireEvent
		require.NoError(t, json.Unmarshal(raw, &event))
		return event
	}
	for _, source := range []string{"events", "control"} {
		t.Run(source, func(t *testing.T) {
			rdb := testkit.NewRedis(t)
			clk := testkit.NewClock()
			p := principal.Principal{AccountID: uuid.New(), SessionID: uuid.New(), Kind: principal.KindMember}
			res := &blockingResyncResolver{
				staticResolver: staticResolver{tokens: map[string]principal.Principal{"token": p}},
				started:        make(chan struct{}, 4), release: make(chan struct{}),
			}
			channel := "test:resync:" + uuid.NewString()
			gw, err := realtime.NewGateway(realtime.GatewayConfig{
				Redis: rdb, Clock: clk, Logger: logger, Resolver: res,
				Limiter:        ratelimit.New(rdb, clk, logger, ratelimit.Hooks{}),
				AllowedOrigins: []string{origin}, EventsChannel: channel,
				ConnLimitPrefix: "test:resync:conn:" + uuid.NewString(), PingInterval: time.Hour,
			})
			require.NoError(t, err)
			srv := httptest.NewServer(gw)
			defer srv.Close()
			dialCtx, stopDial := context.WithTimeout(t.Context(), 3*time.Second)
			client, response, err := websocket.Dial(dialCtx, "ws"+strings.TrimPrefix(srv.URL, "http")+"/ws", &websocket.DialOptions{
				HTTPHeader: http.Header{"Origin": []string{origin}, "Cookie": []string{"oneshort_session=token"}},
			})
			stopDial()
			if response != nil && response.Body != nil {
				_ = response.Body.Close()
			}
			require.NoError(t, err)
			defer func() { _ = client.CloseNow() }()
			ctx, cancel := context.WithCancel(t.Context())
			var wg sync.WaitGroup
			defer func() {
				cancel()
				close(res.release)
				closeCtx, stop := context.WithTimeout(context.Background(), time.Second)
				defer stop()
				gw.Close(closeCtx)
				wg.Wait()
			}()
			control := realtime.NewControl(rdb, logger)
			ready := make(chan struct{})
			var readyOnce sync.Once
			wg.Go(func() {
				_ = control.Run(ctx, realtime.ControlHandlers{
					Reset:        func() { readyOnce.Do(func() { close(ready) }) },
					SystemResync: func() { gw.HandleResync(ctx) }, SessionRevoked: gw.CloseSession,
				})
			})
			select {
			case <-ready:
			case <-time.After(time.Second):
				t.Fatal("控制頻道未就緒")
			}
			if source == "events" {
				res.blocked.Store(true)
			}
			wg.Go(func() { _ = gw.Run(ctx) })
			if source == "control" {
				initial := readEvent(t, client)
				require.Equal(t, realtime.EventSystemResync, initial.Type)
				res.blocked.Store(true)
				require.NoError(t, control.PublishSystemResync(ctx))
			}
			select {
			case <-res.started:
			case <-time.After(time.Second):
				t.Fatal("未開始阻塞的 session 驗證")
			}
			publisher := realtime.NewPublisher(rdb, clk, logger, nil, realtime.WithPublisherChannel(channel))
			publisher.PublishDirect(ctx, realtime.DirectEvent{ID: "live", Room: realtime.RoomBroadcast, Type: "test.live"})
			live := readEvent(t, client)
			require.Equal(t, "live", live.ID)
			require.NoError(t, control.PublishSessionRevoked(ctx, p.SessionID))
			readCtx, stop := context.WithTimeout(ctx, time.Second)
			defer stop()
			_, _, err = client.Read(readCtx)
			require.Equal(t, realtime.CloseSessionRevoked, websocket.CloseStatus(err), "恢復期間仍須即時接收 session 撤銷")
		})
	}
}
