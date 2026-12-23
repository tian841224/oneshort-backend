//go:build integration

// 用途：驗證登入 session 以 Redis 為唯一來源：後台直接刪除 key 並發出通知後全部裝置登出，
// Redis 中斷、重啟與資料遺失時的行為，以及訪客過期排程不會在 Redis 中斷時結束任何訪客。

package app_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync/atomic"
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

// revokeAsBackoffice 照後台的約定撤銷帳號：刪除一個 key，再發一則通知。
// key 與通知內容刻意寫死，格式變動會讓已上線的後台失效。
func (s identityServer) revokeAsBackoffice(t *testing.T, accountID uuid.UUID) {
	t.Helper()
	require.NoError(t, s.container.Redis.Do(t.Context(), "DEL", "identity:account-sessions:"+accountID.String()).Err())
	require.NoError(t, s.container.Redis.Do(t.Context(), "PUBLISH", "rt:control",
		fmt.Sprintf(`{"type":"account.sessions_revoked","account_id":"%s"}`, accountID)).Err())
}

func requireWSRevoked(t *testing.T, conn *websocket.Conn) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for {
		if _, _, err := conn.Read(ctx); err != nil {
			require.Equal(t, realtime.CloseSessionRevoked, websocket.CloseStatus(err), "%v", err)
			return
		}
	}
}

func newInterruptibleServer(t *testing.T) (identityServer, func(bool)) {
	t.Helper()
	rdb, setOnline := interruptibleRedis(t)
	c := newContainerWithClients(t, discord.NewFake(frontend+"/auth/discord/callback"), rdb)
	t.Cleanup(func() { setOnline(true) })
	h, _, err := c.HTTPHandler()
	require.NoError(t, err)
	return startIdentityServer(t, c, h), setOnline
}

func TestSessionRedis_BackofficeBanLogsOutEveryDevice(t *testing.T) {
	for _, byAccount := range []bool{true, false} {
		t.Run(fmt.Sprintf("byAccount=%t", byAccount), func(t *testing.T) {
			s, dc := newDiscordServer(t)
			first := s.quickLoginMember(t, "BOBAN", 80)
			second := s.loginExistingMember(t, "BOBAN")
			bystander := s.member(t, "BOOTHER", 80)
			accountID := s.bindDiscord(t, first, "771")
			conns := []*websocket.Conn{dialTestWS(t, s.srv, first.token), dialTestWS(t, s.srv, second.token)}
			other := dialTestWS(t, s.srv, bystander.token)
			s.startRevocationSubscriptions(t, append(conns, other)...)

			var ban uuid.UUID
			if byAccount {
				ban = s.banAccount(t, accountID, nil)
			} else {
				ban = s.banDiscord(t, "771", nil)
			}
			s.revokeAsBackoffice(t, accountID)

			for i, actor := range []partyActor{first, second} {
				s.membershipRequest(t, actor, http.MethodGet, "/me", "", http.StatusUnauthorized)
				requireWSRevoked(t, conns[i])
			}
			requireBannedDiscordLogin(t, s, dc, "771")
			s.membershipRequest(t, bystander, http.MethodGet, "/me", "", http.StatusOK)
			require.Equal(t, "ack", subscribeRoom(t, other, realtime.RoomLobby).Op)

			s.liftBan(t, ban)
			s.membershipRequest(t, first, http.MethodGet, "/me", "", http.StatusUnauthorized)
			again := s.loginExistingMember(t, "BOBAN")
			s.membershipRequest(t, again, http.MethodGet, "/me", "", http.StatusOK)
		})
	}
}

// 漏收通知時連線可能還開著，但不能再執行操作。
func TestSessionRedis_MissedNoticeStillBlocksWebSocketOps(t *testing.T) {
	s := newIdentityServer(t)
	user := s.member(t, "MISSED", 80)
	conn := dialTestWS(t, s.srv, user.token)
	require.Equal(t, "ack", subscribeRoom(t, conn, realtime.RoomLobby).Op)
	require.NoError(t, s.container.Redis.Del(t.Context(), "identity:account-sessions:"+s.membershipAccount(t, user).String()).Err())
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	require.NoError(t, conn.Write(ctx, websocket.MessageText, fmt.Appendf(nil,
		`{"op":"chat.send","ref":"x","room":"lobby","client_msg_id":%q,"body":"不該送出"}`, uuid.NewString())))
	requireWSRevoked(t, conn)
	require.Zero(t, s.countRows(t, `SELECT count(*) FROM messaging.chat_messages`))
}

