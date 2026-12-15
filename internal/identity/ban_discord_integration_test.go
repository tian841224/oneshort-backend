//go:build integration

// 用途：以未提交的封禁重現 Discord 首次登入、綁定或移轉帳號時的競爭。

package identity_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/identity/discord"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func banWaitForBlocker(t *testing.T, pool *db.Pool, blocker int) int {
	t.Helper()
	var pid int
	require.Eventually(t, func() bool {
		return pool.QueryRow(t.Context(), `SELECT pid FROM pg_stat_activity
			WHERE datname=current_database() AND wait_event_type='Lock'
			AND $1::int=ANY(pg_blocking_pids(pid))`, blocker).Scan(&pid) == nil
	}, 3*time.Second, 10*time.Millisecond)
	return pid
}

func banLinkInput(t *testing.T, m *identity.Module, dc *discord.Fake, p principal.Principal, subject string) identity.LinkDiscordInput {
	t.Helper()
	auth, err := m.AuthorizeDiscord(t.Context(), p, identity.DiscordIntentLink)
	require.NoError(t, err)
	code := uuid.NewString()
	dc.SetUser(code, discord.User{ID: subject})
	return identity.LinkDiscordInput{
		Code: code, State: extractStateFromAuthURL(t, auth.AuthorizeURL), StateCookie: auth.StateCookie,
	}
}

func TestBan_PendingBanPreventsDiscordAssignment(t *testing.T) {
	ctx := t.Context()
	m, dc, pool, clk, broadcast := newDiscordModule(t)
	const loginID, linkID, mergeID = "135001", "135002", "135003"
	auth, err := m.AuthorizeDiscord(ctx, principal.Principal{}, identity.DiscordIntentLogin)
	require.NoError(t, err)
	dc.SetUser("login", discord.User{ID: loginID})
	login := identity.DiscordCallbackInput{
		Code: "login", State: extractStateFromAuthURL(t, auth.AuthorizeURL), StateCookie: auth.StateCookie,
	}
	_, caller := registerMemberPrincipal(t, m, "BLINK", "1234", "嘗試綁定")
	link := banLinkInput(t, m, dc, caller, linkID)
	_, source := discordLoginAs(t, m, dc, principal.Principal{}, mergeID)
	_, target := registerMemberPrincipal(t, m, "BMERGE", "1234", "合併目標")
	preview, err := m.LinkDiscord(ctx, target, banLinkInput(t, m, dc, target, mergeID))
	require.NoError(t, err)
	require.NotNil(t, preview.MergePreview)
	require.NotNil(t, preview.MergePreview.MergeToken)
	merge := identity.ConfirmAccountMergeInput{MergeToken: *preview.MergePreview.MergeToken}

	// 身分尚未綁定時沒有帳號可鎖。只在外部身分上保留交易鎖，確認三種入口都會等候並重讀封禁。
	for _, tc := range []struct {
		name    string
		subject string
		apply   func() error
	}{
		{"首次登入", loginID, func() error {
			_, err := m.CompleteDiscordLogin(ctx, principal.Principal{}, login)
			return err
		}},
		{"首次綁定", linkID, func() error {
			_, err := m.LinkDiscord(ctx, caller, link)
			return err
		}},
		{"合併", mergeID, func() error {
			_, err := m.ConfirmAccountMerge(ctx, target, merge)
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pending, err := pool.Begin(ctx)
			require.NoError(t, err)
			defer func() { _ = testkit.Rollback(pending) }()
			_, err = pending.Exec(ctx, `SELECT pg_advisory_xact_lock(1869835589, hashtext($1::text))`, tc.subject)
			require.NoError(t, err)
			var blocker int
			require.NoError(t, pending.QueryRow(ctx, `INSERT INTO identity.bans (id,provider,subject,created_at)
				VALUES ($1,'DISCORD',$2,$3) RETURNING pg_backend_pid()`, uuid.New(), tc.subject, clk.Now()).Scan(&blocker))
			done := make(chan error, 1)
			go func() { done <- tc.apply() }()
			banWaitForBlocker(t, pool, blocker)
			require.NoError(t, pending.Commit(ctx))
			testkit.RequireCode(t, <-done, identity.ErrAccountBanned.Code)
		})
	}
	var accounts []uuid.UUID
	require.NoError(t, pool.QueryRow(ctx, `SELECT array_agg(account_id) FROM identity.auth_identities`).Scan(&accounts))
	require.Equal(t, []uuid.UUID{source.AccountID}, accounts)
	require.ElementsMatch(t, []uuid.UUID{source.SessionID, caller.SessionID}, broadcast.sessions())
}
