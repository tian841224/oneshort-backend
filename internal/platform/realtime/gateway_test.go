// 用途：WebSocket Gateway、房間命名與規則、私密房間訂閱限流、訂閱撤銷、背壓、心跳、resync 與直接發布的單元測試。

package realtime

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
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/platform/ratelimit"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

const testOrigin = "http://localhost:3000"

type fakeResolver struct {
	mu           sync.Mutex
	tokens       map[string]principal.Principal
	resolveErr   error
	resolveCount atomic.Int32
	touchCounts  map[uuid.UUID]int
	touchCh      chan uuid.UUID
}

func newFakeResolver() *fakeResolver {
	return &fakeResolver{
		tokens:      make(map[string]principal.Principal),
		touchCounts: make(map[uuid.UUID]int),
		touchCh:     make(chan uuid.UUID, 32),
	}
}

func (f *fakeResolver) Set(token string, p principal.Principal) {
	f.mu.Lock()
	f.tokens[token] = p
	f.mu.Unlock()
}

func (f *fakeResolver) Revoke(token string) {
	f.mu.Lock()
	delete(f.tokens, token)
	f.mu.Unlock()
}

func (f *fakeResolver) Resolve(_ context.Context, token string) (principal.Principal, error) {
	f.resolveCount.Add(1)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.resolveErr != nil {
		return principal.Principal{}, f.resolveErr
	}
	return f.tokens[token], nil
}

func (f *fakeResolver) Touch(_ context.Context, sessionID uuid.UUID) (principal.Extension, error) {
	f.mu.Lock()
	f.touchCounts[sessionID]++
	f.mu.Unlock()
	select {
	case f.touchCh <- sessionID:
	default:
	}
	return principal.Extension{}, nil
}

type fakeAuthorizer struct {
	prefix string
	fn     func(ctx context.Context, p principal.Principal, roomID string) (bool, error)
}

func (a fakeAuthorizer) Prefix() string { return a.prefix }
func (a fakeAuthorizer) Authorize(ctx context.Context, p principal.Principal, roomID string) (RoomAccess, error) {
	ok, err := a.fn(ctx, p, roomID)
	return RoomAccess{Allowed: ok}, err
}

type fakeOpHandler struct {
	op    string
	class func(json.RawMessage) ratelimit.Class
	fn    func(ctx context.Context, p principal.Principal, req json.RawMessage) (json.RawMessage, error)
}

func (h fakeOpHandler) Op() string { return h.op }

func (fakeOpHandler) Contract() (request, ack any) { return nil, nil }

func (h fakeOpHandler) RateLimitClass(req json.RawMessage) ratelimit.Class {
	if h.class == nil {
		return ""
	}
	return h.class(req)
}

func (h fakeOpHandler) Handle(ctx context.Context, p principal.Principal, req json.RawMessage) (json.RawMessage, error) {
	return h.fn(ctx, p, req)
}

type fakePresence struct {
	registered   atomic.Int32
	renewed      atomic.Int32
	unregistered atomic.Int32
	renewCh      chan uuid.UUID
}

func newFakePresence() *fakePresence {
	return &fakePresence{renewCh: make(chan uuid.UUID, 32)}
}

func (p *fakePresence) Register(_ context.Context, _, _ uuid.UUID) error {
	p.registered.Add(1)
	return nil
}

func (p *fakePresence) Renew(_ context.Context, id, _ uuid.UUID) error {
	p.renewed.Add(1)
	select {
	case p.renewCh <- id:
	default:
	}
	return nil
}

func (p *fakePresence) Unregister(_ context.Context, _, _ uuid.UUID) error {
	p.unregistered.Add(1)
	return nil
}

type fakeMetrics struct {
	active     atomic.Int32
	bufFull    atomic.Int32
	mu         sync.Mutex
	closedCode []int
}

func (m *fakeMetrics) IncWSConnections() { m.active.Add(1) }
func (m *fakeMetrics) DecWSConnections() { m.active.Add(-1) }
func (m *fakeMetrics) ObserveWSClosed(code int) {
	m.mu.Lock()
	m.closedCode = append(m.closedCode, code)
	m.mu.Unlock()
}
func (m *fakeMetrics) ObserveWSSendBufferFull() { m.bufFull.Add(1) }

func newDeadRedis(t *testing.T) *redis.Client {
	t.Helper()
	rdb := redis.NewClient(&redis.Options{
		Addr:                  "127.0.0.1:1",
		DialTimeout:           20 * time.Millisecond,
		ReadTimeout:           20 * time.Millisecond,
		MaxRetries:            -1,
		DialerRetries:         -1,
		PoolTimeout:           20 * time.Millisecond,
		ContextTimeoutEnabled: true,
	})
	t.Cleanup(func() { _ = rdb.Close() })
	return rdb
}

func newTestLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// waitRegistered 等伺服器把這些 session 的連線登記完成。
// 撥號在 101 回應後就返回，登記在之後；直接關閉或重新同步可能漏掉該連線。
func waitRegistered(t *testing.T, gw *Gateway, sessionIDs ...uuid.UUID) {
	t.Helper()
	require.Eventually(t, func() bool {
		gw.mu.RLock()
		defer gw.mu.RUnlock()
		for _, id := range sessionIDs {
			if len(gw.bySession[id]) == 0 {
				return false
			}
		}
		return true
	}, 3*time.Second, 5*time.Millisecond)
}

func dialWS(t *testing.T, baseURL, origin, sessionCookie string) (*websocket.Conn, int, error) {
	t.Helper()
	wsURL := "ws" + strings.TrimPrefix(baseURL, "http") + "/ws"
	hdr := make(http.Header)
	if origin != "" {
		hdr.Set("Origin", origin)
	}
	if sessionCookie != "" {
		hdr.Set("Cookie", sessionCookieName+"="+sessionCookie)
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

func writeJSON(t *testing.T, c *websocket.Conn, v any) {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	require.NoError(t, c.Write(ctx, websocket.MessageText, b))
}

func readJSON(t *testing.T, c *websocket.Conn, dst any) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, b, err := c.Read(ctx)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(b, dst))
}

func TestRoomHelpersAndSubscriptionRevokedMatches(t *testing.T) {
	id := uuid.New()
	require.Equal(t, "account:"+id.String(), AccountRoom(id))
	require.Equal(t, "party:"+id.String(), PartyRoom(id))
	require.Equal(t, "party:"+id.String()+":chat", PartyChatRoom(id))
	require.Equal(t, "guild:"+id.String(), GuildRoom(id))
	require.Equal(t, "guild:"+id.String()+":officers", GuildOfficersRoom(id))

	require.True(t, IsPublicRoom(RoomBroadcast))
	require.True(t, IsPublicRoom(RoomLobby))
	require.True(t, IsPublicRoom(RoomPartiesPublic))
	require.False(t, IsPublicRoom(PartyRoom(id)))

	parsed, ok := ParseAccountRoom(AccountRoom(id))
	require.True(t, ok)
	require.Equal(t, id, parsed)
	_, ok = ParseAccountRoom("account:not-a-uuid")
	require.False(t, ok)

	prefix, roomID, ok := SplitRoom(PartyChatRoom(id))
	require.True(t, ok)
	require.Equal(t, "party", prefix)
	require.Equal(t, id.String()+":chat", roomID)

	rev := SubscriptionRevoked{
		Room:         PartyRoom(id),
		Rooms:        []string{PartyChatRoom(id)},
		RoomPrefixes: []string{"guild:" + id.String()},
	}
	require.True(t, rev.Matches(PartyRoom(id)))
	require.True(t, rev.Matches(PartyChatRoom(id)))
	require.True(t, rev.Matches(GuildRoom(id)))
	require.True(t, rev.Matches(GuildOfficersRoom(id)))
	require.False(t, rev.Matches(PartyRoom(uuid.New())))
}

func newTestLimiter(clk *testkit.Clock) *ratelimit.Limiter {
	return ratelimit.New(nil, clk, newTestLogger(), ratelimit.Hooks{})
}

func TestNewGateway_Validation(t *testing.T) {
	rdb := newDeadRedis(t)
	clk := testkit.NewClock()
	logger := newTestLogger()
	res := newFakeResolver()
	lim := newTestLimiter(clk)

	_, err := NewGateway(GatewayConfig{})
	require.Error(t, err)

	// 缺少 Limiter 時必須失敗，避免漏掛限流指標。
	_, err = NewGateway(GatewayConfig{
		Redis: rdb, Clock: clk, Logger: logger, Resolver: res,
	})
	require.Error(t, err)

	_, err = NewGateway(GatewayConfig{
		Redis: rdb, Clock: clk, Logger: logger, Resolver: res, Limiter: lim,
		Authorizers: []RoomAuthorizer{fakeAuthorizer{prefix: "account"}},
	})
	require.Error(t, err)

	_, err = NewGateway(GatewayConfig{
		Redis: rdb, Clock: clk, Logger: logger, Resolver: res, Limiter: lim,
		Authorizers: []RoomAuthorizer{fakeAuthorizer{prefix: "party"}, fakeAuthorizer{prefix: "party"}},
	})
	require.Error(t, err)

	_, err = NewGateway(GatewayConfig{
		Redis: rdb, Clock: clk, Logger: logger, Resolver: res, Limiter: lim,
		OpHandlers: []ClientOpHandler{fakeOpHandler{op: "subscribe"}},
	})
	require.Error(t, err)
}