// failSessionReads 開啟後只讓 session 查詢失敗，模擬驗證 session 時的短暫錯誤，其餘 Redis 操作正常。
type failSessionReads struct{ on atomic.Bool }

func (h *failSessionReads) DialHook(next redis.DialHook) redis.DialHook { return next }

func (h *failSessionReads) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}

func (h *failSessionReads) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		if h.on.Load() && strings.HasSuffix(cmd.Name(), "_ro") {
			err := errors.New("連線中斷")
			cmd.SetErr(err)
			return err
		}
		return next(ctx, cmd)
	}
}

// Discord 授權網址綁定呼叫者的 session。無法確認身分時不可發出綁定匿名的網址，否則回來時會登入失敗。
func TestSessionRedis_DiscordAuthorizeNeedsVerifiedSession(t *testing.T) {
	rdb := testkit.NewRedis(t)
	hook := new(failSessionReads)
	rdb.AddHook(hook)
	s := startServerWithRedis(t, rdb)
	guest := s.guestActor(t)
	hook.on.Store(true)

	r, cookies := s.send(t, http.MethodGet, "/auth/discord/authorize?intent=login", randomIP(), guest.token, "")

	require.Equal(t, http.StatusServiceUnavailable, r.status, string(r.body))
	require.Equal(t, "SYSTEM_SESSION_VERIFYING", problem(t, r).Code)
	require.Empty(t, cookies)
}

// 封禁當下已通過檢查的請求可以完成，之後的請求全部被擋。
func TestSessionRedis_InFlightRequestMayFinish(t *testing.T) {
	s := newIdentityServer(t)
	user := s.member(t, "INFLIGHT", 80)
	accountID := s.membershipAccount(t, user)
	tx, err := s.pool.Begin(t.Context())
	require.NoError(t, err)
	defer func() { _ = testkit.Rollback(tx) }()
	var blocker int
	require.NoError(t, tx.QueryRow(t.Context(), `SELECT pg_backend_pid() FROM identity.accounts WHERE id=$1 FOR UPDATE`, accountID).Scan(&blocker))
	type outcome struct {
		r   result
		err error
	}
	done := make(chan outcome, 1)
	path := "/me/characters/" + user.characterID.String()
	go func() {
		r, _, err := s.sendRequest(t.Context(), http.MethodPatch, path, randomIP(), user.token, `{"level":81}`)
		done <- outcome{r, err}
	}()
	s.waitForPartyQueryLock(t, blocker, "identity.accounts")
	s.revokeAsBackoffice(t, accountID)
	require.NoError(t, tx.Commit(t.Context()))
	got := <-done
	require.NoError(t, got.err)
	require.Equal(t, http.StatusOK, got.r.status, string(got.r.body))
	s.membershipRequest(t, user, http.MethodPatch, path, `{"level":82}`, http.StatusUnauthorized)
}

func TestSessionRedis_OutageKeepsLoginsAndGuests(t *testing.T) {
	s, setOnline := newInterruptibleServer(t)
	member := s.quickLoginMember(t, "OUTAGE", 80)
	guest, away := s.guestActor(t), s.guestActor(t)
	room := s.approvalParty(t, away, s.firstRaidTargetID(t))
	purgeable := uuid.New()
	s.retentionExec(t, `INSERT INTO identity.accounts (id,kind,created_at,guest_expired_at) VALUES ($1,'GUEST',$2,$2)`, purgeable, s.clk.Now())
	s.clk.Advance(20 * time.Minute)
	s.membershipRequest(t, guest, http.MethodGet, "/me", "", http.StatusOK)
	s.clk.Advance(15 * time.Minute) // away 已離線逾時，guest 仍在期限內
	accounts := s.countRows(t, `SELECT count(*) FROM identity.accounts`)
	setOnline(false)

	for _, tc := range []struct {
		token, method, path, body string
	}{
		{member.token, http.MethodGet, "/me", ""},
		{guest.token, http.MethodGet, "/me", ""},
		{member.token, http.MethodGet, "/auth/discord/authorize?intent=login", ""},
		{member.token, http.MethodPost, "/auth/logout", ""},
		{"", http.MethodPost, "/auth/quick-login", `{"intent":"login","account_name":"OUTAGE","pin":"1234"}`},
		{"", http.MethodPost, "/auth/quick-login", `{"intent":"register","account_name":"OUTNEW","pin":"1234"}`},
		{"", http.MethodPost, "/guest-sessions", `{"name":"阿明","job_class_id":0,"level":1}`},
	} {
		r, cookies := s.send(t, tc.method, tc.path, randomIP(), tc.token, tc.body)
		require.Equal(t, http.StatusServiceUnavailable, r.status, "%s %s %s", tc.method, tc.path, r.body)
		require.Equal(t, "SYSTEM_SESSION_VERIFYING", problem(t, r).Code)
		require.Equal(t, "1", r.header.Get("Retry-After"))
		require.Empty(t, cookies, "中斷不代表登出，不可清除 cookie")
	}
	public, cookies := s.send(t, http.MethodGet, "/parties", randomIP(), member.token, "")
	require.Equal(t, http.StatusOK, public.status, string(public.body))
	require.Empty(t, cookies)
	require.Error(t, retentionJob(t, s.container, "identity.guest-expiry").Run(t.Context(), s.clk.Now()))
	require.Equal(t, accounts, s.countRows(t, `SELECT count(*) FROM identity.accounts`), "不清除也不新增帳號")
	require.Equal(t, 1, s.countRows(t, `SELECT count(*) FROM identity.accounts WHERE guest_expired_at IS NOT NULL`))
	require.Equal(t, 1, s.countRows(t, `SELECT count(*) FROM party.parties WHERE id=$1 AND status<>'CLOSED'`, room.ID))

	setOnline(true)
	s.membershipRequest(t, member, http.MethodGet, "/me", "", http.StatusOK)
	s.membershipRequest(t, guest, http.MethodGet, "/me", "", http.StatusOK)
	s.runGuestExpiry(t)
	require.Equal(t, 1, s.countRows(t, `SELECT count(*) FROM party.parties WHERE id=$1 AND status='CLOSED'`, room.ID))
	s.membershipRequest(t, guest, http.MethodGet, "/me", "", http.StatusOK)
}

