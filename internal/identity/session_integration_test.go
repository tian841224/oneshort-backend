//go:build integration

// 用途：session 的整合測試（需要真的 PostgreSQL；跨實例撤銷另外需要 Redis）：
// 解析有效、過期、撤銷、不認得的 token 與快取 TTL；滑動延展的節流、視窗與絕對上限；
// 登出撤銷 session 並讓訪客過期；登出後其他實例經 rt:control 或快取過期拒絕舊 token。

package identity_test

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/kernel/opt"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/crypto"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

// newGuest 建立一個訪客並回傳結果（含 token）。
func newGuest(t *testing.T, m *identity.Module) identity.GuestSession {
	t.Helper()
	g, err := m.CreateGuest(context.Background(), principal.Principal{}, validInput())
	require.NoError(t, err)
	return g
}

// memberSession 在資料庫建立指定期限的會員 session，回傳 token 與 session ID。
func memberSession(t *testing.T, pool *db.Pool, now, expiresAt, absoluteExpiresAt time.Time) (string, uuid.UUID) {
	t.Helper()
	ctx := context.Background()
	accountID, sessionID := uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7())
	token, hash, err := crypto.NewToken()
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO identity.accounts (id, kind, created_at) VALUES ($1, 'MEMBER', $2)`, accountID, now)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO identity.sessions (id, token_hash, account_id, created_at, last_seen_at, expires_at, absolute_expires_at)
		VALUES ($1, $2, $3, $4, $4, $5, $6)`, sessionID, hash, accountID, now, expiresAt, absoluteExpiresAt)
	require.NoError(t, err)
	return token, sessionID
}

type sessionRow struct {
	lastSeenAt time.Time
	expiresAt  time.Time
	revokedAt  *time.Time
}

func readSession(t *testing.T, pool *db.Pool, id uuid.UUID) sessionRow {
	t.Helper()
	var r sessionRow
	require.NoError(t, pool.QueryRow(context.Background(),
		`SELECT last_seen_at, expires_at, revoked_at FROM identity.sessions WHERE id = $1`, id).
		Scan(&r.lastSeenAt, &r.expiresAt, &r.revokedAt))
	return r
}

func sessionIDOf(t *testing.T, m *identity.Module, token string) uuid.UUID {
	t.Helper()
	p, err := m.Resolve(context.Background(), token)
	require.NoError(t, err)
	require.True(t, p.HasSession())
	return p.SessionID
}

func TestResolve_ReturnsGuestPrincipal(t *testing.T) {
	m, _, _ := newModule(t)
	g := newGuest(t, m)

	p, err := m.Resolve(context.Background(), g.Token)

	require.NoError(t, err)
	require.Equal(t, principal.KindGuest, p.Kind)
	require.Equal(t, g.AccountID, p.AccountID)
	require.Equal(t, g.CharacterID, p.CharacterID)
	require.NotEqual(t, uuid.Nil, p.SessionID)
}

func TestResolve_ReturnsMemberPrincipal(t *testing.T) {
	m, pool, clk := newModule(t)
	now := clk.Now()
	token, sessionID := memberSession(t, pool, now, now.Add(30*24*time.Hour), now.Add(90*24*time.Hour))

	p, err := m.Resolve(context.Background(), token)

	require.NoError(t, err)
	require.Equal(t, principal.KindMember, p.Kind)
	require.Equal(t, sessionID, p.SessionID)
	require.Equal(t, uuid.Nil, p.CharacterID, "沒有目前角色的會員")
}