func TestGateway_OriginCheckAndConnectionLimits(t *testing.T) {
	res := newFakeResolver()
	acctID := uuid.New()
	sessID := uuid.New()
	res.Set("tok-1", principal.Principal{AccountID: acctID, Kind: principal.KindMember, SessionID: sessID})

	clk := testkit.NewClock()
	gw, err := NewGateway(GatewayConfig{
		Redis:                  newDeadRedis(t),
		Clock:                  clk,
		Logger:                 newTestLogger(),
		Resolver:               res,
		Limiter:                newTestLimiter(clk),
		AllowedOrigins:         []string{testOrigin},
		MaxConnsPerAccount:     2,
		MaxAnonymousConnsPerIP: 2,
	})
	require.NoError(t, err)

	srv := httptest.NewServer(gw)
	defer srv.Close()

	// 缺少或非法 Origin 一律回 403 ACCESS_ORIGIN_REJECTED。
	_, status, err := dialWS(t, srv.URL, "", "")
	require.Error(t, err)
	require.Equal(t, http.StatusForbidden, status)

	_, status, err = dialWS(t, srv.URL, "https://evil.example", "")
	require.Error(t, err)
	require.Equal(t, http.StatusForbidden, status)

	// 匿名同 IP 上限 2 條，第 3 條回 429。
	a1, _, err := dialWS(t, srv.URL, testOrigin, "")
	require.NoError(t, err)
	a2, _, err := dialWS(t, srv.URL, testOrigin, "")
	require.NoError(t, err)
	_, status, err = dialWS(t, srv.URL, testOrigin, "")
	require.Error(t, err)
	require.Equal(t, http.StatusTooManyRequests, status)
	_ = a1.Close(websocket.StatusNormalClosure, "")
	_ = a2.Close(websocket.StatusNormalClosure, "")

	// 每帳號上限 2 條，第 3 條回 429。
	u1, _, err := dialWS(t, srv.URL, testOrigin, "tok-1")
	require.NoError(t, err)
	u2, _, err := dialWS(t, srv.URL, testOrigin, "tok-1")
	require.NoError(t, err)
	_, status, err = dialWS(t, srv.URL, testOrigin, "tok-1")
	require.Error(t, err)
	require.Equal(t, http.StatusTooManyRequests, status)
	_ = u1.Close(websocket.StatusNormalClosure, "")
	_ = u2.Close(websocket.StatusNormalClosure, "")
}

