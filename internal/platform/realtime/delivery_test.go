// 用途：驗證排隊事件在訂閱失效及重新訂閱後的可見性。

package realtime

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

// controlledWriteContext 在第一次呼叫 Deadline 時暫停，用來卡在版本檢查之後、寫入之前。
// 依賴 context.WithTimeout 會呼叫父 context 的 Deadline。
type controlledWriteContext struct {
	context.Context
	paused  atomic.Bool
	entered chan struct{}
	release chan struct{}
}

func (c *controlledWriteContext) Deadline() (time.Time, bool) {
	if c.paused.CompareAndSwap(false, true) {
		close(c.entered)
		select {
		case <-c.release:
		case <-c.Done():
		}
	}
	return c.Context.Deadline()
}

func TestGateway_AdmittedFramePrecedesRevocationWithoutBlockingReception(t *testing.T) {
	gw, server, client := pausedGatewayConnection(t)
	room := PartyRoom(uuid.New())
	require.NoError(t, gw.trySubscribe(server, room, 0))
	dispatchTestEvent(t, gw, "in-flight", room, "test.private", nil)
	dispatchTestEvent(t, gw, "queued-old", room, "test.private", nil)
	paused := &controlledWriteContext{Context: server.ctx, entered: make(chan struct{}), release: make(chan struct{})}
	server.ctx = paused
	writerDone := make(chan struct{})
	go func() {
		defer close(writerDone)
		gw.writeLoop(server)
	}()
	t.Cleanup(func() {
		server.cancel()
		select {
		case <-writerDone:
		case <-time.After(time.Second):
			t.Error("送出迴圈未結束")
		}
	})
	select {
	case <-paused.entered:
	case <-time.After(time.Second):
		t.Fatal("送出流程未到達版本檢查後的寫入前間隙")
	}
	received := make(chan struct{})
	go func() {
		dispatchTestEvent(t, gw, "revoked", AccountRoom(server.getPrincipal().AccountID), EventSubscriptionRevoked, SubscriptionRevoked{Room: room})
		dispatchTestEvent(t, gw, "end", RoomBroadcast, "test.public", nil)
		close(received)
	}()
	select {
	case <-received:
	case <-time.After(time.Second):
		t.Fatal("單連線尚未開始寫入時，撤銷與其他 Redis 事件接收被阻塞")
	}
	close(paused.release)
	var ids []string
	for {
		var ev WireEvent
		readJSON(t, client, &ev)
		ids = append(ids, ev.ID)
		if ev.ID == "end" {
			break
		}
	}
	require.Equal(t, []string{"in-flight", "revoked", "end"}, ids)
}

func pausedGatewayConnection(t *testing.T) (*Gateway, *clientConn, *websocket.Conn) {
	t.Helper()
	res := newFakeResolver()
	p := principal.Principal{AccountID: uuid.New(), SessionID: uuid.New(), Kind: principal.KindMember}
	res.Set("token", p)
	clk := testkit.NewClock()
	gw, err := NewGateway(GatewayConfig{
		Redis: newDeadRedis(t), Clock: clk, Logger: newTestLogger(), Resolver: res,
		Limiter:     newTestLimiter(clk),
		Authorizers: []RoomAuthorizer{fakeAuthorizer{prefix: "party", fn: func(context.Context, principal.Principal, string) (bool, error) { return true, nil }}},
	})
	require.NoError(t, err)
	accepted := make(chan *websocket.Conn, 1)
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, acceptErr := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if acceptErr != nil {
			return
		}
		defer func() { _ = ws.CloseNow() }()
		accepted <- ws
		<-release
	}))
	client, _, err := dialWS(t, srv.URL, testOrigin, "")
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	c := &clientConn{
		id: uuid.New(), ws: <-accepted, principal: p, sessionToken: "token", ctx: ctx, cancel: cancel,
		sendCh: make(chan outboundFrame, 16), rooms: make(map[string]uint64), closingCh: make(chan struct{}),
	}
	require.True(t, gw.registerConn(c))
	t.Cleanup(func() {
		cancel()
		_ = client.CloseNow()
		_ = c.ws.CloseNow()
		gw.unregisterConn(c)
		gw.wg.Done()
		close(release)
		srv.Close()
	})
	return gw, c, client
}

