//go:build integration

// 用途：直接寫入封禁資料，驗證兩種封禁都阻擋登入並撤銷既有登入，而且不影響公會、隊伍和申請。

package app_test

import (
	"context"
	"net"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/identity/discord"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func newDiscordServer(t *testing.T) (identityServer, *discord.Fake) {
	t.Helper()
	dc := discord.NewFake(frontend + "/auth/discord/callback")
	c := newContainerWithDiscord(t, dc)
	h, _, err := c.HTTPHandler()
	require.NoError(t, err)
	return startIdentityServer(t, c, h), dc
}

func (s identityServer) banAccount(t *testing.T, accountID uuid.UUID, until *time.Time) uuid.UUID {
	t.Helper()
	id := uuid.New()
	_, err := s.pool.Exec(t.Context(), `INSERT INTO identity.bans (id, provider, account_id, created_at, banned_until)
		VALUES ($1, 'ACCOUNT', $2, $3, $4)`, id, accountID, s.clk.Now(), until)
	require.NoError(t, err)
	return id
}

func (s identityServer) banDiscord(t *testing.T, subject string, until *time.Time) uuid.UUID {
	t.Helper()
	id := uuid.New()
	_, err := s.pool.Exec(t.Context(), `INSERT INTO identity.bans (id, provider, subject, created_at, banned_until)
		VALUES ($1, 'DISCORD', $2, $3, $4)`, id, subject, s.clk.Now(), until)
	require.NoError(t, err)
	return id
}

func (s identityServer) liftBan(t *testing.T, id uuid.UUID) {
	t.Helper()
	res, err := s.pool.Exec(t.Context(), `UPDATE identity.bans SET lifted_at=$2 WHERE id=$1 AND lifted_at IS NULL`, id, s.clk.Now())
	require.NoError(t, err)
	require.Equal(t, int64(1), res.RowsAffected())
}

func (s identityServer) bindDiscord(t *testing.T, actor partyActor, subject string) uuid.UUID {
	t.Helper()
	id := s.membershipAccount(t, actor)
	_, err := s.pool.Exec(t.Context(), `INSERT INTO identity.auth_identities (id, account_id, provider, subject, created_at)
		VALUES ($1, $2, 'DISCORD', $3, $4)`, uuid.New(), id, subject, s.clk.Now())
	require.NoError(t, err)
	return id
}

func requireBannedDiscordLogin(t *testing.T, s identityServer, dc *discord.Fake, subject string) {
	t.Helper()
	r, token := guestDiscordLogin(t, s, dc, "", subject)
	require.Equal(t, http.StatusForbidden, r.status, string(r.body))
	require.Equal(t, "IDENTITY_ACCOUNT_BANNED", problem(t, r).Code)
	require.Empty(t, token)
}

func requireDiscordLogin(t *testing.T, s identityServer, dc *discord.Fake, subject string) string {
	t.Helper()
	r, token := guestDiscordLogin(t, s, dc, "", subject)
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	require.NotEmpty(t, token)
	return token
}

func TestAccountBans_QuickLoginAndDirectEligibility(t *testing.T) {
	s, _ := newDiscordServer(t)
	user := s.quickLoginMember(t, "ACCBAN", 80)
	other := s.loginExistingMember(t, "ACCBAN")
	accountID := s.membershipAccount(t, user)
	checkDirect := func(want bool) {
		t.Helper()
		_, found, err := s.container.Identity.FindDirectPeer(t.Context(), s.pool, user.characterID)
		require.NoError(t, err)
		require.Equal(t, want, found)
		ok, err := s.container.Identity.HasDirectCharacter(t.Context(), s.pool, accountID)
		require.NoError(t, err)
		require.Equal(t, want, ok)
	}
	checkDirect(true)
	ban := s.banAccount(t, accountID, nil)
	checkDirect(false)
	r := s.membershipRequest(t, partyActor{}, http.MethodPost, "/auth/quick-login", `{"intent":"login","account_name":"ACCBAN","pin":"1234"}`, http.StatusForbidden)
	require.Equal(t, "IDENTITY_ACCOUNT_BANNED", problem(t, r).Code)
	for _, actor := range []partyActor{user, other} {
		s.membershipRequest(t, actor, http.MethodGet, "/me", "", http.StatusUnauthorized)
	}
	s.liftBan(t, ban)
	checkDirect(true)
	s.membershipRequest(t, user, http.MethodGet, "/me", "", http.StatusUnauthorized)
	require.Equal(t, user.characterID, s.loginExistingMember(t, "ACCBAN").characterID)
}