func TestGateway_SubscribeAuthorizeAndRevoke(t *testing.T) {
	res := newFakeResolver()
	acctA := uuid.New()
	acctB := uuid.New()
	res.Set("tok-a", principal.Principal{AccountID: acctA, Kind: principal.KindMember, SessionID: uuid.New()})
	res.Set("tok-b", principal.Principal{AccountID: acctB, Kind: principal.KindMember, SessionID: uuid.New()})

	partyID := uuid.New()
	partyRoom := PartyRoom(partyID)
	partyChat := PartyChatRoom(partyID)

	clk := testkit.NewClock()
	gw, err := NewGateway(GatewayConfig{
		Redis:          newDeadRedis(t),
		Clock:          clk,
		Logger:         newTestLogger(),
		Resolver:       res,
		Limiter:        newTestLimiter(clk),
		AllowedOrigins: []string{testOrigin},
		Authorizers: []RoomAuthorizer{
			fakeAuthorizer{
				prefix: "party",
				fn: func(_ context.Context, p principal.Principal, _ string) (bool, error) {
					return p.AccountID == acctA || p.AccountID == acctB, nil
				},
			},
		},
	})
	require.NoError(t, err)

	srv := httptest.NewServer(gw)
	defer srv.Close()

	connA, _, err := dialWS(t, srv.URL, testOrigin, "tok-a")
	require.NoError(t, err)
	defer func() { _ = connA.CloseNow() }()

	connB, _, err := dialWS(t, srv.URL, testOrigin, "tok-b")
	require.NoError(t, err)
	defer func() { _ = connB.CloseNow() }()

	connAnon, _, err := dialWS(t, srv.URL, testOrigin, "")
	require.NoError(t, err)
	defer func() { _ = connAnon.CloseNow() }()

	// 匿名訂公開房成功；訂私密房回 ACCESS_SESSION_REQUIRED；訂他人 account 房回 ACCESS_FORBIDDEN。
	writeJSON(t, connAnon, map[string]string{"op": "subscribe", "ref": "r1", "room": RoomLobby})
	var ack AckFrame
	readJSON(t, connAnon, &ack)
	require.Equal(t, "ack", ack.Op)
	require.Equal(t, "r1", ack.Ref)

	writeJSON(t, connAnon, map[string]string{"op": "subscribe", "ref": "r2", "room": partyRoom})
	var errMsg ErrorFrame
	readJSON(t, connAnon, &errMsg)
	require.Equal(t, "error", errMsg.Op)
	require.Equal(t, apperr.CodeAccessSessionRequired, errMsg.Code)

	writeJSON(t, connA, map[string]string{"op": "subscribe", "ref": "r3", "room": AccountRoom(acctB)})
	readJSON(t, connA, &errMsg)
	require.Equal(t, apperr.CodeAccessForbidden, errMsg.Code)

	// A 與 B 都訂閱 partyRoom 與 partyChat。
	for _, c := range []*websocket.Conn{connA, connB} {
		writeJSON(t, c, map[string]string{"op": "subscribe", "ref": "s1", "room": partyRoom})
		readJSON(t, c, &ack)
		require.Equal(t, "ack", ack.Op)
		writeJSON(t, c, map[string]string{"op": "subscribe", "ref": "s2", "room": partyChat})
		readJSON(t, c, &ack)
		require.Equal(t, "ack", ack.Op)
	}

	// 對 A 送出 subscription.revoked（同時撤銷 partyRoom 與 partyChat）。
	revData, err := json.Marshal(SubscriptionRevoked{Rooms: []string{partyRoom, partyChat}})
	require.NoError(t, err)
	revWire, err := json.Marshal(WireEvent{
		ID:   "10",
		Room: AccountRoom(acctA),
		Type: EventSubscriptionRevoked,
		Data: revData,
		TS:   time.Now().UTC(),
	})
	require.NoError(t, err)
	gw.handleRedisEvent(context.Background(), string(revWire))

	// 緊接著發一則 partyChat 事件，A 不應該收到，只有 B 會收到。
	chatWire, err := json.Marshal(WireEvent{
		ID:   "11",
		Room: partyChat,
		Type: "chat.message_created",
		Data: json.RawMessage(`{"body":"hello"}`),
		TS:   time.Now().UTC(),
	})
	require.NoError(t, err)
	gw.handleRedisEvent(context.Background(), string(chatWire))

	// 再發一則 broadcast，驗證 A 收到的是 subscription.revoked 後直接接 broadcast（中間沒有 chat）。
	bcWire, err := json.Marshal(WireEvent{
		ID:   "12",
		Room: RoomBroadcast,
		Type: "system.online_count",
		Data: json.RawMessage(`{"online":3}`),
		TS:   time.Now().UTC(),
	})
	require.NoError(t, err)
	gw.handleRedisEvent(context.Background(), string(bcWire))

	var gotA1, gotA2 WireEvent
	readJSON(t, connA, &gotA1)
	require.Equal(t, EventSubscriptionRevoked, gotA1.Type)
	readJSON(t, connA, &gotA2)
	require.Equal(t, "system.online_count", gotA2.Type)

	// B 不會收到 A 的 subscription.revoked，而是直接收到 chat 與 broadcast。
	var gotB1, gotB2 WireEvent
	readJSON(t, connB, &gotB1)
	require.Equal(t, "chat.message_created", gotB1.Type)
	readJSON(t, connB, &gotB2)
	require.Equal(t, "system.online_count", gotB2.Type)
}

