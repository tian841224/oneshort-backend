//go:build integration

// 用途：驗證封禁採用鎖定後的帳號歸屬、權限及時間，並且只在交易提交後廣播撤銷。

package identity_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/identity/discord"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/page"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func banAdmin(t *testing.T, m *identity.Module, dc *discord.Fake, pool *db.Pool, subject string) principal.Principal {
	t.Helper()
	_, actor := discordLoginAs(t, m, dc, principal.Principal{}, subject)
	_, err := pool.Exec(t.Context(), `UPDATE identity.accounts SET is_admin=true WHERE id=$1`, actor.AccountID)
	require.NoError(t, err)
	// 保留升為管理員前的 Principal，驗證用例採用鎖定後的權限。
	return actor
}

func applyBan(ctx context.Context, m *identity.Module, pool *db.Pool, actor principal.Principal, in identity.BanInput) error {
	return db.NewRunner(pool, db.Hooks{}).Run(ctx, func(ctx context.Context, tx db.Tx) error {
		_, err := m.Ban(ctx, tx, actor, in)
		return err
	})
}

func TestBan_ConcurrentPreBan(t *testing.T) {
	ctx := t.Context()
	m, dc, pool, _, _ := newDiscordModule(t)
	admins := []principal.Principal{banAdmin(t, m, dc, pool, "1001"), banAdmin(t, m, dc, pool, "1002")}
	in := identity.BanInput{DiscordID: "2001"}
	errs := testkit.RunConcurrently(6, func(i int) error {
		return applyBan(ctx, m, pool, admins[i%len(admins)], in)
	})
	var successes int
	for _, err := range errs {
		if err == nil {
			successes++
		} else {
			testkit.RequireCode(t, err, identity.ErrBanConflict.Code)
		}
	}
	require.Equal(t, 1, successes)
	list, err := m.ListBans(ctx, pool, identity.BanFilter{}, page.Request[identity.BanCursor]{Limit: 10})
	require.NoError(t, err)
	require.Len(t, list.Items, 1)
	require.Equal(t, "2001", list.Items[0].DiscordID)
	require.Equal(t, identity.BanStatus("ACTIVE"), list.Items[0].Status)
}

func TestBan_RollbackAndCommit(t *testing.T) {
	ctx := t.Context()
	m, dc, pool, _, broadcast := newDiscordModule(t)
	admin := banAdmin(t, m, dc, pool, "1001")
	in := identity.BanInput{DiscordID: "2001"}
	a, p1 := discordLoginAs(t, m, dc, principal.Principal{}, in.DiscordID)
	b, p2 := discordLoginAs(t, m, dc, principal.Principal{}, in.DiscordID)
	forced := errors.New("測試回滾")
	err := db.NewRunner(pool, db.Hooks{}).Run(ctx, func(ctx context.Context, tx db.Tx) error {
		if _, err := m.Ban(ctx, tx, admin, in); err != nil {
			return err
		}
		require.Empty(t, broadcast.sessions())
		return forced
	})
	require.ErrorIs(t, err, forced)
	require.Empty(t, broadcast.sessions())
	require.Nil(t, readSession(t, pool, p1.SessionID).revokedAt)
	require.Nil(t, readSession(t, pool, p2.SessionID).revokedAt)
	require.NoError(t, applyBan(ctx, m, pool, admin, in))
	require.ElementsMatch(t, []uuid.UUID{p1.SessionID, p2.SessionID}, broadcast.sessions())
	for _, token := range []string{a.Token, b.Token} {
		p, err := m.Resolve(ctx, token)
		require.NoError(t, err)
		require.False(t, p.HasSession())
	}
	require.Nil(t, readSession(t, pool, admin.SessionID).revokedAt)
}

func TestBan_RechecksSubjectAndActorAfterLock(t *testing.T) {
	ctx := t.Context()
	m, dc, pool, clk, broadcast := newDiscordModule(t)
	admin := banAdmin(t, m, dc, pool, "1001")
	_, owner := registerMemberPrincipal(t, m, "BANMOVE", "1234", "即將解綁")
	in := identity.BanInput{DiscordID: "2001"}
	link, err := m.LinkDiscord(ctx, owner, banLinkInput(t, m, dc, owner, in.DiscordID))
	require.NoError(t, err)
	require.True(t, link.HasPIN)
	runWhileLocked := func(locked uuid.UUID, mutation string, advance time.Duration) error {
		t.Helper()
		tx, err := pool.Begin(ctx)
		require.NoError(t, err)
		defer func() { _ = testkit.Rollback(tx) }()
		var blocker int
		require.NoError(t, tx.QueryRow(ctx, `SELECT pg_backend_pid() FROM identity.accounts WHERE id=$1 FOR UPDATE`, locked).Scan(&blocker))
		if mutation != "" {
			_, err = tx.Exec(ctx, mutation, locked)
			require.NoError(t, err)
		}
		done := make(chan error, 1)
		go func() { done <- applyBan(ctx, m, pool, admin, in) }()
		banWaitForBlocker(t, pool, blocker)
		clk.Advance(advance)
		require.NoError(t, tx.Commit(ctx))
		return <-done
	}
	require.NoError(t, runWhileLocked(owner.AccountID, `DELETE FROM identity.auth_identities WHERE account_id=$1`, 0))
	require.Nil(t, readSession(t, pool, owner.SessionID).revokedAt)
	require.Empty(t, broadcast.sessions())

	until := clk.Now().Add(time.Minute)
	in = identity.BanInput{DiscordID: "2002", BannedUntil: &until}
	testkit.RequireCode(t, runWhileLocked(admin.AccountID, "", time.Minute), identity.ErrBanInvalid.Code)

	in = identity.BanInput{DiscordID: "2003"}
	admin.IsAdmin = true
	testkit.RequireCode(t, runWhileLocked(admin.AccountID, `UPDATE identity.accounts SET is_admin=false WHERE id=$1`, 0), apperr.ErrAdminRequired.Code)
	var count int
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM identity.bans`).Scan(&count))
	require.Equal(t, 1, count)
}
