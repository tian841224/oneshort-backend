// 用途：驗證排隊事件在訂閱失效及重新訂閱後的可見性。

package realtime

import (
	"context"
	"encoding/json"
	"net"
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

// 握手完成後才啟用，讓第一個通過訂閱版本檢查的事件停在實際寫入處。
type pausedWriteListener struct {
	net.Listener
	armed   atomic.Bool
	entered chan struct{}
	release <-chan struct{}
}

func (l *pausedWriteListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &pausedWriteConn{Conn: conn, listener: l}, nil
}

type pausedWriteConn struct {
	net.Conn
	listener *pausedWriteListener
}

func (c *pausedWriteConn) Write(p []byte) (int, error) {
	if c.listener.armed.CompareAndSwap(true, false) {
		close(c.listener.entered)
		<-c.listener.release
	}
	return c.Conn.Write(p)
}

func TestGateway_AdmittedFramePrecedesRevocationWithoutBlockingReception(t *testing.T) {
	pause, release := context.WithCancel(t.Context())
	defer release()
	listener := &pausedWriteListener{entered: make(chan struct{}), release: pause.Done()}
	gw, server, client := gatewayConnectionWithListener(t, listener)
	room := PartyRoom(uuid.New())
	require.NoError(t, gw.trySubscribe(server, room, 0, 0))
	dispatchTestEvent(t, gw, "in-flight", room, "test.private", nil)
	dispatchTestEvent(t, gw, "queued-old", room, "test.private", nil)
	listener.armed.Store(true)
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
	case <-listener.entered:
	case <-time.After(time.Second):
		t.Fatal("在途事件未到達連線寫入處")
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
		t.Fatal("單連線寫入暫停時，撤銷與其他 Redis 事件接收被阻塞")
	}
	release()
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
	return gatewayConnectionWithListener(t, nil)
}

func gatewayConnectionWithListener(t *testing.T, listener *pausedWriteListener) (*Gateway, *clientConn, *websocket.Conn) {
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
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, acceptErr := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if acceptErr != nil {
			return
		}
		defer func() { _ = ws.CloseNow() }()
		accepted <- ws
		<-release
	}))
	if listener != nil {
		listener.Listener = srv.Listener
		srv.Listener = listener
	}
	srv.Start()
	client, _, err := dialWS(t, srv.URL, testOrigin, "")
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	c := &clientConn{
		id: uuid.New(), ws: <-accepted, principal: p, sessionToken: "token", ctx: ctx, cancel: cancel,
		sendCh: make(chan outboundFrame, 16), rooms: make(map[string]roomSubscription), closingCh: make(chan struct{}),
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

func TestGateway_ChatSubscriptionAfterID(t *testing.T) {
	gw, server, _ := pausedGatewayConnection(t)
	room := PartyChatRoom(uuid.New())
	require.NoError(t, gw.trySubscribe(server, room, 0, 100))
	for _, id := range []string{"", "invalid", "99", "100", "101"} {
		dispatchTestEvent(t, gw, id, room, "test.private", nil)
	}
	require.Len(t, server.sendCh, 1)
	frame := <-server.sendCh
	var ev WireEvent
	require.NoError(t, json.Unmarshal(frame.payload, &ev))
	require.Equal(t, "101", ev.ID)
	require.Equal(t, server.rooms[room].version, frame.version)

	// 重新入隊時先前排入佇列的事件失效。較舊的授權結果也不能把讀取起點往前移。
	require.NoError(t, gw.trySubscribe(server, room, 0, 102))
	require.NotEqual(t, frame.version, server.rooms[room].version)
	require.NoError(t, gw.trySubscribe(server, room, 0, 100))
	dispatchTestEvent(t, gw, "102", room, "test.private", nil)
	require.Empty(t, server.sendCh)
	dispatchTestEvent(t, gw, "103", room, "test.private", nil)
	require.Len(t, server.sendCh, 1)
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
		require.NoError(t, gw.trySubscribe(server, room, server.subscriptionEpoch, 0))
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
			require.NoError(t, gw.trySubscribe(server, room, 0, 0))
			require.NoError(t, gw.trySubscribe(server, other, 0, 0))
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