func TestGateway_PrivateSubscribeRateLimitedPerAccountBeforeAuthorize(t *testing.T) {
	res := newFakeResolver()
	acct := uuid.New()
	res.Set("tok-1", principal.Principal{AccountID: acct, Kind: principal.KindMember, SessionID: uuid.New()})
	res.Set("tok-2", principal.Principal{AccountID: acct, Kind: principal.KindMember, SessionID: uuid.New()})

	var authorizeCalls atomic.Int32
	clk := testkit.NewClock()
	gw, err := NewGateway(GatewayConfig{
		Redis:          newDeadRedis(t),
		Clock:          clk,
		Logger:         newTestLogger(),
		Resolver:       res,
		Limiter:        newTestLimiter(clk),
		AllowedOrigins: []string{testOrigin},
		Authorizers: []RoomAuthorizer{
			fakeAuthorizer{
				prefix: "party",
				fn: func(context.Context, principal.Principal, string) (bool, error) {
					authorizeCalls.Add(1)
					return false, nil
				},
			},
		},
	})
	require.NoError(t, err)

	srv := httptest.NewServer(gw)
	defer srv.Close()

	subscribe := func(c *websocket.Conn, room string) (string, string) {
		writeJSON(t, c, map[string]string{"op": "subscribe", "ref": "s", "room": room})
		var frame ErrorFrame
		readJSON(t, c, &frame)
		return frame.Op, frame.Code
	}

	c1, _, err := dialWS(t, srv.URL, testOrigin, "tok-1")
	require.NoError(t, err)
	defer func() { _ = c1.CloseNow() }()

	// 可突發 30 次：前 30 次都交給 authorizer 判斷（這裡一律拒絕）。
	for i := range 30 {
		op, code := subscribe(c1, PartyRoom(uuid.New()))
		require.Equal(t, "error", op, "第 %d 次", i+1)
		require.Equal(t, apperr.CodeAccessForbidden, code, "第 %d 次", i+1)
	}
	require.Equal(t, int32(30), authorizeCalls.Load())

	// 第 31 次起在授權前就被限流，不再查詢房間權限。
	_, code := subscribe(c1, PartyRoom(uuid.New()))
	require.Equal(t, apperr.CodeRequestRateLimited, code)
	require.Equal(t, int32(30), authorizeCalls.Load())

	// 同帳號的另一條連線共用額度。
	c2, _, err := dialWS(t, srv.URL, testOrigin, "tok-2")
	require.NoError(t, err)
	defer func() { _ = c2.CloseNow() }()
	_, code = subscribe(c2, PartyRoom(uuid.New()))
	require.Equal(t, apperr.CodeRequestRateLimited, code)
	require.Equal(t, int32(30), authorizeCalls.Load())

	// 公開房間不限流。
	op, _ := subscribe(c1, RoomLobby)
	require.Equal(t, "ack", op)

	// 匿名訂閱私密房間不限流，照常由 authorizer 判斷後回需要登入。
	anon, _, err := dialWS(t, srv.URL, testOrigin, "")
	require.NoError(t, err)
	defer func() { _ = anon.CloseNow() }()
	for range 35 {
		_, code = subscribe(anon, PartyRoom(uuid.New()))
		require.Equal(t, apperr.CodeAccessSessionRequired, code)
	}
	require.Equal(t, int32(65), authorizeCalls.Load())

	// 時間推進後額度恢復。
	clk.Advance(time.Second)
	_, code = subscribe(c1, PartyRoom(uuid.New()))
	require.Equal(t, apperr.CodeAccessForbidden, code)
}

func TestGateway_ClientOpHandlerAndRateLimit(t *testing.T) {
	res := newFakeResolver()
	res.Set("tok-1", principal.Principal{AccountID: uuid.New(), Kind: principal.KindMember, SessionID: uuid.New()})

	clk := testkit.NewClock()
	limiter := ratelimit.New(nil, clk, newTestLogger(), ratelimit.Hooks{})

	gw, err := NewGateway(GatewayConfig{
		Redis:          newDeadRedis(t),
		Clock:          clk,
		Logger:         newTestLogger(),
		Resolver:       res,
		Limiter:        limiter,
		AllowedOrigins: []string{testOrigin},
		OpHandlers: []ClientOpHandler{
			fakeOpHandler{
				op:    "chat.send",
				class: func(json.RawMessage) ratelimit.Class { return ratelimit.BugReport }, // 每分鐘 3 次，方便測限流
				fn: func(_ context.Context, _ principal.Principal, req json.RawMessage) (json.RawMessage, error) {
					if strings.Contains(string(req), "fail_internal") {
						return nil, errors.New("db password leak")
					}
					return json.RawMessage(`{"message_id":"m1"}`), nil
				},
			},
		},
	})
	require.NoError(t, err)

	srv := httptest.NewServer(gw)
	defer srv.Close()

	// 匿名呼叫回 ACCESS_SESSION_REQUIRED。
	anon, _, err := dialWS(t, srv.URL, testOrigin, "")
	require.NoError(t, err)
	defer func() { _ = anon.CloseNow() }()
	writeJSON(t, anon, map[string]string{"op": "chat.send", "ref": "a1", "body": "hi"})
	var errMsg ErrorFrame
	readJSON(t, anon, &errMsg)
	require.Equal(t, apperr.CodeAccessSessionRequired, errMsg.Code)

	// 登入者呼叫 3 次成功，第 4 次觸發限流回 REQUEST_RATE_LIMITED。
	c, _, err := dialWS(t, srv.URL, testOrigin, "tok-1")
	require.NoError(t, err)
	defer func() { _ = c.CloseNow() }()

	for i := range 3 {
		writeJSON(t, c, map[string]string{"op": "chat.send", "ref": "ok", "body": "hi"})
		var ack AckFrame
		readJSON(t, c, &ack)
		require.Equal(t, "ack", ack.Op, "iteration %d", i)
		require.JSONEq(t, `{"message_id":"m1"}`, string(ack.Data))
	}
	writeJSON(t, c, map[string]string{"op": "chat.send", "ref": "rl", "body": "hi"})
	readJSON(t, c, &errMsg)
	require.Equal(t, apperr.CodeRequestRateLimited, errMsg.Code)

	// 推進時間讓額度恢復，測試內部錯誤不洩漏原始訊息。
	clk.Advance(2 * time.Minute)
	writeJSON(t, c, map[string]string{"op": "chat.send", "ref": "err", "body": "fail_internal"})
	readJSON(t, c, &errMsg)
	require.Equal(t, apperr.CodeSystemInternalError, errMsg.Code)
	require.NotContains(t, errMsg.Message, "db password leak")
}

