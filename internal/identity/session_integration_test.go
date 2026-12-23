//go:build integration

// 用途：session 的整合測試（需要真的 PostgreSQL 與 Redis）：解析有效、過期、撤銷與不認得的 token；
// 滑動延展的節流、視窗與絕對上限；登出撤銷 session 並讓訪客過期；撤銷立即對其他實例生效；帳號已結束的 session 不能使用。

package identity_test

import (
	"context"
	"encoding/hex"
	"log/slog"
	"maps"
	"slices"
	"strconv"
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
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

// newGuest 建立一個訪客並回傳結果（含 token）。
func newGuest(t *testing.T, m *identity.Module) identity.GuestSession {
	t.Helper()
	g, err := m.CreateGuest(context.Background(), principal.Principal{}, validInput())
	require.NoError(t, err)
	return g
}

// memberSession 建立沒有角色的會員與指定期限的 session，回傳 token 與登入身分。
func memberSession(t *testing.T, pool *db.Pool, now, expiresAt, absoluteExpiresAt time.Time) (string, principal.Principal) {
	t.Helper()
	accountID := uuid.Must(uuid.NewV7())
	_, err := pool.Exec(t.Context(), `INSERT INTO identity.accounts (id, kind, created_at) VALUES ($1, 'MEMBER', $2)`, accountID, now)
	require.NoError(t, err)
	return testkit.InsertSession(t, testkit.NewRedis(t), testkit.Session{
		AccountID: accountID, Kind: principal.KindMember,
		CreatedAt: now, ExpiresAt: expiresAt, AbsoluteExpiresAt: absoluteExpiresAt,
	})
}

// sessionState 是 session 目前的狀態，已撤銷時為零值。
type sessionState struct {
	lastSeenAt string
	expiresAt  time.Time
}

func readSession(t *testing.T, p principal.Principal) sessionState {
	t.Helper()
	rdb := testkit.NewRedis(t)
	return sessionState{
		lastSeenAt: testkit.SessionFields(t, rdb, p.SessionID)["seen"],
		expiresAt:  testkit.AccountSessions(t, rdb, p.AccountID)[p.SessionID],
	}
}

func unixMicros(at time.Time) string { return strconv.FormatInt(at.UnixMicro(), 10) }

func principalOf(t *testing.T, m *identity.Module, token string) principal.Principal {
	t.Helper()
	p, err := m.Resolve(context.Background(), token)
	require.NoError(t, err)
	require.True(t, p.HasSession())
	return p
}

func sessionIDOf(t *testing.T, m *identity.Module, token string) uuid.UUID {
	t.Helper()
	return principalOf(t, m, token).SessionID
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
	token, want := memberSession(t, pool, now, now.Add(30*24*time.Hour), now.Add(90*24*time.Hour))

	p, err := m.Resolve(context.Background(), token)

	require.NoError(t, err)
	require.Equal(t, principal.KindMember, p.Kind)
	require.Equal(t, want, p)
	require.Equal(t, uuid.Nil, p.CharacterID, "沒有目前角色的會員")
}

func TestResolve_AnonymousForUnknownExpiredOrRevokedToken(t *testing.T) {
	m, _, clk := newModule(t)
	ctx := context.Background()
	expired := newGuest(t, m)
	revoked := newGuest(t, m)
	testkit.RevokeSession(t, testkit.NewRedis(t), principalOf(t, m, revoked.Token))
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

// 到期時間剛好等於現在時視為已過期。
func TestResolve_ExpiresExactlyAtDeadline(t *testing.T) {
	m, _, clk := newModule(t)
	g := newGuest(t, m)

	clk.Advance(30*time.Minute - time.Microsecond)
	require.True(t, principalOf(t, m, g.Token).IsGuest())

	clk.Advance(time.Microsecond)
	p, err := m.Resolve(t.Context(), g.Token)
	require.NoError(t, err)
	require.True(t, p.IsAnonymous())
}

// session ID 由 token 雜湊推導，但只有雜湊完全相同才算同一個 token。
func TestResolve_RequiresFullTokenHash(t *testing.T) {
	m, _, _ := newModule(t)
	g := newGuest(t, m)
	id := sessionIDOf(t, m, g.Token)
	other := hex.EncodeToString(crypto.HashToken("另一個 token"))
	require.NoError(t, testkit.NewRedis(t).HSet(t.Context(), "identity:session:"+id.String(), "hash", other).Err())

	p, err := m.Resolve(t.Context(), g.Token)

	require.NoError(t, err)
	require.True(t, p.IsAnonymous())
}

func TestTouch_SkipsWithinIntervalThenExtendsGuest(t *testing.T) {
	m, _, clk := newModule(t)
	ctx := context.Background()
	p := principalOf(t, m, newGuest(t, m).Token)
	before := readSession(t, p)

	clk.Advance(time.Minute)
	ext, err := m.Touch(ctx, p.SessionID)
	require.NoError(t, err)
	require.False(t, ext.Extended, "1 分鐘內不延展")
	require.Equal(t, before, readSession(t, p))

	clk.Advance(time.Second)
	ext, err = m.Touch(ctx, p.SessionID)
	require.NoError(t, err)
	require.True(t, ext.Extended)
	require.Equal(t, 30*24*time.Hour, ext.CookieMaxAge)
	require.Equal(t, sessionState{lastSeenAt: unixMicros(clk.Now()), expiresAt: clk.Now().Add(30 * time.Minute).UTC()}, readSession(t, p))

	ext, err = m.Touch(ctx, p.SessionID)
	require.NoError(t, err)
	require.False(t, ext.Extended, "剛延展過不再寫入")
}

func TestTouch_MemberSkipsWithinTenMinutes(t *testing.T) {
	m, pool, clk := newModule(t)
	ctx := context.Background()
	now := clk.Now()
	_, p := memberSession(t, pool, now, now.Add(30*24*time.Hour), now.Add(90*24*time.Hour))
	before := readSession(t, p)

	clk.Advance(10 * time.Minute)
	ext, err := m.Touch(ctx, p.SessionID)
	require.NoError(t, err)
	require.False(t, ext.Extended)
	require.Equal(t, before, readSession(t, p))

	clk.Advance(time.Second)
	ext, err = m.Touch(ctx, p.SessionID)
	require.NoError(t, err)
	require.True(t, ext.Extended)
}

func TestTouch_MemberCappedByAbsoluteExpiry(t *testing.T) {
	m, pool, clk := newModule(t)
	now := clk.Now()
	absolute := now.Add(24 * time.Hour)
	_, p := memberSession(t, pool, now, now.Add(12*time.Hour), absolute)
	clk.Advance(11 * time.Minute)

	ext, err := m.Touch(context.Background(), p.SessionID)

	require.NoError(t, err)
	require.True(t, ext.Extended)
	require.Equal(t, absolute.Sub(clk.Now()), ext.CookieMaxAge, "會員 cookie 設到絕對上限")
	require.True(t, absolute.Equal(readSession(t, p).expiresAt), "30 天視窗被絕對上限截斷")
}

func TestTouch_MemberUsesThirtyDayWindow(t *testing.T) {
	m, pool, clk := newModule(t)
	now := clk.Now()
	_, p := memberSession(t, pool, now, now.Add(time.Hour), now.Add(90*24*time.Hour))
	clk.Advance(11 * time.Minute)

	ext, err := m.Touch(context.Background(), p.SessionID)

	require.NoError(t, err)
	require.True(t, ext.Extended)
	require.True(t, clk.Now().Add(30*24*time.Hour).Equal(readSession(t, p).expiresAt))
}

func TestTouch_DoesNotExtendRevokedOrExpiredSession(t *testing.T) {
	m, _, clk := newModule(t)
	revoked := principalOf(t, m, newGuest(t, m).Token)
	expired := principalOf(t, m, newGuest(t, m).Token)
	testkit.RevokeSession(t, testkit.NewRedis(t), revoked)
	clk.Advance(30*time.Minute + time.Second)

	for name, p := range map[string]principal.Principal{"revoked": revoked, "expired": expired} {
		t.Run(name, func(t *testing.T) {
			before := readSession(t, p)

			ext, err := m.Touch(t.Context(), p.SessionID)

			require.NoError(t, err)
			require.False(t, ext.Extended)
			require.Equal(t, before, readSession(t, p))
		})
	}
}

func TestLogout_RevokesSessionAndExpiresGuest(t *testing.T) {
	pool := newDB(t)
	clk := testkit.NewClock()
	b := &recordingBroadcaster{}
	m := newInstance(t, pool, clk, b)
	ctx := context.Background()
	g := newGuest(t, m)
	id := sessionIDOf(t, m, g.Token)
	clk.Advance(time.Minute)

	require.NoError(t, m.Logout(ctx, g.Token))

	require.Empty(t, testkit.AccountSessions(t, testkit.NewRedis(t), g.AccountID))
	var expiredAt *time.Time
	require.NoError(t, pool.QueryRow(ctx, `SELECT guest_expired_at FROM identity.accounts WHERE id = $1`, g.AccountID).Scan(&expiredAt))
	require.NotNil(t, expiredAt)
	require.True(t, clk.Now().Equal(*expiredAt))
	require.Equal(t, []uuid.UUID{id}, b.sessions())
	p, err := m.Resolve(ctx, g.Token)
	require.NoError(t, err)
	require.True(t, p.IsAnonymous(), "登出後立即失效")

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
			m, dc, _, clk, sent := newDiscordModule(t)
			guest := newGuest(t, m)
			caller, err := m.Resolve(ctx, guest.Token)
			require.NoError(t, err)
			rdb := testkit.NewRedis(t)
			secondToken, other := testkit.InsertSession(t, rdb, testkit.Session{
				AccountID: guest.AccountID, Kind: principal.KindGuest, CharacterID: guest.CharacterID,
				CreatedAt: clk.Now(), ExpiresAt: clk.Now().Add(time.Hour),
			})
			require.Equal(t, other, principalOf(t, m, secondToken))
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
			require.ElementsMatch(t, []uuid.UUID{caller.SessionID, other.SessionID}, sent.sessions())
			member := principalOf(t, m, memberToken)
			require.Equal(t, []uuid.UUID{member.SessionID}, slices.Collect(maps.Keys(testkit.AccountSessions(t, rdb, guest.AccountID))))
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
			m, dc, _, clk, sent := newDiscordModule(t)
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
			rdb := testkit.NewRedis(t)
			_, second := testkit.InsertSession(t, rdb, testkit.Session{
				AccountID: guest.AccountID, Kind: principal.KindGuest, CharacterID: guest.CharacterID,
				CreatedAt: clk.Now(), ExpiresAt: clk.Now().Add(time.Hour),
			})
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

			require.ElementsMatch(t, []uuid.UUID{caller.SessionID, second.SessionID}, sent.sessions())
			require.Empty(t, testkit.AccountSessions(t, rdb, guest.AccountID))
			require.Equal(t, memberSessionID, sessionIDOf(t, m, memberToken))
		})
	}
}