func TestResolve_AnonymousForUnknownExpiredOrRevokedToken(t *testing.T) {
	m, pool, clk := newModule(t)
	ctx := context.Background()
	expired := newGuest(t, m)
	revoked := newGuest(t, m)
	_, err := pool.Exec(ctx, `UPDATE identity.sessions SET revoked_at = $2
		WHERE account_id = $1`, revoked.AccountID, clk.Now())
	require.NoError(t, err)
	unknown, _, err := crypto.NewToken()
	require.NoError(t, err)
	clk.Advance(30*time.Minute + time.Second)
	fresh := newGuest(t, m)

	for name, token := range map[string]string{"unknown": unknown, "expired": expired.Token, "revoked": revoked.Token} {
		t.Run(name, func(t *testing.T) {
			p, err := m.Resolve(ctx, token)

			require.NoError(t, err)
			require.True(t, p.IsAnonymous())
		})
	}
	p, err := m.Resolve(ctx, fresh.Token)
	require.NoError(t, err)
	require.True(t, p.IsGuest())
}

func TestResolve_UsesCacheUntilTTL(t *testing.T) {
	m, pool, clk := newModule(t)
	ctx := context.Background()
	g := newGuest(t, m)
	_ = sessionIDOf(t, m, g.Token)
	// 繞過用例直接撤銷，模擬別的實例撤銷而本實例沒收到廣播
	_, err := pool.Exec(ctx, `UPDATE identity.sessions SET revoked_at = $2 WHERE account_id = $1`, g.AccountID, clk.Now())
	require.NoError(t, err)

	clk.Advance(29 * time.Second)
	cached, err := m.Resolve(ctx, g.Token)
	require.NoError(t, err)
	require.True(t, cached.IsGuest(), "TTL 內使用快取")

	clk.Advance(2 * time.Second)
	reloaded, err := m.Resolve(ctx, g.Token)
	require.NoError(t, err)
	require.True(t, reloaded.IsAnonymous(), "TTL 後重新讀取資料庫")
}

func TestTouch_SkipsWithinIntervalThenExtendsGuest(t *testing.T) {
	m, pool, clk := newModule(t)
	ctx := context.Background()
	g := newGuest(t, m)
	id := sessionIDOf(t, m, g.Token)
	before := readSession(t, pool, id)

	clk.Advance(time.Minute)
	ext, err := m.Touch(ctx, id)
	require.NoError(t, err)
	require.False(t, ext.Extended, "1 分鐘內不寫資料庫")
	require.Equal(t, before, readSession(t, pool, id))

	clk.Advance(time.Second)
	ext, err = m.Touch(ctx, id)
	require.NoError(t, err)
	require.True(t, ext.Extended)
	require.Equal(t, 30*24*time.Hour, ext.CookieMaxAge)
	after := readSession(t, pool, id)
	require.True(t, clk.Now().Equal(after.lastSeenAt))
	require.True(t, clk.Now().Add(30*time.Minute).Equal(after.expiresAt))

	ext, err = m.Touch(ctx, id)
	require.NoError(t, err)
	require.False(t, ext.Extended, "剛延展過不再寫入")
}

func TestTouch_ExtendsWithoutCachedEntry(t *testing.T) {
	m, pool, clk := newModule(t)
	g := newGuest(t, m)
	id := sessionIDOf(t, m, g.Token)
	other := newInstance(pool, clk, &recordingBroadcaster{})
	clk.Advance(time.Minute + time.Second)

	ext, err := other.Touch(context.Background(), id)

	require.NoError(t, err)
	require.True(t, ext.Extended, "沒有快取時以資料庫的 last_seen_at 判斷")
}

func TestTouch_MemberSkipsWithinTenMinutes(t *testing.T) {
	m, pool, clk := newModule(t)
	ctx := context.Background()
	now := clk.Now()
	token, id := memberSession(t, pool, now, now.Add(30*24*time.Hour), now.Add(90*24*time.Hour))
	_ = sessionIDOf(t, m, token)
	uncached := newInstance(pool, clk, &recordingBroadcaster{})
	before := readSession(t, pool, id)

	clk.Advance(10 * time.Minute)
	for name, instance := range map[string]*identity.Module{"有快取": m, "沒有快取": uncached} {
		ext, err := instance.Touch(ctx, id)
		require.NoError(t, err, name)
		require.False(t, ext.Extended, name)
	}
	require.Equal(t, before, readSession(t, pool, id))

	clk.Advance(time.Second)
	ext, err := uncached.Touch(ctx, id)
	require.NoError(t, err)
	require.True(t, ext.Extended)
}