func TestGateway_GuildChatFrameLimit(t *testing.T) {
	res := newFakeResolver()
	res.Set("member", principal.Principal{AccountID: uuid.New(), Kind: principal.KindMember, SessionID: uuid.New()})
	res.Set("guest", principal.Principal{AccountID: uuid.New(), Kind: principal.KindGuest, SessionID: uuid.New()})
	clk := testkit.NewClock()
	gw, err := NewGateway(GatewayConfig{
		Redis: newDeadRedis(t), Clock: clk, Logger: newTestLogger(), Resolver: res,
		Limiter: newTestLimiter(clk), AllowedOrigins: []string{testOrigin},
		OpHandlers: []ClientOpHandler{fakeOpHandler{
			op: "chat.send",
			fn: func(context.Context, principal.Principal, json.RawMessage) (json.RawMessage, error) { return nil, nil },
		}},
	})
	require.NoError(t, err)
	// 逐一連線驗證訊息大小時，使用本機連線額度，避免每次關閉都等待 Redis。
	gw.connLimiter = newConnLimiter(nil, clk, gw.logger, DefaultConnLeaseTTL, "")
	srv := httptest.NewServer(gw)
	t.Cleanup(srv.Close)

	id := uuid.MustParse("01930000-0000-7000-8000-00000000abcd")
	room := GuildRoom(id)
	for _, tc := range []struct {
		name, token, op, room string
		size                  int
		accept                bool
	}{
		{"公會上限", "member", "chat.send", room, 128 * 1024, true},
		{"公會超限", "member", "chat.send", room, 128*1024 + 1, false},
		{"訪客", "guest", "chat.send", room, 8193, false},
		{"匿名", "", "chat.send", room, 8193, false},
		{"大廳上限", "member", "chat.send", RoomLobby, 8192, true},
		{"大廳超限", "member", "chat.send", RoomLobby, 8193, false},
		{"隊聊", "member", "chat.send", PartyChatRoom(id), 8193, false},
		{"幹部房", "member", "chat.send", GuildOfficersRoom(id), 8193, false},
		{"非標準公會編號", "member", "chat.send", GuildRoom(uuid.Nil), 8193, false},
		{"訂閱", "member", "subscribe", room, 8193, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _, err := dialWS(t, srv.URL, testOrigin, tc.token)
			require.NoError(t, err)
			t.Cleanup(func() { _ = c.CloseNow() })
			msg := map[string]string{"op": tc.op, "room": tc.room, "body_html": ""}
			raw, err := json.Marshal(msg)
			require.NoError(t, err)
			msg["body_html"] = strings.Repeat("a", tc.size-len(raw))
			writeJSON(t, c, msg)
			if tc.accept {
				var ack AckFrame
				readJSON(t, c, &ack)
				require.Equal(t, "ack", ack.Op)
				return
			}
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			_, _, err = c.Read(ctx)
			require.Equal(t, websocket.StatusMessageTooBig, websocket.CloseStatus(err))
		})
	}
}

func TestGateway_HeartbeatTouchAndPresence(t *testing.T) {
	res := newFakeResolver()
	sessID := uuid.New()
	res.Set("tok-1", principal.Principal{AccountID: uuid.New(), Kind: principal.KindMember, SessionID: sessID})

	pres := newFakePresence()
	metrics := &fakeMetrics{}

	clk := testkit.NewClock()
	gw, err := NewGateway(GatewayConfig{
		Redis:          newDeadRedis(t),
		Clock:          clk,
		Logger:         newTestLogger(),
		Resolver:       res,
		Limiter:        newTestLimiter(clk),
		Presence:       pres,
		Metrics:        metrics,
		AllowedOrigins: []string{testOrigin},
		PingInterval:   30 * time.Millisecond,
		PongTimeout:    time.Second,
	})
	require.NoError(t, err)

	srv := httptest.NewServer(gw)
	defer srv.Close()

	c, _, err := dialWS(t, srv.URL, testOrigin, "tok-1")
	require.NoError(t, err)

	// 背景讀取讓 coder/websocket 客戶端自動回覆 Pong。
	readCtx, cancelRead := context.WithCancel(context.Background())
	go func() {
		for {
			if _, _, err := c.Read(readCtx); err != nil {
				return
			}
		}
	}()

	select {
	case gotSess := <-res.touchCh:
		require.Equal(t, sessID, gotSess)
	case <-time.After(2 * time.Second):
		t.Fatal("預期收到心跳 pong 並呼叫 Resolver.Touch")
	}

	select {
	case <-pres.renewCh:
	case <-time.After(2 * time.Second):
		t.Fatal("預期收到心跳 pong 並呼叫 PresenceTracker.Renew")
	}

	require.Equal(t, int32(1), pres.registered.Load())
	require.Equal(t, int32(1), metrics.active.Load())

	cancelRead()
	_ = c.Close(websocket.StatusNormalClosure, "")

	require.Eventually(t, func() bool {
		return pres.unregistered.Load() == 1 && metrics.active.Load() == 0
	}, 2*time.Second, 20*time.Millisecond)
}