// 已過期的 session 在 Redis 可能已不存在，登出視為完成；訪客身分由排程結束。
func TestLogout_ExpiredSessionLeavesGuestToCleanup(t *testing.T) {
	m, pool, clk := newModule(t)
	g := newGuest(t, m)
	clk.Advance(31 * time.Minute)

	require.NoError(t, m.Logout(t.Context(), g.Token))

	n, err := m.ExpireInactiveGuests(t.Context())
	require.NoError(t, err)
	require.Equal(t, 1, n)
	var expired bool
	require.NoError(t, pool.QueryRow(t.Context(), `SELECT guest_expired_at IS NOT NULL FROM identity.accounts WHERE id = $1`, g.AccountID).Scan(&expired))
	require.True(t, expired)
}

func TestLogout_MemberOnlyRevokesThisSession(t *testing.T) {
	m, pool, clk := newModule(t)
	ctx := context.Background()
	now := clk.Now()
	token, p := memberSession(t, pool, now, now.Add(time.Hour), now.Add(90*24*time.Hour))
	rdb := testkit.NewRedis(t)
	_, other := testkit.InsertSession(t, rdb, testkit.Session{
		AccountID: p.AccountID, Kind: principal.KindMember, CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	})

	require.NoError(t, m.Logout(ctx, token))

	require.Equal(t, []uuid.UUID{other.SessionID}, slices.Collect(maps.Keys(testkit.AccountSessions(t, rdb, p.AccountID))))
	var expiredAt *time.Time
	require.NoError(t, pool.QueryRow(ctx, `SELECT guest_expired_at FROM identity.accounts WHERE id = $1`, p.AccountID).Scan(&expiredAt))
	require.Nil(t, expiredAt)
}

