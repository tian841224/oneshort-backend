//go:build integration

// 用途：驗證歷史資料清理用的部分索引可升降版，且只留下排程執行紀錄仍在使用的一個。

package migrations_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func TestHistoryRetentionIndexesMigration_DownAndUp(t *testing.T) {
	pool := testkit.NewDB(t)
	m, err := db.NewMigrator(pool)
	require.NoError(t, err)
	defer func() { _ = m.Close() }()
	ctx := t.Context()
	// 每個索引的名稱、所屬資料表與定義中必須出現的片段（涵蓋欄位與部分索引條件）。
	indexes := []struct {
		schema, name string
		parts        []string
	}{
		{"party", "parties_closed_at_idx", []string{"ON party.parties", "(closed_at, id)", "WHERE (status = 'CLOSED'::text)"}},
		{"guild", "guild_match_runs_retention_idx", []string{"ON guild.guild_match_runs", "(cycle_start)", "WHERE (status <> 'GENERATED'::text)"}},
		{"identity", "bans_lifted_at_idx", []string{"ON identity.bans", "(lifted_at)", "WHERE (lifted_at IS NOT NULL)"}},
		{"identity", "bans_banned_until_idx", []string{"ON identity.bans", "(banned_until)", "WHERE ((lifted_at IS NULL) AND (banned_until IS NOT NULL))"}},
		{"platform", "job_runs_finished_at_idx", []string{"ON platform.job_runs", "(finished_at)", "WHERE (status <> 'RUNNING'::text)"}},
	}
	requireIndexes := func() {
		t.Helper()
		for _, idx := range indexes {
			var def string
			var valid bool
			require.NoError(t, pool.QueryRow(ctx, `SELECT i.indexdef, x.indisvalid FROM pg_indexes AS i
				JOIN pg_class AS c ON c.relname = i.indexname
				JOIN pg_namespace AS n ON n.oid = c.relnamespace AND n.nspname = i.schemaname
				JOIN pg_index AS x ON x.indexrelid = c.oid
				WHERE i.schemaname=$1 AND i.indexname=$2`, idx.schema, idx.name).Scan(&def, &valid), idx.name)
			require.True(t, valid, idx.name)
			for _, part := range idx.parts {
				require.Contains(t, def, part, idx.name)
			}
		}
	}
	for range 2 {
		require.NoError(t, m.DownTo(ctx, 20261222151221))
		requireIndexes()
		require.NoError(t, m.DownTo(ctx, 20261220120000))
		for _, idx := range indexes {
			var n int
			require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM pg_indexes WHERE schemaname=$1 AND indexname=$2`, idx.schema, idx.name).Scan(&n))
			require.Zero(t, n, idx.name)
		}
		require.NoError(t, m.Up(ctx))
		for _, idx := range indexes {
			var n, want int
			if idx.name == "job_runs_finished_at_idx" {
				want = 1
			}
			require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM pg_indexes WHERE schemaname=$1 AND indexname=$2`, idx.schema, idx.name).Scan(&n))
			require.Equal(t, want, n, idx.name)
		}
	}
}