func TestTouch_MemberCappedByAbsoluteExpiry(t *testing.T) {
	m, pool, clk := newModule(t)
	now := clk.Now()
	absolute := now.Add(24 * time.Hour)
	token, id := memberSession(t, pool, now, now.Add(12*time.Hour), absolute)
	_ = sessionIDOf(t, m, token)
	clk.Advance(11 * time.Minute)

	ext, err := m.Touch(context.Background(), id)

	require.NoError(t, err)
	require.True(t, ext.Extended)
	require.Equal(t, absolute.Sub(clk.Now()), ext.CookieMaxAge, "會員 cookie 設到絕對上限")
	require.True(t, absolute.Equal(readSession(t, pool, id).expiresAt), "30 天視窗被絕對上限截斷")
}

func TestTouch_MemberUsesThirtyDayWindow(t *testing.T) {
	m, pool, clk := newModule(t)
	now := clk.Now()
	token, id := memberSession(t, pool, now, now.Add(time.Hour), now.Add(90*24*time.Hour))
	_ = sessionIDOf(t, m, token)
	clk.Advance(11 * time.Minute)

	ext, err := m.Touch(context.Background(), id)

	require.NoError(t, err)
	require.True(t, ext.Extended)
	require.True(t, clk.Now().Add(30*24*time.Hour).Equal(readSession(t, pool, id).expiresAt))
}

func TestTouch_DoesNotExtendRevokedOrExpiredSession(t *testing.T) {
	m, pool, clk := newModule(t)
	ctx := context.Background()
	revoked := newGuest(t, m)
	revokedID := sessionIDOf(t, m, revoked.Token)
	expired := newGuest(t, m)
	expiredID := sessionIDOf(t, m, expired.Token)
	_, err := pool.Exec(ctx, `UPDATE identity.sessions SET revoked_at = $2 WHERE id = $1`, revokedID, clk.Now())
	require.NoError(t, err)
	clk.Advance(30*time.Minute + time.Second)

	for name, id := range map[string]uuid.UUID{"revoked": revokedID, "expired": expiredID} {
		t.Run(name, func(t *testing.T) {
			before := readSession(t, pool, id)

			ext, err := m.Touch(ctx, id)

			require.NoError(t, err)
			require.False(t, ext.Extended)
			require.Equal(t, before, readSession(t, pool, id))
		})
	}
}

func TestLogout_RevokesSessionAndExpiresGuest(t *testing.T) {
	pool := newDB(t)
	clk := testkit.NewClock()
	b := &recordingBroadcaster{}
	m := newInstance(pool, clk, b)
	ctx := context.Background()
	g := newGuest(t, m)
	id := sessionIDOf(t, m, g.Token)
	clk.Advance(time.Minute)

	require.NoError(t, m.Logout(ctx, g.Token))

	require.True(t, clk.Now().Equal(*readSession(t, pool, id).revokedAt))
	var expiredAt *time.Time
	require.NoError(t, pool.QueryRow(ctx, `SELECT guest_expired_at FROM identity.accounts WHERE id = $1`, g.AccountID).Scan(&expiredAt))
	require.NotNil(t, expiredAt)
	require.True(t, clk.Now().Equal(*expiredAt))
	require.Equal(t, []uuid.UUID{id}, b.sessions())
	p, err := m.Resolve(ctx, g.Token)
	require.NoError(t, err)
	require.True(t, p.IsAnonymous(), "本實例的快取立即失效")

	clk.Advance(time.Minute)
	require.NoError(t, m.Logout(ctx, g.Token), "重複登出不回錯誤")
	require.Equal(t, []uuid.UUID{id}, b.sessions(), "已撤銷的 session 不再廣播")
	require.NoError(t, pool.QueryRow(ctx, `SELECT guest_expired_at FROM identity.accounts WHERE id = $1`, g.AccountID).Scan(&expiredAt))
	require.True(t, clk.Now().Add(-time.Minute).Equal(*expiredAt), "已過期的訪客不重寫時間")
}

