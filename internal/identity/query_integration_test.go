//go:build integration

// 用途：驗證會員統計的帳號範圍與呼叫端交易的快照。

package identity_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func TestCountMembers_RegisteredPlayersInCallerSnapshot(t *testing.T) {
	m, dc, pool, clk, _ := newDiscordModule(t)
	ctx := t.Context()
	check := func(q db.Querier, want int64) {
		t.Helper()
		got, err := m.CountMembers(ctx, q)
		require.NoError(t, err)
		require.Equal(t, want, got)
	}
	newGuest(t, m)
	check(pool, 0)

	discordLoginAs(t, m, dc, principal.Principal{}, "1001")
	discordLoginAs(t, m, dc, principal.Principal{}, "2001")
	_, err := pool.Exec(ctx, `INSERT INTO identity.bans (id, provider, subject, created_at) VALUES ($1, 'DISCORD', '2001', $2)`, uuid.New(), clk.Now())
	require.NoError(t, err)
	discordLoginAs(t, m, dc, principal.Principal{}, "3001")
	_, target := registerMemberPrincipal(t, m, "COUNT1", "1122", "保留帳號")
	check(pool, 4)

	_, merged := discordLoginAs(t, m, dc, principal.Principal{}, "4001")
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	require.NoError(t, err)
	defer func() { _ = testkit.Rollback(tx) }()
	check(tx, 5)
	_, err = pool.Exec(ctx, `UPDATE identity.accounts SET merged_into = $1 WHERE id = $2`, target.AccountID, merged.AccountID)
	require.NoError(t, err)
	check(tx, 5)
	check(pool, 4)
}
