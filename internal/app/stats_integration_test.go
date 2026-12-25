//go:build integration

// 用途：stats 與即時事件端到端整合測試（需要真的 PostgreSQL 與 Redis）：
// 驗證 GET /stats/online 與 WebSocket PresenceTracker 連動、stats.online-broadcast 推播，
// 以及 PATCH /me/characters 更新透過 outbox 推播 character.updated 給擁有者帳號。

package app_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	catalogdata "github.com/tian841224/oneshort-backend/db/catalog"
	"github.com/tian841224/oneshort-backend/internal/app"
	"github.com/tian841224/oneshort-backend/internal/events"
	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
)

func newRealtimeAppServer(t *testing.T) (*app.Container, *httptest.Server) {
	t.Helper()
	c := newContainer(t)
	seed, err := catalogdata.Load()
	require.NoError(t, err)
	_, err = c.Catalog.SeedCatalog(context.Background(), seed)
	require.NoError(t, err)

	h, _, err := c.HTTPHandler()
	require.NoError(t, err)
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return c, srv
}

func startGatewayAndOutbox(t *testing.T, c *app.Container, withOutbox bool) {
	t.Helper()
	rtCtx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Go(func() {
		_ = c.Gateway.Run(rtCtx)
	})
	if withOutbox {
		wg.Go(func() {
			_ = c.OutboxDispatcher.Run(rtCtx)
		})
	}
	t.Cleanup(func() {
		closeCtx, closeCancel := context.WithTimeout(context.Background(), 3*time.Second)
		c.Gateway.Close(closeCtx)
		closeCancel()
		cancel()
		wg.Wait()
	})
}

func dialTestWS(t *testing.T, srv *httptest.Server, sessionToken string) *websocket.Conn {
	t.Helper()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws"
	hdr := http.Header{
		"Origin":          []string{frontend},
		"X-Forwarded-For": []string{randomIP()},
	}
	if sessionToken != "" {
		hdr.Add("Cookie", httpx.SessionCookieName+"="+sessionToken)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	conn, resp, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: hdr})
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.CloseNow() })

	// 伺服器登記連線後才會回覆操作。登記前若發生重新同步，連線會被要求重連，所以等到回覆才交給測試使用。
	const ref = "dial-ready"
	require.NoError(t, conn.Write(ctx, websocket.MessageText,
		[]byte(`{"op":"unsubscribe","ref":"`+ref+`","room":"`+realtime.RoomBroadcast+`"}`)))
	for {
		_, raw, err := conn.Read(ctx)
		require.NoError(t, err)
		var reply realtime.AckFrame
		require.NoError(t, json.Unmarshal(raw, &reply))
		if reply.Ref == ref {
			return conn
		}
	}
}

func readWSUntil(t *testing.T, conn *websocket.Conn, match func(realtime.WireEvent) bool) realtime.WireEvent {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for {
		_, raw, err := conn.Read(ctx)
		require.NoError(t, err)
		var ev realtime.WireEvent
		require.NoError(t, json.Unmarshal(raw, &ev))
		if match(ev) {
			return ev
		}
	}
}

func getOnlineCountHTTP(t *testing.T, srv *httptest.Server, token string) int64 {
	t.Helper()
	hdr := http.Header{"X-Forwarded-For": []string{randomIP()}}
	if token != "" {
		hdr.Add("Cookie", httpx.SessionCookieName+"="+token)
	}
	r := do(t, srv, http.MethodGet, "/api/v3/stats/online", hdr)
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	require.Equal(t, "no-store", r.header.Get("Cache-Control"))
	var body struct {
		OnlineCount int64 `json:"online_count"`
	}
	r.decode(t, &body)
	return body.OnlineCount
}

func TestStatsAPI_OnlineCountTracksWebSocketConnections(t *testing.T) {
	c, srv := newRealtimeAppServer(t)
	startGatewayAndOutbox(t, c, false)

	s := identityServer{srv: srv, pool: c.Pool}
	guestToken := s.guest(t)

	baseline := getOnlineCountHTTP(t, srv, "")

	ws1 := dialTestWS(t, srv, "")
	ws2 := dialTestWS(t, srv, guestToken)

	require.Eventually(t, func() bool {
		return getOnlineCountHTTP(t, srv, "") == baseline+2
	}, 3*time.Second, 20*time.Millisecond)
	require.Equal(t, baseline+2, getOnlineCountHTTP(t, srv, guestToken))

	require.NoError(t, ws1.Close(websocket.StatusNormalClosure, "bye"))
	require.Eventually(t, func() bool {
		return getOnlineCountHTTP(t, srv, "") == baseline+1
	}, 3*time.Second, 20*time.Millisecond)

	require.NoError(t, ws2.Close(websocket.StatusNormalClosure, "bye"))
	require.Eventually(t, func() bool {
		return getOnlineCountHTTP(t, srv, "") == baseline
	}, 3*time.Second, 20*time.Millisecond)
}

