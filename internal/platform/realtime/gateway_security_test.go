// 用途：驗證 WebSocket session 失效、訂閱撤銷競態與無效 cookie 防洪。

package realtime

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/crypto"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/platform/ratelimit"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

type pausedHandshakeWriter struct {
	http.ResponseWriter
	ctx     context.Context
	flushed chan struct{}
	release chan struct{}
}

func (w *pausedHandshakeWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, rw, err := w.ResponseWriter.(http.Hijacker).Hijack()
	if err != nil {
		return nil, nil, err
	}
	if err := rw.Flush(); err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	close(w.flushed)
	select {
	case <-w.release:
	case <-w.ctx.Done():
	}
	return conn, rw, nil
}

func TestGateway_SessionVerificationTimePrecedesHandshakeResponse(t *testing.T) {
	res := newFakeResolver()
	res.Set("token", principal.Principal{AccountID: uuid.New(), SessionID: uuid.New(), Kind: principal.KindMember})
	clk := testkit.NewClock()
	gw, err := NewGateway(GatewayConfig{
		Redis: newDeadRedis(t), Clock: clk, Logger: newTestLogger(), Resolver: res,
		Limiter: newTestLimiter(clk), AllowedOrigins: []string{testOrigin}, PingInterval: 20 * time.Millisecond, PongTimeout: time.Second,
	})
	require.NoError(t, err)
	flushed, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gw.ServeHTTP(&pausedHandshakeWriter{ResponseWriter: w, ctx: t.Context(), flushed: flushed, release: release}, r)
	}))
	t.Cleanup(srv.Close)
	conn, _, err := dialWS(t, srv.URL, testOrigin, "token")
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.CloseNow() })
	select {
	case <-flushed:
	case <-time.After(time.Second):
		t.Fatal("升級回應未送出")
	}
	res.Revoke("token")
	clk.Advance(DefaultSessionVerifyInterval)
	unblock()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	_, _, err = conn.Read(ctx)
	require.Equal(t, CloseSessionRevoked, websocket.CloseStatus(err))
}

type countingSessionResolver struct {
	*fakeResolver
	resolved atomic.Int32
}

func (r *countingSessionResolver) Resolve(ctx context.Context, token string) (principal.Principal, error) {
	r.resolved.Add(1)
	return r.fakeResolver.Resolve(ctx, token)
}

type blockingSessionResolver struct {
	*fakeResolver
	blocked atomic.Bool
	started chan struct{}
	release chan struct{}
}

func (r *blockingSessionResolver) Resolve(ctx context.Context, token string) (principal.Principal, error) {
	if !r.blocked.Load() {
		return r.fakeResolver.Resolve(ctx, token)
	}
	select {
	case r.started <- struct{}{}:
	default:
	}
	select {
	case <-ctx.Done():
		return principal.Principal{}, ctx.Err()
	case <-r.release:
		return principal.Principal{}, errors.New("lookup stopped")
	}
}

func TestGateway_ResyncStopsQueuedLookupsOnCancellation(t *testing.T) {
	res := &blockingSessionResolver{fakeResolver: newFakeResolver(), started: make(chan struct{}, 4), release: make(chan struct{})}
	clk := testkit.NewClock()
	gw, err := NewGateway(GatewayConfig{
		Redis: newDeadRedis(t), Clock: clk, Logger: newTestLogger(), Resolver: res,
		Limiter: newTestLimiter(clk), AllowedOrigins: []string{testOrigin}, PingInterval: time.Hour,
	})
	require.NoError(t, err)
	srv := httptest.NewServer(gw)
	defer srv.Close()
	var conns []*websocket.Conn
	var sessions []uuid.UUID
	for i := range 9 {
		token := fmt.Sprintf("token-%d", i)
		sessions = append(sessions, uuid.New())
		res.Set(token, principal.Principal{AccountID: uuid.New(), SessionID: sessions[i], Kind: principal.KindMember})
		conn, _, err := dialWS(t, srv.URL, testOrigin, token)
		require.NoError(t, err)
		conns = append(conns, conn)
		defer func() { _ = conn.CloseNow() }()
	}
	waitRegistered(t, gw, sessions...)
	res.blocked.Store(true)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		gw.HandleResync(ctx)
	}()
	defer func() {
		close(res.release)
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Error("resync 未結束")
		}
	}()
	for range 4 {
		select {
		case <-res.started:
		case <-time.After(time.Second):
			t.Fatal("未開始四個並行查詢")
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(200 * time.Millisecond):
		t.Fatal("取消後仍在等待執行中或排隊的 session 查詢")
	}

	// 取消時不應將既有連線誤判為 4401 關閉。
	gw.mu.RLock()
	activeConns := len(gw.conns)
	gw.mu.RUnlock()
	require.Equal(t, 9, activeConns)
	_ = conns
}