func TestLogout_IgnoresUnknownToken(t *testing.T) {
	pool := newDB(t)
	b := &recordingBroadcaster{}
	m := newInstance(t, pool, testkit.NewClock(), b)
	unknown, _, err := crypto.NewToken()
	require.NoError(t, err)

	require.NoError(t, m.Logout(context.Background(), unknown))
	require.Empty(t, b.sessions())
}

// 其他實例沒收到廣播，時鐘也沒有前進，仍要立即拒絕已撤銷的 session。
func TestSessionRevoked_OtherInstanceRejectsWithoutBroadcast(t *testing.T) {
	pool := newDB(t)
	clk := testkit.NewClock()
	a := newInstance(t, pool, clk, &recordingBroadcaster{})
	b := newInstance(t, pool, clk, &recordingBroadcaster{})
	g := newGuest(t, a)
	require.True(t, principalOf(t, b, g.Token).IsGuest())

	require.NoError(t, a.Logout(context.Background(), g.Token))

	p, err := b.Resolve(context.Background(), g.Token)
	require.NoError(t, err)
	require.True(t, p.IsAnonymous())
}

// 資料庫已結束帳號、撤銷 session 卻失敗時會留下這種 session：不能取得資料，讀取個人資料時會順便清除。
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
			m := newInstance(t, pool, clk, &recordingBroadcaster{})
			tok, charID := setup(t, m, pool, clk)
			cached := principalOf(t, m, tok)
			var err error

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

			_, err = m.ListMyCharacters(ctx, cached)
			testkit.RequireCode(t, err, apperr.CodeAccessSessionRequired)
			_, err = m.SwitchSessionCharacter(ctx, cached, charID)
			testkit.RequireCode(t, err, apperr.CodeAccessSessionRequired)
			_, err = m.GetMe(ctx, cached)
			testkit.RequireCode(t, err, apperr.CodeAccessSessionRequired)
			resolved, err := m.Resolve(ctx, tok)
			require.NoError(t, err)
			require.True(t, resolved.IsAnonymous(), "殘留的 session 已清除")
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