func TestAccountBans_UnknownDiscordBlockedUntilExpiry(t *testing.T) {
	s, dc := newDiscordServer(t)
	const subject = "1234567890123456789"
	until := s.clk.Now().Add(time.Minute)
	s.banDiscord(t, subject, &until)
	requireBannedDiscordLogin(t, s, dc, subject)
	s.requireGuildCount(t, 0, "SELECT count(*) FROM identity.auth_identities WHERE subject=$1", subject)
	s.clk.Set(until)
	requireDiscordLogin(t, s, dc, subject)
}

func TestAccountBans_DiscordAndAccountIndependent(t *testing.T) {
	s, dc := newDiscordServer(t)
	id := s.bindDiscord(t, s.member(t, "BANOWNER", 80), "910")
	first := s.banAccount(t, id, nil)
	requireBannedDiscordLogin(t, s, dc, "910")
	second := s.banDiscord(t, "910", nil)
	s.liftBan(t, first)
	requireBannedDiscordLogin(t, s, dc, "910")
	until := s.clk.Now().Add(time.Hour)
	s.banAccount(t, id, &until)
	s.liftBan(t, second)
	requireBannedDiscordLogin(t, s, dc, "910")
	s.clk.Set(until)
	requireDiscordLogin(t, s, dc, "910")
}