func TestGateway_CloseWaitsForRegisteredConnectionCleanup(t *testing.T) {
	clk := testkit.NewClock()
	gw, err := NewGateway(GatewayConfig{
		Redis: newDeadRedis(t), Clock: clk, Logger: newTestLogger(), Resolver: newFakeResolver(),
		Limiter: newTestLimiter(clk),
	})
	require.NoError(t, err)
	accepted := make(chan *websocket.Conn, 1)
	releaseHandler := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer func() { _ = ws.CloseNow() }()
		accepted <- ws
		<-releaseHandler
	}))
	defer srv.Close()
	defer close(releaseHandler)
	client, _, err := dialWS(t, srv.URL, testOrigin, "")
	require.NoError(t, err)
	defer func() { _ = client.CloseNow() }()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c := &clientConn{id: uuid.New(), ws: <-accepted, ctx: ctx, cancel: cancel, rooms: make(map[string]roomSubscription), closingCh: make(chan struct{})}
	require.True(t, gw.registerConn(c))
	defer gw.unregisterConn(c)
	closed := make(chan struct{})
	closeCtx, cancelClose := context.WithTimeout(t.Context(), time.Second)
	defer cancelClose()
	go func() {
		gw.Close(closeCtx)
		close(closed)
	}()
	_, _, err = client.Read(closeCtx)
	require.Equal(t, websocket.StatusGoingAway, websocket.CloseStatus(err))
	select {
	case <-closed:
		t.Fatal("關機未等待已登記連線完成清理")
	case <-time.After(50 * time.Millisecond):
	}
	gw.unregisterConn(c)
	gw.wg.Done()
	select {
	case <-closed:
	case <-closeCtx.Done():
		t.Fatal("完成連線清理後關機仍未結束")
	}
}

func TestGateway_InvalidSessionFloodStopsBeforeResolve(t *testing.T) {
	res := &countingSessionResolver{fakeResolver: newFakeResolver()}
	clk := testkit.NewClock()
	logger := newTestLogger()
	gw, err := NewGateway(GatewayConfig{
		Redis: newDeadRedis(t), Clock: clk, Logger: logger, Resolver: res,
		Limiter: ratelimit.New(nil, clk, logger, ratelimit.Hooks{}), AllowedOrigins: []string{testOrigin},
	})
	require.NoError(t, err)
	send := func(remoteAddr string) *httptest.ResponseRecorder {
		token, _, err := crypto.NewToken()
		require.NoError(t, err)
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/ws", nil)
		req.RemoteAddr = remoteAddr
		req.Header.Set("Origin", testOrigin)
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: token})
		rec := httptest.NewRecorder()
		gw.ServeHTTP(rec, req)
		return rec
	}
	for range 20 {
		require.NotEqual(t, http.StatusTooManyRequests, send("127.0.0.1:1234").Code)
	}
	for range 3 {
		rec := send("127.0.0.1:1234")
		require.Equal(t, http.StatusTooManyRequests, rec.Code)
		require.Contains(t, rec.Body.String(), apperr.CodeRequestRateLimited)
		require.NotEmpty(t, rec.Header().Get("Retry-After"))
	}
	srv := httptest.NewServer(gw)
	defer srv.Close()
	token, _, err := crypto.NewToken()
	require.NoError(t, err)
	conn, status, err := dialWS(t, srv.URL, testOrigin, token)
	if conn != nil {
		defer func() { _ = conn.CloseNow() }()
	}
	require.Error(t, err)
	require.Equal(t, http.StatusTooManyRequests, status)
	require.Equal(t, int32(20), res.resolved.Load())
	require.NotEqual(t, http.StatusTooManyRequests, send("198.51.100.11:1234").Code)
	clk.Advance(time.Minute)
	require.NotEqual(t, http.StatusTooManyRequests, send("127.0.0.1:1234").Code)
	require.Equal(t, int32(22), res.resolved.Load())
}