// afterTxRunner 在第一個寫入交易提交後執行 after，用來固定「資料庫已提交、Redis 尚未更新」的時序。
type afterTxRunner struct {
	db.TxRunner
	after func()
}

func (r *afterTxRunner) Run(ctx context.Context, fn db.TxFunc) error {
	err := r.TxRunner.Run(ctx, fn)
	if f := r.after; f != nil && err == nil {
		r.after = nil
		f()
	}
	return err
}

func newAfterTxInstance(t *testing.T, pool *db.Pool, clk *testkit.Clock) (*identity.Module, *afterTxRunner) {
	t.Helper()
	runner := &afterTxRunner{TxRunner: db.NewRunner(pool, db.Hooks{})}
	rdb := testkit.NewRedis(t)
	return identity.New(identity.Deps{
		Pool: pool, Tx: runner, Redis: rdb, Clock: clk, Logger: slog.New(slog.DiscardHandler),
		Sessions: &recordingBroadcaster{}, PINPepper: "test-pin-pepper", PINThrottlePrefix: uniqueThrottlePrefix(t, rdb),
	}), runner
}

func quickLoginInput(accountName, pin string) identity.QuickLoginInput {
	return identity.QuickLoginInput{Intent: identity.QuickLoginIntentLogin, AccountName: accountName, PIN: pin}
}