func (s identityServer) startRevocationSubscriptions(t *testing.T, conns ...*websocket.Conn) {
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
			Reset:                  func() { once.Do(func() { close(ready) }) },
			SessionRevoked:         s.container.Gateway.CloseSession,
			AccountSessionsRevoked: s.container.Gateway.CloseAccountSessions,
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
func interruptibleRedis(t *testing.T) (*redis.Client, func(bool)) {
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

func TestAccountBans_ResyncAfterRedisOutage(t *testing.T) {
	rdb, setOnline := interruptibleRedis(t)
	c := newContainerWithClients(t, discord.NewFake(frontend+"/auth/discord/callback"), rdb)
	t.Cleanup(func() { setOnline(true) })
	h, _, err := c.HTTPHandler()
	require.NoError(t, err)
	s := startIdentityServer(t, c, h)
	bystander := s.member(t, "BANREC", 80)
	user := s.quickLoginMember(t, "BANMISS", 80)
	target := dialTestWS(t, s.srv, user.token)
	other := dialTestWS(t, s.srv, bystander.token)
	accountID := s.membershipAccount(t, user)
	s.startRevocationSubscriptions(t, target, other)

	setOnline(false)
	require.Error(t, rdb.Ping(t.Context()).Err())
	s.banAccount(t, accountID, nil)
	login := func(status int) result {
		return s.membershipRequest(t, partyActor{}, http.MethodPost, "/auth/quick-login", `{"intent":"login","account_name":"BANMISS","pin":"1234"}`, status)
	}
	require.Equal(t, "SYSTEM_SESSION_VERIFYING", problem(t, login(http.StatusServiceUnavailable)).Code)
	s.membershipRequest(t, user, http.MethodGet, "/me", "", http.StatusServiceUnavailable)
	// 後台恢復連線後補刪 session，本服務還沒重新訂閱，收不到通知。
	require.NoError(t, testkit.NewRedis(t).Del(t.Context(), "identity:account-sessions:"+accountID.String()).Err())
	setOnline(true)

	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	_, _, err = target.Read(ctx)
	require.Equal(t, realtime.CloseSessionRevoked, websocket.CloseStatus(err), "%v", err)
	readWSUntil(t, other, func(ev realtime.WireEvent) bool { return ev.Type == realtime.EventSystemResync })
	s.membershipRequest(t, bystander, http.MethodGet, "/me", "", http.StatusOK)
	s.membershipRequest(t, user, http.MethodGet, "/me", "", http.StatusUnauthorized)
	require.Equal(t, "IDENTITY_ACCOUNT_BANNED", problem(t, login(http.StatusForbidden)).Code)
	require.NoError(t, other.Close(websocket.StatusNormalClosure, ""))
}

func TestAccountBans_RevokeLoginsAndRetainParticipation(t *testing.T) {
	t.Run("Discord", func(t *testing.T) { checkBanRevocation(t, false) })
	t.Run("Account", func(t *testing.T) { checkBanRevocation(t, true) })
}

func checkBanRevocation(t *testing.T, byAccount bool) {
	t.Helper()
	s, dc := newDiscordServer(t)
	user := s.quickLoginMember(t, "BANUSER", 80)
	accountID := s.bindDiscord(t, user, "123456")
	s.membershipGuild(t, user, `{"name":"保留會員資格","join_mode":"OPEN"}`)
	raid := s.firstRaidTargetID(t)
	other := s.approvalParty(t, s.member(t, "BANLEAD", 90), raid)
	application, _ := s.apply(t, user, other.ID, "", http.StatusCreated)
	own := s.approvalParty(t, user, raid, `"timing":"SCHEDULED"`, `"scheduled_at":"2026-12-08T06:00:00Z"`)
	token := requireDiscordLogin(t, s, dc, "123456")
	require.NotEqual(t, user.token, token)
	actors := []partyActor{user, {token: token}}
	connections := make([]*websocket.Conn, len(actors))
	for i, actor := range actors {
		connections[i] = dialTestWS(t, s.srv, actor.token)
		s.membershipRequest(t, actor, http.MethodGet, "/me", "", http.StatusOK)
	}
	s.startRevocationSubscriptions(t, connections...)
	require.Len(t, testkit.AccountSessions(t, s.container.Redis, accountID), 2)

	// 封禁資料由外部寫入，後端在下一次登入嘗試時拒絕並撤銷所有裝置。
	var ban uuid.UUID
	if byAccount {
		ban = s.banAccount(t, accountID, nil)
	} else {
		ban = s.banDiscord(t, "123456", nil)
	}
	requireBannedDiscordLogin(t, s, dc, "123456")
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
	require.Empty(t, testkit.AccountSessions(t, s.container.Redis, accountID))
	s.requireGuildCount(t, 1, "SELECT count(*) FROM guild.guild_members WHERE account_id=$1", accountID)
	s.requireGuildCount(t, 1, "SELECT count(*) FROM party.party_members WHERE party_id=$1 AND character_id=$2 AND left_at IS NULL", own.ID, user.characterID)
	status, reason := s.applicationStatus(t, application.ID)
	require.Equal(t, "PENDING", status)
	require.Nil(t, reason)
	retry := s.membershipRequest(t, partyActor{}, http.MethodPost, "/auth/quick-login", `{"intent":"login","account_name":"BANUSER","pin":"1234"}`, http.StatusForbidden)
	require.Equal(t, "IDENTITY_ACCOUNT_BANNED", problem(t, retry).Code)
	s.liftBan(t, ban)
	for _, actor := range actors {
		s.membershipRequest(t, actor, http.MethodGet, "/me", "", http.StatusUnauthorized)
	}
	again := s.loginExistingMember(t, "BANUSER")
	require.Equal(t, user.characterID, again.characterID)
}