func TestSessionRedis_DataLossMeansLoggedOut(t *testing.T) {
	s := newIdentityServer(t)
	member := s.quickLoginMember(t, "LOST", 80)
	guest := s.guestActor(t)
	room := s.approvalParty(t, guest, s.firstRaidTargetID(t))
	for _, actor := range []partyActor{member, guest} {
		require.Equal(t, int64(1), s.container.Redis.Del(t.Context(), "identity:account-sessions:"+s.membershipAccount(t, actor).String()).Val())
	}

	s.membershipRequest(t, member, http.MethodGet, "/me", "", http.StatusUnauthorized)
	s.membershipRequest(t, guest, http.MethodGet, "/me", "", http.StatusUnauthorized)
	require.Equal(t, member.characterID, s.loginExistingMember(t, "LOST").characterID)
	s.clk.Advance(30 * time.Minute)
	s.runGuestExpiry(t)
	require.Equal(t, 1, s.countRows(t, `SELECT count(*) FROM party.parties WHERE id=$1 AND status='CLOSED'`, room.ID))
}

func docker(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), "docker", args...).CombinedOutput()
	require.NoError(t, err, "docker %s: %s", strings.Join(args, " "), out)
	return strings.TrimSpace(string(out))
}

// startDeployRedis 用正式部署設定的映像與參數啟動一次性 Redis，回傳連線、容器名稱與「是否可用」。
func startDeployRedis(t *testing.T) (rdb *redis.Client, name string, ready func() bool) {
	t.Helper()
	if err := exec.CommandContext(t.Context(), "docker", "info").Run(); err != nil {
		t.Skip("需要 Docker 才能啟動一次性 Redis")
	}
	raw, err := os.ReadFile("../../deploy/compose.yaml")
	require.NoError(t, err)
	found := regexp.MustCompile(`image: (redis:\S+)[\s\S]*?command: (\[.*\])`).FindSubmatch(raw)
	require.Len(t, found, 3, "找不到正式環境的 Redis 設定")
	const password = "disposable-test-password"
	args := strings.Replace(string(found[2]), "${REDIS_PASSWORD:?set REDIS_PASSWORD}", password, 1)
	var command []string
	require.NoError(t, json.Unmarshal([]byte(args), &command))
	name = "oneshort-test-" + uuid.NewString()
	t.Cleanup(func() { _ = exec.CommandContext(context.Background(), "docker", "rm", "-f", "-v", name).Run() })
	docker(t, append([]string{"run", "-d", "--name", name, "-p", "127.0.0.1::6379", string(found[1])}, command...)...)
	// 重啟後對外的連接埠可能改變，每次連線都重新查詢。
	dial := func(ctx context.Context, network, _ string) (net.Conn, error) {
		out, err := exec.CommandContext(ctx, "docker", "port", name, "6379/tcp").Output()
		if err != nil {
			return nil, err
		}
		return (&net.Dialer{}).DialContext(ctx, network, strings.TrimSpace(string(out)))
	}
	rdb = redis.NewClient(&redis.Options{Dialer: dial, Password: password})
	t.Cleanup(func() { _ = rdb.Close() })
	ready = func() bool { return rdb.Ping(t.Context()).Err() == nil }
	require.Eventually(t, ready, 20*time.Second, 100*time.Millisecond)

	anonymous := redis.NewClient(&redis.Options{Dialer: dial})
	t.Cleanup(func() { _ = anonymous.Close() })
	require.ErrorContains(t, anonymous.Ping(t.Context()).Err(), "NOAUTH", "正式環境的 Redis 必須要求密碼")
	return rdb, name, ready
}