// 同一訪客送出兩次時，後到的請求會在先到者換發 session 之前被拒絕，並撤銷訪客的 session。先到者仍須登入成功。
func TestQuickLogin_GuestDuplicateRejectedBeforeSessionReplaced(t *testing.T) {
	cases := map[string]struct{ first, second identity.QuickLoginInput }{
		"登入會員": {quickLoginInput("DUPA1", "1234"), quickLoginInput("DUPA1", "1234")},
		"升級":   {quickRegisterInput("DUPB1", "1234", "先到"), quickRegisterInput("DUPB2", "1234", "後到")},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			m, pool, clk := newModule(t)
			registerMember(t, m, "DUPA1", "1234", "會員")
			late, runner := newAfterTxInstance(t, pool, clk)
			g := newGuest(t, m)
			gp := principalOf(t, m, g.Token)
			var secondErr error
			runner.after = func() { _, secondErr = m.QuickLogin(t.Context(), gp, tc.second) }

			first, err := late.QuickLogin(t.Context(), gp, tc.first)

			testkit.RequireCode(t, secondErr, apperr.CodeAccessSessionRequired)
			require.NoError(t, err)
			require.True(t, principalOf(t, m, first.Token).IsMember())
			old, err := m.Resolve(t.Context(), g.Token)
			require.NoError(t, err)
			require.True(t, old.IsAnonymous())
		})
	}
}

// 會員的舊 session 只能換發一次，重複送出的登入不可各自成功。
func TestQuickLogin_MemberSessionReplacedOnce(t *testing.T) {
	m, pool, clk := newModule(t)
	old := registerMember(t, m, "ONCE1", "1234", "會員")
	p := principalOf(t, m, old.Token)
	late, runner := newAfterTxInstance(t, pool, clk)
	var (
		second    identity.QuickLoginResult
		secondErr error
	)
	runner.after = func() { second, secondErr = m.QuickLogin(t.Context(), p, quickLoginInput("ONCE1", "1234")) }

	_, err := late.QuickLogin(t.Context(), p, quickLoginInput("ONCE1", "1234"))

	require.NoError(t, secondErr)
	testkit.RequireCode(t, err, apperr.CodeAccessSessionRequired)
	require.Len(t, testkit.AccountSessions(t, testkit.NewRedis(t), old.AccountID), 1)
	require.True(t, principalOf(t, m, second.Token).IsMember())
}

// 登入交易提交後才封禁或變更 PIN，當下沒有新 session 可刪除，必須由登入流程複查後拒絕。
func TestQuickLogin_RechecksAccountAfterSessionCreated(t *testing.T) {
	cases := map[string]struct {
		change func(t *testing.T, m *identity.Module, pool *db.Pool, clk *testkit.Clock, p principal.Principal)
		code   string
	}{
		"封禁": {func(t *testing.T, _ *identity.Module, pool *db.Pool, clk *testkit.Clock, p principal.Principal) {
			_, err := pool.Exec(t.Context(), `INSERT INTO identity.bans (id, provider, account_id, created_at) VALUES ($1, 'ACCOUNT', $2, $3)`,
				uuid.New(), p.AccountID, clk.Now())
			require.NoError(t, err)
		}, identity.ErrAccountBanned.Code},
		"變更 PIN": {func(t *testing.T, m *identity.Module, _ *db.Pool, _ *testkit.Clock, p principal.Principal) {
			current := "1234"
			_, err := m.UpdatePIN(t.Context(), p, identity.UpdatePINInput{PIN: "5678", CurrentPIN: &current})
			require.NoError(t, err)
		}, apperr.CodeAccessSessionRequired},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			m, pool, clk := newModule(t)
			member := registerMember(t, m, "RECHK1", "1234", "會員")
			p := principalOf(t, m, member.Token)
			late, runner := newAfterTxInstance(t, pool, clk)
			runner.after = func() { tc.change(t, m, pool, clk, p) }

			_, err := late.QuickLogin(t.Context(), principal.Principal{}, quickLoginInput("RECHK1", "1234"))

			testkit.RequireCode(t, err, tc.code)
			require.Empty(t, testkit.AccountSessions(t, testkit.NewRedis(t), member.AccountID))
		})
	}
}

