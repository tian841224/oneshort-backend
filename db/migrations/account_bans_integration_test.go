//go:build integration

// 用途：封禁必須指定一種對象，降版不能默默清除會員封禁或影響舊 Discord 封禁。

package migrations_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func TestAccountBansMigration_TargetAndRollback(t *testing.T) {
	ctx := t.Context()
	pool := testkit.NewDB(t)
	m, err := db.NewMigrator(pool)
	require.NoError(t, err)
	defer func() { _ = m.Close() }()
	const previous = 20261220130000
	require.NoError(t, m.DownTo(ctx, previous))
	member, external, platform := newID(), newID(), newID()
	_, err = pool.Exec(ctx, `INSERT INTO identity.accounts (id,kind,created_at) VALUES ($1,'MEMBER',$2)`, member, now)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO identity.bans (id,provider,subject,created_at) VALUES ($1,'DISCORD','301',$2)`, external, now)
	require.NoError(t, err)
	require.NoError(t, m.Up(ctx))
	const insert = `INSERT INTO identity.bans (id,provider,subject,account_id,created_at) VALUES ($1,$2,$3,$4,$5)`
	_, err = pool.Exec(ctx, insert, platform, "ACCOUNT", nil, member, now)
	require.NoError(t, err)
	for _, bad := range []struct {
		provider string
		subject  any
		account  any
	}{
		{"ACCOUNT", nil, nil},
		{"ACCOUNT", "301", member},
		{"DISCORD", nil, nil},
		{"DISCORD", "301", member},
	} {
		_, err = pool.Exec(ctx, insert, newID(), bad.provider, bad.subject, bad.account, now)
		require.True(t, db.IsCheckViolation(err, "bans_target_ck"), "%v", err)
	}
	_, err = pool.Exec(ctx, insert, newID(), "ACCOUNT", nil, newID(), now)
	require.True(t, db.IsForeignKeyViolation(err, "bans_account_id_fk"), "%v", err)
	require.Error(t, m.DownTo(ctx, previous))
	var count int
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM identity.unlifted_account_bans_v WHERE account_id=$1`, member).Scan(&count))
	require.Equal(t, 1, count)
	_, err = pool.Exec(ctx, "DELETE FROM identity.bans WHERE id=$1", platform)
	require.NoError(t, err)
	require.NoError(t, m.DownTo(ctx, previous))
	require.NoError(t, m.Up(ctx))
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM identity.bans WHERE id=$1 AND provider='DISCORD' AND subject='301' AND account_id IS NULL`, external).Scan(&count))
	require.Equal(t, 1, count)
}
