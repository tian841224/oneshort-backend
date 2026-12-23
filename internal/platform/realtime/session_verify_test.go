// 用途：驗證漏掉撤銷通知時，訂閱與客戶端操作仍會重新確認 session，以及撤銷整個帳號時只關閉該帳號的連線。

package realtime

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

// newVerifyServer 建立提供 echo 操作與 party 房間的 Gateway，calls 記錄實際執行到的操作與授權。
func newVerifyServer(t *testing.T, res *fakeResolver) (*Gateway, string, chan principal.Principal) {
	t.Helper()
	calls := make(chan principal.Principal, 10)
	clk := testkit.NewClock()
	gw, err := NewGateway(GatewayConfig{
		Redis: newDeadRedis(t), Clock: clk, Logger: newTestLogger(), Resolver: res,
		Limiter: newTestLimiter(clk), AllowedOrigins: []string{testOrigin},
		OpHandlers: []ClientOpHandler{fakeOpHandler{op: "echo", fn: func(_ context.Context, p principal.Principal, _ json.RawMessage) (json.RawMessage, error) {
			calls <- p
			return json.RawMessage(`{}`), nil
		}}},
		Authorizers: []RoomAuthorizer{fakeAuthorizer{prefix: "party", fn: func(_ context.Context, p principal.Principal, _ string) (bool, error) {
			calls <- p
			return true, nil
		}}},
	})
	require.NoError(t, err)
	srv := httptest.NewServer(gw)
	t.Cleanup(srv.Close)
	return gw, srv.URL, calls
}

func verifyFrames() map[string]map[string]string {
	return map[string]map[string]string{
		"操作":   {"op": "echo", "ref": "r1"},
		"訂閱房間": {"op": "subscribe", "ref": "r1", "room": PartyRoom(uuid.New())},
	}
}

func TestGateway_RevokedSessionCannotActWithoutNotice(t *testing.T) {
	for name, frame := range verifyFrames() {
		t.Run(name, func(t *testing.T) {
			res := newFakeResolver()
			p := principal.Principal{AccountID: uuid.New(), SessionID: uuid.New(), Kind: principal.KindMember}
			res.Set("token", p)
			gw, url, calls := newVerifyServer(t, res)
			conn, _, err := dialWS(t, url, testOrigin, "token")
			require.NoError(t, err)
			defer func() { _ = conn.CloseNow() }()
			waitRegistered(t, gw, p.SessionID)

			res.Revoke("token")
			writeJSON(t, conn, frame)

			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			for err == nil {
				_, _, err = conn.Read(ctx)
			}
			require.Equal(t, CloseSessionRevoked, websocket.CloseStatus(err))
			require.Empty(t, calls)
		})
	}
}

func TestGateway_UnverifiableSessionRejectsActionButKeepsConnection(t *testing.T) {
	for name, frame := range verifyFrames() {
		t.Run(name, func(t *testing.T) {
			res := newFakeResolver()
			p := principal.Principal{AccountID: uuid.New(), SessionID: uuid.New(), Kind: principal.KindMember}
			res.Set("token", p)
			gw, url, calls := newVerifyServer(t, res)
			conn, _, err := dialWS(t, url, testOrigin, "token")
			require.NoError(t, err)
			defer func() { _ = conn.CloseNow() }()
			waitRegistered(t, gw, p.SessionID)

			res.setErr(apperr.ErrSessionVerifying)
			writeJSON(t, conn, frame)
			var failed ErrorFrame
			readJSON(t, conn, &failed)
			require.Equal(t, "error", failed.Op)
			require.Equal(t, "SYSTEM_SESSION_VERIFYING", failed.Code)
			require.Equal(t, 1, failed.RetryAfter)
			require.Empty(t, calls)

			res.setErr(nil)
			writeJSON(t, conn, frame)
			var ack AckFrame
			readJSON(t, conn, &ack)
			require.Equal(t, "ack", ack.Op)
			require.Equal(t, p, <-calls)
		})
	}
}

func TestGateway_CloseAccountSessionsOnlyClosesThatAccount(t *testing.T) {
	res := newFakeResolver()
	target := principal.Principal{AccountID: uuid.New(), SessionID: uuid.New(), Kind: principal.KindMember}
	secondDevice := principal.Principal{AccountID: target.AccountID, SessionID: uuid.New(), Kind: principal.KindMember}
	other := principal.Principal{AccountID: uuid.New(), SessionID: uuid.New(), Kind: principal.KindMember}
	gw, url, _ := newVerifyServer(t, res)
	conns := make(map[string]*websocket.Conn)
	for token, p := range map[string]principal.Principal{"target": target, "second": secondDevice, "other": other} {
		res.Set(token, p)
		conn, _, err := dialWS(t, url, testOrigin, token)
		require.NoError(t, err)
		defer func() { _ = conn.CloseNow() }()
		waitRegistered(t, gw, p.SessionID)
		conns[token] = conn
	}

	gw.CloseAccountSessions(target.AccountID)

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	for _, token := range []string{"target", "second"} {
		_, _, err := conns[token].Read(ctx)
		require.Equal(t, CloseSessionRevoked, websocket.CloseStatus(err), token)
	}
	writeJSON(t, conns["other"], map[string]string{"op": "echo", "ref": "alive"})
	var ack AckFrame
	readJSON(t, conns["other"], &ack)
	require.Equal(t, "alive", ack.Ref)

	// 帳號重新登入後可以再連線。
	conn, _, err := dialWS(t, url, testOrigin, "target")
	require.NoError(t, err)
	defer func() { _ = conn.CloseNow() }()
	writeJSON(t, conn, map[string]string{"op": "echo", "ref": "back"})
	readJSON(t, conn, &ack)
	require.Equal(t, "back", ack.Ref)
}