func TestStatsBroadcast_PushesOnlineCountToWebSocketClients(t *testing.T) {
	c, srv := newRealtimeAppServer(t)

	// 先建立 WebSocket 連線再啟動 Gateway.Run，確保訂閱 rt:events 就緒後必定送出初始 system.resync。
	ws := dialTestWS(t, srv, "")
	startGatewayAndOutbox(t, c, false)
	_ = readWSUntil(t, ws, func(ev realtime.WireEvent) bool {
		return ev.Type == realtime.EventSystemResync
	})

	require.NoError(t, c.Stats.BroadcastOnlineCount(context.Background()))

	ev := readWSUntil(t, ws, func(ev realtime.WireEvent) bool {
		return ev.Type == events.TypeSystemOnlineCount
	})
	require.Empty(t, ev.ID)
	require.Equal(t, realtime.RoomBroadcast, ev.Room)

	var payload events.SystemOnlineCount
	require.NoError(t, json.Unmarshal(ev.Data, &payload))
	require.GreaterOrEqual(t, payload.OnlineCount, int64(1))
}

func TestCharacterUpdated_EndToEndOutboxToWebSocket(t *testing.T) {
	c, srv := newRealtimeAppServer(t)

	s := identityServer{srv: srv, pool: c.Pool}

	// 建立會員 A（可改玩家代碼、名稱、職業與等級）。
	memberA := s.registerWithCharacter(t, "RTCHAR1", `{"player_code":"TEST0072","name":"原名稱","job_class_id":100,"level":50}`)
	tokenA := memberA.token

	// 建立另一位訪客 B，驗證不會收到 A 的角色更新事件。
	tokenB := s.guest(t)
	meBRes, _ := s.send(t, http.MethodGet, "/me", randomIP(), tokenB, "")
	require.Equal(t, http.StatusOK, meBRes.status)
	var meB struct {
		Account struct {
			ID uuid.UUID `json:"id"`
		} `json:"account"`
	}
	meBRes.decode(t, &meB)

	// 先建立兩條 WebSocket 連線再啟動 Gateway.Run 與 OutboxDispatcher，
	// 以初始 system.resync 作為 Gateway 已完成訂閱 rt:events 的明確訊號。
	wsA := dialTestWS(t, srv, tokenA)
	wsB := dialTestWS(t, srv, tokenB)
	startGatewayAndOutbox(t, c, true)

	_ = readWSUntil(t, wsA, func(ev realtime.WireEvent) bool {
		return ev.Type == realtime.EventSystemResync
	})
	_ = readWSUntil(t, wsB, func(ev realtime.WireEvent) bool {
		return ev.Type == realtime.EventSystemResync
	})

	patchRes, _ := s.send(t, http.MethodPatch, "/me/characters/"+memberA.characterID.String(), randomIP(), tokenA,
		`{"player_code":"TEST0073","name":"新名稱","job_class_id":132,"level":160}`)
	require.Equal(t, http.StatusOK, patchRes.status, string(patchRes.body))

	ev := readWSUntil(t, wsA, func(ev realtime.WireEvent) bool {
		return ev.Type == events.TypeCharacterUpdated
	})
	require.NotEmpty(t, ev.ID)
	require.Equal(t, realtime.AccountRoom(s.membershipAccount(t, memberA)), ev.Room)

	require.NotContains(t, string(ev.Data), "RTCHAR1", "事件不得包含註冊帳號")
	require.NotContains(t, string(ev.Data), "TEST0072")
	var got events.CharacterUpdated
	require.NoError(t, json.Unmarshal(ev.Data, &got))
	require.Equal(t, memberA.characterID, got.CharacterID)
	require.NotNil(t, got.PlayerCode)
	require.Equal(t, "TEST0073", *got.PlayerCode)
	require.Equal(t, "新名稱", got.Name)
	require.Equal(t, int16(132), got.JobClassID)
	require.Equal(t, int16(160), got.Level)
	require.True(t, got.IsActive)

	// 向 B 的個人房發送標記事件，確認在此之前 B 沒有收到任何 character.updated。
	c.Publisher.PublishDirect(context.Background(), realtime.DirectEvent{
		Room: realtime.AccountRoom(meB.Account.ID),
		Type: "test.marker",
		Data: map[string]string{"ok": "1"},
	})
	marker := readWSUntil(t, wsB, func(ev realtime.WireEvent) bool {
		require.NotEqual(t, events.TypeCharacterUpdated, ev.Type, "不應收到其他帳號的 character.updated 事件")
		return ev.Type == "test.marker"
	})
	require.Equal(t, realtime.AccountRoom(meB.Account.ID), marker.Room)
}