func dispatchTestEvent(t *testing.T, gw *Gateway, id, room, typ string, data any) {
	t.Helper()
	b, err := json.Marshal(data)
	require.NoError(t, err)
	raw, err := json.Marshal(WireEvent{ID: id, Room: room, Type: typ, Data: b})
	require.NoError(t, err)
	gw.handleRedisEvent(t.Context(), string(raw))
}

func TestGateway_DeduplicatesSubscriptionRevocationsByEventID(t *testing.T) {
	gw, server, _ := pausedGatewayConnection(t)
	room := PartyRoom(uuid.New())
	accountRoom := AccountRoom(server.getPrincipal().AccountID)
	var count int
	for _, step := range []struct {
		id        string
		duplicate bool
	}{
		{"42", false},
		{"42", true},
		{"41", false},
		{"43", false},
		{"42", true},
		{"", false},
		{"", false},
	} {
		require.NoError(t, gw.trySubscribe(server, room, server.subscriptionEpoch))
		dispatchTestEvent(t, gw, step.id, accountRoom, EventSubscriptionRevoked, SubscriptionRevoked{Room: room})
		if step.duplicate {
			require.Contains(t, server.rooms, room, "重複撤銷不能移除新訂閱")
		} else {
			require.NotContains(t, server.rooms, room)
			count++
		}
		require.Equal(t, uint64(count), server.subscriptionEpoch)
		require.Len(t, server.sendCh, count, "只有第一次處理撤銷時才能通知本人")
	}
}

func TestGateway_QueuedPrivateEventsDoNotSurviveSubscriptionChanges(t *testing.T) {
	for _, change := range []string{"revoked", "resync", "unsubscribe"} {
		t.Run(change, func(t *testing.T) {
			gw, server, client := pausedGatewayConnection(t)
			room, other := PartyRoom(uuid.New()), PartyRoom(uuid.New())
			require.NoError(t, gw.trySubscribe(server, room, 0))
			require.NoError(t, gw.trySubscribe(server, other, 0))
			dispatchTestEvent(t, gw, "old-private", room, "test.private", nil)
			dispatchTestEvent(t, gw, "other-private", other, "test.private", nil)
			dispatchTestEvent(t, gw, "public", RoomBroadcast, "test.public", nil)
			switch change {
			case "revoked":
				dispatchTestEvent(t, gw, "revoked", AccountRoom(server.getPrincipal().AccountID), EventSubscriptionRevoked, SubscriptionRevoked{Room: room})
			case "resync":
				gw.HandleResync(t.Context())
			case "unsubscribe":
				gw.handleUnsubscribe(server, clientFrame{Room: room})
			}
			gw.handleSubscribe(server, clientFrame{Room: room})
			dispatchTestEvent(t, gw, "new-private", room, "test.private", nil)
			dispatchTestEvent(t, gw, "end", RoomBroadcast, "test.public", nil)
			done := make(chan struct{})
			go func() {
				defer close(done)
				gw.writeLoop(server)
			}()
			t.Cleanup(func() {
				server.cancel()
				select {
				case <-done:
				case <-time.After(time.Second):
					t.Error("送出迴圈未結束")
				}
			})
			seen := make(map[string]bool)
			for !seen["end"] {
				var ev WireEvent
				readJSON(t, client, &ev)
				seen[ev.ID] = true
			}
			require.False(t, seen["old-private"], "失效前排隊的事件不能因重新訂閱而恢復")
			require.True(t, seen["new-private"])
			require.True(t, seen["public"])
			require.Equal(t, change != "resync", seen["other-private"], "單房撤銷不得丟棄其他房間的排隊事件")
			if change == "revoked" {
				require.True(t, seen["revoked"], "撤銷控制事件仍須送給本人")
			}
		})
	}
}