func TestGateway_UpgradeFloodRateLimitsBeforeSessionResolution(t *testing.T) {
	res := &countingSessionResolver{fakeResolver: newFakeResolver()}
	res.Set("token", principal.Principal{AccountID: uuid.New(), SessionID: uuid.New(), Kind: principal.KindMember})
	clk := testkit.NewClock()
	logger := newTestLogger()
	lim := ratelimit.New(nil, clk, logger, ratelimit.Hooks{})
	gw, err := NewGateway(GatewayConfig{
		Redis: newDeadRedis(t), Clock: clk, Logger: logger, Resolver: res,
		Limiter: lim, AllowedOrigins: []string{testOrigin},
		MaxConnsPerAccount: 1,
	})
	require.NoError(t, err)
	srv := httptest.NewServer(gw)
	defer srv.Close()
	conn, _, err := dialWS(t, srv.URL, testOrigin, "token")
	require.NoError(t, err)
	defer func() { _ = conn.CloseNow() }()
	for range 119 {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/ws", nil)
		req.RemoteAddr = "127.0.0.1:1234"
		req.Header.Set("Origin", testOrigin)
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: "token"})
		rec := httptest.NewRecorder()
		gw.ServeHTTP(rec, req)
		require.Equal(t, http.StatusTooManyRequests, rec.Code)
	}
	require.Equal(t, int32(120), res.resolved.Load())
	_, status, err := dialWS(t, srv.URL, testOrigin, "token")
	require.Error(t, err)
	require.Equal(t, http.StatusTooManyRequests, status)
	require.Equal(t, int32(120), res.resolved.Load(), "請求限流必須在解析有效 session 之前執行")

	// WSConnect 不得消耗同 IP 的 HTTP Query 額度。
	dec, err := lim.Allow(t.Context(), ratelimit.Query, "ip:127.0.0.1")
	require.NoError(t, err)
	require.True(t, dec.Allowed)
}

func TestGateway_SessionInvalidatedWithoutBroadcast(t *testing.T) {
	cases := []struct {
		name     string
		wantCode websocket.StatusCode
	}{
		{name: "revoked", wantCode: CloseSessionRevoked},
		{name: "identity_changed", wantCode: CloseSessionRevoked},
		{name: "resolve_error", wantCode: websocket.StatusTryAgainLater},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := newFakeResolver()
			res.Set("token", principal.Principal{AccountID: uuid.New(), SessionID: uuid.New(), Kind: principal.KindMember})
			clk := testkit.NewClock()
			gw, err := NewGateway(GatewayConfig{
				Redis: newDeadRedis(t), Clock: clk, Logger: newTestLogger(), Resolver: res,
				Limiter: newTestLimiter(clk), AllowedOrigins: []string{testOrigin}, PingInterval: 20 * time.Millisecond, PongTimeout: time.Second,
			})
			require.NoError(t, err)
			srv := httptest.NewServer(gw)
			defer srv.Close()
			conn, _, err := dialWS(t, srv.URL, testOrigin, "token")
			require.NoError(t, err)
			defer func() { _ = conn.CloseNow() }()
			switch tc.name {
			case "revoked":
				res.Revoke("token")
			case "identity_changed":
				res.Set("token", principal.Principal{AccountID: uuid.New(), SessionID: uuid.New(), Kind: principal.KindMember})
			default:
				res.mu.Lock()
				res.resolveErr = errors.New("unavailable")
				res.mu.Unlock()
			}
			clk.Advance(DefaultSessionVerifyInterval)

			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			_, _, err = conn.Read(ctx)
			require.Equal(t, tc.wantCode, websocket.CloseStatus(err))
		})
	}
}

func TestGateway_SessionRefreshesPrincipalOnHeartbeat(t *testing.T) {
	res := newFakeResolver()
	p := principal.Principal{AccountID: uuid.New(), SessionID: uuid.New(), CharacterID: uuid.New(), Kind: principal.KindMember, IsAdmin: true}
	res.Set("token", p)
	clk := testkit.NewClock()
	gw, err := NewGateway(GatewayConfig{
		Redis: newDeadRedis(t), Clock: clk, Logger: newTestLogger(), Resolver: res,
		Limiter: newTestLimiter(clk), AllowedOrigins: []string{testOrigin}, PingInterval: 30 * time.Millisecond, PongTimeout: time.Second,
		OpHandlers: []ClientOpHandler{fakeOpHandler{op: "actor", fn: func(_ context.Context, actor principal.Principal, _ json.RawMessage) (json.RawMessage, error) {
			return json.Marshal(actor)
		}}},
	})
	require.NoError(t, err)
	srv := httptest.NewServer(gw)
	defer srv.Close()
	conn, _, err := dialWS(t, srv.URL, testOrigin, "token")
	require.NoError(t, err)
	defer func() { _ = conn.CloseNow() }()
	p.CharacterID = uuid.New()
	p.IsAdmin = false
	res.Set("token", p)
	clk.Advance(DefaultSessionVerifyInterval)
	type response struct {
		raw []byte
		err error
	}
	received := make(chan response, 1)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	go func() {
		_, raw, err := conn.Read(ctx)
		received <- response{raw: raw, err: err}
	}()
	select {
	case <-res.touchCh:
	case <-ctx.Done():
		t.Fatal("有效 session 未完成心跳延展")
	}
	writeJSON(t, conn, ClientFrame{Op: "actor", Ref: "current"})
	result := <-received
	require.NoError(t, result.err)
	var ack AckFrame
	require.NoError(t, json.Unmarshal(result.raw, &ack))
	require.Equal(t, "ack", ack.Op)
	var actor principal.Principal
	require.NoError(t, json.Unmarshal(ack.Data, &actor))
	require.Equal(t, p, actor)
}