// 並行切換角色時，先提交的結果可能較晚寫入 Redis，不可蓋掉較新的選擇。
func TestSwitchSessionCharacter_LateWriteKeepsNewerSelection(t *testing.T) {
	m, pool, clk := newModule(t)
	res, p := registerMemberPrincipal(t, m, "LATE1", "1234", "角色一")
	second, err := m.CreateCharacter(t.Context(), p, identity.CreateCharacterInput{
		PlayerCode: "LATE0002", Name: "角色二", JobClassID: 112, Level: 88,
	})
	require.NoError(t, err)
	late, runner := newAfterTxInstance(t, pool, clk)
	clk.Advance(time.Second)
	runner.after = func() {
		clk.Advance(time.Second)
		_, err := m.SwitchSessionCharacter(t.Context(), p, second.ID)
		require.NoError(t, err)
	}

	_, err = late.SwitchSessionCharacter(t.Context(), p, res.Character.ID)

	require.NoError(t, err)
	require.Equal(t, second.ID, principalOf(t, m, res.Token).CharacterID)
}

// 變更 PIN 先撤銷全部 session 再提交新 PIN。中間用舊 PIN 登入的 session 由提交後的第二次撤銷清除。
func TestUpdatePIN_RevokesLoginBetweenRevokeAndCommit(t *testing.T) {
	m, pool, clk := newModule(t)
	member := registerMember(t, m, "PINGAP1", "1234", "會員")
	p := principalOf(t, m, member.Token)
	runner := &beforeTxRunner{TxRunner: db.NewRunner(pool, db.Hooks{})}
	rdb := testkit.NewRedis(t)
	changing := identity.New(identity.Deps{
		Pool: pool, Tx: runner, Redis: rdb, Clock: clk, Logger: slog.New(slog.DiscardHandler),
		PINPepper: "test-pin-pepper", PINThrottlePrefix: uniqueThrottlePrefix(t, rdb),
	})
	var old identity.QuickLoginResult
	runner.before = func() {
		var err error
		old, err = m.QuickLogin(t.Context(), principal.Principal{}, quickLoginInput("PINGAP1", "1234"))
		require.NoError(t, err)
	}
	current := "1234"

	changed, err := changing.UpdatePIN(t.Context(), p, identity.UpdatePINInput{PIN: "5678", CurrentPIN: &current})

	require.NoError(t, err)
	require.True(t, changed)
	require.NotEmpty(t, old.Token)
	require.Empty(t, testkit.AccountSessions(t, rdb, member.AccountID))
}

// 第二次撤銷失敗時可能還有舊 PIN 的登入，不可回報成功。新 PIN 已生效。
func TestUpdatePIN_ReportsFailedFinalRevoke(t *testing.T) {
	m, pool, clk := newModule(t)
	member := registerMember(t, m, "PINFAIL", "1234", "會員")
	p := principalOf(t, m, member.Token)
	rdb := testkit.NewRedis(t)
	broken := &failScripts{}
	rdb.AddHook(broken)
	changing := identity.New(identity.Deps{
		Pool: pool, Tx: &afterTxRunner{TxRunner: db.NewRunner(pool, db.Hooks{}), after: func() { broken.on.Store(true) }}, Redis: rdb, Clock: clk,
		Logger: slog.New(slog.DiscardHandler), PINPepper: "test-pin-pepper", PINThrottlePrefix: uniqueThrottlePrefix(t, rdb),
	})
	current := "1234"

	_, err := changing.UpdatePIN(t.Context(), p, identity.UpdatePINInput{PIN: "5678", CurrentPIN: &current})

	testkit.RequireCode(t, err, "SYSTEM_SESSION_VERIFYING")
	_, err = m.QuickLogin(t.Context(), principal.Principal{}, quickLoginInput("PINFAIL", "5678"))
	require.NoError(t, err)
}
