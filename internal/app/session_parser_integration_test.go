//go:build integration

// 用途：透過同一個 HTTP 伺服器確認 API 與 WebSocket 握手共用無效 session 的快取與來源額度。

package app_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/crypto"
	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
)

func TestInvalidSession_SharedAcrossHTTPAndWebSocket(t *testing.T) {
	s := newIdentityServer(t)
	ip := randomIP()
	fromAPI, fromWS := s.guest(t), s.guest(t)
	s.clk.Advance(31 * 24 * time.Hour)
	unknown := func() string {
		t.Helper()
		token, _, err := crypto.NewToken()
		require.NoError(t, err)
		return token
	}
	me := func(token string, want int) {
		t.Helper()
		r, _ := s.send(t, http.MethodGet, "/me", ip, token, "")
		require.Equal(t, want, r.status, string(r.body))
	}
	handshake := func(token string, want int) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		headers := http.Header{
			"Origin":          []string{frontend},
			"X-Forwarded-For": []string{ip},
			"Cookie":          []string{httpx.SessionCookieName + "=" + token},
		}
		conn, resp, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(s.srv.URL, "http")+"/ws", &websocket.DialOptions{HTTPHeader: headers})
		if conn != nil {
			defer func() { _ = conn.CloseNow() }()
		}
		require.NotNil(t, resp, "%v", err)
		if resp.Body != nil {
			_ = resp.Body.Close()
		}
		require.Equal(t, want, resp.StatusCode)
		if want == http.StatusSwitchingProtocols {
			require.NoError(t, err)
		} else {
			require.Error(t, err)
		}
	}

	me(fromAPI, http.StatusUnauthorized)
	handshake(fromWS, http.StatusSwitchingProtocols)
	for range 18 {
		me(unknown(), http.StatusUnauthorized)
	}

	// 額度已用完，另一個入口已確認過期的 cookie 仍可直接當成匿名。
	me(fromWS, http.StatusUnauthorized)
	handshake(fromAPI, http.StatusSwitchingProtocols)
	handshake(unknown(), http.StatusTooManyRequests)
	me(unknown(), http.StatusTooManyRequests)
	s.clk.Advance(time.Minute)
	me(unknown(), http.StatusUnauthorized)
}