func TestUpgradeGuest_RevokesEveryOldSession(t *testing.T) {
	for _, method := range []string{"quick", "discord"} {
		t.Run(method, func(t *testing.T) {
			ctx := t.Context()
			m, dc, pool, clk, sent := newDiscordModule(t)
			guest := newGuest(t, m)
			caller, err := m.Resolve(ctx, guest.Token)
			require.NoError(t, err)
			secondID := uuid.New()
			secondToken, hash, err := crypto.NewToken()
			require.NoError(t, err)
			_, err = pool.Exec(ctx, `INSERT INTO identity.sessions
				(id, token_hash, account_id, current_character_id, created_at, last_seen_at, expires_at)
				VALUES ($1, $2, $3, $4, $5, $5, $6)`, secondID, hash, guest.AccountID, guest.CharacterID, clk.Now(), clk.Now().Add(time.Hour))
			require.NoError(t, err)
			other, err := m.Resolve(ctx, secondToken)
			require.NoError(t, err)
			require.True(t, other.IsGuest())
			var memberToken string
			if method == "quick" {
				out, err := m.QuickLogin(ctx, caller, quickRegisterInput("TWOSESS", "1234", "升級角色"))
				require.NoError(t, err)
				memberToken = out.Token
			} else {
				out, _ := discordLoginAs(t, m, dc, caller, "upgrade-two-sessions")
				memberToken = out.Token
			}

			for _, token := range []string{guest.Token, secondToken} {
				p, err := m.Resolve(ctx, token)
				require.NoError(t, err)
				require.False(t, p.HasSession())
			}
			require.ElementsMatch(t, []uuid.UUID{caller.SessionID, secondID}, sent.sessions())
			for _, id := range []uuid.UUID{caller.SessionID, secondID} {
				require.NotNil(t, readSession(t, pool, id).revokedAt)
			}
			member, err := m.Resolve(ctx, memberToken)
			require.NoError(t, err)
			require.True(t, member.IsMember())
			require.Equal(t, guest.AccountID, member.AccountID)
			require.Equal(t, guest.CharacterID, member.CharacterID)
		})
	}
}

func TestEndGuest_RevokesAllGuestSessionsOnly(t *testing.T) {
	for _, action := range []string{"logout", "quick", "discord"} {
		t.Run(action, func(t *testing.T) {
			ctx := t.Context()
			m, dc, pool, clk, sent := newDiscordModule(t)
			var memberToken string
			if action == "discord" {
				member, _ := discordLoginAs(t, m, dc, principal.Principal{}, "original-member")
				memberToken = member.Token
			} else {
				memberToken = registerMember(t, m, "ORIGINAL", "1234", "會員").Token
			}
			memberSessionID := sessionIDOf(t, m, memberToken)
			guest := newGuest(t, m)
			caller, err := m.Resolve(ctx, guest.Token)
			require.NoError(t, err)
			second := insertSessionRow(t, pool, guest.AccountID, clk.Now(), clk.Now().Add(time.Hour), nil, nil)
			clk.Advance(time.Minute)

			switch action {
			case "logout":
				require.NoError(t, m.Logout(ctx, guest.Token))
			case "quick":
				_, err := m.QuickLogin(ctx, caller, identity.QuickLoginInput{Intent: identity.QuickLoginIntentLogin, AccountName: "ORIGINAL", PIN: "1234", IP: validInput().IP})
				require.NoError(t, err)
			case "discord":
				discordLoginAs(t, m, dc, caller, "original-member")
			}

			ids := []uuid.UUID{caller.SessionID, second}
			require.ElementsMatch(t, ids, sent.sessions())
			for _, id := range ids {
				revokedAt := readSession(t, pool, id).revokedAt
				require.NotNil(t, revokedAt)
				require.True(t, revokedAt.Equal(clk.Now()))
			}
			require.Nil(t, readSession(t, pool, memberSessionID).revokedAt)
			require.Equal(t, memberSessionID, sessionIDOf(t, m, memberToken))
		})
	}
}

