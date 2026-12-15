//go:build integration

// 用途：驗證會員統計的帳號範圍與呼叫端交易的快照。

package identity_test

import (
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/identity/discord"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func TestCountMembers_RegisteredPlayersInCallerSnapshot(t *testing.T) {
	m, dc, pool, _, _ := newDiscordModule(t)
	ctx := t.Context()
	check := func(q db.Querier, want int64) {
		t.Helper()
		got, err := m.CountMembers(ctx, q)
		require.NoError(t, err)
		require.Equal(t, want, got)
	}
	newGuest(t, m)
	check(pool, 0)

	admin := banAdmin(t, m, dc, pool, "1001")
	discordLoginAs(t, m, dc, principal.Principal{}, "2001")
	require.NoError(t, applyBan(ctx, m, pool, admin, identity.BanInput{DiscordID: "2001"}))
	discordLoginAs(t, m, dc, principal.Principal{}, "3001")
	_, target := registerMemberPrincipal(t, m, "COUNT1", "1122", "保留帳號")
	check(pool, 4)

	discordLoginAs(t, m, dc, principal.Principal{}, "4001")
	auth, err := m.AuthorizeDiscord(ctx, target, identity.DiscordIntentLink)
	require.NoError(t, err)
	dc.SetUser("merge-count", discord.User{ID: "4001"})
	link, err := m.LinkDiscord(ctx, target, identity.LinkDiscordInput{
		Code: "merge-count", State: extractStateFromAuthURL(t, auth.AuthorizeURL), StateCookie: auth.StateCookie,
	})
	require.NoError(t, err)
	require.NotNil(t, link.MergePreview)
	require.NotNil(t, link.MergePreview.MergeToken)
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	require.NoError(t, err)
	defer func() { _ = testkit.Rollback(tx) }()
	check(tx, 5)
	_, err = m.ConfirmAccountMerge(ctx, target, identity.ConfirmAccountMergeInput{MergeToken: *link.MergePreview.MergeToken})
	require.NoError(t, err)
	check(tx, 5)
	check(pool, 4)
}
