//go:build integration

// 用途：驗證封禁透過共用撤銷通知關閉既有連線，並保留成員的公會、隊伍和申請。

package app_test

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/identity/discord"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func (s identityServer) startBanSubscriptions(t *testing.T, conns ...*websocket.Conn) {
	t.Helper()
	// 握手完成時連線可能尚未登記。收到訂閱回覆後，首次同步才會涵蓋所有裝置。
	for _, conn := range conns {
		require.Equal(t, "ack", subscribeRoom(t, conn, realtime.RoomPartiesPublic).Op)
	}
	ctx, cancel := context.WithCancel(t.Context())
	ready, done := make(chan struct{}), make(chan error, 1)
	var once sync.Once
	go func() {
		done <- s.container.Control.Run(ctx, realtime.ControlHandlers{
			Reset:          func() { once.Do(func() { close(ready) }) },
			SessionRevoked: s.container.Gateway.CloseSession,
		})
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			require.NoError(t, err)
		case <-time.After(5 * time.Second):
			t.Error("撤銷通知訂閱未停止")
		}
	})
	select {
	case <-ready:
	case <-time.After(5 * time.Second):
		t.Fatal("未完成撤銷通知訂閱")
	}
	startGatewayAndOutbox(t, s.container, false)
	for _, conn := range conns {
		readWSUntil(t, conn, func(ev realtime.WireEvent) bool { return ev.Type == realtime.EventSystemResync })
	}
}

// 只中斷這個 client 的連線，其他測試仍能使用同一台 Redis。
func interruptibleAdminRedis(t *testing.T) (*redis.Client, func(bool)) {
	t.Helper()
	opts := *testkit.NewRedis(t).Options()
	opts.MaxRetries = -1
	dial := opts.Dialer
	require.NotNil(t, dial)
	var mu sync.Mutex
	var conns []net.Conn
	online := true
	opts.Dialer = func(ctx context.Context, network, addr string) (net.Conn, error) {
		mu.Lock()
		defer mu.Unlock()
		if !online {
			return nil, net.ErrClosed
		}
		conn, err := dial(ctx, network, addr)
		if err == nil {
			conns = append(conns, conn)
		}
		return conn, err
	}
	rdb := redis.NewClient(&opts)
	t.Cleanup(func() { _ = rdb.Close() })
	return rdb, func(available bool) {
		mu.Lock()
		defer mu.Unlock()
		online = available
		if !online {
			for _, conn := range conns {
				_ = conn.Close()
			}
			conns = nil
		}
	}
}

func TestAdminBans_ResyncAfterRedisOutage(t *testing.T) {
	rdb, setOnline := interruptibleAdminRedis(t)
	c := newContainerWithClients(t, discord.NewFake(frontend+"/auth/discord/callback"), rdb)
	t.Cleanup(func() { setOnline(true) })
	h, err := c.HTTPHandlerWithTestRoutes(c.Moderation.AdminRoutes())
	require.NoError(t, err)
	s := startIdentityServer(t, c, h)
	admin := s.contentAdmin(t, "BANREC")
	user := s.quickLoginMember(t, "BANMISS", 80)
	s.bindBanTarget(t, user, "864")
	target := dialTestWS(t, s.srv, user.token)
	other := dialTestWS(t, s.srv, admin.token)
	s.startBanSubscriptions(t, target, other)

	setOnline(false)
	require.Error(t, rdb.Ping(t.Context()).Err())
	s.createAdminBan(t, admin, `{"discord_id":"864"}`)
	s.membershipRequest(t, user, http.MethodGet, "/me", "", http.StatusUnauthorized)
	setOnline(true)

	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	_, _, err = target.Read(ctx)
	require.Equal(t, realtime.CloseSessionRevoked, websocket.CloseStatus(err), "%v", err)
	readWSUntil(t, other, func(ev realtime.WireEvent) bool { return ev.Type == realtime.EventSystemResync })
	s.membershipRequest(t, admin, http.MethodGet, "/me", "", http.StatusOK)
	require.NoError(t, other.Close(websocket.StatusNormalClosure, ""))
}