func TestGateway_CloseSessionBackpressureResyncAndShutdown(t *testing.T) {
	res := newFakeResolver()
	sessA := uuid.New()
	sessB := uuid.New()
	res.Set("tok-a", principal.Principal{AccountID: uuid.New(), Kind: principal.KindMember, SessionID: sessA})
	res.Set("tok-b", principal.Principal{AccountID: uuid.New(), Kind: principal.KindMember, SessionID: sessB})

	var resetCalled atomic.Int32
	metrics := &fakeMetrics{}
	clk := testkit.NewClock()

	gw, err := NewGateway(GatewayConfig{
		Redis:           newDeadRedis(t),
		Clock:           clk,
		Logger:          newTestLogger(),
		Resolver:        res,
		Limiter:         newTestLimiter(clk),
		Metrics:         metrics,
		AllowedOrigins:  []string{testOrigin},
		OnResetSessions: func() { resetCalled.Add(1) },
		SendBufferSize:  2,
		Authorizers: []RoomAuthorizer{
			fakeAuthorizer{
				prefix: "party",
				fn:     func(context.Context, principal.Principal, string) (bool, error) { return true, nil },
			},
		},
	})
	require.NoError(t, err)

	srv := httptest.NewServer(gw)
	defer srv.Close()

	// 1. CloseSession 以 4401 關閉指定 session。
	cA, _, err := dialWS(t, srv.URL, testOrigin, "tok-a")
	require.NoError(t, err)
	waitRegistered(t, gw, sessA)
	gw.CloseSession(sessA)
	_, _, err = cA.Read(context.Background())
	require.Equal(t, CloseSessionRevoked, websocket.CloseStatus(err))
	// 撤銷的 session 不能再用，之後的連線以新的 session 建立。
	res.Set("tok-a", principal.Principal{AccountID: uuid.New(), Kind: principal.KindMember, SessionID: uuid.New()})

	// 2. HandleResync：收回私密訂閱、清快取、關閉已撤銷 session（4401）、其餘送 system.resync。
	cA2, _, err := dialWS(t, srv.URL, testOrigin, "tok-a")
	require.NoError(t, err)
	defer func() { _ = cA2.CloseNow() }()

	cB, _, err := dialWS(t, srv.URL, testOrigin, "tok-b")
	require.NoError(t, err)
	defer func() { _ = cB.CloseNow() }()

	partyRoom := PartyRoom(uuid.New())
	writeJSON(t, cA2, map[string]string{"op": "subscribe", "ref": "s1", "room": partyRoom})
	var ack AckFrame
	readJSON(t, cA2, &ack)
	require.Equal(t, "ack", ack.Op)

	// 撤銷 tok-b 後執行 HandleResync。
	waitRegistered(t, gw, sessB)
	res.Revoke("tok-b")
	gw.HandleResync(context.Background())

	require.GreaterOrEqual(t, resetCalled.Load(), int32(1))

	// B 被 4401 關閉。
	_, _, err = cB.Read(context.Background())
	require.Equal(t, CloseSessionRevoked, websocket.CloseStatus(err))

	// A 收到 system.resync，且私密房 partyRoom 已被收回（不再收到該房事件）。
	var resyncMsg WireEvent
	readJSON(t, cA2, &resyncMsg)
	require.Equal(t, EventSystemResync, resyncMsg.Type)

	privWire, _ := json.Marshal(WireEvent{ID: "99", Room: partyRoom, Type: "party.updated", Data: json.RawMessage(`{}`), TS: time.Now().UTC()})
	bcWire, _ := json.Marshal(WireEvent{ID: "100", Room: RoomBroadcast, Type: "system.online_count", Data: json.RawMessage(`{}`), TS: time.Now().UTC()})
	gw.handleRedisEvent(context.Background(), string(privWire))
	gw.handleRedisEvent(context.Background(), string(bcWire))

	var afterResync WireEvent
	readJSON(t, cA2, &afterResync)
	require.Equal(t, "system.online_count", afterResync.Type)

	// 3. 背壓：送出緩衝容量 2，塞入大量訊息會觸發 4429（獨立測試，不干擾 cA2）。
	cSlow, _, err := dialWS(t, srv.URL, testOrigin, "tok-a")
	require.NoError(t, err)
	slowRoom := PartyRoom(uuid.New())
	writeJSON(t, cSlow, map[string]string{"op": "subscribe", "ref": "slow", "room": slowRoom})
	readJSON(t, cSlow, &ack)
	// 用戶端不讀取；訊息要大到填滿 socket 緩衝、讓寫出端停住，送出緩衝才一定會滿。
	large := json.RawMessage(`"` + strings.Repeat("x", 64<<10) + `"`)
	slowWire, _ := json.Marshal(WireEvent{ID: "101", Room: slowRoom, Type: "party.updated", Data: large, TS: clk.Now()})
	start := time.Now()
	sent := 0
	for sent < 1000 && metrics.bufFull.Load() == 0 {
		gw.handleRedisEvent(context.Background(), string(slowWire))
		sent++
	}
	t.Logf("背壓測試送入 %d 則事件，耗時 %s，緩衝滿次數 %d", sent, time.Since(start), metrics.bufFull.Load())
	require.Positive(t, metrics.bufFull.Load())
	_ = cSlow.CloseNow()

	// 4. Close 優雅關閉：現存連線收到 1001，且新連線被拒（503）。
	closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	gw.Close(closeCtx)

	_, _, err = cA2.Read(context.Background())
	require.Equal(t, websocket.StatusGoingAway, websocket.CloseStatus(err))

	_, status, err := dialWS(t, srv.URL, testOrigin, "tok-a")
	require.Error(t, err)
	require.Equal(t, http.StatusServiceUnavailable, status)
}