func TestLogout_RevokesExpiredSession(t *testing.T) {
	m, pool, clk := newModule(t)
	g := newGuest(t, m)
	id := sessionIDOf(t, m, g.Token)
	clk.Advance(31 * time.Minute)

	require.NoError(t, m.Logout(context.Background(), g.Token))

	require.NotNil(t, readSession(t, pool, id).revokedAt, "已過期的 session 也能登出")
}

func TestLogout_MemberAccountIsNotExpired(t *testing.T) {
	m, pool, clk := newModule(t)
	ctx := context.Background()
	now := clk.Now()
	token, id := memberSession(t, pool, now, now.Add(time.Hour), now.Add(90*24*time.Hour))

	require.NoError(t, m.Logout(ctx, token))

	require.NotNil(t, readSession(t, pool, id).revokedAt)
	var expiredAt *time.Time
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT a.guest_expired_at FROM identity.accounts a JOIN identity.sessions s ON s.account_id = a.id WHERE s.id = $1`, id).Scan(&expiredAt))
	require.Nil(t, expiredAt)
}

func TestLogout_IgnoresUnknownToken(t *testing.T) {
	pool := newDB(t)
	b := &recordingBroadcaster{}
	m := newInstance(pool, testkit.NewClock(), b)
	unknown, _, err := crypto.NewToken()
	require.NoError(t, err)

	require.NoError(t, m.Logout(context.Background(), unknown))
	require.Empty(t, b.sessions())
}

// subscribe 讓 m 訂閱 rt:control，等訂閱建立後才回傳；測試結束時停止訂閱。
func subscribe(t *testing.T, ctl *realtime.Control, m *identity.Module) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan struct{}, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = ctl.Run(ctx, realtime.ControlHandlers{
			SessionRevoked: m.ForgetSession,
			Reset: func() {
				m.ForgetAllSessions()
				select {
				case ready <- struct{}{}:
				default:
				}
			},
		})
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	select {
	case <-ready:
	case <-time.After(5 * time.Second):
		t.Fatal("rt:control 訂閱沒有建立")
	}
}

func TestSessionRevoked_PropagatesToOtherInstance(t *testing.T) {
	pool := newDB(t)
	clk := testkit.NewClock()
	ctl := realtime.NewControl(testkit.NewRedis(t), slog.New(slog.NewTextHandler(io.Discard, nil)))
	a := newInstance(pool, clk, ctl)
	b := newInstance(pool, clk, ctl)
	subscribe(t, ctl, b)
	g := newGuest(t, a)
	_ = sessionIDOf(t, a, g.Token)
	_ = sessionIDOf(t, b, g.Token)

	require.NoError(t, a.Logout(context.Background(), g.Token))

	require.Eventually(t, func() bool {
		p, err := b.Resolve(context.Background(), g.Token)
		return err == nil && p.IsAnonymous()
	}, 5*time.Second, 20*time.Millisecond, "時鐘沒有前進，只有廣播能讓 B 丟掉快取")
}

func TestSessionRevoked_OtherInstanceRejectsAfterTTLWithoutBroadcast(t *testing.T) {
	pool := newDB(t)
	clk := testkit.NewClock()
	a := newInstance(pool, clk, &recordingBroadcaster{})
	b := newInstance(pool, clk, &recordingBroadcaster{})
	g := newGuest(t, a)
	_ = sessionIDOf(t, b, g.Token)

	require.NoError(t, a.Logout(context.Background(), g.Token))

	p, err := b.Resolve(context.Background(), g.Token)
	require.NoError(t, err)
	require.True(t, p.IsGuest(), "B 沒收到廣播，快取仍有效")
	clk.Advance(31 * time.Second)
	p, err = b.Resolve(context.Background(), g.Token)
	require.NoError(t, err)
	require.True(t, p.IsAnonymous(), "快取 TTL 後 B 也拒絕")
}

func TestSession_EndedAccountInvalidatesUnrevokedSession(t *testing.T) {
	ctx := context.Background()
	cases := map[string]func(t *testing.T, m *identity.Module, pool *db.Pool, clk *testkit.Clock) (string, uuid.UUID){
		"已結束的訪客": func(t *testing.T, m *identity.Module, pool *db.Pool, clk *testkit.Clock) (string, uuid.UUID) {
			g := newGuest(t, m)
			return g.Token, g.CharacterID
		},
		"已合併的會員": func(t *testing.T, m *identity.Module, _ *db.Pool, _ *testkit.Clock) (string, uuid.UUID) {
			res, _ := registerMemberPrincipal(t, m, "MRG1", "1234", "來源")
			return res.Token, res.Character.ID
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			pool := newDB(t)
			clk := testkit.NewClock()
			m := newInstance(pool, clk, &recordingBroadcaster{})
			tok, charID := setup(t, m, pool, clk)
			cached, err := m.Resolve(ctx, tok)
			require.NoError(t, err)
			require.True(t, cached.HasSession())

			// 直接在資料庫把帳號標成已結束，但不撤銷 session
			if cached.Kind == principal.KindGuest {
				_, err = pool.Exec(ctx, `UPDATE identity.accounts SET guest_expired_at = $2 WHERE id = $1`, cached.AccountID, clk.Now())
			} else {
				target := uuid.Must(uuid.NewV7())
				_, err = pool.Exec(ctx, `INSERT INTO identity.accounts (id, kind, created_at) VALUES ($1, 'MEMBER', $2)`, target, clk.Now())
				require.NoError(t, err)
				_, err = pool.Exec(ctx, `UPDATE identity.accounts SET merged_into = $2 WHERE id = $1`, cached.AccountID, target)
			}
			require.NoError(t, err)

			fresh := newInstance(pool, clk, &recordingBroadcaster{})
			resolved, err := fresh.Resolve(ctx, tok)
			require.NoError(t, err)
			require.True(t, resolved.IsAnonymous(), "未命中快取時要依帳號狀態拒絕 session")

			_, err = m.GetMe(ctx, cached)
			testkit.RequireCode(t, err, apperr.CodeAccessSessionRequired)
			_, err = m.ListMyCharacters(ctx, cached)
			testkit.RequireCode(t, err, apperr.CodeAccessSessionRequired)
			_, err = m.SwitchSessionCharacter(ctx, cached, charID)
			testkit.RequireCode(t, err, apperr.CodeAccessSessionRequired)
		})
	}
}

func TestGetMe_IgnoresDeletedCurrentCharacter(t *testing.T) {
	m, pool, clk := newModule(t)
	ctx := context.Background()
	res, p := registerMemberPrincipal(t, m, "GONE1", "1234", "消失")
	_, err := pool.Exec(ctx, `UPDATE identity.characters SET deleted_at = $2, is_primary = false WHERE id = $1`, res.Character.ID, clk.Now())
	require.NoError(t, err)

	me, err := m.GetMe(ctx, p)
	require.NoError(t, err)
	require.Nil(t, me.Character, "session 仍指向已停用的角色時不回傳")
}

func TestGetMe_ReturnsCharacterUpdatedAt(t *testing.T) {
	m, _, clk := newModule(t)
	ctx := context.Background()
	_, p := registerMemberPrincipal(t, m, "UPD1", "1234", "頭像")
	clk.Advance(time.Minute)
	updated, err := m.UpdateCharacter(ctx, p, identity.UpdateCharacterInput{CharacterID: p.CharacterID, Name: opt.Of("新名字")})
	require.NoError(t, err)

	me, err := m.GetMe(ctx, p)
	require.NoError(t, err)
	require.NotNil(t, me.Character)
	require.True(t, clk.Now().Equal(me.Character.UpdatedAt))
	require.True(t, updated.UpdatedAt.Equal(me.Character.UpdatedAt))
}