func TestAdminBans_RevokeLoginsAndRetainParticipation(t *testing.T) {
	t.Run("Discord", func(t *testing.T) { checkBanRevocation(t, false) })
	t.Run("Account", func(t *testing.T) { checkBanRevocation(t, true) })
}

func checkBanRevocation(t *testing.T, byAccount bool) {
	t.Helper()
	s, dc := newAdminServerWithDiscord(t)
	admin := s.contentAdmin(t, "BANADMIN")
	user := s.quickLoginMember(t, "BANUSER", 80)
	accountID := s.bindBanTarget(t, user, "123456")
	s.membershipGuild(t, user, `{"name":"保留會員資格","join_mode":"OPEN"}`)
	raid := s.firstRaidTargetID(t)
	other := s.approvalParty(t, s.member(t, "BANLEAD", 90), raid)
	application, _ := s.apply(t, user, other.ID, "", http.StatusCreated)
	own := s.approvalParty(t, user, raid, `"timing":"SCHEDULED"`, `"scheduled_at":"2026-12-08T06:00:00Z"`)
	login, token := guestDiscordLogin(t, s, dc, "", "123456")
	require.Equal(t, http.StatusOK, login.status, string(login.body))
	require.NotEmpty(t, token)
	require.NotEqual(t, user.token, token)
	actors := []partyActor{user, {token: token}}
	connections := make([]*websocket.Conn, len(actors))
	for i, actor := range actors {
		connections[i] = dialTestWS(t, s.srv, actor.token)
		s.membershipRequest(t, actor, http.MethodGet, "/me", "", http.StatusOK)
	}
	s.startBanSubscriptions(t, connections...)
	s.requireGuildCount(t, 2, "SELECT count(*) FROM identity.sessions WHERE account_id=$1 AND revoked_at IS NULL", accountID)
	body := `{"discord_id":"123456","reason":"管理紀錄"}`
	if byAccount {
		body = fmt.Sprintf(`{"account_id":%q,"reason":"管理紀錄"}`, accountID)
	}
	ban := s.createAdminBan(t, admin, body)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for i, actor := range actors {
		s.membershipRequest(t, actor, http.MethodGet, "/me", "", http.StatusUnauthorized)
		for {
			_, _, err := connections[i].Read(ctx)
			if err != nil {
				require.Equal(t, realtime.CloseSessionRevoked, websocket.CloseStatus(err), "%v", err)
				break
			}
		}
	}
	s.requireGuildCount(t, 0, "SELECT count(*) FROM identity.sessions WHERE account_id=$1 AND revoked_at IS NULL", accountID)
	s.requireGuildCount(t, 1, "SELECT count(*) FROM guild.guild_members WHERE account_id=$1", accountID)
	s.requireGuildCount(t, 1, "SELECT count(*) FROM party.party_members WHERE party_id=$1 AND character_id=$2 AND left_at IS NULL", own.ID, user.characterID)
	status, reason := s.applicationStatus(t, application.ID)
	require.Equal(t, "PENDING", status)
	require.Nil(t, reason)
	retry := s.membershipRequest(t, partyActor{}, http.MethodPost, "/auth/quick-login", `{"intent":"login","account_name":"BANUSER","pin":"1234"}`, http.StatusForbidden)
	require.Equal(t, "IDENTITY_ACCOUNT_BANNED", problem(t, retry).Code)
	s.membershipRequest(t, admin, http.MethodDelete, adminBans+"/"+ban["id"].(string), "", http.StatusNoContent)
	for _, actor := range actors {
		s.membershipRequest(t, actor, http.MethodGet, "/me", "", http.StatusUnauthorized)
	}
	again := s.loginExistingMember(t, "BANUSER")
	require.Equal(t, user.characterID, again.characterID)
}