func TestGateway_SubscribeCannotRestoreRevokedAuthorization(t *testing.T) {
	for _, scenario := range []string{"revoked", "resync"} {
		t.Run(scenario, func(t *testing.T) {
			res := newFakeResolver()
			accountID := uuid.New()
			res.Set("token", principal.Principal{AccountID: accountID, SessionID: uuid.New(), Kind: principal.KindMember})
			started, resume := make(chan struct{}), make(chan struct{})
			var calls atomic.Int32
			var resumeOnce sync.Once
			unblock := func() { resumeOnce.Do(func() { close(resume) }) }
			defer unblock()
			clk := testkit.NewClock()
			gw, err := NewGateway(GatewayConfig{
				Redis: newDeadRedis(t), Clock: clk, Logger: newTestLogger(), Resolver: res,
				Limiter: newTestLimiter(clk), AllowedOrigins: []string{testOrigin},
				Authorizers: []RoomAuthorizer{fakeAuthorizer{
					prefix: RoomPrefixParty,
					fn: func(ctx context.Context, _ principal.Principal, _ string) (bool, error) {
						if calls.Add(1) == 1 {
							close(started)
							select {
							case <-resume:
							case <-ctx.Done():
								return false, ctx.Err()
							}
						}
						return true, nil
					},
				}},
			})
			require.NoError(t, err)
			srv := httptest.NewServer(gw)
			defer srv.Close()
			conn, _, err := dialWS(t, srv.URL, testOrigin, "token")
			require.NoError(t, err)
			defer func() { _ = conn.CloseNow() }()
			room := PartyChatRoom(uuid.New())
			writeJSON(t, conn, ClientFrame{Op: "subscribe", Ref: "old", Room: room})
			select {
			case <-started:
			case <-time.After(time.Second):
				t.Fatal("未開始訂閱授權")
			}
			if scenario == "resync" {
				gw.HandleResync(context.Background())
			} else {
				data, err := json.Marshal(SubscriptionRevoked{Rooms: []string{room}})
				require.NoError(t, err)
				raw, err := json.Marshal(WireEvent{Room: AccountRoom(accountID), Type: EventSubscriptionRevoked, Data: data})
				require.NoError(t, err)
				gw.handleRedisEvent(context.Background(), string(raw))
			}
			var control WireEvent
			readJSON(t, conn, &control)
			unblock()
			var rejected ErrorFrame
			readJSON(t, conn, &rejected)
			require.Equal(t, "error", rejected.Op)
			require.Equal(t, "old", rejected.Ref)
			require.Equal(t, apperr.CodeAccessForbidden, rejected.Code)

			private, err := json.Marshal(WireEvent{Room: room, Type: "chat.message_created", Data: json.RawMessage(`{}`)})
			require.NoError(t, err)
			broadcast, err := json.Marshal(WireEvent{Room: RoomBroadcast, Type: "system.online_count", Data: json.RawMessage(`{}`)})
			require.NoError(t, err)
			gw.handleRedisEvent(context.Background(), string(private))
			gw.handleRedisEvent(context.Background(), string(broadcast))
			var received WireEvent
			readJSON(t, conn, &received)
			require.Equal(t, RoomBroadcast, received.Room)

			writeJSON(t, conn, ClientFrame{Op: "subscribe", Ref: "fresh", Room: room})
			var accepted AckFrame
			readJSON(t, conn, &accepted)
			require.Equal(t, "ack", accepted.Op)
			require.Equal(t, "fresh", accepted.Ref)
			gw.handleRedisEvent(context.Background(), string(private))
			readJSON(t, conn, &received)
			require.Equal(t, room, received.Room)
		})
	}
}
