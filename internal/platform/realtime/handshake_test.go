// 用途：驗證 session 解析完成後、連線登記前發生撤銷或重新同步時，該連線不會被當成有效連線。

package realtime

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

// handshakeResolver 在回傳解析結果前執行 during，模擬握手期間抵達的控制訊息。
type handshakeResolver struct {
	*fakeResolver
	during func(principal.Principal)
}

func (r *handshakeResolver) Resolve(ctx context.Context, token string) (principal.Principal, error) {
	p, err := r.fakeResolver.Resolve(ctx, token)
	r.during(p)
	return p, err
}

func TestGateway_ControlDuringHandshakeClosesConnection(t *testing.T) {
	for name, tc := range map[string]struct {
		during func(*Gateway, principal.Principal)
		want   websocket.StatusCode
	}{
		"撤銷 session": {func(gw *Gateway, p principal.Principal) { gw.CloseSession(p.SessionID) }, CloseSessionRevoked},
		"重新同步":       {func(gw *Gateway, _ principal.Principal) { gw.HandleResync(context.Background()) }, websocket.StatusTryAgainLater},
	} {
		t.Run(name, func(t *testing.T) {
			res := &handshakeResolver{fakeResolver: newFakeResolver()}
			res.Set("token", principal.Principal{AccountID: uuid.New(), SessionID: uuid.New(), Kind: principal.KindMember})
			clk := testkit.NewClock()
			gw, err := NewGateway(GatewayConfig{
				Redis: newDeadRedis(t), Clock: clk, Logger: newTestLogger(), Resolver: res,
				Limiter: newTestLimiter(clk), AllowedOrigins: []string{testOrigin},
			})
			require.NoError(t, err)
			res.during = func(p principal.Principal) { tc.during(gw, p) }
			srv := httptest.NewServer(gw)
			defer srv.Close()

			conn, _, err := dialWS(t, srv.URL, testOrigin, "token")
			require.NoError(t, err)
			defer func() { _ = conn.CloseNow() }()

			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			_, _, err = conn.Read(ctx)
			require.Equal(t, tc.want, websocket.CloseStatus(err))
		})
	}
}

// 撤銷訊息遺失時只能靠重新同步；清快取期間用舊身分建立的連線也必須被重驗。
func TestGateway_ConnectionDuringSessionResetIsReverified(t *testing.T) {
	res := newFakeResolver()
	p := principal.Principal{AccountID: uuid.New(), SessionID: uuid.New(), Kind: principal.KindMember}
	res.Set("token", p)
	clk := testkit.NewClock()
	var reset func()
	gw, err := NewGateway(GatewayConfig{
		Redis: newDeadRedis(t), Clock: clk, Logger: newTestLogger(), Resolver: res,
		Limiter: newTestLimiter(clk), AllowedOrigins: []string{testOrigin},
		OnResetSessions: func() { reset() },
	})
	require.NoError(t, err)
	srv := httptest.NewServer(gw)
	defer srv.Close()

	var conn *websocket.Conn
	reset = func() {
		conn, _, err = dialWS(t, srv.URL, testOrigin, "token")
		require.NoError(t, err)
		waitRegistered(t, gw, p.SessionID)
		// 快取清掉之後，解析結果才反映撤銷。
		res.Revoke("token")
	}
	gw.HandleResync(t.Context())
	defer func() { _ = conn.CloseNow() }()

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	_, _, err = conn.Read(ctx)
	require.Equal(t, CloseSessionRevoked, websocket.CloseStatus(err))
}

func TestGateway_RemembersBoundedNumberOfRevokedSessions(t *testing.T) {
	clk := testkit.NewClock()
	gw, err := NewGateway(GatewayConfig{
		Redis: newDeadRedis(t), Clock: clk, Logger: newTestLogger(), Resolver: newFakeResolver(),
		Limiter: newTestLimiter(clk),
	})
	require.NoError(t, err)

	first, last := uuid.New(), uuid.New()
	gw.CloseSession(first)
	for range 9_999 {
		gw.CloseSession(uuid.New())
	}
	require.Contains(t, gw.revokedSessions.seen, first)
	gw.CloseSession(last)

	require.Len(t, gw.revokedSessions.seen, 10_000)
	require.NotContains(t, gw.revokedSessions.seen, first)
	require.Contains(t, gw.revokedSessions.seen, last)
}
