//go:build integration

// 用途：WebSocket Gateway 與真實 Redis（rt:events、rt:control、跨實例連線上限）的整合測試。

package realtime_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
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

type staticResolver struct {
	tokens map[string]principal.Principal
}

func (r staticResolver) Resolve(_ context.Context, token string) (principal.Principal, error) {
	return r.tokens[token], nil
}

func (r staticResolver) Touch(context.Context, uuid.UUID) (principal.Extension, error) {
	return principal.Extension{}, nil
}

type allowAllAuthorizer struct{ prefix string }

func (a allowAllAuthorizer) Prefix() string { return a.prefix }
func (a allowAllAuthorizer) Authorize(context.Context, principal.Principal, string) (realtime.RoomAccess, error) {
	return realtime.RoomAccess{Allowed: true}, nil
}

func TestGateway_RedisEventsCrossInstanceAndConnLimit(t *testing.T) {
	rdb := testkit.NewRedis(t)
	clk := testkit.NewClock()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	acctID := uuid.New()
	sessID := uuid.New()
	res := staticResolver{
		tokens: map[string]principal.Principal{
			"tok-int": {AccountID: acctID, Kind: principal.KindMember, SessionID: sessID},
		},
	}

	eventsCh := "test:rt:events:" + uuid.NewString()
	connPrefix := "test:ws:conn:" + uuid.NewString() + ":"

	newGW := func() *realtime.Gateway {
		gw, err := realtime.NewGateway(realtime.GatewayConfig{
			Redis:              rdb,
			Clock:              clk,
			Logger:             logger,
			Resolver:           res,
			Limiter:            ratelimit.New(rdb, clk, logger, ratelimit.Hooks{}),
			AllowedOrigins:     []string{"http://localhost:3000"},
			EventsChannel:      eventsCh,
			ConnLimitPrefix:    connPrefix,
			MaxConnsPerAccount: 2,
			Authorizers:        []realtime.RoomAuthorizer{allowAllAuthorizer{prefix: "party"}},
		})
		require.NoError(t, err)
		return gw
	}

	gw1 := newGW()
	gw2 := newGW()

	srv1 := httptest.NewServer(gw1)
	defer srv1.Close()
	srv2 := httptest.NewServer(gw2)
	defer srv2.Close()

	dial := func(baseURL string) (*websocket.Conn, int, error) {
		wsURL := "ws" + strings.TrimPrefix(baseURL, "http") + "/ws"
		hdr := http.Header{
			"Origin": []string{"http://localhost:3000"},
			"Cookie": []string{"oneshort_session=tok-int"},
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		c, resp, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: hdr})
		status := 0
		if resp != nil {
			status = resp.StatusCode
			if resp.Body != nil {
				_ = resp.Body.Close()
			}
		}
		return c, status, err
	}

	// 跨兩個實例各建一條連線（合計 2 條達上限），第 3 條被擋下回 429。
	c1, _, err := dial(srv1.URL)
	require.NoError(t, err)
	defer func() { _ = c1.CloseNow() }()

	c2, _, err := dial(srv2.URL)
	require.NoError(t, err)
	defer func() { _ = c2.CloseNow() }()

	_, status, err := dial(srv1.URL)
	require.Error(t, err)
	require.Equal(t, http.StatusTooManyRequests, status)

	runCtx, stopRun := context.WithCancel(context.Background())
	done1 := make(chan struct{})
	done2 := make(chan struct{})
	go func() {
		defer close(done1)
		_ = gw1.Run(runCtx)
	}()
	go func() {
		defer close(done2)
		_ = gw2.Run(runCtx)
	}()
	defer func() {
		stopRun()
		<-done1
		<-done2
	}()
	for _, c := range []*websocket.Conn{c1, c2} {
		rctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_, raw, err := c.Read(rctx)
		cancel()
		require.NoError(t, err)
		var ev realtime.WireEvent
		require.NoError(t, json.Unmarshal(raw, &ev))
		require.Equal(t, realtime.EventSystemResync, ev.Type)
	}

	// 兩條連線都訂閱同一個房間，透過 Publisher.PublishDirect 發布事件，兩邊都應即時收到。
	room := realtime.PartyRoom(uuid.New())
	subPayload, _ := json.Marshal(map[string]string{"op": "subscribe", "ref": "s1", "room": room})
	for _, c := range []*websocket.Conn{c1, c2} {
		require.NoError(t, c.Write(context.Background(), websocket.MessageText, subPayload))
		_, raw, err := c.Read(context.Background())
		require.NoError(t, err)
		require.Contains(t, string(raw), `"op":"ack"`)
	}

	pub := realtime.NewPublisher(rdb, clk, logger, nil, realtime.WithPublisherChannel(eventsCh))
	pub.PublishDirect(context.Background(), realtime.DirectEvent{
		ID:   "msg-1",
		Room: room,
		Type: "chat.message_created",
		Data: map[string]string{"body": "hello cross-instance"},
	})

	for _, c := range []*websocket.Conn{c1, c2} {
		rctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_, raw, err := c.Read(rctx)
		cancel()
		require.NoError(t, err)
		var ev realtime.WireEvent
		require.NoError(t, json.Unmarshal(raw, &ev))
		require.Equal(t, "msg-1", ev.ID)
		require.Equal(t, room, ev.Room)
		require.Equal(t, "chat.message_created", ev.Type)
	}
}
