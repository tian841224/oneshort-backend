//go:build integration

// 用途：驗證封禁理由與管理列表索引，升降版不可改寫已存在的封禁。

package migrations_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func TestAdminListsMigration_ConstraintsAndRollback(t *testing.T) {
	pool := testkit.NewDB(t)
	ctx := t.Context()
	m, err := db.NewMigrator(pool)
	require.NoError(t, err)
	defer func() { _ = m.Close() }()
	const insert = `INSERT INTO identity.bans(id,provider,subject,reason,created_at) VALUES ($1,'DISCORD',$2,$3,$4)`
	const update = `UPDATE identity.bans SET reason=$2 WHERE id=$1`
	const indexes = `SELECT count(*) FROM pg_indexes
        WHERE (schemaname,tablename,indexname) IN (
            ('identity','bans','bans_created_idx'),
            ('guild','guilds','guilds_admin_list_idx'),
            ('party','parties','parties_admin_list_idx')
        )`
	valid := strings.Repeat("界", 500)
	tooLong := valid + "外"
	id := newID()
	_, err = pool.Exec(ctx, insert, id, "134", valid, now)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, insert, newID(), "135", nil, now)
	require.NoError(t, err)
	for _, bad := range []string{tooLong, "", " \t\n\u0085\u3000"} {
		_, err = pool.Exec(ctx, update, id, bad)
		require.True(t, db.IsCheckViolation(err, "bans_reason_ck"), "%v", err)
	}
	var n int
	for range 2 {
		require.NoError(t, m.DownTo(ctx, 20261215103517))
		require.NoError(t, pool.QueryRow(ctx, indexes).Scan(&n))
		require.Zero(t, n)
		_, err = pool.Exec(ctx, update, id, tooLong)
		require.NoError(t, err)
		// 舊資料若無法套用新約束，整筆升版失敗，留下原值供查明。
		require.Error(t, m.Up(ctx))
		var reason string
		require.NoError(t, pool.QueryRow(ctx, "SELECT reason FROM identity.bans WHERE id=$1", id).Scan(&reason))
		require.Equal(t, tooLong, reason)
		require.NoError(t, pool.QueryRow(ctx, indexes).Scan(&n))
		require.Zero(t, n)
		_, err = pool.Exec(ctx, update, id, valid)
		require.NoError(t, err)
		require.NoError(t, m.Up(ctx))
		require.NoError(t, pool.QueryRow(ctx, indexes).Scan(&n))
		require.Equal(t, 3, n)
		require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM identity.bans WHERE
            (id=$1 AND reason=$2) OR (subject='135' AND reason IS NULL)`, id, valid).Scan(&n))
		require.Equal(t, 2, n)
	}
}