func startServerWithRedis(t *testing.T, rdb *redis.Client) identityServer {
	t.Helper()
	c := newContainerWithClients(t, discord.NewFake(frontend+"/auth/discord/callback"), rdb)
	h, _, err := c.HTTPHandler()
	require.NoError(t, err)
	return startIdentityServer(t, c, h)
}

// 強制終止正式設定的 Redis 後重啟，登入仍須有效。
func TestSessionRedis_RestartKeepsLogins(t *testing.T) {
	rdb, name, ready := startDeployRedis(t)
	s := startServerWithRedis(t, rdb)
	member, guest := s.quickLoginMember(t, "RESTART", 80), s.guestActor(t)
	time.Sleep(1500 * time.Millisecond) // 每秒存檔一次，等最後一次變更寫入
	docker(t, "kill", name)
	docker(t, "start", name)
	require.Eventually(t, ready, 20*time.Second, 100*time.Millisecond)

	s.membershipRequest(t, member, http.MethodGet, "/me", "", http.StatusOK)
	s.membershipRequest(t, guest, http.MethodGet, "/me", "", http.StatusOK)
}

// 記憶體用完時拒絕新登入，既有登入不受影響，登出也照常生效。
func TestSessionRedis_FullMemoryRejectsNewLoginsOnly(t *testing.T) {
	rdb, _, _ := startDeployRedis(t)
	s := startServerWithRedis(t, rdb)
	member, leaving := s.quickLoginMember(t, "FULLMEM", 80), s.quickLoginMember(t, "LEAVING", 80)
	guest := s.guestActor(t)
	require.NoError(t, rdb.ConfigSet(t.Context(), "maxmemory", "1").Err())

	login := `{"intent":"login","account_name":"FULLMEM","pin":"1234"}`
	rejected, cookies := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), "", login)
	require.Equal(t, http.StatusServiceUnavailable, rejected.status, string(rejected.body))
	require.Contains(t, string(rejected.body), "SYSTEM_SESSION_VERIFYING")
	require.Empty(t, cookies)
	// 訪客登入或升級被拒時，原本的身分必須保留。
	for _, body := range []string{login, `{"intent":"register","player_code":"FULL0001","account_name":"FULLNEW","pin":"1234","name":"升級","job_class_id":100,"level":50}`} {
		r, _ := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), guest.token, body)
		require.Equal(t, http.StatusServiceUnavailable, r.status, string(r.body))
	}
	require.Equal(t, 1, s.countRows(t, `SELECT count(*) FROM identity.accounts WHERE id=$1 AND kind='GUEST' AND guest_expired_at IS NULL`, s.membershipAccount(t, guest)))
	// Discord 登入同樣先拒絕。綁定不建立 session，不受影響。
	discordLogin, _ := s.send(t, http.MethodGet, "/auth/discord/authorize?intent=login", randomIP(), "", "")
	require.Equal(t, http.StatusServiceUnavailable, discordLogin.status, string(discordLogin.body))
	discordLink, _ := s.send(t, http.MethodGet, "/auth/discord/authorize?intent=link", randomIP(), member.token, "")
	require.Equal(t, http.StatusOK, discordLink.status, string(discordLink.body))
	s.membershipRequest(t, member, http.MethodPatch, "/me/session", fmt.Sprintf(`{"current_character_id":%q}`, member.characterID), http.StatusOK)
	for range 3 { // 訪客離線 30 分鐘到期，持續活動時必須能延展
		s.clk.Advance(20 * time.Minute)
		s.membershipRequest(t, guest, http.MethodGet, "/me", "", http.StatusOK)
	}
	s.membershipRequest(t, leaving, http.MethodPost, "/auth/logout", "", http.StatusNoContent)
	s.membershipRequest(t, leaving, http.MethodGet, "/me", "", http.StatusUnauthorized)

	require.NoError(t, rdb.ConfigSet(t.Context(), "maxmemory", "256mb").Err())
	accepted, _ := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), "", login)
	require.Equal(t, http.StatusOK, accepted.status, string(accepted.body))
}