type fakeDirectMetrics struct {
	failed atomic.Int32
}

func (m *fakeDirectMetrics) ObserveRealtimeDirectPublishFailed() { m.failed.Add(1) }

func TestPublisher_PublishDirectBlocksInsideTxAndCountsFailure(t *testing.T) {
	clk := testkit.NewClock()
	metrics := &fakeDirectMetrics{}
	pub := NewPublisher(newDeadRedis(t), clk, newTestLogger(), metrics)

	// 在 db.InTx 的 context 內呼叫必須被攔截並記失敗指標。
	inTxCtx := context.Background()
	// 以真實交易測試的替代方式在 outbox_integration_test；此處測試 Redis 斷線時失敗計數與不回傳錯誤。
	pub.PublishDirect(inTxCtx, DirectEvent{
		ID:   "m1",
		Room: RoomLobby,
		Type: "chat.message_created",
		Data: map[string]string{"body": "hi"},
	})
	require.Equal(t, int32(1), metrics.failed.Load())

	// 不可序列化的 payload 也必須記錄失敗指標且不 panic。
	pub.PublishDirect(inTxCtx, DirectEvent{
		Room: RoomLobby,
		Type: "chat.message_created",
		Data: make(chan int),
	})
	require.Equal(t, int32(2), metrics.failed.Load())
}

func TestGateway_HeartbeatSessionVerifyRespectsInterval(t *testing.T) {
	res := newFakeResolver()
	sessID := uuid.New()
	res.Set("tok-1", principal.Principal{AccountID: uuid.New(), Kind: principal.KindMember, SessionID: sessID})

	clk := testkit.NewClock()
	gw, err := NewGateway(GatewayConfig{
		Redis:          newDeadRedis(t),
		Clock:          clk,
		Logger:         newTestLogger(),
		Resolver:       res,
		Limiter:        newTestLimiter(clk),
		AllowedOrigins: []string{testOrigin},
		PingInterval:   25 * time.Millisecond,
		PongTimeout:    time.Second,
	})
	require.NoError(t, err)

	srv := httptest.NewServer(gw)
	defer srv.Close()

	c, _, err := dialWS(t, srv.URL, testOrigin, "tok-1")
	require.NoError(t, err)
	defer func() { _ = c.CloseNow() }()

	readCtx, cancelRead := context.WithCancel(context.Background())
	defer cancelRead()
	go func() {
		for {
			if _, _, err := c.Read(readCtx); err != nil {
				return
			}
		}
	}()

	// 連線升級解析一次，未達 DefaultSessionVerifyInterval 前即使收到多次 pong 也不重複呼叫 Resolve。
	for range 3 {
		select {
		case <-res.touchCh:
		case <-time.After(2 * time.Second):
			t.Fatal("預期收到心跳 pong")
		}
	}
	require.Equal(t, int32(1), res.resolveCount.Load())

	// 推進時間達 DefaultSessionVerifyInterval 後，下一次 pong 應觸發重驗 Resolve。
	clk.Advance(DefaultSessionVerifyInterval)
	require.Eventually(t, func() bool {
		return res.resolveCount.Load() >= 2
	}, 2*time.Second, 15*time.Millisecond)
}
